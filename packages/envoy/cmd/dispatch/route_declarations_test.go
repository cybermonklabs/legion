package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

type printedDeclaration struct {
	Method              string `json:"method"`
	Path                string `json:"path"`
	NoRequestKey        *bool  `json:"no_request_key"`
	CallerIntrospection *bool  `json:"caller_introspection"`
	AnswersAsOf         *bool  `json:"answers_as_of"`
}

func routeDeclarations(t *testing.T) []printedDeclaration {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"route-declarations"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch route-declarations: exit %d, stderr %q", code, stderr.String())
	}
	var printed struct {
		Routes []printedDeclaration `json:"routes"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
		t.Fatalf("read route declarations: %v", err)
	}
	for _, row := range printed.Routes {
		if row.NoRequestKey == nil || row.CallerIntrospection == nil || row.AnswersAsOf == nil {
			t.Fatalf("%s %s is printed without no_request_key, caller_introspection or answers_as_of", row.Method, row.Path)
		}
	}
	return printed.Routes
}

type v2IndexItem struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Kind   string `json:"kind"`
}

func v2RouteIndex(t *testing.T) []v2IndexItem {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"routes", "--version", "2"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch routes --version 2: exit %d, stderr %q", code, stderr.String())
	}
	var index struct {
		Items []v2IndexItem `json:"items"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &index); err != nil {
		t.Fatalf("read the /api/v2 route index: %v", err)
	}
	if len(index.Items) == 0 {
		t.Fatal("envoy-dispatch routes --version 2 lists no route")
	}
	return index.Items
}

func TestRouteDeclarationsListsTheRoutesOfGETAPIV2InItsOrder(t *testing.T) {
	t.Parallel()
	items := v2RouteIndex(t)
	want := make([]string, len(items))
	for i, item := range items {
		want[i] = item.Method + " " + item.Path
	}
	declarations := routeDeclarations(t)
	got := make([]string, len(declarations))
	for i, row := range declarations {
		got[i] = row.Method + " " + row.Path
	}
	if !slices.Equal(got, want) {
		t.Fatalf("route-declarations lists %q, want the routes of GET /api/v2 in its order, %q", got, want)
	}
}

func TestRouteDeclarationsRefusesAnArgument(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := runSubcommand(t.Context(), []string{"route-declarations", "extra"}, envGetter(nil), &stdout, &stderr)
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), `"extra"`) {
		t.Errorf("envoy-dispatch route-declarations extra: exit %d, stdout %q, stderr %q; want exit 2 naming the argument", code, stdout.String(), stderr.String())
	}
}
