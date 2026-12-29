package stores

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

// ErrRecordVersion prevents an older build from overwriting a newer record format.
var ErrRecordVersion = errors.New("stores: unsupported record version")

// Fields holds the fields of a stored object as JSON, with those that this build does not know.
type Fields map[string]json.RawMessage

func readFields(body []byte) (Fields, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("stores: record is not a JSON object")
	}
	fields := Fields{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		name := token.(string)
		if _, exists := fields[name]; exists {
			return nil, fmt.Errorf("stores: repeated record field %s", name)
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, err
		}
		fields[name] = raw
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("stores: bytes follow the record")
	}
	return fields, nil
}

func versioned(body []byte) (Fields, error) {
	fields, err := readFields(body)
	if err != nil {
		return nil, err
	}
	var version int
	if err := json.Unmarshal(fields["v"], &version); err != nil || version != 1 {
		return nil, ErrRecordVersion
	}
	return fields, nil
}

func writeFields(fields Fields) ([]byte, error) {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, key := range slices.Sorted(maps.Keys(fields)) {
		value := fields[key]
		if !json.Valid(value) {
			return nil, fmt.Errorf("stores: %s is not JSON", key)
		}
		if i > 0 {
			out.WriteByte(',')
		}
		name, err := jsonValue(key)
		if err != nil {
			return nil, err
		}
		out.Write(name)
		out.WriteByte(':')
		out.Write(value)
	}
	out.WriteByte('}')
	return out.Bytes(), nil
}

func jsonValue(value any) (json.RawMessage, error) {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(out.Bytes(), []byte{'\n'}), nil
}

func merged(original Fields, value any) (Fields, error) {
	out := make(Fields, len(original)+1)
	maps.Copy(out, original)
	fields := reflect.ValueOf(value)
	typ := fields.Type()
	for i := range typ.NumField() {
		name, options, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		delete(out, name)
		field := fields.Field(i)
		if options == "omitempty" && emptyField(field) {
			continue
		}
		body, err := fieldJSON(field.Interface())
		if err != nil {
			return nil, err
		}
		out[name] = body
	}
	return out, nil
}

func emptyField(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return value.Len() == 0
	default:
		return value.IsZero()
	}
}

func fieldJSON(value any) (json.RawMessage, error) {
	switch value := value.(type) {
	case json.RawMessage:
		if value == nil {
			return json.RawMessage("null"), nil
		}
		return value, nil
	case json.Marshaler:
		if reflect.ValueOf(value).Kind() == reflect.Pointer && reflect.ValueOf(value).IsNil() {
			return json.RawMessage("null"), nil
		}
		return value.MarshalJSON()
	case []ReplacedName:
		if value == nil {
			return json.RawMessage("null"), nil
		}
		var out bytes.Buffer
		out.WriteByte('[')
		for i, name := range value {
			body, err := name.MarshalJSON()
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
	default:
		return jsonValue(value)
	}
}

func decodeValue(body []byte, value any) (Fields, error) {
	fields, err := versioned(body)
	if err != nil {
		return nil, err
	}
	return fields, json.Unmarshal(body, value)
}

func encodeValue(fields Fields, value any) ([]byte, error) {
	all, err := merged(fields, value)
	if err != nil {
		return nil, err
	}
	all["v"] = json.RawMessage("1")
	return writeFields(all)
}

func decodeNested(body []byte, value any) (Fields, error) {
	fields, err := readFields(body)
	if err != nil {
		return nil, err
	}
	return fields, json.Unmarshal(body, value)
}

func encodeNested(fields Fields, value any) ([]byte, error) {
	all, err := merged(fields, value)
	if err != nil {
		return nil, err
	}
	return writeFields(all)
}
