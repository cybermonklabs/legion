// Package toolargs decodes built-in tool arguments without a dependency on the harness.
package toolargs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
)

// Required reports the first required argument that is missing, or an empty string.
type Required interface{ Missing() string }

// Decode requires one JSON object with exact, unique field names and all required fields.
func Decode[T Required](args json.RawMessage) (T, error) {
	v, err := decodeObject[T](args)
	if err != nil {
		return v, fmt.Errorf("the arguments do not fit the tool: %w", err)
	}
	if name := v.Missing(); name != "" {
		return v, fmt.Errorf("the arguments miss %s", name)
	}
	return v, nil
}

var argumentFields sync.Map // reflect.Type -> map[string]int

// decodeObject reads a flat, tagged tool argument struct. JSON field names are exact and may
// appear once: otherwise a hook that reads an object by key can check a different value from the
// tool's struct decoder.
func decodeObject[T Required](args json.RawMessage) (T, error) {
	var value T
	dest := reflect.ValueOf(&value).Elem()
	typ := dest.Type()
	fields, ok := argumentFields.Load(typ)
	if !ok {
		if typ.Kind() != reflect.Struct {
			return value, fmt.Errorf("tool arguments need a struct, got %s", typ)
		}
		byName := make(map[string]int, typ.NumField())
		for i := range typ.NumField() {
			field := typ.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if field.IsExported() && name != "" && name != "-" {
				byName[name] = i
			}
		}
		fields, _ = argumentFields.LoadOrStore(typ, byName)
	}
	byName := fields.(map[string]int)
	dec := json.NewDecoder(bytes.NewReader(args))
	open, err := dec.Token()
	if err != nil {
		return value, err
	}
	if open != json.Delim('{') {
		return value, errors.New("the arguments must be a JSON object")
	}
	var small [8]bool
	seen := small[:]
	if typ.NumField() > len(seen) {
		seen = make([]bool, typ.NumField())
	}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return value, err
		}
		name, ok := token.(string)
		if !ok {
			return value, errors.New("expected a JSON field name")
		}
		index, ok := byName[name]
		if !ok {
			return value, fmt.Errorf("unknown field %q", name)
		}
		if seen[index] {
			return value, fmt.Errorf("duplicate field %q", name)
		}
		seen[index] = true
		if err := dec.Decode(dest.Field(index).Addr().Interface()); err != nil {
			// Decoding a field alone leaves its enclosing struct out of type errors.
			if mismatch, ok := err.(*json.UnmarshalTypeError); ok && mismatch.Struct == "" && mismatch.Field == "" {
				mismatch.Struct, mismatch.Field = typ.Name(), name
				return value, mismatch
			}
			return value, fmt.Errorf("field %q: %w", name, err)
		}
	}
	if _, err := dec.Token(); err != nil {
		return value, err
	}
	if len(bytes.TrimSpace(args[dec.InputOffset():])) != 0 {
		return value, errors.New("unexpected data after the JSON object")
	}
	return value, nil
}
