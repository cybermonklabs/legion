package hookkit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
)

// ParseJSON decodes raw as JSON.parse does, with JSON.parse's messages for the common failures. A
// leading byte order mark is dropped, as Bun drops it from stdin. An object comes back as
// map[string]json.RawMessage, with the last of repeated keys, and an array as []json.RawMessage;
// other values as string, float64, bool or nil.
func ParseJSON(raw []byte) (any, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	trimmed := bytes.TrimFunc(raw, unicode.IsSpace)
	if len(trimmed) == 0 {
		return nil, errors.New("JSON Parse error: Unexpected EOF")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	var value json.RawMessage
	if err := decoder.Decode(&value); err != nil {
		return nil, jsonParseError(trimmed, err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("JSON Parse error: Unable to parse JSON string")
	}
	return decodeShallow(value)
}

func decodeShallow(value json.RawMessage) (any, error) {
	trimmed := bytes.TrimFunc(value, unicode.IsSpace)
	switch {
	case len(trimmed) > 0 && trimmed[0] == '{':
		var object map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &object); err != nil {
			return nil, err
		}
		return object, nil
	case len(trimmed) > 0 && trimmed[0] == '[':
		var array []json.RawMessage
		if err := json.Unmarshal(trimmed, &array); err != nil {
			return nil, err
		}
		return array, nil
	default:
		var scalar any
		if err := json.Unmarshal(trimmed, &scalar); err != nil {
			return nil, err
		}
		return scalar, nil
	}
}

func jsonParseError(raw []byte, err error) error {
	var syntax *json.SyntaxError
	if errors.Is(err, io.ErrUnexpectedEOF) || (errors.As(err, &syntax) && strings.Contains(syntax.Error(), "unexpected end")) {
		if bytes.Count(raw, []byte(`"`))%2 == 1 {
			return errors.New("JSON Parse error: Unterminated string")
		}
		if raw[0] == '{' && !bytes.Contains(raw, []byte(":")) {
			return errors.New("JSON Parse error: Expected '}'")
		}
		return errors.New("JSON Parse error: Unexpected EOF")
	}
	if r := raw[0]; (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
		end := 0
		for end < len(raw) && ((raw[end] >= 'a' && raw[end] <= 'z') || (raw[end] >= 'A' && raw[end] <= 'Z') || (raw[end] >= '0' && raw[end] <= '9') || raw[end] == '_' || raw[end] == '$') {
			end++
		}
		return fmt.Errorf("JSON Parse error: Unexpected identifier %q", string(raw[:end]))
	}
	if raw[0] == '{' {
		return errors.New("JSON Parse error: Expected '}'")
	}
	return errors.New("JSON Parse error: Unable to parse JSON string")
}

// JSONString is raw as a string when it is a JSON string.
func JSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimFunc(raw, unicode.IsSpace)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err != nil {
		return "", false
	}
	return text, true
}

// JSONIsNull is whether raw is JSON null.
func JSONIsNull(raw json.RawMessage) bool {
	return string(bytes.TrimFunc(raw, unicode.IsSpace)) == "null"
}

// MessageFor is an error's text as the plugins' messageFor prints it; the caller's writer withholds
// held secrets.
func MessageFor(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
