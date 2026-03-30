package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ReconstructResult holds the outcome of a working tree reconstruction.
type ReconstructResult struct {
	FilesWritten int
	Errors       []string // non-fatal errors encountered during traversal
}

// HeadInfo holds basic information about the HEAD commit.
type HeadInfo struct {
	SHA     string // full commit SHA1
	Message string // first line of the commit message
}

// GetHeadInfo resolves HEAD and returns the commit SHA and first line of the message.
func GetHeadInfo(gitDir string) (*HeadInfo, error) {
	ps := newPackStore(gitDir)
	defer ps.close()

	commitSHA, err := resolveHEAD(gitDir)
	if err != nil {
		return nil, fmt.Errorf("resolve HEAD: %w", err)
	}

	obj, err := loadObject(gitDir, commitSHA, ps)
	if err != nil {
		return &HeadInfo{SHA: commitSHA, Message: "(commit object not available)"}, nil
	}

	commit, err := ParseCommitObject(commitSHA, obj.Content)
	if err != nil {
		return &HeadInfo{SHA: commitSHA, Message: "(could not parse commit)"}, nil
	}

	return &HeadInfo{SHA: commitSHA, Message: firstLine(commit.Message)}, nil
}

// CountReachableBlobs counts all blob objects reachable from HEAD without writing anything.
func CountReachableBlobs(gitDir string) (int, error) {
	ps := newPackStore(gitDir)
	defer ps.close()

	commitSHA, err := resolveHEAD(gitDir)
	if err != nil {
		return 0, fmt.Errorf("resolve HEAD: %w", err)
	}

	return countTreeBlobs(gitDir, commitSHA, ps)
}

// countTreeBlobs recursively counts all blob objects reachable from a commit SHA.
func countTreeBlobs(gitDir, commitSHA string, ps *packStore) (int, error) {
	obj, err := loadObject(gitDir, commitSHA, ps)
	if err != nil {
		return 0, fmt.Errorf("load commit %s: %w", commitSHA, err)
	}

	commit, err := ParseCommitObject(commitSHA, obj.Content)
	if err != nil {
		return 0, fmt.Errorf("parse commit %s: %w", commitSHA, err)
	}

	visited := make(map[string]bool)
	return countBlobsInTree(gitDir, commit.Tree, ps, visited), nil
}

// countBlobsInTree recursively counts blob entries in a tree.
func countBlobsInTree(gitDir, treeSHA string, ps *packStore, visited map[string]bool) int {
	if visited[treeSHA] {
		return 0
	}
	visited[treeSHA] = true

	obj, err := loadObject(gitDir, treeSHA, ps)
	if err != nil {
		return 0
	}

	entries, err := ParseTreeObject(obj.Content)
	if err != nil {
		return 0
	}

	count := 0
	for _, e := range entries {
		switch {
		case e.Mode == "040000" || e.Mode == "40000":
			count += countBlobsInTree(gitDir, e.SHA1, ps, visited)
		case e.Mode == "160000":
			// submodule — skip
		default:
			count++
		}
	}
	return count
}

// Reconstruct walks the git object graph starting from the HEAD commit and
// writes all reachable source files to outputDir.
//
// It transparently reads from both loose objects and pack files, so it works
// whether the repository objects are unpacked or consolidated into a .pack.
//
// gitDir is the path to the local reconstructed .git directory.
// outputDir is where the working tree files will be written.
// progress is an optional callback called with live status messages (pass nil to silence).
func Reconstruct(gitDir, outputDir string, progress func(string)) (*ReconstructResult, error) {
	result := &ReconstructResult{}

	emit := func(msg string) {
		if progress != nil {
			progress(msg)
		}
	}

	ps := newPackStore(gitDir)
	defer ps.close()

	commitSHA, err := resolveHEAD(gitDir)
	if err != nil {
		return nil, fmt.Errorf("resolve HEAD: %w", err)
	}

	obj, err := loadObject(gitDir, commitSHA, ps)
	if err != nil {
		return nil, fmt.Errorf("load commit object %s: %w", commitSHA, err)
	}

	if obj.Type != ObjectCommit {
		return nil, fmt.Errorf("HEAD points to a %s object, expected commit", obj.Type)
	}

	commit, err := ParseCommitObject(commitSHA, obj.Content)
	if err != nil {
		return nil, fmt.Errorf("parse commit %s: %w", commitSHA, err)
	}

	if progress != nil {
		emit(fmt.Sprintf("[>] HEAD → %s", commitSHA))
		emit(fmt.Sprintf("[>] Commit: %s", firstLine(commit.Message)))
	}

	reconstructTree(gitDir, outputDir, commit.Tree, "/", ps, result, progress)

	return result, nil
}

