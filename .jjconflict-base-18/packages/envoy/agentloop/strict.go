package agentloop

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strings"
)

var strictKeywords = []string{
	"$defs", "$ref", "additionalProperties", "definitions", "description", "enum", "format",
	"items", "properties", "required", "title", "type",
}

var strictUnions = []string{"allOf", "anyOf", "else", "if", "not", "oneOf", "then"}

var strictTypes = []string{"array", "boolean", "integer", "null", "number", "object", "string"}

var strictFormats = []string{
	"date", "date-time", "duration", "email", "hostname", "ipv4", "ipv6", "time", "uuid",
}

func strictFinal(final json.RawMessage) error {
	var s strictSchema
	return s.walk(final)
}

type strictSchema struct {
	doc     any
	states  map[string]strictState
	queue   []strictDef
	checked int
}

func (s *strictSchema) walk(final json.RawMessage) error {
	if err := json.Unmarshal(final, &s.doc); err != nil {
		return err
	}
	s.states = map[string]strictState{}
	if err := s.node(s.doc, "", "#"); err != nil {
		return err
	}
	for len(s.queue) > 0 {
		def := s.queue[0]
		s.queue = s.queue[1:]
		if err := s.node(def.value, def.path, def.pointer); err != nil {
			return err
		}
	}
	return nil
}

type strictState int

const (
	strictUnseen strictState = iota
	strictInProgress
	strictDone
)

type strictDef struct {
	value         any
	path, pointer string
}

func (s *strictSchema) node(value any, path, pointer string) error {
	switch s.states[pointer] {
	case strictDone:
		return nil
	case strictInProgress:
		return fmt.Errorf("%s: a recursive schema, which comes back to %q", at(path), pointer)
	}
	s.states[pointer] = strictInProgress
	s.checked++
	if err := s.check(value, path, pointer); err != nil {
		return err
	}
	s.states[pointer] = strictDone
	return nil
}

func (s *strictSchema) check(value any, path, pointer string) error {
	m, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s: not a JSON object", at(path))
	}
	for _, key := range slices.Sorted(maps.Keys(m)) {
		switch {
		case slices.Contains(strictUnions, key):
			return fmt.Errorf("%s: an %s union (a node of a Final schema takes one type)", at(path), key)
		case !slices.Contains(strictKeywords, key):
			return fmt.Errorf("%s: unsupported keyword %q", at(path), key)
		}
	}
	if _, ok := m["$ref"]; ok {
		if path == "" {
			return fmt.Errorf("%s: the schema itself is a $ref, not an object", at(path))
		}
		return s.ref(m, path)
	}

	kind := ""
	if raw, ok := m["type"]; ok {
		switch t := raw.(type) {
		case string:
			kind = t
		case []any:
			return fmt.Errorf("%s: a type union (type is an array)", at(path))
		default:
			return fmt.Errorf("%s: type is not a string", at(path))
		}
		if !slices.Contains(strictTypes, kind) {
			return fmt.Errorf("%s: unsupported type %q", at(path), kind)
		}
	}
	if path == "" && kind != "object" {
		return fmt.Errorf("%s: the schema itself is not an object", at(path))
	}
	if kind == "" {
		return fmt.Errorf("%s: no type (a node of a Final schema takes one type)", at(path))
	}
	if err := s.scalar(m, path); err != nil {
		return err
	}

	_, properties := m["properties"]
	_, required := m["required"]
	_, additional := m["additionalProperties"]
	if kind == "object" || properties || required || additional {
		if err := s.object(m, path, pointer); err != nil {
			return err
		}
	}
	if _, items := m["items"]; kind == "array" || items {
		if err := s.array(m, path, pointer); err != nil {
			return err
		}
	}
	return s.defs(m, path, pointer)
}

func (s *strictSchema) ref(m map[string]any, path string) error {
	pointer, ok := m["$ref"].(string)
	if !ok {
		return fmt.Errorf("%s: $ref is not a string", at(path))
	}
	for _, key := range slices.Sorted(maps.Keys(m)) {
		if key != "$ref" && key != "description" && key != "title" {
			return fmt.Errorf("%s: a $ref that carries %q as well", at(path), key)
		}
	}
	target, place, err := s.resolve(pointer, path)
	if err != nil {
		return err
	}
	return s.node(target, path, place)
}

