package hookkit

import (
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
	for _, r := range value {
		if r >= 0x10000 && r != utf8.RuneError {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// UTF16 is value as UTF-16 code units.
func UTF16(value string) []uint16 { return utf16.Encode([]rune(value)) }

// FromUTF16 is UTF-16 code units as a string; a lone surrogate becomes U+FFFD.
func FromUTF16(units []uint16) string { return string(utf16.Decode(units)) }
