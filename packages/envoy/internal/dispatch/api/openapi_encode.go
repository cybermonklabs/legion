package api

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/swaggest/openapi-go/openapi31"
)

// openAPIParts names, for each openapi31 type a document holds, what its MarshalJSON unites with
// marshalUnion, in that order: "" is the struct's own tagged fields, any other name a field
// tagged json:"-". Components and Reference declare no MarshalJSON, so their tagged fields are
// the whole of them. openapi-go generates these methods; a type it adds or changes, or one this
// table does not name, is written by encoding/json (openAPIWriter.unites).
var openAPIParts = map[reflect.Type][]string{
	reflect.TypeFor[openapi31.Spec]():                   {"", "MapOfAnything"},
	reflect.TypeFor[openapi31.Info]():                   {"", "MapOfAnything"},
	reflect.TypeFor[openapi31.Paths]():                  {"MapOfPathItemValues", "MapOfAnything"},
	reflect.TypeFor[openapi31.PathItem]():               {"", "MapOfAnything"},
	reflect.TypeFor[openapi31.Operation]():              {"", "MapOfAnything"},
	reflect.TypeFor[openapi31.ParameterOrReference]():   {"Reference", "Parameter"},
	reflect.TypeFor[openapi31.Parameter]():              {"", "MapOfAnything"},
	reflect.TypeFor[openapi31.RequestBodyOrReference](): {"Reference", "RequestBody"},
	reflect.TypeFor[openapi31.RequestBody]():            {"", "MapOfAnything"},
	reflect.TypeFor[openapi31.MediaType]():              {"", "MapOfAnything"},
	reflect.TypeFor[openapi31.Responses]():              {"", "MapOfResponseOrReferenceValues", "MapOfAnything"},
	reflect.TypeFor[openapi31.ResponseOrReference]():    {"Reference", "Response"},
	reflect.TypeFor[openapi31.Response]():               {"", "MapOfAnything"},
	reflect.TypeFor[openapi31.Components]():             {""},
	reflect.TypeFor[openapi31.Reference]():              {""},
}

var (
	openAPIStringType      = reflect.TypeFor[string]()
	openAPIParameterInType = reflect.TypeFor[openapi31.ParameterIn]()
	openAPIMarshalerType   = reflect.TypeFor[json.Marshaler]()
)

// openAPIWriter writes a document byte for byte as a json.Encoder with a two-space indent and
// no HTML escaping writes it, in one pass. The encoder asks each openapi31 value for its
// MarshalJSON, which encodes its parts with a json.Marshal each and joins the bytes, and the
// level above checks and copies those bytes again: a schema under an operation is encoded once
// and copied at each of the eight levels above it, then once more to indent it. The writer
// walks the same values, writes each member once where the encoder would put it, and hands a
// value it does not model to json.Marshal, indented where it sits. It holds nothing past one
// document.
type openAPIWriter struct {
	out    bytes.Buffer
	depth  int
	fields map[reflect.Type]openAPIStruct
}

type openAPIStruct struct {
	fields  []openAPIField
	modeled bool
}

type openAPIField struct {
	index     int
	name      string
	omitEmpty bool
}

func writeOpenAPISpec(spec *openapi31.Spec) ([]byte, error) {
	writer := &openAPIWriter{fields: map[reflect.Type]openAPIStruct{}}
	if err := writer.value(reflect.ValueOf(spec), false); err != nil {
		return nil, err
	}
	writer.out.WriteByte('\n')
	return writer.out.Bytes(), nil
}