func (s *strictSchema) resolve(pointer, path string) (any, string, error) {
	if pointer == "#" {
		return s.doc, pointer, nil
	}
	if !strings.HasPrefix(pointer, "#/") {
		return nil, "", fmt.Errorf("%s: $ref %q points outside this schema", at(path), pointer)
	}
	node := s.doc
	var names []string
	for segment := range jsontext.Pointer(strings.TrimPrefix(pointer, "#")).Tokens() {
		m, ok := node.(map[string]any)
		if !ok {
			return nil, "", fmt.Errorf("%s: $ref %q names nothing in this schema", at(path), pointer)
		}
		if node, ok = m[segment]; !ok {
			return nil, "", fmt.Errorf("%s: $ref %q names nothing in this schema", at(path), pointer)
		}
		names = append(names, segment)
	}
	return node, within("#", names...), nil
}

func (s *strictSchema) object(m map[string]any, path, pointer string) error {
	additional, ok := m["additionalProperties"]
	switch {
	case !ok:
		return fmt.Errorf("%s: no additionalProperties: false", at(path))
	case additional != false:
		return fmt.Errorf("%s: additionalProperties is %v, want false", at(path), additional)
	}
	properties := map[string]any{}
	if raw, ok := m["properties"]; ok {
		if properties, ok = raw.(map[string]any); !ok {
			return fmt.Errorf("%s: properties is not an object", at(path))
		}
	}
	required := map[string]bool{}
	if raw, ok := m["required"]; ok {
		list, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("%s: required is not an array", at(path))
		}
		for _, value := range list {
			name, ok := value.(string)
			if !ok {
				return fmt.Errorf("%s: required holds %v, which is no property name", at(path), value)
			}
			if _, ok := properties[name]; !ok {
				return fmt.Errorf("%s: required names %q, which is no property of this object", at(path), name)
			}
			required[name] = true
		}
	}
	names := slices.Sorted(maps.Keys(properties))
	for _, name := range names {
		if !required[name] {
			return fmt.Errorf("%s: optional property (not in required)", at(under(path, "properties", name)))
		}
	}
	for _, name := range names {
		if err := s.node(properties[name], under(path, "properties", name), within(pointer, "properties", name)); err != nil {
			return err
		}
	}
	return nil
}

func (s *strictSchema) array(m map[string]any, path, pointer string) error {
	items, ok := m["items"]
	if !ok {
		return fmt.Errorf("%s: an array with no items schema", at(path))
	}
	return s.node(items, under(path, "items"), within(pointer, "items"))
}

func (s *strictSchema) scalar(m map[string]any, path string) error {
	if raw, ok := m["enum"]; ok {
		values, ok := raw.([]any)
		if !ok {
			return fmt.Errorf("%s: enum is not an array", at(path))
		}
		for _, value := range values {
			switch value.(type) {
			case nil, bool, float64, string:
			default:
				return fmt.Errorf("%s: enum holds %v, which is no plain value", at(path), value)
			}
		}
	}
	if raw, ok := m["format"]; ok {
		format, ok := raw.(string)
		if !ok || !slices.Contains(strictFormats, format) {
			return fmt.Errorf("%s: unsupported format %v", at(path), raw)
		}
	}
	return nil
}

func (s *strictSchema) defs(m map[string]any, path, pointer string) error {
	for _, keyword := range []string{"$defs", "definitions"} {
		raw, ok := m[keyword]
		if !ok {
			continue
		}
		defs, ok := raw.(map[string]any)
		if !ok {
			return fmt.Errorf("%s: %s is not an object", at(path), keyword)
		}
		for _, name := range slices.Sorted(maps.Keys(defs)) {
			s.queue = append(s.queue, strictDef{
				value:   defs[name],
				path:    under(path, keyword, name),
				pointer: within(pointer, keyword, name),
			})
		}
	}
	return nil
}

func under(path string, segments ...string) string {
	if path != "" {
		segments = append([]string{path}, segments...)
	}
	return strings.Join(segments, ".")
}

func within(pointer string, names ...string) string {
	p := jsontext.Pointer(pointer)
	for _, name := range names {
		p = p.AppendToken(name)
	}
	return string(p)
}

func at(path string) string {
	if path == "" {
		return "the root"
	}
	return path
}
