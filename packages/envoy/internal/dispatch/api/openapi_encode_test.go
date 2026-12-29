package api

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/swaggest/jsonschema-go"
	"github.com/swaggest/openapi-go/openapi31"
)

// Both documents are the committed entries under packages/contracts/schemas byte for byte, and
// openAPIWriter writes each of them in its one pass, without handing the document to json.Encoder,
// as the bytes json.Encoder writes for it.
// The committed entries are the render of the tree they are committed with: a change to a route
// or a shape regenerates them with `go run ./cmd/dispatch openapi` in packages/envoy, and
// openapifiles.Read assembles them into the document compared here.
func TestOpenAPIDocumentIsTheCommittedBytes(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		committed := committedOpenAPIOf(t, version)
		requireOpenAPIBytes(t, "the render", renderOpenAPI(t, version), "the committed document", committed)
		emitter, spec, err := openAPIDocument(version)
		if err != nil || len(emitter.failures) > 0 {
			t.Fatalf("emit the /api/v%d document: %v %v", version, err, emitter.failures)
		}
		written, wrote := writeOpenAPISpec(spec)
		if !wrote {
			t.Fatalf("openAPIWriter handed the /api/v%d document to json.Encoder", version)
		}
		requireOpenAPIBytes(t, "openAPIWriter", written, "the committed document", committed)
		encoded, err := encodeOpenAPISpecByEncoder(spec)
		if err != nil {
			t.Fatal(err)
		}
		requireOpenAPIBytes(t, "openAPIWriter", written, "json.Encoder", encoded)
	})
}

// The /api/v2 document a server without test hooks serves, which no committed entry holds, is
// what the emitter rendered before it built schema maps directly and wrote documents in one pass:
// openAPIWriter writes it in its one pass and its bytes are the ones json.Encoder writes, and each
// map openAPISimpleMap builds for the types that document reflects is the one
// SchemaOrBool.ToSimpleMap makes by a JSON round trip, most of them without the round trip.
func TestTheDocumentWithoutTestHooksIsWhatTheRoundTripAndTheEncoderGive(t *testing.T) {
	t.Parallel()
	routes := servedAt(apiV2, register(http.NewServeMux(), t.Context(), Deps{}).routes())
	rendered, spec, err := openAPIDocumentFor(apiV2, routes)
	if err != nil || len(rendered.failures) > 0 {
		t.Fatalf("emit the /api/v2 document of a server without test hooks: %v %v", err, rendered.failures)
	}
	t.Run("bytes", func(t *testing.T) {
		encoded, err := encodeOpenAPISpecByEncoder(spec)
		if err != nil {
			t.Fatal(err)
		}
		written, wrote := writeOpenAPISpec(spec)
		if !wrote {
			t.Fatal("openAPIWriter handed the document to json.Encoder")
		}
		requireOpenAPIBytes(t, "openAPIWriter", written, "json.Encoder", encoded)
		served, err := encodeOpenAPISpec(apiV2, spec)
		if err != nil {
			t.Fatal(err)
		}
		requireOpenAPIBytes(t, "encodeOpenAPISpec", served, "json.Encoder", encoded)
	})
	t.Run("schemas", func(t *testing.T) {
		emitter, _ := newOpenAPIEmitter(apiV2, routes)
		if err := emitter.resolveRawFields(routes); err != nil {
			t.Fatal(err)
		}
		roots := slices.SortedFunc(maps.Keys(rendered.schemas), func(a, b reflect.Type) int {
			return strings.Compare(a.String(), b.String())
		})
		definitions, direct := 0, 0
		for _, root := range roots {
			value := reflect.New(root).Elem().Interface()
			if root.Kind() == reflect.Pointer {
				value = reflect.New(root.Elem()).Interface()
			}
			reflected, err := emitter.reflector.Reflect(value,
				jsonschema.RootRef,
				jsonschema.DefinitionsPrefix("#/components/schemas/"),
				jsonschema.CollectDefinitions(func(name string, schema jsonschema.Schema) {
					definitions++
					if requireOpenAPISimpleMap(t, name, schema) {
						direct++
					}
					emitter.define(name, schema)
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			requireOpenAPISimpleMap(t, root.String(), reflected)
		}
		if definitions < 100 || direct < 100 {
			t.Fatalf("the walk compared %d definitions of %d root types and built %d without the round trip, "+
				"want the hundreds a document declares", definitions, len(roots), direct)
		}
	})
}

func requireOpenAPIBytes(t *testing.T, gotName string, got []byte, wantName string, want []byte) {
	t.Helper()
	if at := openAPIFirstDifference(got, want); at >= 0 {
		t.Errorf("%s and %s differ first at byte %d: %q, want %q (regenerate the committed entries with "+
			"`go run ./cmd/dispatch openapi` in packages/envoy if the routes changed)",
			gotName, wantName, at, openAPIAround(got, at), openAPIAround(want, at))
	}
}

func requireOpenAPISimpleMap(t *testing.T, name string, schema jsonschema.Schema) bool {
	t.Helper()
	_, direct := openAPISchemaObject(&schema, 0)
	got, gotErr := openAPISimpleMap(&schema)
	want, wantErr := schema.ToSchemaOrBool().ToSimpleMap()
	if !sameOpenAPIError(gotErr, wantErr) || !reflect.DeepEqual(got, want) {
		t.Errorf("%s: openAPISimpleMap gave %#v (%v), the round trip %#v (%v)", name, got, gotErr, want, wantErr)
	}
	return direct
}

func sameOpenAPIError(got, want error) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return got.Error() == want.Error() && reflect.TypeOf(got) == reflect.TypeOf(want)
}

func openAPIFirstDifference(got, want []byte) int {
	for index := range min(len(got), len(want)) {
		if got[index] != want[index] {
			return index
		}
	}
	if len(got) != len(want) {
		return min(len(got), len(want))
	}
	return -1
}

func openAPIAround(data []byte, at int) string {
	return string(data[max(0, at-60):min(len(data), at+60)])
}

type openAPIPointerMarshaler struct{ Name string }

func (m *openAPIPointerMarshaler) MarshalJSON() ([]byte, error) {
	return json.Marshal("pointer:" + m.Name)
}

type openAPIValueMarshaler struct{ Name string }

func (m openAPIValueMarshaler) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"value": m.Name})
}

