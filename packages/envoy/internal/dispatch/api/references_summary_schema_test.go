package api

import (
	"bytes"
	"maps"
	"strconv"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestReferencesPagesMatchExactlyOneOpenAPIAlternative(t *testing.T) {
	t.Parallel()
	read, err := jsonschema.UnmarshalJSON(bytes.NewReader(renderOpenAPI(t, apiV1)))
	if err != nil {
		t.Fatalf("decode the reflected /api/v1 document: %v", err)
	}
	document, isObject := read.(map[string]any)
	if !isObject {
		t.Fatal("the reflected /api/v1 document is no JSON object")
	}
	const location = "https://example.test/dispatch-openapi.json"
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatalf("load the reflected /api/v1 document: %v", err)
	}
	contract := &tourContract{location: location, document: document, compiler: compiler, compiled: map[string]*jsonschema.Schema{}}
	const pattern = "/api/v1/issues/{key}/references"
	answer := contract.schemaAt(t, "paths", pattern, "get", "responses", "200", "content", "application/json", "schema")
	alternatives, isUnion := openAPIAnswerSchema(t, document, pattern)["oneOf"].([]any)
	if !isUnion || len(alternatives) < 2 {
		t.Fatal("the references route declares no exclusive response alternatives")
	}
	branches := make([]*jsonschema.Schema, len(alternatives))
	for index := range alternatives {
		branches[index] = contract.schemaAt(t, "paths", pattern, "get", "responses", "200", "content", "application/json", "schema", "oneOf", strconv.Itoa(index))
	}
	check := func(t *testing.T, value any, wantMatches int) {
		t.Helper()
		var matches []int
		for index, branch := range branches {
			if branch.Validate(value) == nil {
				matches = append(matches, index)
			}
		}
		if len(matches) != wantMatches {
			t.Errorf("the response matches alternatives %v, want %d matching alternatives; response: %v", matches, wantMatches, value)
		}
		if err := answer.Validate(value); (err == nil) != (wantMatches == 1) {
			t.Errorf("validate the response against the route's 200 schema: %v; want accepted=%t; response: %v", err, wantMatches == 1, value)
		}
	}
	handler, key, _ := referenceSectionsForTest(t)
	for _, query := range []string{
		"direction=out",
		"direction=in",
		"direction=in&kind_class=mentions",
		"direction=out&kind_class=mentions&order=newest",
		"direction=out&order=newest",
	} {
		t.Run(query, func(t *testing.T) {
			response := summaryTestGet(t, handler, key, query, false)
			value, err := jsonschema.UnmarshalJSON(bytes.NewReader(response.Body.Bytes()))
			if err != nil {
				t.Fatalf("decode the actual page response: %v", err)
			}
			page, isObject := value.(map[string]any)
			if !isObject {
				t.Fatalf("the actual page response is no JSON object: %s", response.Body.Bytes())
			}
			if items, isArray := page["items"].([]any); !isArray || len(items) == 0 {
				t.Fatalf("the representative page has no rows: %s", response.Body.Bytes())
			}
			check(t, value, 1)
			t.Run("missing total", func(t *testing.T) {
				invalid := maps.Clone(page)
				delete(invalid, "total")
				check(t, invalid, 0)
			})
			for _, control := range []struct{ field, value string }{
				{"kind_class", "unknown"},
				{"order", "oldest"},
			} {
				t.Run("invalid "+control.field, func(t *testing.T) {
					invalid := maps.Clone(page)
					invalid[control.field] = control.value
					check(t, invalid, 0)
				})
			}
		})
	}
}