// packStore provides on-demand access to objects stored in .pack files.
// Pack files are kept open but never fully loaded into memory — objects are
// read at their specific offset via io.ReaderAt as needed.
type packStore struct {
	entries []packedEntry
}

type packedEntry struct {
	index PackIndex
	file  *os.File
	size  int64
}

// newPackStore opens every .idx/.pack pair found under <gitDir>/objects/pack/.
// Pack data is NOT loaded into memory; files are read on demand via ReadAt.
func newPackStore(gitDir string) *packStore {
	ps := &packStore{}

	idxFiles, _ := filepath.Glob(filepath.Join(gitDir, "objects", "pack", "*.idx"))
	for _, idxPath := range idxFiles {
		idxData, err := os.ReadFile(idxPath)
		if err != nil {
			continue
		}
		idx, err := LoadPackIndex(idxData)
		if err != nil {
			continue
		}
		packPath := strings.TrimSuffix(idxPath, ".idx") + ".pack"
		f, err := os.Open(packPath)
		if err != nil {
			continue
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			continue
		}
		ps.entries = append(ps.entries, packedEntry{index: idx, file: f, size: info.Size()})
	}

	return ps
}

// close releases all open pack file handles.
func (ps *packStore) close() {
	for _, e := range ps.entries {
		e.file.Close()
	}
}

// has reports whether the given SHA1 is present in any pack index.
// It does not read the pack data.
func (ps *packStore) has(sha1 string) bool {
	for _, e := range ps.entries {
		if _, ok := e.index[sha1]; ok {
			return true
		}
	}
	return false
}

// get extracts an object by SHA1 from the first pack that contains it.
// Only the bytes at the object's offset are read — the pack file is not buffered.
func (ps *packStore) get(sha1 string) (*Object, error) {
	for _, e := range ps.entries {
		off, ok := e.index[sha1]
		if !ok {
			continue
		}
		obj, err := ExtractFromPack(e.file, e.size, e.index, off)
		if err != nil {
			continue
		}
		obj.SHA1 = sha1
		return obj, nil
	}
	return nil, fmt.Errorf("object %s not found in any pack file", sha1)
}

// loadObject reads a git object by SHA1, trying loose storage first then packs.
func loadObject(gitDir, sha1 string, ps *packStore) (*Object, error) {
	// Try loose object first.
	relPath, err := LooseObjectPath(sha1)
	if err != nil {
		return nil, err
	}
	if compressed, err := os.ReadFile(filepath.Join(gitDir, relPath)); err == nil {
		raw, err := DecompressObject(compressed)
		if err != nil {
			return nil, fmt.Errorf("decompress loose object %s: %w", sha1, err)
		}
		return ParseLooseObject(sha1, raw)
	}

	// Fall back to pack files.
	if ps != nil {
		return ps.get(sha1)
	}

	return nil, fmt.Errorf("object %s not found (loose or packed)", sha1)
}

// objectExists reports whether a git object is available locally without reading its content.
// It checks loose storage (via stat) and pack indexes.
func objectExists(gitDir, sha1 string, ps *packStore) bool {
	relPath, err := LooseObjectPath(sha1)
	if err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(gitDir, relPath)); err == nil {
		return true
	}
	return ps != nil && ps.has(sha1)
}