type openAPICountingMarshaler struct{ calls *int }

func (m openAPICountingMarshaler) MarshalJSON() ([]byte, error) {
	*m.calls++
	return json.Marshal(*m.calls)
}

type openAPIRefusingFirstMarshaler struct{ calls *int }

func (m openAPIRefusingFirstMarshaler) MarshalJSON() ([]byte, error) {
	*m.calls++
	if *m.calls == 1 {
		return nil, errors.New("the first call is refused")
	}
	return json.Marshal("a later call")
}

type openAPINamedString string

type openAPINamedInt int

type openAPIZeroOnce struct{ calls *int }

func (z openAPIZeroOnce) IsZero() bool {
	*z.calls++
	return *z.calls == 1
}

type openAPIOmitsZero struct {
	Value openAPIZeroOnce `json:"value,omitzero"`
}

type openAPIAppender int

func (a openAPIAppender) AppendText(text []byte) ([]byte, error) {
	return append(text, "appended"...), nil
}

type openAPINested []openAPINested

func openAPICycle() map[string]any {
	cycle := map[string]any{}
	cycle["self"] = cycle
	return cycle
}

type openAPIPair[T any] struct {
	A *T `json:"a"`
	B *T `json:"b,omitempty"`
}

type openAPIPairs4[T any] = openAPIPair[openAPIPair[openAPIPair[openAPIPair[T]]]]

type openAPIPairs16[T any] = openAPIPairs4[openAPIPairs4[openAPIPairs4[openAPIPairs4[T]]]]

type openAPIPairs64 = openAPIPairs16[openAPIPairs16[openAPIPairs16[openAPIPairs16[int]]]]

func openAPINest(levels int) any {
	var nest any
	for range levels {
		nest = []any{nest}
	}
	return nest
}

