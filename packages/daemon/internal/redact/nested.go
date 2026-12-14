package redact

import (
	"bytes"
	"encoding/json"
	"log/slog"
)

// NestedValues applies URLCredentials, in place, to every string at any depth inside each of
// attrs whose value a handler writes as JSON (slog.KindAny), and returns attrs: HandlerOptions
// reaches only a value's top-level text. Each such value is replaced by its JSON with only those
// strings rewritten, so a missing key stays missing, an empty list stays [], and the value itself
// is not changed. A value HandlerOptions writes as its text (textOf), and one JSON cannot encode,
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

// nestedJSON is a value's JSON as NestedValues rewrote it. It has no String method, which would
// make HandlerOptions write it as a quoted string rather than as the JSON value.
type nestedJSON []byte

func (j nestedJSON) MarshalJSON() ([]byte, error) { return j, nil }

func (j nestedJSON) MarshalText() ([]byte, error) { return j, nil }

// redactedJSON is v's JSON with each string literal that URLCredentials changes rewritten and every
// other byte kept, so object key order and exact numbers stay as encoded. ok is false where v does
// not encode.
func redactedJSON(v any) (nestedJSON, bool) {
	encoded, err := encodeJSON(v)
	if err != nil {
		return nil, false
	}
	// A literal can hide "://" only behind an escape, as a json.RawMessage inside v keeps its own.
	if !bytes.Contains(encoded, []byte("://")) && bytes.IndexByte(encoded, '\\') < 0 {
		return encoded, true
	}
	var out []byte
	kept := 0
	for i := 0; i < len(encoded); {
		start := bytes.IndexByte(encoded[i:], '"')
		if start < 0 {
			break
		}
		start += i
		end := start + 1
		for encoded[end] != '"' {
			if encoded[end] == '\\' {
				end++
			}
			end++
		}
		literal := encoded[start : end+1]
		i = end + 1
		if !bytes.Contains(literal, []byte("://")) && bytes.IndexByte(literal, '\\') < 0 {
			continue
		}
		var text string
		if err := json.Unmarshal(literal, &text); err != nil {
			return nil, false
		}
		if shown := URLCredentials(text); shown != text {
			quoted, err := encodeJSON(shown)
			if err != nil {
				return nil, false
			}
			if out == nil {
				out = make([]byte, 0, len(encoded))
			}
			out = append(out, encoded[kept:start]...)
			out = append(out, quoted...)
			kept = end + 1
		}
	}
	if out == nil {
		return encoded, true
	}
	return append(out, encoded[kept:]...), true
}

// encodeJSON is v's JSON without HTML escaping, as slog's JSON handler writes a value, and without
// the encoder's trailing newline.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
