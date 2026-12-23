package githubbody

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"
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
	shapes := map[string]projection{
		"pull_request":        projectionOf(reflect.TypeFor[PullRequestEvent]()),
		"pull_request_review": projectionOf(reflect.TypeFor[ReviewEvent]()),
		"push":                projectionOf(reflect.TypeFor[PushEvent]()),
	}
	identityFields := projectionOf(reflect.TypeFor[identity]()).fields
	for _, shape := range shapes {
		// Of also decodes the repository fallback fields before using the event-specific decoder.
		// Retain the action even for push, whose event-specific decoder has no Action field.
		shape.fields["action"] = identityFields["action"]
		repository := shape.fields["repository"]
		for name, field := range identityFields["repository"].value.fields {
			repository.value.fields[name] = field
		}
	}
	return shapes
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
	if t == reflect.TypeFor[time.Time]() {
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
	case reflect.Slice:
		item := projectionOf(t.Elem())
		if item.raw {
			return projection{raw: true}
		}
		return projection{item: &item}
	case reflect.Bool, reflect.String, reflect.Int, reflect.Int64:
		return projection{}
	default:
		panic("unsupported GitHub body projection type: " + t.String())
	}
}

func (p projection) field(name string) (projectionField, bool) {
	if field, ok := p.fields[name]; ok {
		return field, true
	}
	for i := range len(name) {
		if name[i] < utf8.RuneSelf {
			continue
		}
		// encoding/json folds Unicode case variants, including long s and the Kelvin sign.
		for key, field := range p.fields {
			if strings.EqualFold(key, name) {
				return field, true
			}
		}
		return projectionField{}, false
	}
	field, ok := p.fields[strings.ToLower(name)]
	return field, ok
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
			field, ok = p.field(key.String())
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
