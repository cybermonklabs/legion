package api

import (
	"bytes"
	"encoding/json"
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

// encodeOpenAPISpecByEncoder is how the documents were written before openAPIWriter, kept as the
// writer's reference: a json.Encoder with a two-space indent and no HTML escaping.
func encodeOpenAPISpecByEncoder(spec any) ([]byte, error) {
	var rendered bytes.Buffer
	encoder := json.NewEncoder(&rendered)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(spec)
	return rendered.Bytes(), err
}

// The documents are the committed entries under packages/contracts/schemas, byte for byte, and
// each document the emitter builds (both versions with their test hooks, and /api/v2 as a server
// without test hooks mounts and serves it) is written as json.Encoder wrote it before the emitter
// wrote it in one pass. The committed entries are the render of the tree they are committed with:
// a change to a route or a shape regenerates them with `go run ./cmd/dispatch openapi` in
// packages/envoy, and openapifiles.Read assembles them into the document compared here.
func TestOpenAPIDocumentIsTheCommittedBytes(t *testing.T) {
	t.Parallel()
	documents, err := openAPIDocuments()
	if err != nil {
		t.Fatal(err)
	}
	unhooked := servedAt(apiV2, register(http.NewServeMux(), t.Context(), Deps{}).routes())
	emitter, plain, err := openAPIDocumentFor(apiV2, unhooked)
	if err != nil || len(emitter.failures) > 0 {
		t.Fatalf("emit the /api/v2 document of a server without test hooks: %v %v", err, emitter.failures)
	}
	for _, document := range []struct {
		name      string
		version   apiVersion
		spec      *openapi31.Spec
		committed bool
	}{
		{"v1", apiV1, documents[apiV1].spec, true},
		{"v2", apiV2, documents[apiV2].spec, true},
		{"v2-without-test-hooks", apiV2, plain, false},
	} {
		t.Run(document.name, func(t *testing.T) {
			written, err := encodeOpenAPISpec(document.version, document.spec)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := encodeOpenAPISpecByEncoder(document.spec)
			if err != nil {
				t.Fatal(err)
			}
			if at := openAPIFirstDifference(written, encoded); at >= 0 {
				t.Errorf("the writer and json.Encoder differ first at byte %d: %q, want %q",
					at, openAPIAround(written, at), openAPIAround(encoded, at))
			}
			if !document.committed {
				return
			}
			committed := committedOpenAPIOf(t, document.version)
			if at := openAPIFirstDifference(written, committed); at >= 0 {
				t.Errorf("the render and the committed document differ first at byte %d: %q, want %q "+
					"(regenerate the committed entries with `go run ./cmd/dispatch openapi` in packages/envoy)",
					at, openAPIAround(written, at), openAPIAround(committed, at))
			}
		})
	}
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

type openAPINamedString string

// The writer writes what json.Encoder writes for the values a document can hold beyond the ones
// the emitter puts there today: values it hands to json.Marshal (named types, methods on a
// pointer or a value, bytes, a key or a number it does not write itself) and strings encoding/json
// escapes.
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
			{Parameter: &openapi31.Parameter{Name: "accented", In: openapi31.ParameterInQuery, MapOfAnything: map[string]any{"x-é": 1}}},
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
						"ETag": {Header: &openapi31.Header{Description: text("tag"), Schema: map[string]any{"type": "string"}}},
					},
					Content: map[string]openapi31.MediaType{
						"application/json": {Schema: map[string]any{
							"type":       "object",
							"properties": map[string]any{"é": map[string]any{}, "b": map[string]any{"type": "integer"}},
							"enum":       []any{float64(0), math.Copysign(0, -1), 1e-7, 1e21, 123456789.25, int64(-3), uint32(7), nil},
							"bytes":      []byte("raw"),
							"named":      openAPINamedString("n"),
							"pointer":    []openAPIPointerMarshaler{{Name: "slice"}},
							"inPointer":  &openAPIPointerMarshaler{Name: "ptr"},
							"inMap":      map[string]openAPIPointerMarshaler{"k": {Name: "map"}},
							"value":      openAPIValueMarshaler{Name: "v"},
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
		MapOfAnything: map[string]any{"x-auth": "token", "x-list": []any{}, "x-int": 3},
	}
	spec := &openapi31.Spec{Openapi: "3.1.0"}
	spec.Info.WithTitle("t").WithVersion("1").WithMapOfAnythingItem("x-info", openAPIValueMarshaler{Name: "info"})
	spec.PathsEns().WithMapOfPathItemValuesItem("/things/{id}", openapi31.PathItem{Get: operation, Post: &openapi31.Operation{
		MapOfAnything: map[string]any{"x-é": 1},
	}})
	spec.PathsEns().WithMapOfPathItemValuesItem("/empty", openapi31.PathItem{})
	accented := &openapi31.Spec{Openapi: "3.1.0"}
	accented.PathsEns().WithMapOfPathItemValuesItem("/é", openapi31.PathItem{})
	spec.ComponentsEns().WithSchemasItem("Thing", map[string]any{"type": "object"})
	spec.WithMapOfAnythingItem("x-components", map[string]any{"schemas": map[string]map[string]any{"A": {"$ref": "#/b"}}})
	for _, value := range []*openapi31.Spec{spec, accented, {Openapi: "3.1.0"}} {
		written, err := writeOpenAPISpec(value)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := encodeOpenAPISpecByEncoder(value)
		if err != nil {
			t.Fatal(err)
		}
		if at := openAPIFirstDifference(written, encoded); at >= 0 {
			t.Errorf("the writer and json.Encoder differ first at byte %d: %q, want %q",
				at, openAPIAround(written, at), openAPIAround(encoded, at))
		}
	}
	for _, refused := range []any{math.NaN(), math.Inf(1), openapi31.ParameterIn("nowhere")} {
		broken := &openapi31.Spec{Openapi: "3.1.0"}
		broken.WithMapOfAnythingItem("x-refused", refused)
		if _, err := encodeOpenAPISpecByEncoder(broken); err == nil {
			t.Fatalf("json.Encoder wrote %#v, which this test takes for a value it refuses", refused)
		}
		if _, err := writeOpenAPISpec(broken); err == nil {
			t.Errorf("the writer wrote %#v, which json.Encoder refuses", refused)
		}
	}
}

// openAPISimpleMap builds the map SchemaOrBool.ToSimpleMap makes by a JSON round trip, member
// for member and Go type for Go type: for the schemas of every type a /api/v2 server without
// test hooks reflects, and for schemas that hold what the reflector does not write today.
func TestOpenAPISimpleMapIsTheRoundTrip(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, name string, schema jsonschema.Schema) {
		t.Helper()
		got, gotErr := openAPISimpleMap(&schema)
		want, wantErr := schema.ToSchemaOrBool().ToSimpleMap()
		if (gotErr != nil) != (wantErr != nil) || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: openAPISimpleMap gave %#v (%v), the round trip %#v (%v)", name, got, gotErr, want, wantErr)
		}
	}
	t.Run("reflected", func(t *testing.T) {
		routes := servedAt(apiV2, register(http.NewServeMux(), t.Context(), Deps{}).routes())
		rendered, _, err := openAPIDocumentFor(apiV2, routes)
		if err != nil {
			t.Fatal(err)
		}
		emitter, _ := newOpenAPIEmitter(apiV2, routes)
		if err := emitter.resolveRawFields(routes); err != nil {
			t.Fatal(err)
		}
		roots := slices.SortedFunc(maps.Keys(rendered.schemas), func(a, b reflect.Type) int {
			return strings.Compare(a.String(), b.String())
		})
		definitions := 0
		for _, root := range roots {
			value := reflect.New(root).Elem().Interface()
			if root.Kind() == reflect.Pointer {
				value = reflect.New(root.Elem()).Interface()
			}
			reflected, err := emitter.reflector.Reflect(value,
				jsonschema.RootRef,
				jsonschema.DefinitionsPrefix(openAPISchemaPrefix),
				jsonschema.CollectDefinitions(func(name string, schema jsonschema.Schema) {
					definitions++
					check(t, name, schema)
					emitter.define(name, schema)
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			check(t, root.String(), reflected)
		}
		if definitions < 100 {
			t.Fatalf("the walk compared %d definitions of %d root types, want the hundreds a document declares", definitions, len(roots))
		}
	})
	t.Run("crafted", func(t *testing.T) {
		text, number, count, yes := "t", 1.5, int64(9), true
		var nothing any
		var typed any = openAPINamedString("typed")
		objectType := jsonschema.Object.Type()
		empty, object := jsonschema.Schema{}, (&jsonschema.Schema{}).WithType(objectType)
		no := false
		cases := map[string]jsonschema.Schema{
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
			"items both":       {Items: (&jsonschema.Items{}).WithSchemaOrBool(object.ToSchemaOrBool()).WithSchemaArray(object.ToSchemaOrBool())},
			"type list":        {Type: (&jsonschema.Type{}).WithSliceOfSimpleTypeValues(jsonschema.String, jsonschema.Null)},
			"type none":        {Type: &jsonschema.Type{}},
			"type unknown":     {Type: (&jsonschema.Type{}).WithSimpleTypes(jsonschema.SimpleType("date"))},
			"extra":            {Title: &text, ExtraProperties: map[string]any{"x-a": typed, "x-b": map[string]any{"c": 1.0}}},
			"extra clash":      {Title: &text, ExtraProperties: map[string]any{"title": "other"}},
			"extra known":      {ExtraProperties: map[string]any{"title": "only"}},
			"dependencies":     {Dependencies: map[string]jsonschema.DependenciesAdditionalProperties{"a": {StringArray: []string{"b"}}}},
			"not utf-8":        {Description: func() *string { s := "\xff"; return &s }()},
			"negative zero":    {Minimum: func() *float64 { f := math.Copysign(0, -1); return &f }()},
			"infinite":         {Maximum: func() *float64 { f := math.Inf(1); return &f }()},
			"missing typed":    {Not: &jsonschema.SchemaOrBool{}},
			"type and default": {Type: &objectType, Default: &typed},
		}
		for name, schema := range cases {
			check(t, name, schema)
		}
	})
}
