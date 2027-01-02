package hookkit

import (
	"strings"
	"unicode/utf8"
)

// DecodeUTF8 is raw as JavaScript reads UTF-8 text (Buffer.toString("utf8"), readFile with "utf8"):
// each maximal invalid subpart becomes one U+FFFD, as the WHATWG decoder does, and a byte order
// mark stays in the text.
func DecodeUTF8(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	var out strings.Builder
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRune(raw[i:])
		if r != utf8.RuneError || size > 1 {
			out.Write(raw[i : i+size])
			i += size
			continue
		}
		out.WriteRune(utf8.RuneError)
		i += maximalSubpart(raw[i:])
	}
	return out.String()
}

func maximalSubpart(raw []byte) int {
	lo, hi := byte(0x80), byte(0xbf)
	var need int
	switch c := raw[0]; {
	case c >= 0xc2 && c <= 0xdf:
		need = 1
	case c == 0xe0:
		need, lo = 2, 0xa0
	case c == 0xed:
		need, hi = 2, 0x9f
	case c >= 0xe1 && c <= 0xef:
		need = 2
	case c == 0xf0:
		need, lo = 3, 0x90
	case c == 0xf4:
		need, hi = 3, 0x8f
	case c >= 0xf1 && c <= 0xf3:
		need = 3
	default:
		return 1
	}
	n := 1
	for ; n <= need && n < len(raw); n++ {
		if raw[n] < lo || raw[n] > hi {
			break
		}
		lo, hi = 0x80, 0xbf
	}
	return n
}
