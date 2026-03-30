package git

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
)

// Ref represents a git reference with its resolved SHA1.
type Ref struct {
	Name string // e.g. "refs/heads/main"
	SHA1 string // 40-char hex SHA1
}

// IndexEntry represents a file tracked in the git index.
type IndexEntry struct {
	SHA1 string // 40-char hex SHA1 of the blob object
	Path string // file path relative to the repo root
	Mode uint32 // file mode (e.g. 0100644)
}

// ParseHEAD parses the contents of a .git/HEAD file.
// Returns the ref name (e.g. "refs/heads/main") or a bare SHA1 for detached HEAD.
// The second return value is true when HEAD is detached (points directly to a SHA1).
func ParseHEAD(data []byte) (string, bool, error) {
	content := strings.TrimSpace(string(data))

	if strings.HasPrefix(content, "ref: ") {
		return strings.TrimPrefix(content, "ref: "), false, nil
	}

	// Detached HEAD: must look like a valid 40-char hex SHA1.
	if len(content) == 40 {
		return content, true, nil
	}

	return "", false, fmt.Errorf("unrecognized HEAD format: %q", content)
}

// ParsePackedRefs parses the contents of a packed-refs file.
// Lines starting with '#' are comments; lines starting with '^' are peeled
// tag objects and are skipped.
func ParsePackedRefs(data []byte) []Ref {
	var refs []Ref

	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == '^' {
			continue
		}

		parts := strings.Fields(line)
		if len(parts) == 2 {
			refs = append(refs, Ref{SHA1: parts[0], Name: parts[1]})
		}
	}

	return refs
}

// ParseInfoRefs parses the contents of an info/refs file.
// Format: "<sha1>\t<refname>" per line.
func ParseInfoRefs(data []byte) []Ref {
	var refs []Ref

	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		parts := strings.SplitN(line, "\t", 2)
		if len(parts) == 2 {
			refs = append(refs, Ref{SHA1: parts[0], Name: parts[1]})
		}
	}

	return refs
}

// ParseIndex parses a git index file (version 2 or 3) and returns all
// tracked file entries. Version 4 (path-compressed) is not supported.
func ParseIndex(data []byte) ([]IndexEntry, error) {
	if len(data) < 12 {
		return nil, fmt.Errorf("index file too short (%d bytes)", len(data))
	}

	if !bytes.Equal(data[:4], []byte("DIRC")) {
		return nil, fmt.Errorf("invalid index magic: %q", data[:4])
	}

	version := binary.BigEndian.Uint32(data[4:8])
	if version != 2 && version != 3 {
		return nil, fmt.Errorf("unsupported index version %d (only v2 and v3 supported)", version)
	}

	count := binary.BigEndian.Uint32(data[8:12])
	entries := make([]IndexEntry, 0, count)
	offset := 12

	for i := uint32(0); i < count; i++ {
		// Each entry has a 62-byte fixed header.
		if offset+62 > len(data) {
			return nil, fmt.Errorf("index truncated at entry %d", i)
		}

		mode := binary.BigEndian.Uint32(data[offset+24 : offset+28])
		sha1 := fmt.Sprintf("%x", data[offset+40:offset+60])
		flags := binary.BigEndian.Uint16(data[offset+60 : offset+62])
		nameLen := int(flags & 0x0fff)

		// In v3, entries with the "extended" bit (bit 14) set have an extra 2-byte
		// extended flags field between the standard flags and the file name.
		// headerSize tracks the true fixed-header width for this entry so that
		// the 8-byte-aligned offset advance is correct in both cases.
		nameStart := offset + 62
		headerSize := 62
		if version == 3 && flags&0x4000 != 0 {
			if nameStart+2 > len(data) {
				return nil, fmt.Errorf("index truncated reading v3 extended flags at entry %d", i)
			}
			nameStart += 2
			headerSize = 64
		}

		var name string

		if nameLen < 0xfff {
			if nameStart+nameLen > len(data) {
				return nil, fmt.Errorf("index truncated reading name at entry %d", i)
			}
			name = string(data[nameStart : nameStart+nameLen])
			// Advance past fixed header + name + null terminator, padded to 8 bytes.
			raw := headerSize + nameLen + 1
			offset += (raw + 7) &^ 7
		} else {
			// Long name (>= 0xfff): read until the null terminator.
			end := nameStart
			for end < len(data) && data[end] != 0 {
				end++
			}
			if end == len(data) {
				return nil, fmt.Errorf("index truncated: no null terminator for long name at entry %d", i)
			}
			name = string(data[nameStart:end])
			raw := headerSize + (end - nameStart) + 1
			offset += (raw + 7) &^ 7
		}

		entries = append(entries, IndexEntry{
			SHA1: sha1,
			Path: name,
			Mode: mode,
		})
	}

	return entries, nil
}
