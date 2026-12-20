package event

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// The text rule: model-visible text in a jsonb body is valid UTF-8, with NUL and each run of
// invalid bytes replaced by U+FFFD, and so is a \u0000 escape and a lone surrogate escape, which
// jsonb refuses. It is the rule every string the daemon stores passes (storetext), so the harness
// and the daemon's own tables read text the same way. The exact bytes live in bytea: Event.Raw and
// output chunks.

// ValidText is s under the text rule.
func ValidText[T ~string | ~[]byte](s T) string { return storetext.Text(string(s)) }

// Encode is v as JSON under the text rule. The rule applies to v's strings before encoding/json
// reads them, since encoding/json would write each invalid byte as its own U+FFFD and NUL as
// \u0000, and again to the whole document, for a json.RawMessage field (tool arguments, structured
// content), which encoding/json copies as it is.
func Encode(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(storetext.Strings(v)); err != nil {
		return nil, err
	}
	return storetext.JSON(bytes.TrimSuffix(buf.Bytes(), []byte("\n"))), nil
}

// ErrBody is a body that is not one JSON value.
var ErrBody = errors.New("event: the body is not one JSON value")

// ValidBody is body under the text rule, for a body a writer built without Encode.
func ValidBody(body json.RawMessage) (json.RawMessage, error) {
	if !json.Valid(body) {
		return nil, ErrBody
	}
	return storetext.JSON(body), nil
}