// openAPIWriter writes what json.Encoder writes. A document of values it models (the emitter's
// maps and strings, the openapi-go types whose MarshalJSON it follows, and values without methods
// that it hands to json.Marshal) it writes in its one pass; a document holding anything else (a
// value with a MarshalJSON or MarshalText of its own, an openapi-go type it does not follow, a key
// that is not UTF-8 or holds a character beyond U+FFFF, which encoding/json may order otherwise, a
// value json.Encoder refuses, a cycle, a nest deeper than openAPIMaxDepth whose types no shallower
// place of the same render has already found fit, which
// TestOpenAPIWriterDepthLimitAnswersEachTypeOncePerRender holds to) it hands whole to
// json.Encoder, before it runs any method of the document's, so encodeOpenAPISpec writes or
// refuses it as json.Encoder does.
func TestOpenAPIWriterWritesWhatTheEncoderWrites(t *testing.T) {
	t.Parallel()
	text := func(value string) *string { return &value }
	yes := true
	var example any = map[string]any{"z": 1.5, "a": []any{nil, true, "x"}}
	operation := &openapi31.Operation{
		Description: text(`quote " backslash \ tag <b> & U+2028 ` + "\u2028 tab \t bell \a é — \xff end"),
		ID:          text("getThing"),
		Deprecated:  &yes,
		Parameters: []openapi31.ParameterOrReference{
			{Parameter: &openapi31.Parameter{Name: "id", In: openapi31.ParameterInPath, Schema: map[string]any{"type": "string"}, Example: &example}},
			{Reference: &openapi31.Reference{Ref: "#/components/parameters/x"}},
			{Reference: &openapi31.Reference{Ref: "#/a"}, Parameter: &openapi31.Parameter{Name: "both", In: openapi31.ParameterInQuery}},
			{},
		},
		Responses: &openapi31.Responses{
			Default: &openapi31.ResponseOrReference{Response: &openapi31.Response{Description: "refusal"}},
			MapOfResponseOrReferenceValues: map[string]openapi31.ResponseOrReference{
				"200": {Response: &openapi31.Response{
					Description: "ok",
					Headers: map[string]openapi31.HeaderOrReference{
						"ETag":  {Header: &openapi31.Header{Description: text("tag"), Schema: map[string]any{"type": "string"}}},
						"Other": {Reference: &openapi31.Reference{Ref: "#/components/headers/other"}},
						"Bare":  {Header: &openapi31.Header{}},
					},
					Content: map[string]openapi31.MediaType{
						"application/json": {Schema: map[string]any{
							"type":       "object",
							"properties": map[string]any{"é": map[string]any{}, "b": map[string]any{"type": "integer"}},
							"enum":       []any{float64(0), math.Copysign(0, -1), 1e-7, 1e21, 123456789.25, int64(-3), uint32(7), nil},
							"bytes":      []byte("raw"),
							"named":      openAPINamedString("n"),
							"struct":     struct{ A int }{1},
							"in":         openapi31.ParameterInHeader,
							"empty":      map[string]any{},
							"nil":        map[string]any(nil),
							"list":       []string{},
							"nilList":    []string(nil),
							"float32":    float32(0.1),
						}},
						"text/plain": {},
					},
				}},
				"304": {Reference: &openapi31.Reference{Ref: "#/components/responses/notModified", Summary: text("s")}},
			},
			MapOfAnything: map[string]any{"x-b": "b"},
		},
		MapOfAnything: map[string]any{"x-auth": "token", "x-list": []any{}, "x-int": 3, "x-é": 4, "x-\uffee": 5, "x-\u2028\u2029": "a\u2028b\u2029c"},
	}
	no := false
	spec := &openapi31.Spec{Openapi: "3.1.0"}
	spec.Info.WithTitle("t").WithVersion("1").WithMapOfAnythingItem("x-info", "info")
	spec.PathsEns().WithMapOfPathItemValuesItem("/things/{id}", openapi31.PathItem{Get: operation})
	spec.PathsEns().WithMapOfPathItemValuesItem("/empty", openapi31.PathItem{})
	spec.PathsEns().WithMapOfPathItemValuesItem("/zero", openapi31.PathItem{Summary: text(""), Post: &openapi31.Operation{
		Deprecated: &no, ID: text(""), Description: text("\u2029"), MapOfAnything: map[string]any{"x-\u2029": map[string]any{"\u2028": "\u2029"}},
	}})
	spec.PathsEns().WithMapOfPathItemValuesItem("/é", openapi31.PathItem{})
	spec.ComponentsEns().WithSchemasItem("Thing", map[string]any{"type": "object"})
	spec.WithMapOfAnythingItem("x-components", map[string]any{"schemas": map[string]map[string]any{"A": {"$ref": "#/b"}}})
	spec.WithMapOfAnythingItem("x-types", openAPIPairs64{})
	for name, value := range map[string]*openapi31.Spec{"modelled": spec, "bare": {Openapi: "3.1.0"}, "empty paths": {Openapi: "3.1.0", Paths: &openapi31.Paths{}}} {
		encoded, err := encodeOpenAPISpecByEncoder(value)
		if err != nil {
			t.Fatal(err)
		}
		written, wrote := writeOpenAPISpec(value)
		if !wrote {
			t.Errorf("%s: openAPIWriter handed the document to json.Encoder", name)
		}
		requireOpenAPIBytes(t, name+": openAPIWriter", written, "json.Encoder", encoded)
	}

	withExtension := func(value any) func() *openapi31.Spec {
		return func() *openapi31.Spec {
			handed := &openapi31.Spec{Openapi: "3.1.0"}
			handed.WithMapOfAnythingItem("x-handed", value)
			return handed
		}
	}
	handedOver := map[string]func() *openapi31.Spec{
		"value marshaler":   withExtension(openAPIValueMarshaler{Name: "v"}),
		"pointer marshaler": withExtension(&openAPIPointerMarshaler{Name: "ptr"}),
		"marshaler slice":   withExtension([]openAPIPointerMarshaler{{Name: "slice"}}),
		"marshaler map":     withExtension(map[string]openAPIPointerMarshaler{"k": {Name: "map"}}),
		"counting": func() *openapi31.Spec {
			calls := 0
			return withExtension(map[string]any{"a": "first", "count": openAPICountingMarshaler{calls: &calls}})()
		},
		"zero once": func() *openapi31.Spec {
			calls := 0
			return withExtension(openAPIOmitsZero{Value: openAPIZeroOnce{calls: &calls}})()
		},
		"appender":         withExtension(openAPIAppender(1)),
		"number":           withExtension(json.Number("9007199254740993")),
		"bad number":       withExtension(json.Number("bad")),
		"recursive type":   withExtension(openAPINested{{{}}, {}}),
		"cycle":            withExtension(openAPICycle()),
		"deep":             withExtension(openAPINest(10_001)),
		"not a number":     withExtension(math.NaN()),
		"infinite":         withExtension(math.Inf(1)),
		"unknown location": withExtension(openapi31.ParameterIn("nowhere")),
		"server": func() *openapi31.Spec {
			handed := &openapi31.Spec{Openapi: "3.1.0"}
			handed.Servers = []openapi31.Server{{URL: "https://dispatch.example"}}
			return handed
		},
		"non-BMP key": withExtension(map[string]any{"\U0001F600": 1, "\uFFFF": 2}),
		"accented path": func() *openapi31.Spec {
			handed := &openapi31.Spec{Openapi: "3.1.0"}
			handed.PathsEns().WithMapOfPathItemValuesItem("/\U0001F600", openapi31.PathItem{})
			return handed
		},
		"invalid key": func() *openapi31.Spec {
			handed := &openapi31.Spec{Openapi: "3.1.0"}
			handed.PathsEns().WithMapOfPathItemValuesItem("/p", openapi31.PathItem{Post: &openapi31.Operation{
				MapOfAnything: map[string]any{"x-\xff": 1, "x-a": 2},
			}})
			return handed
		},
	}
	for name, build := range handedOver {
		if _, wrote := writeOpenAPISpec(build()); wrote {
			t.Errorf("%s: openAPIWriter wrote a document it does not model", name)
		}
		encoded, encodeErr := encodeOpenAPISpecByEncoder(build())
		written, err := encodeOpenAPISpec(apiV2, build())
		if encodeErr == nil {
			if err != nil {
				t.Errorf("%s: encodeOpenAPISpec refused what json.Encoder writes: %v", name, err)
			}
			requireOpenAPIBytes(t, name+": encodeOpenAPISpec", written, "json.Encoder", encoded)
			continue
		}
		if err == nil || err.Error() != "write the /api/v2 document: "+encodeErr.Error() ||
			!sameOpenAPIError(errors.Unwrap(err), encodeErr) {
			t.Errorf("%s: encodeOpenAPISpec answered %v, want json.Encoder's refusal %v", name, err, encodeErr)
		}
	}
	for _, name := range []string{"cycle", "not a number", "infinite", "unknown location"} {
		if _, err := encodeOpenAPISpecByEncoder(handedOver[name]()); err == nil {
			t.Errorf("%s: json.Encoder wrote it, and this test takes it for a value json.Encoder refuses", name)
		}
	}
}

