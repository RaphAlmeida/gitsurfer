package git

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
)

// PackIndex maps a SHA1 hex string to its byte offset within a .pack file.
type PackIndex map[string]uint64

// LoadPackIndex parses a v1 or v2 pack index file and returns a SHA1→offset map.
func LoadPackIndex(data []byte) (PackIndex, error) {
	if len(data) < 8 {
		return nil, fmt.Errorf("pack index file too short")
	}
	if bytes.Equal(data[:4], []byte{0xff, 0x74, 0x4f, 0x63}) {
		return loadPackIdxV2(data)
	}
	return loadPackIdxV1(data)
}

func loadPackIdxV1(data []byte) (PackIndex, error) {
	if len(data) < 256*4 {
		return nil, fmt.Errorf("pack index v1: truncated fan-out table")
	}
	count := int(binary.BigEndian.Uint32(data[255*4 : 256*4]))
	idx := make(PackIndex, count)
	off := 256 * 4
	for range count {
		if off+24 > len(data) {
			break
		}
		offset := uint64(binary.BigEndian.Uint32(data[off : off+4]))
		sha1 := hex.EncodeToString(data[off+4 : off+24])
		idx[sha1] = offset
		off += 24
	}
	return idx, nil
}

func loadPackIdxV2(data []byte) (PackIndex, error) {
	const fanoutStart = 8
	if len(data) < fanoutStart+256*4 {
		return nil, fmt.Errorf("pack index v2: truncated fan-out table")
	}
	count := int(binary.BigEndian.Uint32(data[fanoutStart+255*4 : fanoutStart+256*4]))
	sha1Start := fanoutStart + 256*4
	crcStart := sha1Start + count*20
	offsetStart := crcStart + count*4
	if len(data) < offsetStart+count*4 {
		return nil, fmt.Errorf("pack index v2: truncated offset table")
	}
	largeOffsetStart := offsetStart + count*4

	idx := make(PackIndex, count)
	for i := range count {
		sha1 := hex.EncodeToString(data[sha1Start+i*20 : sha1Start+(i+1)*20])
		raw := binary.BigEndian.Uint32(data[offsetStart+i*4 : offsetStart+(i+1)*4])
		var offset uint64
		if raw&0x80000000 != 0 {
			li := int(raw & 0x7fffffff)
			start := largeOffsetStart + li*8
			if start+8 > len(data) {
				return nil, fmt.Errorf("pack index v2: large offset out of bounds")
			}
			offset = binary.BigEndian.Uint64(data[start : start+8])
		} else {
			offset = uint64(raw)
		}
		idx[sha1] = offset
	}
	return idx, nil
}

// ExtractFromPack reads and fully decompresses an object at the given offset in a pack file.
// r must implement io.ReaderAt (e.g. *os.File). size is the total file size in bytes.
// index must be the PackIndex of this same pack file (needed to resolve REF_DELTA bases).
// The returned Object's SHA1 field is empty; the caller should set it.
func ExtractFromPack(r io.ReaderAt, size int64, index PackIndex, offset uint64) (*Object, error) {
	return extractPackRec(r, size, index, offset, 0)
}

