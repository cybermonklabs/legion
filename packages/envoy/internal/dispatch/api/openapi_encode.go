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

const openAPIMaxDepth = 1000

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
	reflect.TypeFor[openapi31.HeaderOrReference]():      {"Reference", "Header"},
	reflect.TypeFor[openapi31.Header]():                 {"", "MapOfAnything"},
	reflect.TypeFor[openapi31.Responses]():              {"", "MapOfResponseOrReferenceValues", "MapOfAnything"},
	reflect.TypeFor[openapi31.ResponseOrReference]():    {"Reference", "Response"},
	reflect.TypeFor[openapi31.Response]():               {"", "MapOfAnything"},
	reflect.TypeFor[openapi31.Components]():             {""},
	reflect.TypeFor[openapi31.Reference]():              {""},
}

var openAPIConstants = map[reflect.Type][]string{
	reflect.TypeFor[openapi31.Header](): {"style", "simple"},
}

var (
	openAPIStringType      = reflect.TypeFor[string]()
	openAPIParameterInType = reflect.TypeFor[openapi31.ParameterIn]()
	openAPIMarshalerType   = reflect.TypeFor[json.Marshaler]()
)

type openAPIWriter struct {
	out     bytes.Buffer
	depth   int
	frames  int
	structs map[reflect.Type]openAPIStruct
	inert   map[reflect.Type]bool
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

func encodeOpenAPISpecByEncoder(spec *openapi31.Spec) ([]byte, error) {
	var rendered bytes.Buffer
	encoder := json.NewEncoder(&rendered)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(spec); err != nil {
		return nil, err
	}
	return rendered.Bytes(), nil
}

func writeOpenAPISpec(spec *openapi31.Spec) ([]byte, bool) {
	writer := &openAPIWriter{structs: map[reflect.Type]openAPIStruct{}, inert: map[reflect.Type]bool{}}
	if !writer.value(reflect.ValueOf(spec)) {
		return nil, false
	}
	writer.out.WriteByte('\n')
	return writer.out.Bytes(), true
}

func (w *openAPIWriter) value(v reflect.Value) bool {
	if w.frames >= openAPIMaxDepth {
		return false
	}
	w.frames++
	written := w.write(v)
	w.frames--
	return written
}

func (w *openAPIWriter) write(v reflect.Value) bool {
	if !v.IsValid() {
		w.out.WriteString("null")
		return true
	}
	t := v.Type()
	if parts, known := openAPIParts[t]; known {
		return w.union(v, parts)
	}
	if t == openAPIParameterInType {
		switch in := openapi31.ParameterIn(v.String()); in {
		case openapi31.ParameterInQuery, openapi31.ParameterInHeader, openapi31.ParameterInPath, openapi31.ParameterInCookie:
			w.string(string(in))
			return true
		}
		return false
	}
	if !openAPIModels(t) {
		return w.marshalled(v)
	}
	switch t.Kind() {
	case reflect.Interface, reflect.Pointer:
		if v.IsNil() {
			w.out.WriteString("null")
			return true
		}
		return w.value(v.Elem())
	case reflect.String:
		w.string(v.String())
	case reflect.Bool:
		w.out.WriteString(strconv.FormatBool(v.Bool()))
	case reflect.Float64:
		f := v.Float()
		if abs := math.Abs(f); math.IsNaN(f) || (abs < 1e-6 || abs >= 1e21) && (f != 0 || math.Signbit(f)) {
			return w.marshalled(v)
		}
		w.out.Write(strconv.AppendFloat(w.out.AvailableBuffer(), f, 'f', -1, 64))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		w.out.Write(strconv.AppendInt(w.out.AvailableBuffer(), v.Int(), 10))
	case reflect.Uint, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		w.out.Write(strconv.AppendUint(w.out.AvailableBuffer(), v.Uint(), 10))
	case reflect.Map:
		if v.IsNil() {
			w.out.WriteString("null")
			return true
		}
		for _, key := range v.MapKeys() {
			if !openAPISortsByBytes(key.String()) {
				return w.marshalled(v)
			}
		}
		open := false
		for _, key := range openAPISortedKeys(v) {
			w.member(&open, key.String())
			if !w.value(v.MapIndex(key)) {
				return false
			}
		}
		w.close(open)
	case reflect.Slice:
		if v.IsNil() {
			w.out.WriteString("null")
			return true
		}
		if v.Len() == 0 {
			w.out.WriteString("[]")
			return true
		}
		w.out.WriteByte('[')
		w.depth++
		for index := range v.Len() {
			if index > 0 {
				w.out.WriteByte(',')
			}
			w.newline()
			if !w.value(v.Index(index)) {
				return false
			}
		}
		w.depth--
		w.newline()
		w.out.WriteByte(']')
	default:
		return w.marshalled(v)
	}
	return true
}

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

func (w *openAPIWriter) unites(t reflect.Type, parts []string) bool {
	if known, held := w.structs[t]; held {
		return known.modeled
	}
	modeled := openAPIUnionOf(t, parts)
	w.structs[t] = modeled
	return modeled.modeled
}

func openAPIUnionOf(t reflect.Type, parts []string) openAPIStruct {
	ownMarshaler := !slices.Equal(parts, []string{""})
	if t.Implements(openAPIMarshalerType) != ownMarshaler || reflect.PointerTo(t).Implements(openAPIMarshalerType) != ownMarshaler {
		return openAPIStruct{}
	}
	for _, method := range []string{"MarshalJSONTo", "MarshalText", "AppendText", "IsZero"} {
		if _, held := reflect.PointerTo(t).MethodByName(method); held {
			return openAPIStruct{}
		}
	}
	var fields []openAPIField
	excluded := 0
	for index := range t.NumField() {
		field := t.Field(index)
		if field.Anonymous {
			return openAPIStruct{}
		}
		if !field.IsExported() {
			continue
		}
		tag := field.Tag.Get("json")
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

func (w *openAPIWriter) union(v reflect.Value, parts []string) bool {
	if !w.joins(v, parts) {
		return false
	}
	open := false
	if !w.members(&open, v, parts) {
		return false
	}
	w.close(open)
	return true
}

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
			if !openAPISortsByBytes(key.String()) {
				return false
			}
		}
	}
	return true
}

