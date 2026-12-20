package event

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

// The text rule: model-visible text in a jsonb body is valid UTF-8, with NUL and each invalid byte
// replaced by U+FFFD. PostgreSQL's jsonb refuses the escape \u0000 and an escaped surrogate with no
// partner, and a NUL or an invalid byte is no text a model can read anyway. The exact bytes live in
// bytea: Event.Raw, output chunks.

const replacement = "\uFFFD"

// ValidText is s with NUL and each byte that is not part of valid UTF-8 replaced by U+FFFD, one
// replacement per byte, as encoding/json and a Go range loop read invalid bytes.
func ValidText[T ~string | ~[]byte](s T) string {
	text := string(s)
	if utf8.ValidString(text) && strings.IndexByte(text, 0) < 0 {
		return text
	}
	var out bytes.Buffer
	out.Grow(len(text) + 8)
	for _, r := range text {
		if r == 0 || r == utf8.RuneError {
			out.WriteString(replacement)
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

// Encode is v as JSON under the text rule. encoding/json already writes each invalid byte of a
// Go string as \ufffd, but it writes NUL as \u0000, and it copies a json.RawMessage field (tool
// arguments, structured content) as it is, which can hold \u0000, a lone surrogate escape or raw
// invalid bytes. So the whole document is passed through validJSON.
func Encode(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return validJSON(bytes.TrimSuffix(buf.Bytes(), []byte("\n"))), nil
}

// validJSON is doc, a valid JSON document, with the text rule applied inside every string: an
// escaped NUL and an escaped surrogate with no partner become \ufffd, and each invalid raw byte
// becomes U+FFFD. Everything else is copied as it is.
func validJSON(doc []byte) []byte {
	out := make([]byte, 0, len(doc))
	inString := false
	for i := 0; i < len(doc); {
		c := doc[i]
		if !inString {
			if c == '"' {
				inString = true
			}
			out = append(out, c)
			i++
			continue
		}
		switch {
		case c == '"':
			inString = false
			out = append(out, c)
			i++
		case c == '\\':
			if i+1 < len(doc) && doc[i+1] == 'u' {
				n := unicodeEscape(doc[i:])
				out = append(out, doc[i:i+n]...)
				if n == 6 && !keepEscape(doc[i:]) {
					out = append(out[:len(out)-6], `\ufffd`...)
				}
				i += n
				continue
			}
			end := min(i+2, len(doc))
			out = append(out, doc[i:end]...)
			i = end
		case c < utf8.RuneSelf:
			out = append(out, c)
			i++
		default:
			r, size := utf8.DecodeRune(doc[i:])
			if r == utf8.RuneError && size == 1 {
				out = append(out, replacement...)
			} else {
				out = append(out, doc[i:i+size]...)
			}
			i += size
		}
	}
	return out
}

// unicodeEscape is the length of the escape that starts esc: 12 for a high surrogate escape
// followed by a low one, else 6.
func unicodeEscape(esc []byte) int {
	first, ok := hex4(esc, 2)
	if ok && isHigh(first) && len(esc) >= 12 && esc[6] == '\\' && esc[7] == 'u' {
		if second, ok := hex4(esc, 8); ok && isLow(second) {
			return 12
		}
	}
	return 6
}

// keepEscape reports whether the six-byte escape that starts esc may stay: not NUL and not a
// surrogate (a paired one is taken whole by unicodeEscape, as twelve bytes).
func keepEscape(esc []byte) bool {
	unit, ok := hex4(esc, 2)
	return ok && unit != 0 && !isHigh(unit) && !isLow(unit)
}

func isHigh(u rune) bool { return u >= 0xD800 && u <= 0xDBFF }
func isLow(u rune) bool  { return u >= 0xDC00 && u <= 0xDFFF }

func hex4(b []byte, at int) (rune, bool) {
	if len(b) < at+4 {
		return 0, false
	}
	var r rune
	for _, c := range b[at : at+4] {
		var d byte
		switch {
		case c >= '0' && c <= '9':
			d = c - '0'
		case c >= 'a' && c <= 'f':
			d = c - 'a' + 10
		case c >= 'A' && c <= 'F':
			d = c - 'A' + 10
		default:
			return 0, false
		}
		r = r<<4 | rune(d)
	}
	return r, true
}