func extractPackRec(r io.ReaderAt, size int64, index PackIndex, offset uint64, depth int) (*Object, error) {
	if depth > 64 {
		return nil, fmt.Errorf("delta chain too deep (limit 64)")
	}
	if int64(offset) >= size {
		return nil, fmt.Errorf("offset %d beyond pack length %d", offset, size)
	}

	// Read a small header buffer — enough to cover any variable-length type+size header.
	headerBuf := make([]byte, 32)
	n, _ := r.ReadAt(headerBuf, int64(offset))
	headerBuf = headerBuf[:n]

	objType, _, headerLen, err := readPackObjHeader(headerBuf)
	if err != nil {
		return nil, fmt.Errorf("read pack object header at %d: %w", offset, err)
	}
	dataOffset := offset + uint64(headerLen)

	switch objType {
	case 1, 2, 3, 4: // commit, tree, blob, tag
		content, err := unzlibAt(r, size, dataOffset)
		if err != nil {
			return nil, fmt.Errorf("decompress pack object at %d: %w", offset, err)
		}
		typeNames := map[int]ObjectType{1: ObjectCommit, 2: ObjectTree, 3: ObjectBlob, 4: ObjectTag}
		return &Object{Type: typeNames[objType], Size: len(content), Content: content}, nil

	case 6: // OBJ_OFS_DELTA
		negBuf := make([]byte, 16)
		nb, _ := r.ReadAt(negBuf, int64(dataOffset))
		negBuf = negBuf[:nb]
		negOff, negLen, err := readNegOffset(negBuf)
		if err != nil {
			return nil, fmt.Errorf("read neg offset at %d: %w", dataOffset, err)
		}
		base, err := extractPackRec(r, size, index, offset-negOff, depth+1)
		if err != nil {
			return nil, fmt.Errorf("load ofs-delta base: %w", err)
		}
		delta, err := unzlibAt(r, size, dataOffset+uint64(negLen))
		if err != nil {
			return nil, fmt.Errorf("decompress ofs-delta: %w", err)
		}
		content, err := applyDelta(base.Content, delta)
		if err != nil {
			return nil, fmt.Errorf("apply ofs-delta: %w", err)
		}
		return &Object{Type: base.Type, Size: len(content), Content: content}, nil

	case 7: // OBJ_REF_DELTA
		sha1Buf := make([]byte, 20)
		if nn, err2 := r.ReadAt(sha1Buf, int64(dataOffset)); err2 != nil || nn < 20 {
			return nil, fmt.Errorf("ref-delta base SHA1 out of pack bounds at %d", dataOffset)
		}
		baseSHA1 := hex.EncodeToString(sha1Buf)
		baseOff, ok := index[baseSHA1]
		if !ok {
			return nil, fmt.Errorf("ref-delta base %s not in index", baseSHA1)
		}
		base, err := extractPackRec(r, size, index, baseOff, depth+1)
		if err != nil {
			return nil, fmt.Errorf("load ref-delta base %s: %w", baseSHA1, err)
		}
		delta, err := unzlibAt(r, size, dataOffset+20)
		if err != nil {
			return nil, fmt.Errorf("decompress ref-delta: %w", err)
		}
		content, err := applyDelta(base.Content, delta)
		if err != nil {
			return nil, fmt.Errorf("apply ref-delta: %w", err)
		}
		return &Object{Type: base.Type, Size: len(content), Content: content}, nil

	default:
		return nil, fmt.Errorf("unknown pack object type %d at offset %d", objType, offset)
	}
}

// readPackObjHeader parses the variable-length type+size header of a pack object.
// Returns: object type (1–7), uncompressed size, bytes consumed.
func readPackObjHeader(data []byte) (objType, size, n int, err error) {
	if len(data) == 0 {
		return 0, 0, 0, fmt.Errorf("empty data")
	}
	b := data[0]
	n = 1
	objType = int((b >> 4) & 0x7)
	size = int(b & 0xf)
	shift := 4
	for b&0x80 != 0 {
		if n >= len(data) {
			return 0, 0, 0, fmt.Errorf("truncated pack object header")
		}
		b = data[n]
		n++
		size |= int(b&0x7f) << shift
		shift += 7
	}
	return
}

// readNegOffset decodes git's variable-length negative offset used in OBJ_OFS_DELTA.
// Returns (negative_offset_value, bytes_consumed, error).
func readNegOffset(data []byte) (uint64, int, error) {
	if len(data) == 0 {
		return 0, 0, fmt.Errorf("empty data")
	}
	val := uint64(data[0] & 0x7f)
	n := 1
	for data[n-1]&0x80 != 0 {
		if n >= len(data) {
			return 0, 0, fmt.Errorf("truncated neg offset")
		}
		val++
		val <<= 7
		val += uint64(data[n] & 0x7f)
		n++
	}
	return val, n, nil
}

