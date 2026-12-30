package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"

	"net/http"
	"strings"
	"sync"
)

func (route ApiRoute) TagsItsAnswers() bool {
	return route.Method == http.MethodGet && route.Shape.NoETag == "" &&
		(route.Version == ApiV2 || route.Shape.TaggedAtV1 != "")
}

func IfNoneMatchMatches(values []string, tag string) bool {
	if tag == "" {
		return false
	}
	if len(values) == 1 && strings.Trim(values[0], " \t") == "*" {
		return true
	}
	want := strings.TrimPrefix(tag, "W/")
	matched := false
	for _, value := range values {
		for rest := strings.TrimLeft(value, " \t"); rest != ""; rest = strings.TrimLeft(rest, " \t") {
			if rest[0] == ',' {
				rest = rest[1:]
				continue
			}
			opaque, after, ok := cutEntityTag(rest)
			if !ok {
				return false
			}
			matched = matched || opaque == want
			rest = strings.TrimLeft(after, " \t")
			if rest != "" && rest[0] != ',' {
				return false
			}
		}
	}
	return matched
}

func cutEntityTag(field string) (opaque, rest string, ok bool) {
	field = strings.TrimPrefix(field, "W/")
	if field == "" || field[0] != '"' {
		return "", "", false
	}
	for end := 1; end < len(field); end++ {
		switch c := field[end]; {
		case c == '"':
			return field[:end+1], field[end+1:], true
		case c < 0x21 || c == 0x7f:
			return "", "", false
		}
	}
	return "", "", false
}

func QuotedTag(sum []byte) string {
	var quoted [2 + 2*sha256.Size]byte
	quoted[0], quoted[len(quoted)-1] = '"', '"'
	hex.Encode(quoted[1:len(quoted)-1], sum)
	return string(quoted[:])
}

func AnswersJSON(header http.Header) bool {
	mediaType, _, _ := strings.Cut(header.Get("Content-Type"), ";")
	return strings.EqualFold(strings.TrimSpace(mediaType), "application/json")
}

var heldAnswers = sync.Pool{New: func() any { return new(bytes.Buffer) }}

const heldAnswerPoolBytes = 1 << 20

func HoldAnswer() *bytes.Buffer {
	held := heldAnswers.Get().(*bytes.Buffer)
	held.Reset()
	return held
}

func ReleaseAnswer(held *bytes.Buffer) {
	if held.Cap() <= heldAnswerPoolBytes {
		heldAnswers.Put(held)
	}
}
