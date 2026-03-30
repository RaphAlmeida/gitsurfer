package git

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ObjectType represents the type of a git object.
type ObjectType string

const (
	ObjectBlob   ObjectType = "blob"
	ObjectTree   ObjectType = "tree"
	ObjectCommit ObjectType = "commit"
	ObjectTag    ObjectType = "tag"
)

// Object represents a parsed git loose object.
type Object struct {
	SHA1    string
	Type    ObjectType
	Size    int
	Content []byte
}

// TreeEntry represents a single entry inside a git tree object.
type TreeEntry struct {
	Mode string // "100644", "100755", "040000", "120000", etc.
	Name string
	SHA1 string
}

// CommitInfo holds the parsed content of a git commit object.
type CommitInfo struct {
	SHA1      string
	Tree      string   // SHA1 of the root tree object
	Parents   []string // SHA1s of parent commits (empty for root commits)
	Author    string
	Committer string
	Message   string
}

// LooseObjectPath returns the relative path of a loose object inside .git.
// e.g. "abc123..." → "objects/ab/c123..."
func LooseObjectPath(sha1 string) (string, error) {
	if len(sha1) != 40 {
		return "", fmt.Errorf("invalid SHA1 length: %d (expected 40)", len(sha1))
	}

	return "objects/" + sha1[:2] + "/" + sha1[2:], nil
}

// DecompressObject decompresses a zlib-compressed git loose object.
func DecompressObject(data []byte) ([]byte, error) {
	r, err := zlib.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("zlib open: %w", err)
	}
	defer r.Close()

	out, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("zlib read: %w", err)
	}

	return out, nil
}

// ParseLooseObject parses a decompressed git object.
// Git object format: "<type> <size>\0<content>"
func ParseLooseObject(sha1 string, raw []byte) (*Object, error) {
	null := bytes.IndexByte(raw, 0)
	if null < 0 {
		return nil, fmt.Errorf("missing null byte separator in object header")
	}

	header := string(raw[:null])
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 {
		return nil, fmt.Errorf("malformed object header: %q", header)
	}

	size, err := strconv.Atoi(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid object size in header: %q", parts[1])
	}

	return &Object{
		SHA1:    sha1,
		Type:    ObjectType(parts[0]),
		Size:    size,
		Content: raw[null+1:],
	}, nil
}

// ParseTreeObject parses the binary content of a tree object into its entries.
// Binary format (repeated): "<mode> <name>\0<20-byte-sha1>"
func ParseTreeObject(content []byte) ([]TreeEntry, error) {
	var entries []TreeEntry
	buf := content

	for len(buf) > 0 {
		sp := bytes.IndexByte(buf, ' ')
		if sp < 0 {
			return nil, fmt.Errorf("tree entry missing space separator")
		}
		mode := string(buf[:sp])
		buf = buf[sp+1:]

		null := bytes.IndexByte(buf, 0)
		if null < 0 {
			return nil, fmt.Errorf("tree entry missing null terminator after name")
		}
		name := string(buf[:null])
		buf = buf[null+1:]

		if len(buf) < 20 {
			return nil, fmt.Errorf("tree entry truncated: missing 20-byte SHA1 for %q", name)
		}
		sha1 := hex.EncodeToString(buf[:20])
		buf = buf[20:]

		entries = append(entries, TreeEntry{Mode: mode, Name: name, SHA1: sha1})
	}

	return entries, nil
}

// ParseCommitObject parses the text content of a git commit object.
func ParseCommitObject(sha1 string, content []byte) (*CommitInfo, error) {
	info := &CommitInfo{SHA1: sha1}
	text := string(content)

	// Header and message are separated by a blank line.
	headerEnd := strings.Index(text, "\n\n")

	var header string
	if headerEnd >= 0 {
		header = text[:headerEnd]
		info.Message = strings.TrimSpace(text[headerEnd+2:])
	} else {
		header = text
	}

	for _, line := range strings.Split(header, "\n") {
		switch {
		case strings.HasPrefix(line, "tree "):
			info.Tree = strings.TrimPrefix(line, "tree ")
		case strings.HasPrefix(line, "parent "):
			info.Parents = append(info.Parents, strings.TrimPrefix(line, "parent "))
		case strings.HasPrefix(line, "author "):
			info.Author = strings.TrimPrefix(line, "author ")
		case strings.HasPrefix(line, "committer "):
			info.Committer = strings.TrimPrefix(line, "committer ")
		}
	}

	if info.Tree == "" {
		return nil, fmt.Errorf("commit %s is missing the tree field", sha1)
	}

	return info, nil
}

// ParsePackIndex parses a pack index file (.idx) and returns the list of
// SHA1 hashes of all objects it references.
// Supports both v1 and v2 index formats.
func ParsePackIndex(data []byte) ([]string, error) {
	if len(data) < 8 {
		return nil, fmt.Errorf("pack index file too short (%d bytes)", len(data))
	}

	// v2 starts with the magic bytes "\xfftOc".
	if bytes.Equal(data[:4], []byte{0xff, 0x74, 0x4f, 0x63}) {
		return parsePackIndexV2(data)
	}

	return parsePackIndexV1(data)
}

// parsePackIndexV1 parses a v1 pack index.
// Format: 256×4-byte fan-out table, then N×(4-byte offset + 20-byte SHA1).
func parsePackIndexV1(data []byte) ([]string, error) {
	if len(data) < 256*4 {
		return nil, fmt.Errorf("pack index v1 too short for fan-out table")
	}

	// The last fan-out entry (index 255) holds the total object count.
	count := binary.BigEndian.Uint32(data[255*4 : 256*4])
	entries := make([]string, 0, count)
	offset := 256 * 4

	for range count {
		if offset+24 > len(data) {
			break
		}
		// 4-byte pack offset, then 20-byte SHA1.
		sha1 := hex.EncodeToString(data[offset+4 : offset+24])
		entries = append(entries, sha1)
		offset += 24
	}

	return entries, nil
}

// parsePackIndexV2 parses a v2 pack index.
// Format: magic(4) + version(4) + fan-out(256×4) + SHA1s(N×20) + CRCs + offsets.
func parsePackIndexV2(data []byte) ([]string, error) {
	const fanoutOffset = 8

	if len(data) < fanoutOffset+256*4 {
		return nil, fmt.Errorf("pack index v2 too short for fan-out table")
	}

	count := binary.BigEndian.Uint32(data[fanoutOffset+255*4 : fanoutOffset+256*4])
	sha1Start := fanoutOffset + 256*4
	entries := make([]string, 0, count)

	for i := range count {
		start := sha1Start + int(i)*20
		if start+20 > len(data) {
			break
		}
		sha1 := hex.EncodeToString(data[start : start+20])
		entries = append(entries, sha1)
	}

	return entries, nil
}
