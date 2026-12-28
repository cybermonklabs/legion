package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestAMovedOperationKeepsItsIDNamesAndExtensions states each /api/v2 row of the table as the module operation
// it will become, with the stamps the table gave it, and holds it to the operation the old emitter
// writes for the row: its ID, description, extensions, parameters, request body and answers, each
// schema under today's name. The binary's Huma error constructor is package app's, which its
// external tests link.
func TestAMovedOperationKeepsItsIDNamesAndExtensions(t *testing.T) {
	t.Parallel()
	hooks := openAPIHookRoutes(apiV2)
	var operations []StampedOperation
	names := map[string]bool{}
	for _, route := range openAPIRoutes(apiV2) {
		name := route.Method + " " + route.Pattern
		if !route.columns || hooks[name] {
			continue
		}
		body := route.Body
		body.WritesContent = route.WritesContent
		operations = append(operations, StampedOperation{ApproveStates: route.ApproveStates, Facts: routing.Operation[struct{}, struct{}]{
			Huma:   huma.Operation{Method: route.Method, Path: strings.TrimPrefix(route.Pattern, versionPrefix(apiV2)), Description: route.Description},
			Policy: route.policy(), Query: route.Query, Body: body, Answers: answerSetOf(route.Shape),
		}.Facts()})
		names[name] = true
	}
	if len(operations) == 0 {
		t.Fatal("the table holds no /api/v2 row")
	}
	sets, err := SchemaSets(2, operations)
	if err != nil {
		t.Fatal(err)
	}
	inputs := humadoc.Inputs{Names: SchemaNames(), Sets: sets}
	for _, operation := range operations {
		extensions, answers := operation.Document(2)
		inputs.Operations = append(inputs.Operations, humadoc.Operation{Facts: operation.Facts, Extensions: extensions, Responses: answers})
	}
	part, err := humadoc.Build(2, inputs)
	if err != nil {
		t.Fatal(err)
	}
	files, err := RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var today struct {
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(files[1].Bytes, &today); err != nil {
		t.Fatal(err)
	}
	for name := range names {
		method, path, _ := strings.Cut(name, " ")
		row := today.Paths[path][strings.ToLower(method)]
		var moved map[string]any
		if err := json.Unmarshal(part.Paths[path][strings.ToLower(method)], &moved); err != nil {
			t.Errorf("%s: the Huma part states %q: %v", name, part.Paths[path][strings.ToLower(method)], err)
			continue
		}
		for key := range row {
			if !reflect.DeepEqual(moved[key], row[key]) {
				got, _ := json.Marshal(moved[key])
				want, _ := json.Marshal(row[key])
				t.Errorf("%s states %s as %.600s, want %.600s", name, key, got, want)
			}
		}
		for key := range moved {
			if _, held := row[key]; !held {
				t.Errorf("%s states %s, which its row does not", name, key)
			}
		}
	}
}
