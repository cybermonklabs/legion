package kit

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ParseJSON decodes raw as JSON.parse does, with JSON.parse's messages for the common failures. A
// leading byte order mark is a failure, as in JSON.parse; Run.ReadStdin drops it first, as Bun's
// stdin text does. An object comes back as
// map[string]json.RawMessage, with the last of repeated keys, and an array as []json.RawMessage;
// other values as string, float64, bool or nil.
func ParseJSON(raw []byte) (any, error) {
	trimmed := bytes.TrimFunc(raw, func(r rune) bool { return r < utf8.RuneSelf && isJSONSpace(byte(r)) })
	if len(trimmed) == 0 {
		return nil, jscError(raw)
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	var value json.RawMessage
	if err := decoder.Decode(&value); err != nil {
		return nil, jscError(raw)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, jscError(raw)
	}
	return decodeShallow(value)
}

func decodeShallow(value json.RawMessage) (any, error) {
	trimmed := value
	switch {
	case len(trimmed) > 0 && trimmed[0] == '{':
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		object := map[string]json.RawMessage{}
		for decoder.More() {
			start := decoder.InputOffset()
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, _ := keyToken.(string)
			key = jsonStringToken(trimmed, start, decoder.InputOffset(), key)
			var field json.RawMessage
			if err := decoder.Decode(&field); err != nil {
				return nil, err
			}
			object[key] = field
		}
		return object, nil
	case len(trimmed) > 0 && trimmed[0] == '[':
		var array []json.RawMessage
		if err := json.Unmarshal(trimmed, &array); err != nil {
			return nil, err
		}
		return array, nil
	case len(trimmed) > 0 && (trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9')):
		number, err := strconv.ParseFloat(string(trimmed), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return nil, err
		}
		return number, nil
	default:
		var scalar any
		if err := json.Unmarshal(trimmed, &scalar); err != nil {
			return nil, err
		}
		if text, ok := JSONString(trimmed); ok {
			return text, nil
		}
		return scalar, nil
	}
}

// JSONString is raw as a string when it is a JSON string; a lone surrogate escape (\ud800) stays,
// in its WTF-8 form.
func JSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimFunc(raw, unicode.IsSpace)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err != nil {
		return "", false
	}
	return jsonStringToken(trimmed, 0, int64(len(trimmed)), text), true
}

// JSONIsNull is whether raw is JSON null.
func JSONIsNull(raw json.RawMessage) bool {
	return string(bytes.TrimFunc(raw, unicode.IsSpace)) == "null"
}

// DispatchFailure is an error that Dispatch answered with. MessageFor puts its code before its text,
// unless the text already starts with the code, and its hint after it.
type DispatchFailure interface {
	error
	DispatchCode() string
	DispatchHint() string
}

// MessageFor is an error's text as the plugins' messageFor gives it, before the scrub of held
// secrets (Held.MessageFor adds the scrub).
func MessageFor(err error) string {
	if err == nil {
		return ""
	}
	var failure DispatchFailure
	if errors.As(err, &failure) {
		message := failure.Error()
		if code := failure.DispatchCode(); code != "" && !strings.HasPrefix(message, code) {
			message = code + ": " + message
		}
		if hint := failure.DispatchHint(); hint != "" {
			message += "; " + hint
		}
		return message
	}
	return err.Error()
}

// MessageFor is MessageFor(err) with h's secrets withheld, as the plugins' messageFor scrubs.
func (h *Held) MessageFor(err error) string { return h.Scrub(MessageFor(err)) }
