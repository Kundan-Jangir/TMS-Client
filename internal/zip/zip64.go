package zip

import (
	"bytes"
	"encoding/binary"
	"errors"
	"path/filepath"
	"strings"
)

// ReadRangeFn reads length bytes starting at offset from a remote Telegram file (or stitched splits).
type ReadRangeFn func(offset, length int64) ([]byte, error)

// Entry represents an audio file inside a remote ZIP/ZIP64 archive.
type Entry struct {
	Index       int
	Name        string
	DisplayName string
	Method      uint16 // 0 = STORED, 8 = DEFLATE
	Size        int64
	CompSize    int64
	LocalOffset int64
	DataOffset  int64
}

var audioExts = map[string]bool{
	".flac": true, ".alac": true, ".wav": true, ".aiff": true, ".aif": true,
	".dsf": true, ".dff": true, ".wv": true, ".ape": true, ".mka": true,
	".mp3": true, ".m4a": true, ".m4b": true, ".aac": true, ".ogg": true,
	".opus": true, ".wma": true, ".ac3": true, ".eac3": true, ".ec3": true,
	".dts": true, ".thd": true, ".mlp": true, ".mha1": true, ".mhm1": true,
}

func u16(b []byte, o int) uint16 { return binary.LittleEndian.Uint16(b[o : o+2]) }
func u32(b []byte, o int) uint32 { return binary.LittleEndian.Uint32(b[o : o+4]) }
func u64(b []byte, o int) uint64 { return binary.LittleEndian.Uint64(b[o : o+8]) }

func parseZip64Extra(extra []byte, uncomp, comp uint64, needOffset bool, offset uint64) (uint64, uint64, uint64) {
	i := 0
	for i+4 <= len(extra) {
		hid := u16(extra, i)
		hsz := int(u16(extra, i+2))
		if i+4+hsz > len(extra) {
			break
		}
		if hid == 0x0001 {
			body := extra[i+4 : i+4+hsz]
			k := 0
			if uncomp == 0xFFFFFFFF && k+8 <= len(body) {
				uncomp = u64(body, k)
				k += 8
			}
			if comp == 0xFFFFFFFF && k+8 <= len(body) {
				comp = u64(body, k)
				k += 8
			}
			if needOffset && offset == 0xFFFFFFFF && k+8 <= len(body) {
				offset = u64(body, k)
			}
			break
		}
		i += 4 + hsz
	}
	return uncomp, comp, offset
}

// ParseLocalHeader reads a PK\x03\x04 local file header and computes the payload data offset.
func ParseLocalHeader(buf []byte) (dataOffset int64, method uint16, err error) {
	if len(buf) < 30 || !bytes.Equal(buf[0:4], []byte{'P', 'K', 0x03, 0x04}) {
		return 0, 0, errors.New("invalid local zip header")
	}
	method = u16(buf, 8)
	nameLen := int(u16(buf, 26))
	extraLen := int(u16(buf, 28))
	return int64(30 + nameLen + extraLen), method, nil
}

// ListAudioEntries inspects only the tail of a remote ZIP/ZIP64 file and returns playable audio entries.
func ListAudioEntries(read ReadRangeFn, zipSize int64) ([]Entry, error) {
	tailLen := int64(256 * 1024)
	if zipSize < tailLen {
		tailLen = zipSize
	}
	tailBase := zipSize - tailLen
	tail, err := read(tailBase, tailLen)
	if err != nil {
		return nil, err
	}

	eocd := bytes.LastIndex(tail, []byte{'P', 'K', 0x05, 0x06})
	if eocd < 0 || eocd+22 > len(tail) {
		return nil, errors.New("zip EOCD not found in tail")
	}
	cdOffset := uint64(u32(tail, eocd+16))
	cdRecords := uint64(u16(tail, eocd+10))

	if cdOffset == 0xFFFFFFFF {
		z64loc := bytes.LastIndex(tail, []byte{'P', 'K', 0x06, 0x07})
		if z64loc >= 0 && z64loc+20 <= len(tail) {
			rel := int64(u64(tail, z64loc+8)) - tailBase
			if rel >= 0 && rel+56 <= int64(len(tail)) && bytes.Equal(tail[rel:rel+4], []byte{'P', 'K', 0x06, 0x06}) {
				cdRecords = u64(tail, int(rel)+32)
				cdOffset = u64(tail, int(rel)+48)
			}
		}
	}

	relCD := int64(cdOffset) - tailBase
	if relCD < 0 || relCD >= int64(len(tail)) {
		return nil, errors.New("zip central directory outside tail window")
	}

	var entries []Entry
	o := int(relCD)
	for i := uint64(0); i < cdRecords; i++ {
		if o+46 > len(tail) || !bytes.Equal(tail[o:o+4], []byte{'P', 'K', 0x01, 0x02}) {
			break
		}
		method := u16(tail, o+10)
		comp := uint64(u32(tail, o+20))
		uncomp := uint64(u32(tail, o+24))
		nameLen := int(u16(tail, o+28))
		extraLen := int(u16(tail, o+30))
		commentLen := int(u16(tail, o+32))
		localOff := uint64(u32(tail, o+42))
		if o+46+nameLen+extraLen > len(tail) {
			break
		}
		name := string(tail[o+46 : o+46+nameLen])
		extra := tail[o+46+nameLen : o+46+nameLen+extraLen]
		if uncomp == 0xFFFFFFFF || comp == 0xFFFFFFFF || localOff == 0xFFFFFFFF {
			uncomp, comp, localOff = parseZip64Extra(extra, uncomp, comp, true, localOff)
		}
		o += 46 + nameLen + extraLen + commentLen

		// Support STORED (0) and DEFLATE (8) audio files only.
		if method != 0 && method != 8 {
			continue
		}
		base := filepath.Base(strings.ReplaceAll(name, "\\", "/"))
		ext := strings.ToLower(filepath.Ext(base))
		if !audioExts[ext] || strings.HasPrefix(base, "._") {
			continue
		}
		entries = append(entries, Entry{
			Index:       int(i),
			Name:        name,
			DisplayName: base,
			Method:      method,
			Size:        int64(uncomp),
			CompSize:    int64(comp),
			LocalOffset: int64(localOff),
		})
	}
	return entries, nil
}

// ResolveDataOffset reads the entry's local header to find the exact byte offset of its payload.
func ResolveDataOffset(read ReadRangeFn, e *Entry) error {
	lh, err := read(e.LocalOffset, 512)
	if err != nil {
		return err
	}
	relOff, _, err := ParseLocalHeader(lh)
	if err != nil {
		return err
	}
	e.DataOffset = e.LocalOffset + relOff
	return nil
}