// openAPISimpleMap builds the map SchemaOrBool.ToSimpleMap makes by a JSON round trip, member
// for member and Go type for Go type, for schemas that hold what the reflector does not write
// today: every member, both arms of each union, and values of Go types of their own. A schema it
// does not model (a value with a method json.Marshal calls, a pointer, a struct, a number or a
// string JSON does not hold, a union the encoder refuses, a cycle or a nest deeper than
// openAPIMaxDepth) takes the round trip whole, so a marshaler runs as often as the round trip runs it.
func TestOpenAPISimpleMapIsTheRoundTrip(t *testing.T) {
	t.Parallel()
	text, number, count, yes := "t", 1.5, int64(9), true
	var nothing any
	var typed any = openAPINamedString("typed")
	objectType := jsonschema.Object.Type()
	empty, object := jsonschema.Schema{}, (&jsonschema.Schema{}).WithType(objectType)
	no := false
	built := map[string]jsonschema.Schema{
		"empty": {},
		"scalars": {
			ID: &text, Schema: &text, Ref: &text, Comment: &text, Title: &text, Description: &text,
			ReadOnly: &yes, WriteOnly: &yes, Deprecated: &yes, MultipleOf: &number, Maximum: &number,
			ExclusiveMaximum: &number, Minimum: &number, ExclusiveMinimum: &number, MaxLength: &count,
			MinLength: 2, Pattern: &text, MaxItems: &count, MinItems: 3, UniqueItems: &yes,
			MaxProperties: &count, MinProperties: 4, Format: &text, ContentMediaType: &text, ContentEncoding: &text,
			Required: []string{"a", "b"},
		},
		"values": {
			Default: &nothing, Const: &typed, Examples: []any{1.0, "x", nil, map[string]any{"k": []any{}}},
			Enum: []any{"a", openAPINamedString("b"), nil, []any(nil), map[string]any(nil), int64(5)},
		},
		"converted values": {Examples: []any{
			[]string{"a"}, []string(nil), map[string]int{"k": 1}, map[string]int(nil), uint8(3), int32(-2), uint64(1 << 60), true,
			openAPINamedInt(4),
		}},
		"nested": {
			Properties:           map[string]jsonschema.SchemaOrBool{"a": object.ToSchemaOrBool(), "b": {TypeBoolean: &no}},
			AdditionalProperties: &jsonschema.SchemaOrBool{TypeBoolean: &no},
			AllOf:                []jsonschema.SchemaOrBool{object.ToSchemaOrBool()},
			AnyOf:                []jsonschema.SchemaOrBool{{TypeBoolean: &yes}},
			OneOf:                []jsonschema.SchemaOrBool{empty.ToSchemaOrBool()},
			Not:                  &jsonschema.SchemaOrBool{TypeObject: object},
			If:                   &jsonschema.SchemaOrBool{TypeBoolean: &yes},
			PatternProperties:    map[string]jsonschema.SchemaOrBool{"^x": object.ToSchemaOrBool()},
			Definitions:          map[string]jsonschema.SchemaOrBool{"d": object.ToSchemaOrBool()},
		},
		"items one":        {Items: (&jsonschema.Items{}).WithSchemaOrBool(object.ToSchemaOrBool())},
		"items empty":      {Items: (&jsonschema.Items{}).WithSchemaOrBool(empty.ToSchemaOrBool())},
		"items bool":       {Items: (&jsonschema.Items{}).WithSchemaOrBool(jsonschema.SchemaOrBool{TypeBoolean: &yes})},
		"items list":       {Items: (&jsonschema.Items{}).WithSchemaArray(object.ToSchemaOrBool(), jsonschema.SchemaOrBool{TypeBoolean: &no})},
		"items none":       {Items: &jsonschema.Items{}},
		"type list":        {Type: (&jsonschema.Type{}).WithSliceOfSimpleTypeValues(jsonschema.String, jsonschema.Null)},
		"type none":        {Type: &jsonschema.Type{}},
		"extra":            {Title: &text, ExtraProperties: map[string]any{"x-a": typed, "x-b": map[string]any{"c": 1.0}}},
		"extra known":      {ExtraProperties: map[string]any{"title": "only"}},
		"negative zero":    {Minimum: func() *float64 { f := math.Copysign(0, -1); return &f }()},
		"type and default": {Type: &objectType, Default: &typed},
	}
	roundTripped := map[string]jsonschema.Schema{
		"items both":    {Items: (&jsonschema.Items{}).WithSchemaOrBool(object.ToSchemaOrBool()).WithSchemaArray(object.ToSchemaOrBool())},
		"type unknown":  {Type: (&jsonschema.Type{}).WithSimpleTypes(jsonschema.SimpleType("date"))},
		"extra clash":   {Title: &text, ExtraProperties: map[string]any{"title": "other"}},
		"dependencies":  {Dependencies: map[string]jsonschema.DependenciesAdditionalProperties{"a": {StringArray: []string{"b"}}}},
		"not utf-8":     {Description: func() *string { s := "\xff"; return &s }()},
		"infinite":      {Maximum: func() *float64 { f := math.Inf(1); return &f }()},
		"missing typed": {Not: &jsonschema.SchemaOrBool{}},
		"float32":       {Examples: []any{float32(0.1)}},
		"bytes":         {Examples: []any{[]byte("raw")}},
		"pointer":       {Examples: []any{&text}},
		"struct":        {Examples: []any{struct{ A int }{1}}},
		"marshaler":     {Examples: []any{openAPIValueMarshaler{Name: "v"}}},
		"named key":     {Examples: []any{map[openAPINamedString]any{"k": 1.0}}},
		"number":        {Examples: []any{json.Number("9007199254740993")}},
		"bad number":    {Examples: []any{json.Number("bad")}},
		"appender":      {Examples: []any{openAPIAppender(3)}},
		"cycle":         {Examples: []any{openAPICycle()}},
		"deep value":    {Examples: []any{openAPINest(10_001)}},
	}
	for name, schema := range built {
		if !requireOpenAPISimpleMap(t, name, schema) {
			t.Errorf("%s: openAPISimpleMap took the round trip for a schema it models", name)
		}
	}
	for name, schema := range roundTripped {
		if requireOpenAPISimpleMap(t, name, schema) {
			t.Errorf("%s: openAPISimpleMap built a schema it does not model", name)
		}
	}
	for _, name := range []string{"cycle", "deep value"} {
		schema := roundTripped[name]
		if _, err := schema.ToSchemaOrBool().ToSimpleMap(); err == nil {
			t.Errorf("%s: the round trip took it, and this test takes it for one the round trip refuses", name)
		}
	}

	got, gotErr := openAPISimpleMap(nil)
	want, wantErr := (*jsonschema.Schema)(nil).ToSchemaOrBool().ToSimpleMap()
	if !sameOpenAPIError(gotErr, wantErr) || !reflect.DeepEqual(got, want) {
		t.Errorf("no schema: openAPISimpleMap gave %#v (%v), the round trip %#v (%v)", got, gotErr, want, wantErr)
	}

	refusing := func() (jsonschema.Schema, *int) {
		calls := 0
		return jsonschema.Schema{Examples: []any{openAPIRefusingFirstMarshaler{calls: &calls}}}, &calls
	}
	schema, calls := refusing()
	_, gotErr = openAPISimpleMap(&schema)
	schema, wantCalls := refusing()
	_, wantErr = schema.ToSchemaOrBool().ToSimpleMap()
	if wantErr == nil || !sameOpenAPIError(gotErr, wantErr) || *calls != *wantCalls {
		t.Errorf("a marshaler refusing its first call: openAPISimpleMap answered %v after %d calls, "+
			"the round trip %v after %d", gotErr, *calls, wantErr, *wantCalls)
	}
}

