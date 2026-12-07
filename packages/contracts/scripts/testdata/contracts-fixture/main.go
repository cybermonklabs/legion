// The emitter of the fixture contract, the contracts-fixture entry of the fixture register
// (packages/contracts/scripts/testdata/register): it reflects the Go types of shapes.go with the
// swaggest openapi-go the Dispatch server's emitter uses, and writes the OpenAPI document to --out,
// as `envoy-dispatch openapi --out` does. Its document holds what the command's tests read: an open
// answer (Thing), a closed answer (Receipt), a component a request and an answer share (Label), an
// open set (ThingState), a bounded integer (Thing.count), a no-content answer and a text/plain one.
// It also writes the entry's values output to --values: data of one of its schemas, a Thing, which
// the entry's reader module exports typed.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"

	"github.com/swaggest/openapi-go"
	"github.com/swaggest/openapi-go/openapi31"
)

// values is the data of the values output.
var values = Thing{ID: "first", Count: 1, State: "new", Label: Label{Key: "colour", Value: "green"}}

func main() {
	out := flag.String("out", "", "the file to write the document to")
	valuesOut := flag.String("values", "", "the file to write the values output to")
	flag.Parse()
	if *out == "" || *valuesOut == "" || flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: go run . --out <file> --values <file>")
		os.Exit(2)
	}
	rendered, err := document()
	if err != nil {
		fmt.Fprintf(os.Stderr, "contracts-fixture: %v\n", err)
		os.Exit(1)
	}
	data, err := indented(values)
	if err != nil {
		fmt.Fprintf(os.Stderr, "contracts-fixture: %v\n", err)
		os.Exit(1)
	}
	for file, text := range map[string][]byte{*out: rendered, *valuesOut: data} {
		if err := os.WriteFile(file, text, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "contracts-fixture: %v\n", err)
			os.Exit(1)
		}
	}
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

// document renders the fixture's OpenAPI 3.1 document, two spaces to the level and a newline at
// its end, as the Dispatch server's emitter writes its own.
func document() ([]byte, error) {
	reflector := openapi31.NewReflector()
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