// value writes v. addressable says whether encoding/json holds v addressable where it meets it
// (a slice element or a pointer's target), which decides whether a pointer method of a value
// handed to json.Marshal runs.
func (w *openAPIWriter) value(v reflect.Value, addressable bool) error {
	if !v.IsValid() {
		w.out.WriteString("null")
		return nil
	}
	t := v.Type()
	if parts, known := openAPIParts[t]; known {
		return w.union(v, parts, addressable)
	}
	if t == openAPIParameterInType {
		switch in := openapi31.ParameterIn(v.String()); in {
		case openapi31.ParameterInQuery, openapi31.ParameterInHeader, openapi31.ParameterInPath, openapi31.ParameterInCookie:
			w.string(string(in))
			return nil
		}
		return w.marshalled(v, addressable)
	}
	if !openAPIModels(t) {
		return w.marshalled(v, addressable)
	}
	switch t.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			w.out.WriteString("null")
			return nil
		}
		return w.value(v.Elem(), false)
	case reflect.Pointer:
		if v.IsNil() {
			w.out.WriteString("null")
			return nil
		}
		return w.value(v.Elem(), true)
	case reflect.String:
		w.string(v.String())
	case reflect.Bool:
		w.out.WriteString(strconv.FormatBool(v.Bool()))
	case reflect.Float64:
		f := v.Float()
		if abs := math.Abs(f); math.IsNaN(f) || (abs < 1e-6 || abs >= 1e21) && (f != 0 || math.Signbit(f)) {
			return w.marshalled(v, addressable)
		}
		w.out.Write(strconv.AppendFloat(w.out.AvailableBuffer(), f, 'f', -1, 64))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		w.out.Write(strconv.AppendInt(w.out.AvailableBuffer(), v.Int(), 10))
	case reflect.Uint, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		w.out.Write(strconv.AppendUint(w.out.AvailableBuffer(), v.Uint(), 10))
	case reflect.Map:
		if v.IsNil() {
			w.out.WriteString("null")
			return nil
		}
		for _, key := range v.MapKeys() {
			if !openAPIASCII(key.String()) {
				return w.marshalled(v, addressable)
			}
		}
		open := false
		for _, key := range openAPISortedKeys(v) {
			w.member(&open, key.String())
			if err := w.value(v.MapIndex(key), false); err != nil {
				return err
			}
		}
		w.close(open)
	case reflect.Slice:
		if v.IsNil() {
			w.out.WriteString("null")
			return nil
		}
		if v.Len() == 0 {
			w.out.WriteString("[]")
			return nil
		}
		w.out.WriteByte('[')
		w.depth++
		for index := range v.Len() {
			if index > 0 {
				w.out.WriteByte(',')
			}
			w.newline()
			if err := w.value(v.Index(index), true); err != nil {
				return err
			}
		}
		w.depth--
		w.newline()
		w.out.WriteByte(']')
	default:
		return w.marshalled(v, addressable)
	}
	return nil
}

// openAPIModels says whether openAPIWriter.value writes a value of type t itself: a predeclared
// boolean, number or string type, an empty interface, or a pointer, an unnamed slice or an
// unnamed string-keyed map of such, or of an openapi31 type openAPIParts names.
func openAPIModels(t reflect.Type) bool {
	if _, known := openAPIParts[t]; known || t == openAPIParameterInType {
		return true
	}
	if t.PkgPath() != "" {
		return false
	}
	switch t.Kind() {
	case reflect.Interface:
		return t.NumMethod() == 0
	case reflect.Bool, reflect.String, reflect.Float64,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return t.Name() == t.Kind().String()
	case reflect.Pointer:
		return openAPIModels(t.Elem())
	case reflect.Map:
		return t.Name() == "" && t.Key() == openAPIStringType && openAPIModels(t.Elem())
	case reflect.Slice:
		return t.Name() == "" && t.Elem().Kind() != reflect.Uint8 && openAPIModels(t.Elem())
	}
	return false
}

// unites says whether t is what openAPIParts says of it: a MarshalJSON exactly where the table
// names a part other than its own fields, each such part a json:"-" field holding a string-keyed
// map or a pointer to another type of the table, each json:"-" field such a part, and fields
// tagged with no option other than omitempty.
func (w *openAPIWriter) unites(t reflect.Type, parts []string) bool {
	if known, held := w.fields[t]; held {
		return known.modeled
	}
	modeled := w.structOf(t, parts)
	w.fields[t] = modeled
	return modeled.modeled
}

func (w *openAPIWriter) structOf(t reflect.Type, parts []string) openAPIStruct {
	marshals := reflect.PointerTo(t).Implements(openAPIMarshalerType)
	if marshals != !slices.Equal(parts, []string{""}) {
		return openAPIStruct{}
	}
	var fields []openAPIField
	excluded := 0
	for index := range t.NumField() {
		field := t.Field(index)
		tag := field.Tag.Get("json")
		if field.Anonymous {
			return openAPIStruct{}
		}
		if !field.IsExported() {
			continue
		}
		if tag == "-" {
			if !slices.Contains(parts, field.Name) {
				return openAPIStruct{}
			}
			excluded++
			switch field.Type.Kind() {
			case reflect.Map:
				if !openAPIModels(field.Type) {
					return openAPIStruct{}
				}
			case reflect.Pointer:
				if _, known := openAPIParts[field.Type.Elem()]; !known {
					return openAPIStruct{}
				}
			default:
				return openAPIStruct{}
			}
			continue
		}
		name, options, _ := strings.Cut(tag, ",")
		if name == "" {
			name = field.Name
		}
		if (options != "" && options != "omitempty") || !openAPIValidTag(name) {
			return openAPIStruct{}
		}
		fields = append(fields, openAPIField{index: index, name: name, omitEmpty: options == "omitempty"})
	}
	if excluded != len(slices.DeleteFunc(slices.Clone(parts), func(part string) bool { return part == "" })) {
		return openAPIStruct{}
	}
	return openAPIStruct{fields: fields, modeled: true}
}

// openAPIValidTag is encoding/json's test of a json tag's name, which a field whose tag fails it
// does not take.
func openAPIValidTag(name string) bool {
	for _, c := range name {
		switch {
		case strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", c):
		case !unicode.IsLetter(c) && !unicode.IsDigit(c):
			return false
		}
	}
	return name != ""
}

