package hookkit

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
)

// TakesUTF8Text is raw decoded as Bun's readFile(file, "utf8") decodes it: each maximal invalid
// UTF-8 subpart becomes one U+FFFD, and a leading byte order mark stays in the text.
func TakesUTF8Text(raw []byte) string {
	var out strings.Builder
	out.Grow(len(raw))
	for i := 0; i < len(raw); {
		c := raw[i]
		if c < 0x80 {
			out.WriteByte(c)
			i++
			continue
		}
		need, lower, upper := 0, byte(0x80), byte(0xbf)
		switch {
		case c >= 0xc2 && c <= 0xdf:
			need = 1
		case c >= 0xe0 && c <= 0xef:
			need = 2
			if c == 0xe0 {
				lower = 0xa0
			} else if c == 0xed {
				upper = 0x9f
			}
		case c >= 0xf0 && c <= 0xf4:
			need = 3
			if c == 0xf0 {
				lower = 0x90
			} else if c == 0xf4 {
				upper = 0x8f
			}
		default:
			out.WriteString("\uFFFD")
			i++
			continue
		}
		end := i + 1
		whole := true
		for k := range need {
			low, high := byte(0x80), byte(0xbf)
			if k == 0 {
				low, high = lower, upper
			}
			if end >= len(raw) || raw[end] < low || raw[end] > high {
				whole = false
				break
			}
			end++
		}
		if whole {
			out.Write(raw[i:end])
		} else {
			out.WriteString("\uFFFD")
		}
		i = end
	}
	return out.String()
}

// TakesJSONParse is JSON.parse(text) for text a file held: it refuses what JSON.parse refuses, with
// JavaScriptCore's message and no byte order mark dropped, and decodes as DecodeJS does, except that
// a number too large for a float64 is ±Infinity, as JSON.parse reads it.
func TakesJSONParse(text string) (any, error) {
	raw := []byte(text)
	if !json.Valid(raw) {
		return nil, jscError(raw)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	value, err := decodeJSValue(decoder, raw)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, jscError(raw)
	}
	return value, nil
}
