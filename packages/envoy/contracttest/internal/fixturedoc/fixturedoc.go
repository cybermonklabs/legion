// Package fixturedoc builds the fixture contract, the document of the contracts-fixture entry of
// the fixture register (packages/contracts/scripts/testdata/register). It reflects the Go types of
// shapes.go with the swaggest openapi-go the Dispatch server's emitter uses, and renders the
// OpenAPI document as `envoy-dispatch openapi --out` does. The document holds what the tests of
// the contracts command and of contracttest read: an open answer (Thing), a closed answer
// (Receipt), a component a request and an answer share (Label), an open set (ThingState), a
// bounded integer (Thing.count), a list that is never null (Thing.list), a list that may be null
// (Thing.nullable_list), a no-content answer and a text/plain one. Values is the entry's values
// output: data of one of its schemas, a Thing, which the entry's reader module exports typed.
//
// The registered emitter step runs cmd/emit, which writes both; contracttest's own tests call
// Document in their process, so they need no step to run first.
package fixturedoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"

	"github.com/swaggest/jsonschema-go"
	"github.com/swaggest/openapi-go"
	"github.com/swaggest/openapi-go/openapi31"
)

// values is the data of the values output. Its lists are empty, which the writer sends as [].
var values = Thing{
	ID: "first", Count: 1, State: "new", Label: Label{Key: "colour", Value: "green"},
	List: []string{}, NullableList: []string{},
}

// thingPath is the path of one thing, whose id the request names.
type thingPath struct {
	ID string `path:"id"`
}

// operation is one operation of the document: its method and path, its request and each answer.
type operation struct {
	method, path string
	request      any
	answers      []answer
}

type answer struct {
	status      int
	body        any
	contentType string
}

// Document renders the fixture's OpenAPI 3.1 document, two spaces to the level and a newline at
// its end, as the Dispatch server's emitter writes its own. A component is named after its Go
// type alone, as a type of a main package is, so the package's path is no part of the name.
func Document() ([]byte, error) {
	reflector := openapi31.NewReflector()
	reflector.DefaultOptions = append(reflector.DefaultOptions,
		jsonschema.InterceptDefName(func(t reflect.Type, _ string) string { return t.Name() }))
	reflector.Spec.Info.WithTitle("contracts fixture").WithVersion("1")
	operations := []operation{
		{method: http.MethodGet, path: "/things/{id}", request: new(thingPath),
			answers: []answer{{status: http.StatusOK, body: new(Thing)}}},
		{method: http.MethodPost, path: "/things", request: new(NewThing),
			answers: []answer{{status: http.StatusCreated, body: new(Receipt)}}},
		{method: http.MethodDelete, path: "/things/{id}", request: new(thingPath),
			answers: []answer{{status: http.StatusNoContent}}},
		{method: http.MethodGet, path: "/things/{id}/note", request: new(thingPath),
			answers: []answer{{status: http.StatusOK, body: "", contentType: "text/plain"}}},
	}
	for _, op := range operations {
		context, err := reflector.NewOperationContext(op.method, op.path)
		if err != nil {
			return nil, err
		}
		context.AddReqStructure(op.request)
		for _, a := range op.answers {
			options := []openapi.ContentOption{openapi.WithHTTPStatus(a.status)}
			if a.contentType != "" {
				options = append(options, openapi.WithContentType(a.contentType))
			}
			context.AddRespStructure(a.body, options...)
		}
		if err := reflector.AddOperation(context); err != nil {
			return nil, fmt.Errorf("%s %s: %w", op.method, op.path, err)
		}
	}
	return indented(reflector.Spec)
}

// Values renders the values output, a Thing, as Document renders the document.
func Values() ([]byte, error) {
	return indented(values)
}

// indented is value as JSON, two spaces to the level and a newline at its end.
func indented(value any) ([]byte, error) {
	var rendered bytes.Buffer
	encoder := json.NewEncoder(&rendered)
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return rendered.Bytes(), nil
}
