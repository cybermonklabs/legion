package hookkit

import "unicode/utf8"

// DecodeUTF8 is raw decoded as the WHATWG UTF-8 decoder does with no BOM handling, as Node's
// readFileSync(file, "utf8") reads a file: each maximal subpart of an ill-formed sequence becomes
// one U+FFFD, and a leading BOM stays.
func DecodeUTF8(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	out := make([]byte, 0, len(raw))
	for at := 0; at < len(raw); {
		r, size := utf8.DecodeRune(raw[at:])
		if r != utf8.RuneError || size > 1 {
			out = append(out, raw[at:at+size]...)
			at += size
			continue
		}
		out = utf8.AppendRune(out, utf8.RuneError)
		at += maximalSubpart(raw[at:])
	}
	return string(out)
}

func maximalSubpart(b []byte) int {
	lead := b[0]
	var need int
	lower, upper := byte(0x80), byte(0xbf)
	switch {
	case lead >= 0xc2 && lead <= 0xdf:
		need = 1
	case lead == 0xe0:
		need, lower = 2, 0xa0
	case lead >= 0xe1 && lead <= 0xec, lead == 0xee, lead == 0xef:
		need = 2
	case lead == 0xed:
		need, upper = 2, 0x9f
	case lead == 0xf0:
		need, lower = 3, 0x90
	case lead >= 0xf1 && lead <= 0xf3:
		need = 3
	case lead == 0xf4:
		need, upper = 3, 0x8f
	default:
		return 1
	}
	at := 1
	for ; at <= need && at < len(b); at++ {
		if b[at] < lower || b[at] > upper {
			break
		}
		lower, upper = 0x80, 0xbf
	}
	return at
}
