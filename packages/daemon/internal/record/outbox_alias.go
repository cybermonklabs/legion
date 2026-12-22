package record

import (
	"bytes"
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
// the type of the field each exact name selects, and the names whose selected field carries the
// `string` option, which encoding/json reads from a JSON string.
type aliasFields struct {
	byName map[string]reflect.Type
	quoted map[string]bool
	names  [][]byte
}

var (
	aliasFieldCache sync.Map // reflect.Type -> *aliasFields
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
	critKey         = []byte("crit")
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
		key := s.key()
		s.space()
		s.at++ // ':'
		field := elem
		if fields != nil {
			if top && string(key) == "crit" {
				field = nil
			} else if exact, ok := fields.byName[string(key)]; ok {
				field = exact
			} else if fields.folds(key) || top && bytes.EqualFold(key, critKey) {
				return []string{"." + string(key)}, true
			} else {
				field = nil
			}
		}
		if segments, found := s.value(field, false); found {
			return append(segments, "."+string(key)), true
		}
	}
}

func (f *aliasFields) folds(key []byte) bool {
	for _, name := range f.names {
		if bytes.EqualFold(key, name) {
			return true
		}
	}
	return false
}

// text steps over the JSON string at the scan's position and answers its bytes between the
// quotes, and whether they hold an escape.
func (s *aliasScan) text() ([]byte, bool) {
	start := s.at + 1
	escaped := false
	for s.at++; s.data[s.at] != '"'; s.at++ {
		if s.data[s.at] == '\\' {
			escaped = true
			s.at++
		}
	}
	s.at++
	return s.data[start : s.at-1], escaped
}

// key reads the object key at the scan's position: its bytes, unescaped when it holds an escape.
func (s *aliasScan) key() []byte {
	raw, escaped := s.text()
	if !escaped {
		return raw
	}
	var value string
	_ = json.Unmarshal(s.data[s.at-len(raw)-2:s.at], &value) // valid JSON, so a valid string
	return []byte(value)
}

// scalar steps over a number, true, false or null.
func (s *aliasScan) scalar() {
	for s.at < len(s.data) {
		switch s.data[s.at] {
		case ',', ']', '}', ' ', '\t', '\r', '\n':
			return
		}
		s.at++
	}
}

func (s *aliasScan) space() {
	for s.at < len(s.data) {
		switch s.data[s.at] {
		case ' ', '\t', '\r', '\n':
			s.at++
		default:
			return
		}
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
// one is shallowest and not exactly one of those is tagged. A kept bool, number or string field (or
// a pointer to one) whose tag carries the `string` option is quoted.
func fieldsOf(t reflect.Type) *aliasFields {
	if cached, ok := aliasFieldCache.Load(t); ok {
		return cached.(*aliasFields)
	}
	type candidate struct {
		typ    reflect.Type
		depth  int
		tagged bool
		quoted bool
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
				name, options, _ := strings.Cut(tag, ",")
				if field.Anonymous && name == "" && fieldType.Kind() == reflect.Struct {
					next = append(next, level{fieldType, at.depth + 1})
					continue
				}
				tagged := name != ""
				if !tagged {
					name = field.Name
				}
				kind := field.Type.Kind()
				if kind == reflect.Pointer {
					kind = field.Type.Elem().Kind()
				}
				quoted := slices.Contains(strings.Split(options, ","), "string") &&
					(kind == reflect.Bool || kind == reflect.String || (kind >= reflect.Int && kind <= reflect.Float64))
				found[name] = append(found[name], candidate{field.Type, at.depth, tagged, quoted})
			}
		}
	}
	fields := &aliasFields{byName: map[string]reflect.Type{}, quoted: map[string]bool{}}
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
		var chosen candidate
		switch {
		case len(kept) == 1:
			chosen = kept[0]
		case len(tagged) == 1:
			chosen = tagged[0]
		default:
			continue
		}
		fields.byName[name] = chosen.typ
		if chosen.quoted {
			fields.quoted[name] = true
		}
		fields.names = append(fields.names, []byte(name))
	}
	slices.SortFunc(fields.names, bytes.Compare)
	cached, _ := aliasFieldCache.LoadOrStore(t, fields)
	return cached.(*aliasFields)
}
