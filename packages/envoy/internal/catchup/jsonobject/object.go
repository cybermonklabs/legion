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
	"reflect"
	"slices"
	"strings"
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

// Names returns the names under which value's type models fields, as their json tags give them.
func Names(value any) []string {
	var names []string
	typ := reflect.TypeOf(value)
	for i := range typ.NumField() {
		if name, _ := modeled(typ.Field(i)); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// Merged returns original with each field that value models as value has it: replaced, or gone where
// value leaves it out. The fields that value does not model keep their text.
func Merged(original map[string]json.RawMessage, value any) (map[string]json.RawMessage, error) {
	out := make(map[string]json.RawMessage, len(original)+1)
	maps.Copy(out, original)
	fields := reflect.ValueOf(value)
	for i := range fields.NumField() {
		name, omitEmpty := modeled(fields.Type().Field(i))
		if name == "" {
			continue
		}
		delete(out, name)
		field := fields.Field(i)
		if omitEmpty && empty(field) {
			continue
		}
		body, err := text(field.Interface())
		if err != nil {
			return nil, err
		}
		out[name] = body
	}
	return out, nil
}

// EncodeFrom writes value over the fields that DecodeInto returned for it, as Merged joins them.
func EncodeFrom(original map[string]json.RawMessage, value any) ([]byte, error) {
	fields, err := Merged(original, value)
	if err != nil {
		return nil, err
	}
	return Encode(fields)
}

func modeled(field reflect.StructField) (name string, omitEmpty bool) {
	name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
	if name == "-" {
		return "", false
	}
	return name, options == "omitempty"
}

func empty(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return value.Len() == 0
	default:
		return value.IsZero()
	}
}

func text(value any) (json.RawMessage, error) {
	field := reflect.ValueOf(value)
	kind := field.Kind()
	if (kind == reflect.Pointer || kind == reflect.Slice) && field.IsNil() {
		return json.RawMessage("null"), nil
	}
	switch value := value.(type) {
	case json.RawMessage:
		return value, nil
	case json.Marshaler:
		return value.MarshalJSON()
	}
	if kind != reflect.Slice || !field.Type().Elem().Implements(reflect.TypeFor[json.Marshaler]()) {
		return Value(value)
	}
	var out bytes.Buffer
	out.WriteByte('[')
	for i := range field.Len() {
		body, err := text(field.Index(i).Interface())
		if err != nil {
			return nil, err
		}
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(body)
	}
	out.WriteByte(']')
	return out.Bytes(), nil
}
