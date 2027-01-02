package hookkit

import (
	"io"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// IsJSSpace is whether r is white space to JavaScript: what String.prototype.trim removes and
// what \s matches in a regular expression.
func IsJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// TrimJS is value.trim() in JavaScript.
func TrimJS(value string) string { return strings.TrimFunc(value, IsJSSpace) }

// Sendable is whether value holds no white space and no control character, as the plugins'
// sendable tests a token: !/[\s\p{Cc}]/u.test(value).
func Sendable(value string) bool {
	for _, r := range value {
		if IsJSSpace(r) || r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return false
		}
	}
	return true
}

// WithoutTrailingSlashes is value with every trailing "/" removed.
func WithoutTrailingSlashes(value string) string { return strings.TrimRight(value, "/") }

// UTF16Len is the length of value in UTF-16 code units, JavaScript's String length.
func UTF16Len(value string) int {
	n := 0
	for i := 0; i < len(value); {
		r, size := DecodeWTF8(value[i:])
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
		i += size
	}
	return n
}

// UTF16 is value as UTF-16 code units; a lone surrogate in its WTF-8 form is that one unit.
func UTF16(value string) []uint16 {
	units := make([]uint16, 0, len(value))
	for i := 0; i < len(value); {
		r, size := DecodeWTF8(value[i:])
		if r >= 0x10000 {
			high, low := utf16.EncodeRune(r)
			units = append(units, uint16(high), uint16(low))
		} else {
			units = append(units, uint16(r))
		}
		i += size
	}
	return units
}

// FromUTF16 is UTF-16 code units as a string; a lone surrogate stays, in its WTF-8 form.
func FromUTF16(units []uint16) string {
	out := make([]byte, 0, len(units))
	for i := 0; i < len(units); i++ {
		unit := rune(units[i])
		if unit >= 0xd800 && unit <= 0xdbff && i+1 < len(units) && units[i+1] >= 0xdc00 && units[i+1] <= 0xdfff {
			out = utf8.AppendRune(out, utf16.DecodeRune(unit, rune(units[i+1])))
			i++
			continue
		}
		out = AppendWTF8(out, unit)
	}
	return string(out)
}

// DecodeWTF8 is the first code point of s and its length in bytes. The strings of this package hold
// JavaScript strings as WTF-8: a lone surrogate, which JSON.parse reads from an escape such as
// \ud800, is its three-byte form (ED A0 80 to ED BF BF), and DecodeWTF8 gives it as that surrogate.
// A high and a low surrogate in a row are the one code point that they make, and a byte that starts
// no sequence is utf8.RuneError with length 1.
func DecodeWTF8(s string) (rune, int) {
	if first, ok := wtf8Surrogate(s); ok {
		if first <= 0xdbff {
			if second, ok := wtf8Surrogate(s[3:]); ok && second >= 0xdc00 {
				return utf16.DecodeRune(first, second), 6
			}
		}
		return first, 3
	}
	return utf8.DecodeRuneInString(s)
}

func wtf8Surrogate(s string) (rune, bool) {
	if len(s) < 3 || s[0] != 0xed || s[1] < 0xa0 || s[1] > 0xbf || s[2] < 0x80 || s[2] > 0xbf {
		return 0, false
	}
	return 0xd000 | rune(s[1]&0x3f)<<6 | rune(s[2]&0x3f), true
}

// AppendWTF8 appends r to out in UTF-8, and a surrogate in its WTF-8 form.
func AppendWTF8(out []byte, r rune) []byte {
	if r >= 0xd800 && r <= 0xdfff {
		return append(out, 0xed, 0x80|byte(r>>6&0x3f), 0x80|byte(r&0x3f))
	}
	return utf8.AppendRune(out, r)
}

// WellFormed is s as Bun writes a string as UTF-8 text, to a stream or with writeFileSync: each lone
// surrogate becomes U+FFFD.
func WellFormed(s string) string {
	if !hasWTF8Surrogate(s) {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		r, size := DecodeWTF8(s[i:])
		switch {
		case r >= 0xd800 && r <= 0xdfff:
			out = utf8.AppendRune(out, utf8.RuneError)
		case size == 6:
			out = utf8.AppendRune(out, r)
		default:
			out = append(out, s[i:i+size]...)
		}
		i += size
	}
	return string(out)
}

func hasWTF8Surrogate(s string) bool {
	for i := 0; i < len(s); {
		at := strings.IndexByte(s[i:], 0xed)
		if at < 0 {
			return false
		}
		if _, ok := wtf8Surrogate(s[i+at:]); ok {
			return true
		}
		i += at + 1
	}
	return false
}

// UTF8Writer is w with each write well formed (WellFormed), as Bun writes a string to stdout or
// stderr.
func UTF8Writer(w io.Writer) io.Writer { return utf8Writing{w} }

type utf8Writing struct {
	w io.Writer
}

func (u utf8Writing) Write(p []byte) (int, error) {
	if _, err := io.WriteString(u.w, WellFormed(string(p))); err != nil {
		return 0, err
	}
	return len(p), nil
}
