package sniffer

import (
	"bytes"
	"encoding/binary"
	"strings"
)

// ExtractArtwork extracts embedded cover art from the beginning of a FLAC or MP3 (ID3v2) file.
// Returns (imageBytes, mimeType) or (nil, "") if no picture block is found within buf.
func ExtractArtwork(buf []byte) ([]byte, string) {
	if bytes.HasPrefix(buf, []byte("fLaC")) {
		return extractFLACPicture(buf[4:])
	}
	if bytes.HasPrefix(buf, []byte("ID3")) {
		return extractID3APIC(buf)
	}
	return nil, ""
}

func extractFLACPicture(buf []byte) ([]byte, string) {
	pos := 0
	for pos+4 <= len(buf) {
		hdr := buf[pos]
		isLast := (hdr & 0x80) != 0
		blockType := hdr & 0x7F
		blockLen := int(buf[pos+1])<<16 | int(buf[pos+2])<<8 | int(buf[pos+3])
		pos += 4
		if pos+blockLen > len(buf) {
			break
		}
		if blockType == 6 { // PICTURE
			body := buf[pos : pos+blockLen]
			if len(body) < 32 {
				return nil, ""
			}
			p := 4 // skip picture type
			mimeLen := int(binary.BigEndian.Uint32(body[p : p+4]))
			p += 4
			if p+mimeLen+4 > len(body) {
				return nil, ""
			}
			mime := string(body[p : p+mimeLen])
			p += mimeLen
			descLen := int(binary.BigEndian.Uint32(body[p : p+4]))
			p += 4 + descLen + 16 // skip description + width/height/depth/colors
			if p+4 > len(body) {
				return nil, ""
			}
			imgLen := int(binary.BigEndian.Uint32(body[p : p+4]))
			p += 4
			if imgLen <= 0 || p+imgLen > len(body) {
				return nil, ""
			}
			if mime == "" {
				mime = sniffImageMIME(body[p : p+imgLen])
			}
			out := make([]byte, imgLen)
			copy(out, body[p:p+imgLen])
			return out, mime
		}
		pos += blockLen
		if isLast {
			break
		}
	}
	return nil, ""
}

func extractID3APIC(buf []byte) ([]byte, string) {
	if len(buf) < 10 {
		return nil, ""
	}
	ver := buf[3]
	tagSize := int(buf[6]&0x7F)<<21 | int(buf[7]&0x7F)<<14 | int(buf[8]&0x7F)<<7 | int(buf[9]&0x7F)
	limit := min(len(buf), 10+tagSize)
	pos := 10
	for pos+10 <= limit {
		id := string(buf[pos : pos+4])
		if id[0] == 0 {
			break
		}
		var sz int
		if ver == 4 {
			sz = int(buf[pos+4]&0x7F)<<21 | int(buf[pos+5]&0x7F)<<14 | int(buf[pos+6]&0x7F)<<7 | int(buf[pos+7]&0x7F)
		} else {
			sz = int(binary.BigEndian.Uint32(buf[pos+4 : pos+8]))
		}
		pos += 10
		if sz <= 0 || pos+sz > limit {
			break
		}
		if id == "APIC" {
			frame := buf[pos : pos+sz]
			if len(frame) < 4 {
				return nil, ""
			}
			enc := frame[0]
			p := 1
			mimeEnd := bytes.IndexByte(frame[p:], 0)
			if mimeEnd < 0 {
				return nil, ""
			}
			mime := string(frame[p : p+mimeEnd])
			p += mimeEnd + 1
			if p >= len(frame) {
				return nil, ""
			}
			p++ // skip picture type
			// skip null-terminated description
			if enc == 1 || enc == 2 {
				for p+1 < len(frame) {
					if frame[p] == 0 && frame[p+1] == 0 {
						p += 2
						break
					}
					p += 2
				}
			} else {
				descEnd := bytes.IndexByte(frame[p:], 0)
				if descEnd < 0 {
					return nil, ""
				}
				p += descEnd + 1
			}
			if p >= len(frame) {
				return nil, ""
			}
			img := frame[p:]
			if mime == "" || strings.EqualFold(mime, "image/jpg") {
				mime = sniffImageMIME(img)
			}
			out := make([]byte, len(img))
			copy(out, img)
			return out, mime
		}
		pos += sz
	}
	return nil, ""
}

func sniffImageMIME(b []byte) string {
	if bytes.HasPrefix(b, []byte{0x89, 0x50, 0x4E, 0x47}) {
		return "image/png"
	}
	if bytes.HasPrefix(b, []byte("RIFF")) && len(b) >= 12 && bytes.Equal(b[8:12], []byte("WEBP")) {
		return "image/webp"
	}
	return "image/jpeg"
}