// unzlibAt decompresses zlib-compressed data starting at the given offset in r.
// No data is loaded into memory upfront — the zlib reader streams directly from r.
func unzlibAt(r io.ReaderAt, size int64, offset uint64) ([]byte, error) {
	if int64(offset) >= size {
		return nil, fmt.Errorf("offset %d beyond pack length %d", offset, size)
	}
	sr := io.NewSectionReader(r, int64(offset), size-int64(offset))
	zr, err := zlib.NewReader(sr)
	if err != nil {
		return nil, fmt.Errorf("zlib init: %w", err)
	}
	defer zr.Close()
	out, err := io.ReadAll(zr)
	if err != nil {
		return nil, fmt.Errorf("zlib read: %w", err)
	}
	return out, nil
}

// applyDelta applies a git binary delta patch onto a base content slice.
func applyDelta(base, delta []byte) ([]byte, error) {
	baseSize, n := decodeDeltaVarint(delta)
	if n < 0 {
		return nil, fmt.Errorf("malformed delta: bad base size varint")
	}
	if int(baseSize) != len(base) {
		return nil, fmt.Errorf("delta base size mismatch: header says %d, got %d", baseSize, len(base))
	}
	delta = delta[n:]

	resultSize, n := decodeDeltaVarint(delta)
	if n < 0 {
		return nil, fmt.Errorf("malformed delta: bad result size varint")
	}
	delta = delta[n:]

	result := make([]byte, 0, resultSize)

	for len(delta) > 0 {
		cmd := delta[0]
		delta = delta[1:]

		if cmd == 0 {
			return nil, fmt.Errorf("unexpected zero instruction in delta")
		}

		if cmd&0x80 != 0 {
			// COPY from base: 4 optional offset bytes + 3 optional size bytes.
			var off, sz uint32
			if cmd&0x01 != 0 { off |= uint32(delta[0]); delta = delta[1:] }
			if cmd&0x02 != 0 { off |= uint32(delta[0]) << 8; delta = delta[1:] }
			if cmd&0x04 != 0 { off |= uint32(delta[0]) << 16; delta = delta[1:] }
			if cmd&0x08 != 0 { off |= uint32(delta[0]) << 24; delta = delta[1:] }
			if cmd&0x10 != 0 { sz |= uint32(delta[0]); delta = delta[1:] }
			if cmd&0x20 != 0 { sz |= uint32(delta[0]) << 8; delta = delta[1:] }
			if cmd&0x40 != 0 { sz |= uint32(delta[0]) << 16; delta = delta[1:] }
			if sz == 0 {
				sz = 0x10000
			}
			end := int(off) + int(sz)
			if end > len(base) {
				return nil, fmt.Errorf("delta COPY [%d:%d] out of bounds (base len %d)", off, end, len(base))
			}
			result = append(result, base[off:end]...)
		} else {
			// INSERT: next `cmd` bytes verbatim.
			if int(cmd) > len(delta) {
				return nil, fmt.Errorf("delta INSERT truncated: need %d, have %d", cmd, len(delta))
			}
			result = append(result, delta[:cmd]...)
			delta = delta[cmd:]
		}
	}

	if uint64(len(result)) != resultSize {
		return nil, fmt.Errorf("delta result size mismatch: expected %d, got %d", resultSize, len(result))
	}
	return result, nil
}

// decodeDeltaVarint reads a little-endian 7-bit variable-length integer.
// Returns (value, bytes_consumed) or (0, -1) on error.
func decodeDeltaVarint(data []byte) (uint64, int) {
	var val uint64
	var shift uint
	for i, b := range data {
		val |= uint64(b&0x7f) << shift
		shift += 7
		if b&0x80 == 0 {
			return val, i + 1
		}
		if shift >= 64 {
			return 0, -1
		}
	}
	return 0, -1
}