// resolveHEAD reads HEAD and resolves it to a commit SHA1.
func resolveHEAD(gitDir string) (string, error) {
	headData, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return "", fmt.Errorf("read HEAD: %w", err)
	}

	ref, detached, err := ParseHEAD(headData)
	if err != nil {
		return "", err
	}

	if detached {
		return ref, nil
	}

	// Try reading the loose ref file first (e.g. refs/heads/main).
	refPath := filepath.Join(gitDir, filepath.FromSlash(ref))
	if refData, err := os.ReadFile(refPath); err == nil {
		return strings.TrimSpace(string(refData)), nil
	}

	// Fall back to packed-refs.
	return lookupPackedRef(gitDir, ref)
}

// lookupPackedRef finds the SHA1 for a named ref in the packed-refs file.
func lookupPackedRef(gitDir, refName string) (string, error) {
	data, err := os.ReadFile(filepath.Join(gitDir, "packed-refs"))
	if err != nil {
		return "", fmt.Errorf("read packed-refs: %w", err)
	}

	for _, r := range ParsePackedRefs(data) {
		if r.Name == refName {
			return r.SHA1, nil
		}
	}

	return "", fmt.Errorf("ref %q not found in packed-refs", refName)
}

// reconstructTree recursively writes all blob files from a tree object to outputDir.
// For each directory it emits one summary line: path, short SHA, file count, ok/failed.
func reconstructTree(gitDir, outputDir, treeSHA, prefix string, ps *packStore, result *ReconstructResult, progress func(string)) {
	emit := func(msg string) {
		if progress != nil {
			progress(msg)
		}
	}

	obj, err := loadObject(gitDir, treeSHA, ps)
	if err != nil {
		msg := fmt.Sprintf("load tree %s: %v", treeSHA, err)
		result.Errors = append(result.Errors, msg)
		emit(fmt.Sprintf("  [!] %s", msg))
		return
	}

	if obj.Type != ObjectTree {
		msg := fmt.Sprintf("expected tree object, got %s for %s", obj.Type, treeSHA)
		result.Errors = append(result.Errors, msg)
		emit(fmt.Sprintf("  [!] %s", msg))
		return
	}

	entries, err := ParseTreeObject(obj.Content)
	if err != nil {
		msg := fmt.Sprintf("parse tree %s: %v", treeSHA, err)
		result.Errors = append(result.Errors, msg)
		emit(fmt.Sprintf("  [!] %s", msg))
		return
	}

	// Separate direct files from subdirectories.
	var subtrees []TreeEntry
	var files []TreeEntry
	for _, e := range entries {
		if e.Mode == "040000" || e.Mode == "40000" {
			subtrees = append(subtrees, e)
		} else if e.Mode != "160000" { // skip submodules
			files = append(files, e)
		}
	}

	// Process direct files and count results.
	ok, failed := 0, 0
	for _, e := range files {
		entryPath := prefix + e.Name
		if err := writeBlobFile(gitDir, outputDir, e.SHA1, entryPath, ps); err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("write %s: %v", entryPath, err))
			failed++
		} else {
			result.FilesWritten++
			ok++
		}
	}

	// Emit one summary line for this directory.
	sha8 := treeSHA
	if len(sha8) > 8 {
		sha8 = sha8[:8]
	}
	emit(fmt.Sprintf("  %-45s [%s]  %d files  →  %d ok  %d failed",
		prefix, sha8, len(files), ok, failed))

	// Recurse into subdirectories (each prints its own summary line).
	for _, e := range subtrees {
		reconstructTree(gitDir, outputDir, e.SHA1, prefix+e.Name+"/", ps, result, progress)
	}
}

// firstLine returns the first non-empty line of s.
func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line != "" {
			return line
		}
	}
	return s
}

// writeBlobFile loads a blob object and writes its content to the appropriate path.
func writeBlobFile(gitDir, outputDir, sha1, relPath string, ps *packStore) error {
	obj, err := loadObject(gitDir, sha1, ps)
	if err != nil {
		return fmt.Errorf("load blob %s: %w", sha1, err)
	}

	if obj.Type != ObjectBlob {
		return fmt.Errorf("expected blob object, got %s", obj.Type)
	}

	destPath := filepath.Join(outputDir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return fmt.Errorf("create parent directory: %w", err)
	}

	return os.WriteFile(destPath, obj.Content, 0o644)
}
