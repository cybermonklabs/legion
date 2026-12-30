package stores

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/sjawhar/envoy/internal/catchup/jsonobject"
)

// ErrRecordVersion prevents an older build from overwriting a newer record format.
var ErrRecordVersion = errors.New("stores: unsupported record version")

// Fields holds the fields of a stored object as JSON, with those that this build does not know.
type Fields map[string]json.RawMessage

func versioned(body []byte) (Fields, error) {
	fields, err := jsonobject.Decode(body)
	if err != nil {
		return nil, fmt.Errorf("stores: read the record: %w", err)
	}
	var version int
	if err := json.Unmarshal(fields["v"], &version); err != nil || version != 1 {
		return nil, ErrRecordVersion
	}
	return fields, nil
}

func merged(original Fields, value any) (Fields, error) {
	out := make(Fields, len(original)+1)
	jsonobject.Merge(out, original)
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
		return jsonobject.Value(value)
	}
}

func decodeValue(kind string, body []byte, value any) (Fields, error) {
	fields, err := versioned(body)
	if err != nil {
		return nil, err
	}
	if err := checkKindSize(kind, body); err != nil {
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
	return jsonobject.Encode(all)
}

func encodeNested(fields Fields, value any) ([]byte, error) {
	all, err := merged(fields, value)
	if err != nil {
		return nil, err
	}
	return jsonobject.Encode(all)
}
