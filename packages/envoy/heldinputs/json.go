package heldinputs

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"
)

func strictJSON(data []byte, out any) error {
	if !utf8.Valid(data) {
		return errors.New("invalid UTF-8 JSON")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := uniqueJSON(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trailing JSON")
	}
	decoder = json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return errors.New("invalid declared JSON shape")
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return errors.New("invalid JSON")
	}
	return requiredJSON(raw, reflect.TypeOf(out).Elem())
}

func uniqueJSON(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return errors.New("invalid JSON")
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return errors.New("invalid JSON object")
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return errors.New("duplicate JSON key")
			}
			seen[name] = true
			if err := uniqueJSON(decoder); err != nil {
				return err
			}
		}
	case '[':
		for decoder.More() {
			if err := uniqueJSON(decoder); err != nil {
				return err
			}
		}
	default:
		return errors.New("invalid JSON delimiter")
	}
	_, err = decoder.Token()
	return err
}

func requiredJSON(raw any, shape reflect.Type) error {
	for shape.Kind() == reflect.Pointer {
		if raw == nil {
			return nil
		}
		shape = shape.Elem()
	}
	if raw == nil && shape.Kind() != reflect.Slice && shape.Kind() != reflect.Map {
		return errors.New("null nonnullable JSON value")
	}
	if shape.Kind() == reflect.Struct {
		object, ok := raw.(map[string]any)
		if !ok {
			return errors.New("missing JSON object")
		}
		for i := range shape.NumField() {
			field := shape.Field(i)
			tag := strings.Split(field.Tag.Get("json"), ",")[0]
			if field.PkgPath != "" || tag == "-" {
				continue
			}
			if tag == "" {
				tag = field.Name
			}
			value, present := object[tag]
			if !present {
				return errors.New("missing declared JSON field")
			}
			if err := requiredJSON(value, field.Type); err != nil {
				return err
			}
		}
	}
	if shape.Kind() == reflect.Slice || shape.Kind() == reflect.Array {
		if values, ok := raw.([]any); ok {
			for _, value := range values {
				if err := requiredJSON(value, shape.Elem()); err != nil {
					return err
				}
			}
		}
	}
	if shape.Kind() == reflect.Map {
		if values, ok := raw.(map[string]any); ok {
			for _, value := range values {
				if err := requiredJSON(value, shape.Elem()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
