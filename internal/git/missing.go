package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MissingPack describes a pack file whose .idx is present but .pack is absent.
type MissingPack struct {
	PackPath    string // relative path e.g. "objects/pack/pack-abc123.pack"
	IdxPath     string // relative path e.g. "objects/pack/pack-abc123.idx"
	ObjectCount int    // number of objects listed in the index
}

// MissingObject describes a git object referenced in the graph but not available locally.
type MissingObject struct {
	SHA1      string
	LoosePath string // relative loose object path e.g. "objects/ab/cdef..."
	InMissing string // name of the missing pack that contains this object (if known)
}

// MissingResult holds the full analysis of a local .git dump.
type MissingResult struct {
	MissingPacks   []MissingPack
	MissingObjects []MissingObject
	Errors         []string
}

// bfsEntry is a queue item for the object graph traversal.
// wantType carries the expected object type derived from context (e.g. a tree
// entry with mode "040000" is known to be a tree before we read it).
// When wantType is ObjectBlob we only check existence — no content is read.
type bfsEntry struct {
	sha1     string
	wantType ObjectType
}

// FindMissing analyses an existing local .git directory and returns everything
// that is referenced but not available: pack files with missing data and loose
// objects that are part of the commit graph but absent from both loose storage
// and all available packs.
func FindMissing(gitDir string) (*MissingResult, error) {
	result := &MissingResult{}

	// --- Step 1: find pack files whose .idx is present but .pack is absent ---
	idxFiles, _ := filepath.Glob(filepath.Join(gitDir, "objects", "pack", "*.idx"))

	// allKnownSHA1s: sha1 → pack basename (even if the pack is missing on disk).
	allKnownSHA1s := make(map[string]string)

	for _, idxPath := range idxFiles {
		data, err := os.ReadFile(idxPath)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("read %s: %v", idxPath, err))
			continue
		}

		sha1s, err := ParsePackIndex(data)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("parse %s: %v", idxPath, err))
			continue
		}

		packPath := strings.TrimSuffix(idxPath, ".idx") + ".pack"
		packName := filepath.Base(packPath)
		packExists := fileExists(packPath)

		relIdx, _ := filepath.Rel(gitDir, idxPath)
		relPack, _ := filepath.Rel(gitDir, packPath)

		if !packExists {
			result.MissingPacks = append(result.MissingPacks, MissingPack{
				PackPath:    filepath.ToSlash(relPack),
				IdxPath:     filepath.ToSlash(relIdx),
				ObjectCount: len(sha1s),
			})
		}

		for _, sha1 := range sha1s {
			allKnownSHA1s[sha1] = packName
		}
	}

	// --- Step 2: walk the object graph from HEAD and collect missing objects ---
	// Pack files are opened but not loaded into RAM — objects are read on demand.
	ps := newPackStore(gitDir)
	defer ps.close()

	commitSHA, err := resolveHEAD(gitDir)
	if err != nil {
		return result, fmt.Errorf("resolve HEAD: %w", err)
	}

	visited := make(map[string]bool)
	queue := []bfsEntry{{sha1: commitSHA, wantType: ObjectCommit}}

	for len(queue) > 0 {
		entry := queue[0]
		queue = queue[1:]

		if visited[entry.sha1] {
			continue
		}
		visited[entry.sha1] = true

		sha1 := entry.sha1
		loosePath, _ := LooseObjectPath(sha1)

		// Blobs have no children: just check existence without reading content.
		if entry.wantType == ObjectBlob {
			if !objectExists(gitDir, sha1, ps) {
				mo := MissingObject{SHA1: sha1, LoosePath: loosePath}
				if pack, known := allKnownSHA1s[sha1]; known {
					mo.InMissing = pack
				}
				result.MissingObjects = append(result.MissingObjects, mo)
			}
			continue
		}

		// Commits, trees, tags: load full content to traverse children.
		obj, err := loadObject(gitDir, sha1, ps)
		if err != nil {
			mo := MissingObject{SHA1: sha1, LoosePath: loosePath}
			if pack, known := allKnownSHA1s[sha1]; known {
				mo.InMissing = pack
			}
			result.MissingObjects = append(result.MissingObjects, mo)
			continue
		}

		switch obj.Type {
		case ObjectCommit:
			commit, err := ParseCommitObject(sha1, obj.Content)
			if err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("parse commit %s: %v", sha1, err))
				continue
			}
			queue = append(queue, bfsEntry{sha1: commit.Tree, wantType: ObjectTree})
			for _, p := range commit.Parents {
				queue = append(queue, bfsEntry{sha1: p, wantType: ObjectCommit})
			}

		case ObjectTree:
			entries, err := ParseTreeObject(obj.Content)
			if err != nil {
				result.Errors = append(result.Errors, fmt.Sprintf("parse tree %s: %v", sha1, err))
				continue
			}
			for _, e := range entries {
				switch {
				case e.Mode == "040000" || e.Mode == "40000":
					queue = append(queue, bfsEntry{sha1: e.SHA1, wantType: ObjectTree})
				case e.Mode == "160000":
					// Submodule commit — not stored locally, skip.
				default:
					queue = append(queue, bfsEntry{sha1: e.SHA1, wantType: ObjectBlob})
				}
			}

		case ObjectTag:
			for _, line := range strings.Split(string(obj.Content), "\n") {
				if strings.HasPrefix(line, "object ") {
					queue = append(queue, bfsEntry{sha1: strings.TrimPrefix(line, "object "), wantType: ObjectCommit})
					break
				}
			}
		}
	}

	return result, nil
}

// fileExists reports whether a file exists and is not a directory.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
