package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// The /api/v2 document offers problem content only where a route's form is the problem
// (Policy.RefusalForm). A route in that form answers each status of 400 or more and its default as
// application/problem+json alone, each schema there requiring the problem's members and holding no
// other than it declares; each 2xx status but 204 of such a route's keyed operation lists Problem
// as well, since ANSWER_NOT_KEPT answers at the first answer's status; and the 410 of such a route
// that declares ARTIFACT_DELETED holds that refusal's members. Every other route answers ErrorBody
// under application/json and no problem anywhere. The document the route table renders holds no
// route in the problem form, and its components Problem and ProblemStep stand with no path naming
// them; the document rendered with every row the rules of /api/v2 bind in the problem form holds
// both kinds.
func TestARouteOffersProblemContentOnlyInTheProblemForm(t *testing.T) {
	t.Parallel()
	t.Run("the document the table renders", func(t *testing.T) {
		t.Parallel()
		tree, _ := readOpenAPITreeOf(t, apiV2)
		document, _ := tree.(map[string]any)
		bound, other, _ := holdV2Problems(t, document, openAPIRoutes(apiV2))
		if bound != 0 || other == 0 {
			t.Fatalf("the document held %d operations in the problem form and %d others, want none and some", bound, other)
		}
		for _, name := range []string{"Problem", "ProblemStep"} {
			if openAPIAt(document, "components", "schemas", name) == nil {
				t.Errorf("the document declares no component %s", name)
			}
		}
		paths, err := json.Marshal(openAPIAt(document, "paths"))
		if err != nil {
			t.Fatal(err)
		}
		for _, reference := range []string{`"` + SchemaPrefix + `Problem"`, `"` + SchemaPrefix + `ProblemStep"`, apirefusal.ProblemContentType} {
			if strings.Contains(string(paths), reference) {
				t.Errorf("a path of the document names %s, and no route is in the problem form", reference)
			}
		}
	})
	t.Run("every bound row in the problem form", func(t *testing.T) {
		t.Parallel()
		routes := openAPIRoutes(apiV2)
		for index := range routes {
			if routes[index].decoded() {
				routes[index].RefusalForm = RefusalProblem
			}
		}
		rendered, err := renderV2OpenAPIDocument(routes)
		if err != nil {
			t.Fatal(err)
		}
		var document map[string]any
		if err := json.Unmarshal(rendered, &document); err != nil {
			t.Fatal(err)
		}
		bound, other, deleted := holdV2Problems(t, document, routes)
		if bound == 0 || other == 0 || deleted == 0 {
			t.Fatalf("the document held %d operations in the problem form, %d others and %d that declare ARTIFACT_DELETED, want some of each",
				bound, other, deleted)
		}
	})
}

func holdV2Problems(t *testing.T, document map[string]any, routes []apiRoute) (bound, other, deleted int) {
	t.Helper()
	schemas := openAPIAt(document, "components", "schemas")
	var components func(schema any) []map[string]any
	components = func(schema any) []map[string]any {
		node, _ := schema.(map[string]any)
		if reference, named := node["$ref"].(string); named {
			component, _ := schemas[strings.TrimPrefix(reference, SchemaPrefix)].(map[string]any)
			return []map[string]any{component}
		}
		var named []map[string]any
		for _, combinator := range []string{"anyOf", "oneOf"} {
			arms, _ := node[combinator].([]any)
			for _, arm := range arms {
				named = append(named, components(arm)...)
			}
		}
		return named
	}
	referenceOf := func(content map[string]any, mediaType string) string {
		reference, _ := openAPIAt(content, mediaType, "schema")["$ref"].(string)
		return strings.TrimPrefix(reference, SchemaPrefix)
	}
	problemMembers := []string{"type", "title", "status", "detail", "code", "error"}
	holdProblems := func(name, status string, named []map[string]any) {
		for _, component := range named {
			required, _ := component["required"].([]any)
			for _, member := range problemMembers {
				if !slices.Contains(required, any(member)) {
					t.Errorf("%s's %s answers a schema that does not require %s: %v", name, status, member, component)
				}
			}
			if component["additionalProperties"] != false {
				t.Errorf("%s's %s answers a schema that is not closed: %v", name, status, component)
			}
		}
	}
	for _, route := range routes {
		if route.Version != apiV2 {
			continue
		}
		name := route.Method + " " + route.Pattern
		responses := openAPIAt(document, "paths", route.Pattern, strings.ToLower(route.Method), "responses")
		if responses == nil {
			t.Errorf("%s has no responses in the document", name)
			continue
		}
		if route.refusalForm() != apirefusal.V2Problem {
			other++
			if def := openAPIAt(responses, "default", "content"); referenceOf(def, "application/json") != "ErrorBody" || len(def) != 1 {
				t.Errorf("%s is not in the problem form, and its default answer lists %v, want ErrorBody under application/json alone", name, def)
			}
			for _, status := range slices.Sorted(maps.Keys(responses)) {
				if content := openAPIAt(responses, status, "content"); content[apirefusal.ProblemContentType] != nil {
					t.Errorf("%s is not in the problem form, and its %s lists %v", name, status, slices.Sorted(maps.Keys(content)))
				}
			}
			continue
		}
		bound++
		for _, status := range slices.Sorted(maps.Keys(responses)) {
			code, err := strconv.Atoi(status)
			numeric := err == nil
			content := openAPIAt(responses, status, "content")
			switch {
			case status == "default" || numeric && code >= http.StatusBadRequest:
				if types := slices.Sorted(maps.Keys(content)); !slices.Equal(types, []string{apirefusal.ProblemContentType}) {
					t.Errorf("%s answers %s as %v, want %s alone", name, status, types, apirefusal.ProblemContentType)
					continue
				}
				named := components(openAPIAt(content, apirefusal.ProblemContentType, "schema"))
				if len(named) == 0 {
					t.Errorf("%s's %s names no component schema", name, status)
				}
				holdProblems(name, status, named)
			case numeric && code/100 == 2 && code != http.StatusNoContent && keyedMethod(route):
				schema := openAPIAt(content, apirefusal.ProblemContentType, "schema")
				if referenceOf(content, apirefusal.ProblemContentType) != "Problem" && !slices.Contains(openAPIAnyOfRefs(schema), SchemaPrefix+"Problem") {
					t.Errorf("%s is keyed, and its %s lists %v, want Problem under %s for ANSWER_NOT_KEPT, alone or beside the problem of the write's own refusal",
						name, status, slices.Sorted(maps.Keys(content)), apirefusal.ProblemContentType)
				}
				holdProblems(name, status, components(schema))
			}
		}
		if !slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code == apicode.ArtifactDeleted }) {
			continue
		}
		deleted++
		holds := slices.ContainsFunc(components(openAPIAt(responses, "410", "content", apirefusal.ProblemContentType, "schema")), func(component map[string]any) bool {
			properties, _ := component["properties"].(map[string]any)
			return properties["deleted_at"] != nil && properties["deleted_by"] != nil
		})
		if !holds {
			t.Errorf("%s declares ARTIFACT_DELETED, and its 410 holds no schema with deleted_at and deleted_by", name)
		}
	}
	return bound, other, deleted
}
