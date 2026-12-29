package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// movedFrom is the module operation that a row of the table becomes, with the stamps that the table
// gave it.
func movedFrom(route apiRoute) StampedOperation {
	body := route.Body
	body.WritesContent = route.WritesContent
	return StampedOperation{ApproveStates: route.ApproveStates, Facts: routing.Operation[struct{}, struct{}]{
		Huma:   huma.Operation{Method: route.Method, Path: strings.TrimPrefix(route.Pattern, versionPrefix(route.Version)), Description: route.Description},
		Policy: route.policy(), Query: route.Query, Body: body, Answers: answerSetOf(route.Shape),
	}.Facts()}
}

func humaPartOf(t *testing.T, version int, operations []StampedOperation) humadoc.Part {
	t.Helper()
	sets, err := SchemaSets(version, operations)
	if err != nil {
		t.Fatal(err)
	}
	inputs := humadoc.Inputs{Names: SchemaNames(), Sets: sets}
	for _, operation := range operations {
		extensions, answers := operation.Document(version)
		inputs.Operations = append(inputs.Operations, humadoc.Operation{Facts: operation.Facts, Extensions: extensions, Responses: answers})
	}
	part, err := humadoc.Build(version, inputs)
	if err != nil {
		t.Fatal(err)
	}
	return part
}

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
		operations = append(operations, movedFrom(route))
		names[name] = true
	}
	if len(operations) == 0 {
		t.Fatal("the table holds no /api/v2 row")
	}
	part := humaPartOf(t, 2, operations)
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

// TestAMovedEntryOfV1KeepsItsBytes states each /api/v1 route that a module takes, a row of both
// versions or a test hook, as the operation it becomes, and holds its entry to the bytes that the
// old emitter writes.
func TestAMovedEntryOfV1KeepsItsBytes(t *testing.T) {
	t.Parallel()
	hooks := openAPIHookRoutes(apiV1)
	var operations []StampedOperation
	names := map[string]bool{}
	for _, route := range openAPIRoutes(apiV1) {
		name := route.Method + " " + route.Pattern
		switch {
		case hooks[name]:
			operations = append(operations, movedFromHook(route))
		case route.columns:
			operations = append(operations, movedFrom(route))
		default:
			continue
		}
		names[name] = true
	}
	if len(operations) == len(hooks) || len(hooks) == 0 {
		t.Fatalf("the table holds %d test hooks and %d rows of both versions", len(hooks), len(operations)-len(hooks))
	}
	part := humaPartOf(t, 1, operations)
	files, err := RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var today struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(files[0].Bytes, &today); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		method, path, _ := strings.Cut(name, " ")
		moved := part.Paths[path][strings.ToLower(method)]
		var row bytes.Buffer
		if err := json.Compact(&row, today.Paths[path][strings.ToLower(method)]); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if differences := routing.OperationDiff(row.Bytes(), moved); len(differences) > 0 {
			t.Errorf("%s changes a value when it moves: %q", name, differences)
		} else if !bytes.Equal(row.Bytes(), moved) {
			t.Errorf("%s is written as\n%s\nwant the bytes\n%s", name, moved, row.Bytes())
		}
	}
}

// movedFromHook is movedFrom for a test hook, whose declaration states its query and its body in its
// shape.
func movedFromHook(route apiRoute) StampedOperation {
	shape := route.shape()
	route.Query, route.Body = shape.Params, routing.RequestBody{Optional: shape.OptionalRequest}
	switch {
	case shape.OpaqueRequest != "":
		route.Body.Kind, route.Body.Opaque = routing.BodyBytes, shape.OpaqueRequest
	case shape.Multipart:
		route.Body.Kind, route.Body.Type = routing.BodyUpload, shape.Request
	case shape.Request != nil:
		route.Body.Kind, route.Body.Type = routing.BodyJSON, shape.Request
	}
	moved := movedFrom(route)
	moved.Facts.Policy.TestHook = true
	return moved
}
