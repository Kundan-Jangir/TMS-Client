package sniffer

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Meta contains audio metadata extracted directly from a header/tail byte slice.
type Meta struct {
	Title      string
	Artist     string
	Album      string
	Year       int
	TrackNum   int
	Duration   int
	Format     string
	MimeType   string
	SampleRate int
	BitDepth   int
	BitRate    int
	Channels   int
	ISRC       string
	IsAtmos    bool
	Is360RA    bool
	HasArtwork bool
	Quality    string
}

var (
	atmosRe = regexp.MustCompile(`(?i)\b(atmos|dolby\s*atmos|eac3[-\s]?joc|ec3[-\s]?joc|ddp[-\s]?atmos)\b`)
	ra360Re = regexp.MustCompile(`(?i)\b(360\s*reality\s*audio|360ra|sony\s*360|mha1|mhm1)\b`)
	extMime = map[string]string{
		"flac": "audio/flac", "alac": "audio/mp4", "m4a": "audio/mp4", "m4b": "audio/mp4",
		"mp3": "audio/mpeg", "aac": "audio/aac", "wav": "audio/wav",
		"aiff": "audio/aiff", "aif": "audio/aiff", "ogg": "audio/ogg", "opus": "audio/opus",
		"dsf": "audio/dsf", "dff": "audio/dff", "wv": "audio/x-wavpack", "ape": "audio/x-ape",
		"eac3": "audio/eac3", "ec3": "audio/eac3", "ac3": "audio/ac3",
		"dts": "audio/vnd.dts", "thd": "audio/truehd", "mha1": "audio/mp4", "mhm1": "audio/mp4",
	}
)

// ParseHeader sniffs format, sample rate, bit depth, channels, and tags from the first chunk of a file.
func ParseHeader(buf []byte, fileName string) Meta {
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(fileName)), ".")
	m := Meta{
		Format:     ext,
		MimeType:   extMime[ext],
		SampleRate: 44100,
		BitDepth:   16,
		Channels:   2,
	}
	if m.MimeType == "" {
		m.MimeType = "application/octet-stream"
	}
	if atmosRe.MatchString(fileName) {
		m.IsAtmos = true
	}
	if ra360Re.MatchString(fileName) {
		m.Is360RA = true
	}

	switch {
	case bytes.HasPrefix(buf, []byte("fLaC")):
		m.Format = "flac"
		m.MimeType = "audio/flac"
		parseFLAC(buf[4:], &m)
	case bytes.HasPrefix(buf, []byte("DSD ")):
		m.Format = "dsf"
		m.MimeType = "audio/dsf"
		parseDSF(buf, &m)
	case bytes.HasPrefix(buf, []byte("ID3")):
		parseID3v2(buf, &m)
	case len(buf) >= 12 && bytes.Equal(buf[4:8], []byte("ftyp")):
		if m.Format == "" || m.Format == "mp4" {
			m.Format = "m4a"
		}
		m.MimeType = "audio/mp4"
		if bytes.Contains(buf[:min(len(buf), 65536)], []byte("ec-3")) || bytes.Contains(buf[:min(len(buf), 65536)], []byte("dac3")) {
			m.IsAtmos = atmosRe.MatchString(fileName) || bytes.Contains(buf[:min(len(buf), 65536)], []byte("joc"))
		}
		if bytes.Contains(buf[:min(len(buf), 65536)], []byte("mha1")) || bytes.Contains(buf[:min(len(buf), 65536)], []byte("mhm1")) {
			m.Is360RA = true
		}
		if bytes.Contains(buf[:min(len(buf), 65536)], []byte("alac")) {
			m.Format = "alac"
		}
	}

	if m.Title == "" {
		m.Title, m.Artist = fallbackTitleArtist(fileName)
	}
	m.Quality = BuildQualityLabel(m)
	return m
}

// BuildQualityLabel formats a concise quality badge for BitChord / OpenSubsonic.
func BuildQualityLabel(m Meta) string {
	switch {
	case m.IsAtmos:
		return "Dolby Atmos"
	case m.Is360RA:
		return "360 Reality Audio"
	case m.Format == "dsf" || m.Format == "dff":
		return fmt.Sprintf("DSD %.1f MHz", float64(m.SampleRate)/1e6)
	case m.Format == "flac" || m.Format == "alac" || m.Format == "wav" || m.Format == "aiff":
		khz := float64(m.SampleRate) / 1000.0
		if m.BitDepth > 16 || m.SampleRate > 44100 {
			return fmt.Sprintf("%s %d-bit/%.1fkHz", strings.ToUpper(m.Format), m.BitDepth, khz)
		}
		return fmt.Sprintf("%s 16-bit/44.1kHz", strings.ToUpper(m.Format))
	case m.BitRate > 0:
		return fmt.Sprintf("%s %dkbps", strings.ToUpper(m.Format), m.BitRate)
	default:
		return strings.ToUpper(m.Format)
	}
}