// union writes the object marshalUnion makes of parts: the members of each part in turn, a part
// that encodes as null or as {} adding none. A value holding a part this writer does not model
// (a map key that is not ASCII, or a part of a type unites refuses) is written by json.Marshal
// whole, before any of its members is written.
func (w *openAPIWriter) union(v reflect.Value, parts []string, addressable bool) error {
	if !w.joins(v, parts) {
		return w.marshalled(v, addressable)
	}
	open := false
	if err := w.members(&open, v, parts); err != nil {
		return err
	}
	w.close(open)
	return nil
}

// joins says whether members can write each part of v that is not its own fields.
func (w *openAPIWriter) joins(v reflect.Value, parts []string) bool {
	if !w.unites(v.Type(), parts) {
		return false
	}
	for _, part := range parts {
		if part == "" {
			continue
		}
		member := v.FieldByName(part)
		if member.Kind() == reflect.Pointer {
			if !member.IsNil() && !w.joins(member.Elem(), openAPIParts[member.Type().Elem()]) {
				return false
			}
			continue
		}
		for _, key := range member.MapKeys() {
			if !openAPIASCII(key.String()) {
				return false
			}
		}
	}
	return true
}

func (w *openAPIWriter) members(open *bool, v reflect.Value, parts []string) error {
	for _, part := range parts {
		if part == "" {
			for _, field := range w.fields[v.Type()].fields {
				member := v.Field(field.index)
				if field.omitEmpty && openAPIEmpty(member) {
					continue
				}
				w.member(open, field.name)
				if err := w.value(member, false); err != nil {
					return err
				}
			}
			continue
		}
		member := v.FieldByName(part)
		if member.Kind() == reflect.Pointer {
			if member.IsNil() {
				continue
			}
			if err := w.members(open, member.Elem(), openAPIParts[member.Type().Elem()]); err != nil {
				return err
			}
			continue
		}
		for _, key := range openAPISortedKeys(member) {
			w.member(open, key.String())
			if err := w.value(member.MapIndex(key), false); err != nil {
				return err
			}
		}
	}
	return nil
}

func openAPISortedKeys(v reflect.Value) []reflect.Value {
	keys := v.MapKeys()
	slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
	return keys
}

// member starts the next member of the object being written, opening it at its first.
func (w *openAPIWriter) member(open *bool, name string) {
	if *open {
		w.out.WriteByte(',')
	} else {
		w.out.WriteByte('{')
		w.depth++
		*open = true
	}
	w.newline()
	w.string(name)
	w.out.WriteString(": ")
}

func (w *openAPIWriter) close(open bool) {
	if !open {
		w.out.WriteString("{}")
		return
	}
	w.depth--
	w.newline()
	w.out.WriteByte('}')
}

func (w *openAPIWriter) newline() {
	w.out.WriteByte('\n')
	for range w.depth {
		w.out.WriteString("  ")
	}
}

// string writes s quoted. A string json.Marshal writes as it stands is written here; any other,
// one json.Marshal escapes a byte of, is written by json.Marshal.
func (w *openAPIWriter) string(s string) {
	if openAPIPlain(s) {
		w.out.WriteByte('"')
		w.out.WriteString(s)
		w.out.WriteByte('"')
		return
	}
	encoded, _ := json.Marshal(s)
	w.out.Write(encoded)
}

// openAPIPlain says whether json.Marshal writes s between quotes as it stands: valid UTF-8 with
// no control character, quote, backslash, <, > or & (HTML escaping), and no U+2028 or U+2029.
func openAPIPlain(s string) bool {
	for index := 0; index < len(s); {
		c := s[index]
		if c < utf8.RuneSelf {
			if c < 0x20 || c == 0x7f || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
				return false
			}
			index++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[index:])
		if r == utf8.RuneError || r == '\u2028' || r == '\u2029' {
			return false
		}
		index += size
	}
	return true
}

func openAPIASCII(s string) bool {
	for index := range len(s) {
		if s[index] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// openAPIEmpty is encoding/json's omitempty test.
func openAPIEmpty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	}
	return false
}

// marshalled writes v as json.Marshal encodes it where encoding/json meets it, indented to sit
// where it does.
func (w *openAPIWriter) marshalled(v reflect.Value, addressable bool) error {
	held := v.Interface()
	if addressable {
		if v.CanAddr() {
			held = v.Addr().Interface()
		} else {
			copied := reflect.New(v.Type())
			copied.Elem().Set(v)
			held = copied.Interface()
		}
	}
	encoded, err := json.Marshal(held)
	if err != nil {
		return err
	}
	return w.indented(encoded)
}

func (w *openAPIWriter) indented(encoded []byte) error {
	return json.Indent(&w.out, encoded, strings.Repeat("  ", w.depth), "  ")
}
