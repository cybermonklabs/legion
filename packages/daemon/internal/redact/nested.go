package redact

import (
	"bytes"
	"encoding/json"
	"log/slog"
)

// NestedValues applies URLCredentials, in place, to every string at any depth inside each of
// attrs whose value a handler writes as JSON (slog.KindAny), and returns attrs: HandlerOptions
// reaches only a value's top-level text, and a nested value can hold a check name or a text that
// came from GitHub or Dispatch. Each such value is replaced by its JSON with only those strings
// rewritten, so a missing key stays missing, an empty list stays [], and every other value and
// each object's key order are written as they were. The value itself is not changed. A value with
// an Error or a String method, which HandlerOptions writes as its text, and one JSON cannot encode,
// which the handler reports, are left as they are.
func NestedValues(attrs []any) []any {
	for i, a := range attrs {
		attr, ok := a.(slog.Attr)
		if !ok || attr.Value.Kind() != slog.KindAny {
			continue
		}
		v := attr.Value.Any()
		if _, ok := textOf(v); ok {
			continue
		}
		if written, ok := redactedJSON(v); ok {
			attrs[i] = slog.Any(attr.Key, written)
		}
	}
	return attrs
}

// nestedJSON is a value's JSON as NestedValues rewrote it. A JSON handler writes it as that JSON
// and a text handler as its text.
type nestedJSON []byte

func (j nestedJSON) MarshalJSON() ([]byte, error) { return j, nil }

func (j nestedJSON) MarshalText() ([]byte, error) { return j, nil }

// redactedJSON is v's JSON, encoded as slog's JSON handler encodes it (no HTML escaping), with
// every string literal, object keys among them, passed through URLCredentials. A literal the rule
// leaves unchanged keeps its bytes. ok is false where v does not encode.
func redactedJSON(v any) (nestedJSON, bool) {
	encoded, err := encodeJSON(v)
	if err != nil {
		return nil, false
	}
	// A literal can hide "://" only behind an escape, as a json.RawMessage inside v keeps its own.
	if !bytes.Contains(encoded, []byte("://")) && bytes.IndexByte(encoded, '\\') < 0 {
		return encoded, true
	}
	out := make([]byte, 0, len(encoded))
	for i := 0; i < len(encoded); {
		start := bytes.IndexByte(encoded[i:], '"')
		if start < 0 {
			out = append(out, encoded[i:]...)
			break
		}
		start += i
		out = append(out, encoded[i:start]...)
		end := start + 1
		for encoded[end] != '"' {
			if encoded[end] == '\\' {
				end++
			}
			end++
		}
		literal := encoded[start : end+1]
		var text string
		if err := json.Unmarshal(literal, &text); err != nil {
			return nil, false
		}
		if shown := URLCredentials(text); shown != text {
			quoted, err := encodeJSON(shown)
			if err != nil {
				return nil, false
			}
			out = append(out, quoted...)
		} else {
			out = append(out, literal...)
		}
		i = end + 1
	}
	return out, true
}

// encodeJSON is v's JSON without HTML escaping and without the encoder's trailing newline.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
