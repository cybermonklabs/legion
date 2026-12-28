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

// Project returns the JSON fields of a delivery's body copy: those the decoder for event reads and
// those ctx-memory reads beside them (shapes.go), or an empty string for an unsupported event. The
// caller supplies a validated webhook object. Keep JSON values as sent: decoding and re-encoding
// them could round numbers or change the bytes read as json.RawMessage.
func Project(event string, raw []byte) (string, error) {
	return project(bodyProjections, event, raw)
}

// ProjectSlim returns the JSON fields of the body a delivery's own envelopes carry: those their
// remaining readers take (shapes.go), or an empty string for an unsupported event. Its values are
// as sent, as Project's are.
func ProjectSlim(event string, raw []byte) (string, error) {
	return project(slimProjections, event, raw)
}

// Projects reports whether Project projects the bodies of event: whether a delivery of event has a
// body copy.
func Projects(event string) bool {
	_, ok := bodyProjections[event]
	return ok
}

func project(shapes map[string]projection, event string, raw []byte) (string, error) {
	shape, ok := shapes[event]
	if !ok {
		return "", nil
	}
	dec := jsontext.NewDecoder(bytes.NewBuffer(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var out strings.Builder
	if err := shape.write(&out, dec); err != nil {
		return "", err
	}
	return out.String(), nil
}

var (
	bodyProjections = projectionsOf(map[string][]reflect.Type{
		"pull_request":        {reflect.TypeFor[PullRequestEvent](), reflect.TypeFor[pullRequestCopyFields]()},
		"pull_request_review": {reflect.TypeFor[ReviewEvent](), reflect.TypeFor[reviewCopyFields]()},
		"push":                {reflect.TypeFor[PushEvent](), reflect.TypeFor[pushCopyFields]()},
	})
	slimProjections = projectionsOf(map[string][]reflect.Type{
		"pull_request":        {reflect.TypeFor[slimPullRequestEvent]()},
		"pull_request_review": {reflect.TypeFor[slimReviewEvent]()},
		"push":                {reflect.TypeFor[slimPushEvent]()},
	})
)

// projectionsOf is, for each event, the union of its types' fields and the identity Of reads: the
// action, and the repository's full_name, name and owner's login.
func projectionsOf(types map[string][]reflect.Type) map[string]projection {
	identityFields := projectionOf(reflect.TypeFor[identity]()).fields
	named := projection{fields: map[string]projectionField{"action": identityFields["action"], "repository": identityFields["repository"]}}
	shapes := make(map[string]projection, len(types))
	for event, kinds := range types {
		shape := named
		for _, kind := range kinds {
			shape = merged(shape, projectionOf(kind))
		}
		shapes[event] = shape
	}
	return shapes
}

// merged is the projection that keeps each field either of a and b keeps, and the whole value where
// either keeps it whole.
func merged(a, b projection) projection {
	if a.raw || b.raw {
		return projection{raw: true}
	}
	var out projection
	if a.fields != nil || b.fields != nil {
		out.fields = make(map[string]projectionField, len(a.fields)+len(b.fields))
		for name, field := range a.fields {
			out.fields[name] = field
		}
		for name, field := range b.fields {
			if kept, ok := out.fields[name]; ok {
				field = projectionField{kept.key, merged(kept.value, field.value)}
			}
			out.fields[name] = field
		}
	}
	if a.item != nil || b.item != nil {
		var left, right projection
		if a.item != nil {
			left = *a.item
		}
		if b.item != nil {
			right = *b.item
		}
		item := merged(left, right)
		out.item = &item
	}
	return out
}

type projection struct {
	fields map[string]projectionField
	item   *projection
	raw    bool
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
