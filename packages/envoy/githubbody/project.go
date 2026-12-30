package githubbody

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/cievidence"
)

// Project returns the JSON fields the decoder for event reads, or an empty string for an
// unsupported event. The caller supplies a validated webhook object. Keep JSON values as sent:
// decoding and re-encoding them could round numbers or change the bytes read as json.RawMessage.
func Project(event string, raw []byte) (string, error) {
	shape, ok := bodyProjections[event]
	if !ok {
		return "", nil
	}
	return shape.project(raw)
}

func (p projection) project(raw []byte) (string, error) {
	dec := jsontext.NewDecoder(bytes.NewBuffer(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	var out strings.Builder
	if err := p.write(&out, dec); err != nil {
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
		shape.fields["action"] = identityFields["action"]
		repository := shape.fields["repository"]
		for name, field := range identityFields["repository"].value.fields {
			repository.value.fields[name] = field
		}
	}
	return shapes
}()

type projection struct {
	fields     map[string]projectionField
	item       *projection
	raw        bool
	runes      int
	exactNames bool
}

type projectionField struct {
	name  string
	key   string
	value projection
}

// matchingExactly is p matching a member only by the name its shape writes, in that letter case.
func (p projection) matchingExactly() projection {
	p.exactNames = true
	if p.fields != nil {
		fields := make(map[string]projectionField, len(p.fields))
		for key, field := range p.fields {
			field.value = field.value.matchingExactly()
			fields[key] = field
		}
		p.fields = fields
	}
	if p.item != nil {
		item := p.item.matchingExactly()
		p.item = &item
	}
	return p
}

func projectionOf(t reflect.Type) projection {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if member, ok := reflect.Zero(t).Interface().(interface{ memberOf() reflect.Type }); ok {
		return projectionOf(member.memberOf())
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return projection{raw: true}
	}
	if t == reflect.TypeFor[OutputText]() {
		return projection{runes: cievidence.OutputRunes}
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
			fields[strings.ToLower(name)] = projectionField{name, string(key) + ":", projectionOf(f.Type)}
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
	if p.exactNames {
		field, ok := p.fields[strings.ToLower(name)]
		return field, ok && field.name == name
	}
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
		if p.runes > 0 && kind == '"' {
			return p.writeText(out, dec)
		}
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

// writeText writes the string value dec holds next, cut to its shortest head that holds p.runes
// characters other than U+0000: a reader that drops U+0000 and keeps p.runes characters reads the
// same text from it as from the whole value. A value that needs no cut is written as sent.
func (p projection) writeText(out *strings.Builder, dec *jsontext.Decoder) error {
	value, err := dec.ReadValue()
	if err != nil {
		return err
	}
	end := len(value) - 1
	for offset, kept := 1, 0; offset < end; {
		if kept == p.runes {
			out.Write(value[:offset])
			out.WriteByte('"')
			return nil
		}
		width, nonNull := jsonStringRune(value[offset:end])
		offset += width
		if nonNull {
			kept++
		}
	}
	out.Write(value)
	return nil
}

func jsonStringRune(value []byte) (width int, nonNull bool) {
	if value[0] != '\\' {
		_, width := utf8.DecodeRune(value)
		return width, true
	}
	if value[1] != 'u' {
		return 2, true
	}
	code, _ := strconv.ParseUint(string(value[2:6]), 16, 16)
	if code >= 0xd800 && code <= 0xdbff && len(value) >= 12 && string(value[6:8]) == `\u` {
		next, _ := strconv.ParseUint(string(value[8:12]), 16, 16)
		if next >= 0xdc00 && next <= 0xdfff {
			return 12, true
		}
	}
	return 6, code != 0
}