func (w *openAPIWriter) members(open *bool, v reflect.Value, parts []string) bool {
	constants := openAPIConstants[v.Type()]
	for index := 0; index+1 < len(constants); index += 2 {
		w.member(open, constants[index])
		w.string(constants[index+1])
	}
	for _, part := range parts {
		if part == "" {
			for _, field := range w.structs[v.Type()].fields {
				member := v.Field(field.index)
				if field.omitEmpty && openAPIEmpty(member) {
					continue
				}
				w.member(open, field.name)
				if !w.value(member) {
					return false
				}
			}
			continue
		}
		member := v.FieldByName(part)
		if member.Kind() == reflect.Pointer {
			if !member.IsNil() && !w.members(open, member.Elem(), openAPIParts[member.Type().Elem()]) {
				return false
			}
			continue
		}
		for _, key := range openAPISortedKeys(member) {
			w.member(open, key.String())
			if !w.value(member.MapIndex(key)) {
				return false
			}
		}
	}
	return true
}

func openAPISortedKeys(v reflect.Value) []reflect.Value {
	keys := v.MapKeys()
	slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
	return keys
}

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

func openAPISortsByBytes(s string) bool {
	for _, r := range s {
		if r == utf8.RuneError || r >= 0x10000 {
			return false
		}
	}
	return true
}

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

func (w *openAPIWriter) marshalled(v reflect.Value) bool {
	if !openAPIInert(v.Type(), 0, map[reflect.Type]bool{}, w.inert) {
		return false
	}
	encoded, err := json.Marshal(v.Interface())
	if err != nil {
		return false
	}
	return json.Indent(&w.out, encoded, strings.Repeat("  ", w.depth), "  ") == nil
}

// openAPIInert answers once per type for the whole render, so the depth it answers under is the
// depth of the first place that asked. A type the render has already found fit in a shallower
// place is fit again under a deeper one, and a value nested past openAPIMaxDepth goes to
// json.Marshal there instead of sending the document to json.Encoder. json.Marshal writes the
// bytes json.Encoder writes, so the document is the same either way; only the writer of it moves.
// TestOpenAPIWriterDepthLimitAnswersEachTypeOncePerRender holds both halves of that.
func openAPIInert(t reflect.Type, depth int, visiting, known map[reflect.Type]bool) bool {
	if inert, held := known[t]; held {
		return inert
	}
	if depth > openAPIMaxDepth || visiting[t] {
		return false
	}
	visiting[t] = true
	inert := openAPIInertKind(t, depth, visiting, known)
	delete(visiting, t)
	known[t] = inert
	return inert
}

func openAPIInertKind(t reflect.Type, depth int, visiting, known map[reflect.Type]bool) bool {
	if t.NumMethod() > 0 || reflect.PointerTo(t).NumMethod() > 0 {
		return false
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String, reflect.Float32, reflect.Float64,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return true
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return openAPIInert(t.Elem(), depth+1, visiting, known)
	case reflect.Map:
		return openAPIInert(t.Key(), depth+1, visiting, known) && openAPIInert(t.Elem(), depth+1, visiting, known)
	case reflect.Struct:
		for index := range t.NumField() {
			if !openAPIInert(t.Field(index).Type, depth+1, visiting, known) {
				return false
			}
		}
		return true
	}
	return false
}
