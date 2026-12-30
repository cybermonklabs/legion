// Package jsonobject reads and writes JSON objects of which this build may know only some fields.
// It keeps each field's stored text, so a field of a newer build goes back as it was read.
package jsonobject

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
)

// Decode returns the text of each field of one whole object. It refuses a repeated field, of which
// encoding/json would keep the last value without an error.
func Decode(body []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("jsonobject: the value is not a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name := token.(string)
		if _, exists := fields[name]; exists {
			return nil, fmt.Errorf("jsonobject: field %s occurs twice", name)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, err
		}
		fields[name] = value
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("jsonobject: bytes follow the object")
	}
	return fields, nil
}

// DecodeInto is Decode, and also reads the fields that value models into it.
func DecodeInto(body []byte, value any) (map[string]json.RawMessage, error) {
	fields, err := Decode(body)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(body, value); err != nil {
		return nil, err
	}
	return fields, nil
}

// Value returns value as JSON without the escapes for HTML that json.Marshal writes.
func Value(value any) (json.RawMessage, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte{'\n'}), nil
}

// Encode writes the fields in the order of their names and leaves the text of each value as it is.
func Encode(fields map[string]json.RawMessage) ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, name := range slices.Sorted(maps.Keys(fields)) {
		value := fields[name]
		if !json.Valid(value) {
			return nil, fmt.Errorf("jsonobject: %s is not JSON", name)
		}
		if i > 0 {
			out.WriteByte(',')
		}
		key, err := Value(name)
		if err != nil {
			return nil, err
		}
		out.Write(key)
		out.WriteByte(':')
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

// Merge adds fields from original without replacing fields already set in known.
func Merge(known, original map[string]json.RawMessage) {
	for name, value := range original {
		if _, set := known[name]; !set {
			known[name] = value
		}
	}
}
