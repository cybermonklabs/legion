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

func TestRouteDeclarationsListsTheRoutesOfGETAPIV2InItsOrder(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runSubcommand(t.Context(), []string{"routes", "--version", "2"}, envGetter(nil), &stdout, &stderr); code != 0 {
		t.Fatalf("envoy-dispatch routes --version 2: exit %d, stderr %q", code, stderr.String())
	}
	var index struct {
		Items []struct {
			Method string `json:"method"`
			Path   string `json:"path"`
		} `json:"items"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &index); err != nil {
		t.Fatalf("read the /api/v2 route index: %v", err)
	}
	if len(index.Items) == 0 {
		t.Fatal("envoy-dispatch routes --version 2 lists no route")
	}
	want := make([]string, len(index.Items))
	for i, item := range index.Items {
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

func TestRouteDeclarationsMarksWhatEachRowDeclares(t *testing.T) {
	t.Parallel()
	type marks struct{ noRequestKey, callerIntrospection, answersAsOf bool }
	got := map[string]marks{}
	for _, row := range routeDeclarations(t) {
		got[row.Method+" "+row.Path] = marks{*row.NoRequestKey, *row.CallerIntrospection, *row.AnswersAsOf}
	}
	for name, want := range map[string]marks{
		"POST /api/v2/delivery-rank":                {noRequestKey: true},
		"POST /api/v2/projects/{key}/delivery-rank": {noRequestKey: true},
		"POST /api/v2/me/capability-checks":         {noRequestKey: true, callerIntrospection: true},
		"GET /api/v2/openapi":                       {callerIntrospection: true},
		"GET /api/v2/me/invocations/{id}":           {callerIntrospection: true},
		"POST /api/v2/issues":                       {},
		"GET /api/v2/me/inbox":                      {answersAsOf: true},
		"GET /api/v2/artifacts/{id}":                {answersAsOf: true},
		"GET /api/v2/agents/{session_id}/answers":   {answersAsOf: true},
		"GET /api/v2/artifacts/{id}/asks":           {answersAsOf: true},
		"GET /api/v2/asks":                          {answersAsOf: true},
		"GET /api/v2/asks/{id}":                     {answersAsOf: true},
		"GET /api/v2/events":                        {answersAsOf: true},
		"GET /api/v2/issues":                        {answersAsOf: true},
		"GET /api/v2/issues/{key}":                  {answersAsOf: true},
		"GET /api/v2/issues/{key}/asks":             {answersAsOf: true},
		"GET /api/v2/issues/{key}/checks":           {answersAsOf: true},
		"GET /api/v2/issues/{key}/events":           {answersAsOf: true},
		"GET /api/v2/projects/{key}/issues":         {answersAsOf: true},
		"GET /api/v2/search-results":                {answersAsOf: true},
	} {
		have, listed := got[name]
		if !listed {
			t.Errorf("route-declarations does not list %s", name)
			continue
		}
		if have != want {
			t.Errorf("%s: no_request_key, caller_introspection and answers_as_of are %+v, want %+v", name, have, want)
		}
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
