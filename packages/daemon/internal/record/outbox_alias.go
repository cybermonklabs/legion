package record

import (
	"encoding"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// An aliased key is a key of a JSON object that encoding/json reads as a field of the Go struct
// the object decodes into, though it is not that field's name: encoding/json takes the field
// whose name equals the key under strings.EqualFold when no name equals it exactly. No writer of
// this build writes such a key, and jsonb keeps one value for each exact key, so a row whose key
// differs from a field's name only in case could carry two values for one field, of which the
// decoder would keep the last. Such a row is unreadable (UnreadableAlias). A key that matches no
// field under EqualFold is unknown, and the decoder ignores it.

// aliasFields is how encoding/json resolves the keys of an object decoded into one struct type:
// the type of the field each exact name selects.
type aliasFields struct {
	byName map[string]reflect.Type
	names  []string
}

var (
	aliasFieldCache sync.Map // reflect.Type -> *aliasFields
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// outboxAlias answers the path of the first aliased key in payload, read as encoding/json decodes
// it into a value of payloadType beside the row's top-level crit key, or "" when it holds none.
// payload is valid JSON.
func outboxAlias(payload []byte, payloadType reflect.Type) string {
	scan := aliasScan{data: payload}
	if segments, found := scan.value(payloadType, true); found {
		slices.Reverse(segments)
		return "$" + strings.Join(segments, "")
	}
	return ""
}

// aliasScan walks valid JSON once, comparing each object key with the fields of the Go type the
// object decodes into. It allocates only to unescape a key that holds an escape and to name the
// path of an aliased key.
type aliasScan struct {
	data []byte
	at   int
}

// value scans the JSON value at the scan's position as a value of t (nil: one no struct field
// reads), and answers the path segments, innermost first, of the first aliased key in it. top
// marks the row's own object, which also holds the crit key.
func (s *aliasScan) value(t reflect.Type, top bool) ([]string, bool) {
	t = decodedType(t)
	s.space()
	switch s.data[s.at] {
	case '{':
		return s.object(t, top)
	case '[':
		var elem reflect.Type
		if t != nil && (t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
			elem = t.Elem()
		}
		s.at++
		for index := 0; ; index++ {
			s.space()
			if s.data[s.at] == ']' {
				s.at++
				return nil, false
			}
			if index > 0 {
				s.at++ // ','
			}
			if segments, found := s.value(elem, false); found {
				return append(segments, "["+strconv.Itoa(index)+"]"), true
			}
			s.space()
			if s.data[s.at] == ']' {
				s.at++
				return nil, false
			}
		}
	case '"':
		s.text()
	default:
		s.scalar()
	}
	return nil, false
}

func (s *aliasScan) object(t reflect.Type, top bool) ([]string, bool) {
	var fields *aliasFields
	var elem reflect.Type
	if t != nil {
		switch t.Kind() {
		case reflect.Struct:
			fields = fieldsOf(t)
		case reflect.Map:
			elem = t.Elem()
		}
	}
	s.at++
	for {
		s.space()
		switch s.data[s.at] {
		case '}':
			s.at++
			return nil, false
		case ',':
			s.at++
			continue
		}
		key := s.text()
		s.space()
		s.at++ // ':'
		field := elem
		if fields != nil {
			if top && key == "crit" {
				field = nil
			} else if exact, ok := fields.byName[key]; ok {
				field = exact
			} else if fields.folds(key) || top && strings.EqualFold(key, "crit") {
				return []string{"." + key}, true
			} else {
				field = nil
			}
		}
		if segments, found := s.value(field, false); found {
			return append(segments, "."+key), true
		}
	}
}

func (f *aliasFields) folds(key string) bool {
	for _, name := range f.names {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

// text reads the JSON string at the scan's position and answers its value.
func (s *aliasScan) text() string {
	start := s.at
	escaped := false
	for s.at++; s.data[s.at] != '"'; s.at++ {
		if s.data[s.at] == '\\' {
			escaped = true
			s.at++
		}
	}
	s.at++
	quoted := s.data[start:s.at]
	if !escaped {
		return string(quoted[1 : len(quoted)-1])
	}
	var value string
	_ = json.Unmarshal(quoted, &value) // valid JSON, so a valid string
	return value
}

// scalar steps over a number, true, false or null.
func (s *aliasScan) scalar() {
	for s.at < len(s.data) && !strings.ContainsRune(",]} \t\r\n", rune(s.data[s.at])) {
		s.at++
	}
}

func (s *aliasScan) space() {
	for s.at < len(s.data) && strings.ContainsRune(" \t\r\n", rune(s.data[s.at])) {
		s.at++
	}
}

// decodedType is the type whose fields an object decoded into t fills, or nil when encoding/json
// hands the object to t whole (an interface, or a type with its own UnmarshalJSON or
// UnmarshalText) and no key of it can be an alias.
func decodedType(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() == reflect.Interface {
		return nil
	}
	if pointer := reflect.PointerTo(t); pointer.Implements(jsonUnmarshaler) || pointer.Implements(textUnmarshaler) {
		return nil
	}
	return t
}

// fieldsOf answers the fields encoding/json decodes into from an object of struct type t, by the
// rules of its typeFields: exported fields under their tag or Go name, the fields of an untagged
// embedded struct promoted, and of the fields with one name the shallowest kept, unless more than
// one is shallowest and not exactly one of those is tagged.
func fieldsOf(t reflect.Type) *aliasFields {
	if cached, ok := aliasFieldCache.Load(t); ok {
		return cached.(*aliasFields)
	}
	type candidate struct {
		typ    reflect.Type
		depth  int
		tagged bool
	}
	found := map[string][]candidate{}
	type level struct {
		typ   reflect.Type
		depth int
	}
	visited := map[reflect.Type]bool{}
	for next := []level{{t, 0}}; len(next) > 0; {
		current := next
		next = nil
		for _, at := range current {
			if visited[at.typ] {
				continue
			}
			visited[at.typ] = true
			for i := range at.typ.NumField() {
				field := at.typ.Field(i)
				fieldType := field.Type
				if field.Anonymous {
					if fieldType.Kind() == reflect.Pointer {
						fieldType = fieldType.Elem()
					}
					if !field.IsExported() && fieldType.Kind() != reflect.Struct {
						continue
					}
				} else if !field.IsExported() {
					continue
				}
				tag := field.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, _, _ := strings.Cut(tag, ",")
				if field.Anonymous && name == "" && fieldType.Kind() == reflect.Struct {
					next = append(next, level{fieldType, at.depth + 1})
					continue
				}
				tagged := name != ""
				if !tagged {
					name = field.Name
				}
				found[name] = append(found[name], candidate{field.Type, at.depth, tagged})
			}
		}
	}
	fields := &aliasFields{byName: map[string]reflect.Type{}}
	for name, candidates := range found {
		shallowest := candidates[0].depth
		for _, c := range candidates {
			shallowest = min(shallowest, c.depth)
		}
		var kept, tagged []candidate
		for _, c := range candidates {
			if c.depth == shallowest {
				kept = append(kept, c)
				if c.tagged {
					tagged = append(tagged, c)
				}
			}
		}
		switch {
		case len(kept) == 1:
			fields.byName[name] = kept[0].typ
		case len(tagged) == 1:
			fields.byName[name] = tagged[0].typ
		default:
			continue
		}
		fields.names = append(fields.names, name)
	}
	slices.Sort(fields.names)
	cached, _ := aliasFieldCache.LoadOrStore(t, fields)
	return cached.(*aliasFields)
}