func parseFLAC(buf []byte, m *Meta) {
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
		body := buf[pos : pos+blockLen]
		switch blockType {
		case 0: // STREAMINFO
			if len(body) >= 18 {
				sr := int(body[10])<<12 | int(body[11])<<4 | int(body[12])>>4
				ch := int((body[12]>>1)&0x07) + 1
				bps := int((body[12]&0x01)<<4|(body[13]>>4)) + 1
				totalSamples := uint64(body[13]&0x0F)<<32 | uint64(binary.BigEndian.Uint32(body[14:18]))
				if sr > 0 {
					m.SampleRate = sr
					if totalSamples > 0 {
						m.Duration = int(totalSamples / uint64(sr))
					}
				}
				if ch > 0 {
					m.Channels = ch
				}
				if bps > 0 {
					m.BitDepth = bps
				}
			}
		case 4: // VORBIS_COMMENT
			parseVorbisComments(body, m)
		case 6: // PICTURE
			m.HasArtwork = true
		}
		pos += blockLen
		if isLast {
			break
		}
	}
}

func parseVorbisComments(body []byte, m *Meta) {
	if len(body) < 8 {
		return
	}
	vLen := int(binary.LittleEndian.Uint32(body[0:4]))
	p := 4 + vLen
	if p+4 > len(body) {
		return
	}
	count := int(binary.LittleEndian.Uint32(body[p : p+4]))
	p += 4
	for i := 0; i < count && p+4 <= len(body); i++ {
		cLen := int(binary.LittleEndian.Uint32(body[p : p+4]))
		p += 4
		if p+cLen > len(body) {
			break
		}
		entry := string(body[p : p+cLen])
		p += cLen
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.ToUpper(k) {
		case "TITLE":
			m.Title = v
		case "ARTIST", "ALBUMARTIST":
			if m.Artist == "" || strings.ToUpper(k) == "ARTIST" {
				m.Artist = v
			}
		case "ALBUM":
			m.Album = v
		case "DATE", "YEAR":
			if len(v) >= 4 {
				m.Year, _ = strconv.Atoi(v[:4])
			}
		case "TRACKNUMBER":
			numPart, _, _ := strings.Cut(v, "/")
			m.TrackNum, _ = strconv.Atoi(strings.TrimSpace(numPart))
		case "ISRC":
			m.ISRC = strings.ToUpper(v)
		}
	}
}

func parseDSF(buf []byte, m *Meta) {
	// fmt chunk starts at offset 28 in standard DSF files.
	if len(buf) < 80 || !bytes.Equal(buf[28:32], []byte("fmt ")) {
		return
	}
	chNum := int(binary.LittleEndian.Uint32(buf[52:56]))
	sr := int(binary.LittleEndian.Uint32(buf[56:60]))
	bps := int(binary.LittleEndian.Uint32(buf[60:64]))
	samples := binary.LittleEndian.Uint64(buf[64:72])
	if chNum > 0 {
		m.Channels = chNum
	}
	if sr > 0 {
		m.SampleRate = sr
		if samples > 0 {
			m.Duration = int(samples / uint64(sr))
		}
	}
	if bps > 0 {
		m.BitDepth = bps
	}
}

func parseID3v2(buf []byte, m *Meta) {
	if len(buf) < 10 {
		return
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
		frame := buf[pos : pos+sz]
		pos += sz
		switch id {
		case "TIT2":
			m.Title = decodeID3Text(frame)
		case "TPE1":
			m.Artist = decodeID3Text(frame)
		case "TALB":
			m.Album = decodeID3Text(frame)
		case "TYER", "TDRC":
			txt := decodeID3Text(frame)
			if len(txt) >= 4 {
				m.Year, _ = strconv.Atoi(txt[:4])
			}
		case "TRCK":
			numPart, _, _ := strings.Cut(decodeID3Text(frame), "/")
			m.TrackNum, _ = strconv.Atoi(strings.TrimSpace(numPart))
		case "TSRC":
			m.ISRC = strings.ToUpper(decodeID3Text(frame))
		case "APIC":
			m.HasArtwork = true
		}
	}
}

func decodeID3Text(frame []byte) string {
	if len(frame) < 2 {
		return ""
	}
	enc := frame[0]
	raw := frame[1:]
	switch enc {
	case 0, 3: // ISO-8859-1 / UTF-8
		return strings.Trim(string(raw), "\x00 ")
	case 1, 2: // UTF-16
		var out []byte
		for i := 0; i+1 < len(raw); i += 2 {
			if raw[i] == 0xFF && raw[i+1] == 0xFE || raw[i] == 0xFE && raw[i+1] == 0xFF {
				continue
			}
			if raw[i] != 0 {
				out = append(out, raw[i])
			}
		}
		return strings.TrimSpace(string(out))
	default:
		return strings.Trim(string(raw), "\x00 ")
	}
}

func fallbackTitleArtist(fileName string) (title, artist string) {
	base := strings.TrimSuffix(filepath.Base(fileName), filepath.Ext(fileName))
	if a, t, ok := strings.Cut(base, " - "); ok {
		return strings.TrimSpace(t), strings.TrimSpace(a)
	}
	return strings.TrimSpace(base), "Unknown Artist"
}
