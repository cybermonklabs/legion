package main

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
	"time"
)

// openObject, embedded in a shape, allows keys the shape does not hold: a row of an API that adds
// fields. closedObject refuses them. Either overrides decodeStrict's closed argument.
type openObject struct{}

type closedObject struct{}

// A gap is evidence a source did not give whole. scope names the key the gap is about: a gap with
// no scope leaves the whole source unread, and no absence claim over it can stand; a scoped gap
// makes UNKNOWN only the conclusions about its key.
type gap struct {
	source, path, scope, reason string
	ambiguous                   bool
}

type gaps []gap

func (g *gaps) at(path, format string, args ...any) {
	*g = append(*g, gap{path: path, reason: fmt.Sprintf(format, args...)})
}

func (g *gaps) item(path, scope, format string, args ...any) {
	*g = append(*g, gap{path: path, scope: scope, reason: fmt.Sprintf(format, args...)})
}

// whole reports whether any gap leaves the source unread as a whole.
func (g gaps) whole() bool {
	return slices.ContainsFunc(g, func(x gap) bool { return x.scope == "" })
}

// about returns the gaps that bear on conclusions about one key: the unscoped gaps and that key's.
func (g gaps) about(scope string) gaps {
	return g.reaching(scope)
}

// reaching returns the gaps the verdict reaches: the unscoped gaps and those scoped to one of the
// keys given. A source the verdict does not reach is not read, so its gaps judge nothing.
func (g gaps) reaching(scopes ...string) gaps {
	var out gaps
	for _, x := range g {
		if x.scope == "" || slices.Contains(scopes, x.scope) {
			out = append(out, x)
		}
	}
	return out
}

func (g gaps) paths() []string {
	out := make([]string, len(g))
	for i, x := range g {
		out[i] = x.path
	}
	return out
}

// under puts each gap's path below prefix, so the gaps of a row read on its own carry the path of
// the row in the list that holds it.
func (g gaps) under(prefix string) gaps {
	out := make(gaps, len(g))
	for i, x := range g {
		x.path = strictPath(prefix, x.path)
		out[i] = x
	}
	return out
}

// from names the source of each gap that does not name one yet, so gaps from several sources can
// be reported together.
func (g gaps) from(source string) gaps {
	out := make(gaps, len(g))
	for i, x := range g {
		if x.source == "" {
			x.source = source
		}
		out[i] = x
	}
	return out
}

// report writes each gap as one UNKNOWN line naming its source and path.
func (g gaps) report(out *result) {
	for _, x := range g {
		switch {
		case x.path == "":
			out.unread("%s %s", x.source, x.reason)
		case x.scope == "":
			out.unread("%s: %s %s", x.source, x.path, x.reason)
		default:
			out.unread("%s: %s %s, so %s is unread", x.source, x.path, x.reason, x.scope)
		}
	}
}

// decodeStrict decodes raw into T and reports every gap between the bytes and T's shape: an absent
// required field (a json tag without omitempty), a null outside a pointer, a value of another type,
// an enum value the `enum` tag does not list, and, for a closed shape, a key the shape does not
// hold. Numbers are read with UseNumber, so no value is rounded before it is judged.
func decodeStrict[T any](source string, raw []byte, closed bool) (T, gaps) {
	return decodeStrictKeepingMember[T](source, raw, closed, "")
}

