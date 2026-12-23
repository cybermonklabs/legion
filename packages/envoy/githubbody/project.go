package githubbody

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"reflect"
	"strings"
)

// Project returns the JSON fields the decoder for event reads, or an empty string for an
// unsupported event. The caller supplies a validated webhook object. Keep JSON values as sent:
// decoding and re-encoding them could round numbers or change the bytes read as json.RawMessage.
func Project(event string, raw []byte) (string, error) {
	shape, ok := bodyProjections[event]
	if !ok {
		return "", nil
	}
	// jsontext reads directly from a bytes.Buffer instead of copying the input into its own buffer.
	dec := jsontext.NewDecoder(bytes.NewBuffer(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var out strings.Builder
	if err := shape.write(&out, dec); err != nil {
		return "", err
	}
	return out.String(), nil
}

var bodyProjections = func() map[string]projection {
	push := projectionOf(reflect.TypeFor[PushEvent]())
	// PushEvent has no Action field, but the envelope retains the action if GitHub supplies one.
	push.fields["action"] = projectionField{key: `"action":`}
	return map[string]projection{
		"pull_request":        projectionOf(reflect.TypeFor[PullRequestEvent]()),
		"pull_request_review": projectionOf(reflect.TypeFor[ReviewEvent]()),
		"push":                push,
	}
}()

type projection struct {
	fields map[string]projectionField
	item   *projection
	// raw keeps a subtree when the decoder reads the whole value, such as push.commits.
	raw bool
}

type projectionField struct {
	key   string
	value projection
}

func projectionOf(t reflect.Type) projection {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return projection{raw: true}
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[json.Unmarshaler]()) {
		// The decoder reads a single value, for example a time.Time string.
		return projection{}
	}
	switch t.Kind() {
	case reflect.Struct:
		fields := make(map[string]projectionField, t.NumField())
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || name == "-" {
				continue
			}
			if name == "" {
				if f.Anonymous {
					panic("body projection needs a JSON name for embedded field " + f.Name)
				}
				name = strings.ToLower(f.Name)
			}
			key, _ := json.Marshal(name)
			fields[strings.ToLower(name)] = projectionField{string(key) + ":", projectionOf(f.Type)}
		}
		return projection{fields: fields}
	case reflect.Slice, reflect.Array:
		item := projectionOf(t.Elem())
		if item.raw {
			return projection{raw: true}
		}
		return projection{item: &item}
	case reflect.Map, reflect.Interface:
		return projection{raw: true}
	default:
		return projection{}
	}
}

func (p projection) write(out *strings.Builder, dec *jsontext.Decoder) error {
	kind := dec.PeekKind()
	object := kind == '{' && p.fields != nil
	array := kind == '[' && p.item != nil
	if !object && !array {
		if !p.raw && (kind == '{' || kind == '[') {
			// Keep the wrong JSON type so the decoder still rejects it, not its unknown fields.
			if kind == '{' {
				out.WriteString("{}")
			} else {
				out.WriteString("[]")
			}
			return dec.SkipValue()
		}
		value, err := dec.ReadValue()
		out.Write(value)
		return err
	}
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	end := jsontext.Kind(']')
	if object {
		end = '}'
	}
	out.WriteByte(byte(kind))
	comma := false
	for dec.PeekKind() != end {
		var field projectionField
		if object {
			key, err := dec.ReadToken()
			if err != nil {
				return err
			}
			var ok bool
			field, ok = p.fields[strings.ToLower(key.String())]
			if !ok {
				if err := dec.SkipValue(); err != nil {
					return err
				}
				continue
			}
		} else {
			field.value = *p.item
		}
		if comma {
			out.WriteByte(',')
		}
		out.WriteString(field.key)
		if err := field.value.write(out, dec); err != nil {
			return err
		}
		comma = true
	}
	out.WriteByte(byte(end))
	_, err := dec.ReadToken()
	return err
}