type openAPIUnionFake struct {
	Name          string         `json:"name,omitempty"`
	MapOfAnything map[string]any `json:"-"`
}

func (openAPIUnionFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

type openAPIPlainFake struct {
	Name string `json:"name"`
}

type openAPIPointerMarshalFake struct {
	Name          string         `json:"name"`
	MapOfAnything map[string]any `json:"-"`
}

func (*openAPIPointerMarshalFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

type openAPIPlainPointerMarshalFake struct {
	Name string `json:"name"`
}

func (*openAPIPlainPointerMarshalFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

type openAPIEmbeddedFake struct {
	openAPIUnionFake
	MapOfAnything map[string]any `json:"-"`
}

type openAPIExtraExcludedFake struct {
	Name          string         `json:"name"`
	Other         string         `json:"-"`
	MapOfAnything map[string]any `json:"-"`
}

func (openAPIExtraExcludedFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

type openAPIOmitZeroFake struct {
	Name          string         `json:"name,omitzero"`
	MapOfAnything map[string]any `json:"-"`
}

func (openAPIOmitZeroFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

type openAPIStringOptionFake struct {
	Count         int            `json:"count,string"`
	MapOfAnything map[string]any `json:"-"`
}

func (openAPIStringOptionFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

type openAPIBadTagFake struct {
	Name          string         `json:"a\\b"`
	MapOfAnything map[string]any `json:"-"`
}

func (openAPIBadTagFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

type openAPIIsZeroFake struct {
	Name          string         `json:"name"`
	MapOfAnything map[string]any `json:"-"`
}

func (openAPIIsZeroFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

func (openAPIIsZeroFake) IsZero() bool { return false }

type openAPIMarshalTextFake struct {
	Name          string         `json:"name"`
	MapOfAnything map[string]any `json:"-"`
}

func (openAPIMarshalTextFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

func (openAPIMarshalTextFake) MarshalText() ([]byte, error) { return nil, nil }

type openAPIAppendTextFake struct {
	Name          string         `json:"name"`
	MapOfAnything map[string]any `json:"-"`
}

func (openAPIAppendTextFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

func (openAPIAppendTextFake) AppendText(text []byte) ([]byte, error) { return text, nil }

type openAPIMarshalToFake struct {
	Name          string         `json:"name"`
	MapOfAnything map[string]any `json:"-"`
}

func (openAPIMarshalToFake) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

func (openAPIMarshalToFake) MarshalJSONTo() error { return nil }

// openAPIWriter follows an openapi-go type only when the type is the shape its table names: a
// MarshalJSON on the value exactly when the type unites parts of its own (a MarshalJSON on the
// pointer alone is not called for a map value, so json.Encoder writes the struct's own fields),
// no other method encoding/json calls, no embedded field, no json:"-" field beyond its parts, and
// tags with no option but omitempty. Each openapi-go type of the table is that shape.
func TestOpenAPIUnionOfFollowsOnlyTheShapeItsTableNames(t *testing.T) {
	t.Parallel()
	for t2, parts := range openAPIParts {
		if !openAPIUnionOf(t2, parts).modeled {
			t.Errorf("%s: openAPIUnionOf refuses an openapi-go type of the table", t2)
		}
	}
	union, plain := []string{"", "MapOfAnything"}, []string{""}
	for _, test := range []struct {
		name    string
		of      reflect.Type
		parts   []string
		modeled bool
	}{
		{"union", reflect.TypeFor[openAPIUnionFake](), union, true},
		{"plain", reflect.TypeFor[openAPIPlainFake](), plain, true},
		{"union without its MarshalJSON", reflect.TypeFor[openAPIPlainFake](), union, false},
		{"plain with a MarshalJSON", reflect.TypeFor[openAPIUnionFake](), plain, false},
		{"MarshalJSON on the pointer", reflect.TypeFor[openAPIPointerMarshalFake](), union, false},
		{"plain with MarshalJSON on the pointer", reflect.TypeFor[openAPIPlainPointerMarshalFake](), plain, false},
		{"embedded field", reflect.TypeFor[openAPIEmbeddedFake](), union, false},
		{"extra json:\"-\" field", reflect.TypeFor[openAPIExtraExcludedFake](), union, false},
		{"omitzero", reflect.TypeFor[openAPIOmitZeroFake](), union, false},
		{"string option", reflect.TypeFor[openAPIStringOptionFake](), union, false},
		{"bad tag", reflect.TypeFor[openAPIBadTagFake](), union, false},
		{"IsZero", reflect.TypeFor[openAPIIsZeroFake](), union, false},
		{"MarshalText", reflect.TypeFor[openAPIMarshalTextFake](), union, false},
		{"AppendText", reflect.TypeFor[openAPIAppendTextFake](), union, false},
		{"MarshalJSONTo", reflect.TypeFor[openAPIMarshalToFake](), union, false},
	} {
		if got := openAPIUnionOf(test.of, test.parts).modeled; got != test.modeled {
			t.Errorf("%s: openAPIUnionOf(%s, %q) modeled %v, want %v", test.name, test.of, test.parts, got, test.modeled)
		}
	}
}

func openAPINestedArray(levels int) any {
	nested := reflect.TypeFor[int]()
	for range levels {
		nested = reflect.ArrayOf(1, nested)
	}
	return reflect.New(nested).Elem().Interface()
}

// Each render checks the types it hands to json.Marshal afresh: a render that found a type fit
// leaves no answer behind, so a later render still hands a value nested deeper than
// openAPIMaxDepth, though it holds that type, whole to json.Encoder.
func TestOpenAPIWriterChecksTypesAgainInEachRender(t *testing.T) {
	t.Parallel()
	shallow := &openapi31.Spec{Openapi: "3.1.0"}
	shallow.WithMapOfAnythingItem("x-shallow", openAPINestedArray(openAPIMaxDepth/2))
	if _, wrote := writeOpenAPISpec(shallow); !wrote {
		t.Fatalf("openAPIWriter handed a value nested %d deep to json.Encoder", openAPIMaxDepth/2)
	}
	deep := &openapi31.Spec{Openapi: "3.1.0"}
	deep.WithMapOfAnythingItem("x-deep", openAPINestedArray(openAPIMaxDepth+openAPIMaxDepth/4))
	if _, wrote := writeOpenAPISpec(deep); wrote {
		t.Errorf("openAPIWriter wrote a value nested %d deep itself after a render that checked its inner types",
			openAPIMaxDepth+openAPIMaxDepth/4)
	}
}

// A render keeps nothing of the spec it read. An edit to a spec that openAPIWriter has already
// written shows whole in the next render of that same spec, and the bytes of the earlier render
// stay as the caller got them.
func TestOpenAPIWriterReadsTheSpecAgainAfterAnEdit(t *testing.T) {
	t.Parallel()
	text := func(value string) *string { return &value }
	spec := &openapi31.Spec{Openapi: "3.1.0"}
	spec.Info.WithTitle("first").WithVersion("1")
	spec.PathsEns().WithMapOfPathItemValuesItem("/things/{id}", openapi31.PathItem{
		Get: &openapi31.Operation{ID: text("getThing"), Responses: &openapi31.Responses{
			MapOfResponseOrReferenceValues: map[string]openapi31.ResponseOrReference{
				"200": {Response: &openapi31.Response{Description: "ok"}},
			},
		}},
	})
	spec.ComponentsEns().WithSchemasItem("Thing", map[string]any{
		"type":       "object",
		"properties": map[string]any{"a": map[string]any{"type": "string"}},
	})
	first := openAPIWrittenAsTheEncoderWrites(t, "the first render", spec)
	kept := slices.Clone(first)

	spec.Info.WithTitle("second")
	spec.Components.Schemas["Thing"]["properties"].(map[string]any)["a"] = map[string]any{"type": "integer"}
	second := openAPIWrittenAsTheEncoderWrites(t, "the render after the edit", spec)

	if slices.Equal(second, kept) {
		t.Error("the render after the edit gave the bytes of the render before it")
	}
	if !slices.Equal(first, kept) {
		t.Error("the render after the edit changed the bytes the render before it gave")
	}
}

func openAPIWrittenAsTheEncoderWrites(t *testing.T, name string, spec *openapi31.Spec) []byte {
	t.Helper()
	written, wrote := writeOpenAPISpec(spec)
	if !wrote {
		t.Fatalf("%s: openAPIWriter handed the spec to json.Encoder", name)
	}
	want, err := encodeOpenAPISpecByEncoder(spec)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if at := openAPIFirstDifference(written, want); at >= 0 {
		t.Fatalf("%s: openAPIWriter differs from json.Encoder at byte %d: %q, want %q",
			name, at, openAPIAround(written, at), openAPIAround(want, at))
	}
	return written
}

// The depth limit that hands a document to json.Encoder answers each type once in a render: a value
// whose type a shallower place of the same render already found fit carries the types under it past
// the limit, so which of the two writes the bytes follows the order of the document. The bytes are
// json.Encoder's on both sides of that line, and that is what encodeOpenAPISpec promises.
func TestOpenAPIWriterDepthLimitAnswersEachTypeOncePerRender(t *testing.T) {
	t.Parallel()
	deep := openAPIMaxDepth + openAPIMaxDepth/4
	for _, test := range []struct {
		name  string
		items map[string]any
		wrote bool
	}{
		{"a value deeper than the limit, alone", map[string]any{"x-b": openAPINestedArray(deep)}, false},
		{"the same value after a shallower one of its types", map[string]any{
			"x-a": openAPINestedArray(openAPIMaxDepth / 2),
			"x-b": openAPINestedArray(deep),
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			spec := &openapi31.Spec{Openapi: "3.1.0"}
			for key, value := range test.items {
				spec.WithMapOfAnythingItem(key, value)
			}
			if _, wrote := writeOpenAPISpec(spec); wrote != test.wrote {
				t.Errorf("openAPIWriter wrote the spec itself: %v, want %v", wrote, test.wrote)
			}
			want, err := encodeOpenAPISpecByEncoder(spec)
			if err != nil {
				t.Fatal(err)
			}
			written, err := encodeOpenAPISpec(apiV2, spec)
			if err != nil {
				t.Fatal(err)
			}
			if at := openAPIFirstDifference(written, want); at >= 0 {
				t.Errorf("encodeOpenAPISpec differs from json.Encoder at byte %d: %q, want %q",
					at, openAPIAround(written, at), openAPIAround(want, at))
			}
		})
	}
}