// The caller separately checks the contents of a member kept in a json.RawMessage.
func decodeStrictKeepingMember[T any](source string, raw []byte, closed bool, rawMember string) (T, gaps) {
	var out T
	var g gaps
	if len(bytes.TrimSpace(raw)) == 0 {
		g.at("", "is empty")
		return out, g.from(source)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	tree, err := readStrictJSONValue(decoder, nil, rawMember)
	var duplicate *duplicateJSONMember
	switch {
	case errors.As(err, &duplicate):
		g.at(duplicate.path, "is a repeated JSON member")
		return out, g.from(source)
	case err != nil:
		g.at("", "is not JSON")
		return out, g.from(source)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		if err != nil {
			g.at("", "is not JSON")
		} else {
			g.at("", "holds more than one JSON document")
		}
		return out, g.from(source)
	}
	strictValue(tree, reflect.TypeFor[T](), "", closed, &g)
	if slices.ContainsFunc(g, func(x gap) bool { return x.ambiguous }) {
		return out, g.from(source)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		g.at("", "does not decode into %s", reflect.TypeFor[T]())
	}
	return out, g.from(source)
}

type duplicateJSONMember struct{ path string }

func (e *duplicateJSONMember) Error() string { return "repeated JSON member " + e.path }

func readStrictJSONValue(decoder *json.Decoder, path []string, rawMember string) (any, error) {
	if rawMember != "" && len(path) == 1 && path[0] == rawMember {
		var raw json.RawMessage
		err := decoder.Decode(&raw)
		return raw, err
	}
	if len(path) > 10000 {
		return nil, errors.New("maximum nesting depth exceeded")
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		fields := map[string]any{}
		for decoder.More() {
			name, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := name.(string)
			if !ok {
				return nil, errors.New("an object member does not have a string name")
			}
			at := append(path, key)
			if _, repeated := fields[key]; repeated {
				return nil, &duplicateJSONMember{path: jsonMemberPath(at)}
			}
			value, err := readStrictJSONValue(decoder, at, rawMember)
			if err != nil {
				return nil, err
			}
			fields[key] = value
		}
		_, err := decoder.Token()
		return fields, err
	case json.Delim('['):
		items := []any{}
		for decoder.More() {
			item, err := readStrictJSONValue(decoder, append(path, fmt.Sprintf("[%d]", len(items))), rawMember)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		_, err := decoder.Token()
		return items, err
	default:
		return token, nil
	}
}

func jsonMemberPath(path []string) string {
	var name strings.Builder
	for i, element := range path {
		if i != 0 && !strings.HasPrefix(element, "[") {
			name.WriteByte('.')
		}
		name.WriteString(element)
	}
	return name.String()
}

func strictPath(path, key string) string {
	switch {
	case path == "":
		return key
	case key == "":
		return path
	}
	return path + "." + key
}

func strictValue(value any, t reflect.Type, path string, closed bool, g *gaps) {
	switch t {
	case reflect.TypeFor[json.RawMessage]():
		return
	case reflect.TypeFor[time.Time]():
		text, ok := value.(string)
		if !ok {
			g.at(path, "is not a time")
			return
		}
		if _, err := time.Parse(time.RFC3339, text); err != nil {
			g.at(path, "is not an RFC 3339 time")
		}
		return
	}
	if t.Kind() == reflect.Pointer {
		if value != nil {
			strictValue(value, t.Elem(), path, closed, g)
		}
		return
	}
	if value == nil {
		g.at(path, "is null, and only a pointer takes null")
		return
	}
	switch t.Kind() {
	case reflect.Interface:
	case reflect.Struct:
		strictStruct(value, t, path, closed, g)
	case reflect.Slice, reflect.Array:
		items, ok := value.([]any)
		if !ok {
			g.at(path, "is not a list")
			return
		}
		for i, item := range items {
			strictValue(item, t.Elem(), fmt.Sprintf("%s[%d]", path, i), closed, g)
		}
	case reflect.Map:
		fields, ok := value.(map[string]any)
		if !ok {
			g.at(path, "is not an object")
			return
		}
		for _, key := range slices.Sorted(maps.Keys(fields)) {
			strictValue(fields[key], t.Elem(), strictPath(path, key), closed, g)
		}
	case reflect.String:
		if _, ok := value.(string); !ok {
			g.at(path, "is not a string")
		}
	case reflect.Bool:
		if _, ok := value.(bool); !ok {
			g.at(path, "is not a boolean")
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		number, ok := value.(json.Number)
		if !ok {
			g.at(path, "is not a number")
			return
		}
		if _, err := number.Int64(); err != nil {
			g.at(path, "is not a whole number")
		}
	case reflect.Float32, reflect.Float64:
		number, ok := value.(json.Number)
		if !ok {
			g.at(path, "is not a number")
			return
		}
		if _, err := number.Float64(); err != nil {
			g.at(path, "is not a number")
		}
	default:
		g.at(path, "has no strict reading for %s", t)
	}
}

type strictField struct {
	name     string
	typ      reflect.Type
	optional bool
	absent   string
	enum     []string
}

func strictStruct(value any, t reflect.Type, path string, closed bool, g *gaps) {
	fields, ok := value.(map[string]any)
	if !ok {
		g.at(path, "is not an object")
		return
	}
	shape := strictFields(t)
	known := make(map[string]bool, len(shape))
	for _, f := range shape {
		known[f.name] = true
		raw, present := fields[f.name]
		if !present {
			if !f.optional && f.absent == "" {
				g.at(strictPath(path, f.name), "is absent")
			}
			continue
		}
		at := strictPath(path, f.name)
		if len(f.enum) > 0 {
			if text, isText := raw.(string); !isText || !slices.Contains(f.enum, text) {
				g.at(at, "is not one of %s", strings.Join(f.enum, ", "))
				continue
			}
		}
		strictValue(raw, f.typ, at, closed, g)
	}
	refuseUnknown := closed
	switch strictOpenness(t) {
	case shapeOpen:
		refuseUnknown = false
	case shapeClosed:
		refuseUnknown = true
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if known[key] {
			continue
		}
		i := slices.IndexFunc(shape, func(f strictField) bool { return strings.EqualFold(f.name, key) })
		switch {
		case i >= 0:
			*g = append(*g, gap{
				path:      strictPath(path, key),
				reason:    fmt.Sprintf("ambiguously matches %q", shape[i].name),
				ambiguous: true,
			})
		case refuseUnknown:
			g.at(strictPath(path, key), "is a key the shape does not hold")
		}
	}
}

type shapeOpenness int

const (
	shapeDefault shapeOpenness = iota
	shapeOpen
	shapeClosed
)

func strictOpenness(t reflect.Type) shapeOpenness {
	for i := range t.NumField() {
		switch t.Field(i).Type {
		case reflect.TypeFor[openObject]():
			return shapeOpen
		case reflect.TypeFor[closedObject]():
			return shapeClosed
		}
	}
	return shapeDefault
}

func strictFields(t reflect.Type) []strictField {
	var out []strictField
	for i := range t.NumField() {
		field := t.Field(i)
		if field.Type == reflect.TypeFor[openObject]() || field.Type == reflect.TypeFor[closedObject]() {
			continue
		}
		tag, tagged := field.Tag.Lookup("json")
		name, options, _ := strings.Cut(tag, ",")
		if name == "-" && options == "" {
			continue
		}
		if field.Anonymous && !tagged && field.Type.Kind() == reflect.Struct {
			out = append(out, strictFields(field.Type)...)
			continue
		}
		if !field.IsExported() {
			continue
		}
		if name == "" {
			name = field.Name
		}
		entry := strictField{name: name, typ: field.Type, optional: slices.Contains(strings.Split(options, ","), "omitempty")}
		switch strict := field.Tag.Get("strict"); {
		case strict == "optional":
			entry.optional = true
		case strings.HasPrefix(strict, "absent="):
			entry.absent = strings.TrimPrefix(strict, "absent=")
		}
		if values, listed := field.Tag.Lookup("enum"); listed {
			entry.enum = strings.Split(values, "|")
		}
		out = append(out, entry)
	}
	return out
}

// uniqueBy indexes items by their key. A repeated key is a gap scoped to that key, so it makes
// UNKNOWN only the conclusions about it.
func uniqueBy[T any, K comparable](path string, items []T, key func(T) K) (map[K]T, gaps) {
	out := make(map[K]T, len(items))
	var g gaps
	for i, item := range items {
		k := key(item)
		if _, repeat := out[k]; repeat {
			g.item(fmt.Sprintf("%s[%d]", path, i), fmt.Sprint(k), "duplicates the key %v", k)
			continue
		}
		out[k] = item
	}
	return out, g
}
