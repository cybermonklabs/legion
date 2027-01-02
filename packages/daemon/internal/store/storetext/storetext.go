package storetext

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

const replacement = "\uFFFD"

func Text(s string) string {
	if storable(s) {
		return s
	}
	return strings.ReplaceAll(strings.ToValidUTF8(s, replacement), "\x00", replacement)
}

func storable(s string) bool {
	return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0
}

func TextBytes(b []byte) []byte {
	if utf8.Valid(b) && bytes.IndexByte(b, 0) < 0 {
		return b
	}
	return bytes.ReplaceAll(bytes.ToValidUTF8(b, []byte(replacement)), []byte{0}, []byte(replacement))
}

func JSON(b []byte) []byte {
	b = TextBytes(b)
	if !refusedEscape(b) {
		return b
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return b
	}
	if _, err := dec.Token(); err != io.EOF {
		return b
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if enc.Encode(storableValue(v)) != nil {
		return b
	}
	return out.Bytes()[:out.Len()-1]
}

func storableValue(v any) any {
	switch v := v.(type) {
	case string:
		return Text(v)
	case []any:
		for i, e := range v {
			v[i] = storableValue(e)
		}
		return v
	case map[string]any:
		out := make(map[string]any, len(v))
		originals := make(originalKeys, len(v))
		for k, e := range v {
			if key := Text(k); originals.keeps(key, k) {
				out[key] = storableValue(e)
			}
		}
		return out
	}
	return v
}

type originalKeys map[string]string

func (o originalKeys) keeps(key, original string) bool {
	if kept, found := o[key]; found && kept > original {
		return false
	}
	o[key] = original
	return true
}

func Changes(s string) bool {
	return !storable(s) || refusedEscape(s)
}

func refusedEscape[T string | []byte](s T) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			continue
		}
		i++
		if i == len(s) || s[i] != 'u' {
			continue
		}
		r, ok := hex4(s, i+1)
		if !ok {
			continue
		}
		i += 4
		switch {
		case r == 0, 0xDC00 <= r && r <= 0xDFFF:
			return true
		case 0xD800 <= r && r <= 0xDBFF:
			if i+2 < len(s) && s[i+1] == '\\' && s[i+2] == 'u' {
				if low, ok := hex4(s, i+3); ok && 0xDC00 <= low && low <= 0xDFFF {
					i += 6
					continue
				}
			}
			return true
		}
	}
	return false
}

func hex4[T string | []byte](s T, i int) (rune, bool) {
	if i+4 > len(s) {
		return 0, false
	}
	var r rune
	for j := i; j < i+4; j++ {
		c := s[j]
		switch {
		case '0' <= c && c <= '9':
			c -= '0'
		case 'a' <= c && c <= 'f':
			c -= 'a' - 10
		case 'A' <= c && c <= 'F':
			c -= 'A' - 10
		default:
			return 0, false
		}
		r = r<<4 | rune(c)
	}
	return r, true
}

const FarSideErrorRunes = 2048

func FarSideText(s string) string {
	return redact.URLCredentials(Text(s))
}

func FarSideError(s string) string {
	return redact.Runes(FarSideText(s), FarSideErrorRunes)
}

func FarSideErrorEnds(s string) string {
	text := FarSideText(s)
	runes := utf8.RuneCountInString(text)
	if runes <= FarSideErrorRunes {
		return text
	}
	keep := FarSideErrorRunes / 2
	head, tail, n := 0, 0, 0
	for at := range text {
		switch n {
		case keep - 1:
			head = at
		case runes - keep:
			tail = at
		}
		n++
	}
	return text[:head] + "…" + text[tail:]
}

const logPartBytes = 32 << 10

func LogWhole(log *slog.Logger, msg string, text string, args ...any) {
	if !log.Enabled(context.Background(), slog.LevelInfo) {
		return
	}
	text = FarSideText(text)
	if utf8.RuneCountInString(text) <= FarSideErrorRunes {
		return
	}
	var parts []string
	for rest := text; rest != ""; {
		n := min(len(rest), logPartBytes)
		for n < len(rest) && !utf8.RuneStart(rest[n]) {
			n--
		}
		parts = append(parts, rest[:n])
		rest = rest[n:]
	}
	args = slices.Clip(args)
	for i, part := range parts {
		log.Info(msg, append(args, "part", i+1, "parts", len(parts), "error", part)...)
	}
}
