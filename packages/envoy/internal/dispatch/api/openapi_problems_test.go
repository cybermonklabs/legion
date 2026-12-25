package api

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// The /api/v2 document states the problem a route the rules of /api/v2 bind refuses with: each
// status of 400 or more and the default answer list application/problem+json alone, and each
// schema there requires the problem's members and holds no other than it declares; each 2xx
// status but 204 of such a route's keyed operation lists Problem as well, since ANSWER_NOT_KEPT
// answers at the first answer's status; and the 410 of a route that declares ARTIFACT_DELETED
// holds that refusal's members. A row OfINFRA979 marks and a test hook keep ErrorBody under
// application/json, and their default answer lists Problem beside it, for the router's refusals at
// their paths.
func TestEveryV2BoundRefusalIsAProblemInTheDocument(t *testing.T) {
	t.Parallel()
	tree, _ := readOpenAPITreeOf(t, apiV2)
	document, _ := tree.(map[string]any)
	schemas := openAPIAt(document, "components", "schemas")
	var components func(schema any) []map[string]any
	components = func(schema any) []map[string]any {
		node, _ := schema.(map[string]any)
		if reference, named := node["$ref"].(string); named {
			component, _ := schemas[strings.TrimPrefix(reference, openAPISchemaPrefix)].(map[string]any)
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
		return strings.TrimPrefix(reference, openAPISchemaPrefix)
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
	bound, other, deleted := 0, 0, 0
	for _, route := range openAPIRoutes(apiV2) {
		name := route.Method + " " + route.Pattern
		responses := openAPIAt(document, "paths", route.Pattern, strings.ToLower(route.Method), "responses")
		if responses == nil {
			t.Errorf("%s has no responses in the document", name)
			continue
		}
		if !route.v2Bound() {
			other++
			if def := openAPIAt(responses, "default", "content"); referenceOf(def, "application/json") != "ErrorBody" ||
				referenceOf(def, apirefusal.ProblemContentType) != "Problem" {
				t.Errorf("%s binds no rule of /api/v2, and its default answer lists %v, want ErrorBody under application/json and Problem under %s",
					name, def, apirefusal.ProblemContentType)
			}
			for _, status := range slices.Sorted(maps.Keys(responses)) {
				code, numeric := strconv.Atoi(status)
				content := openAPIAt(responses, status, "content")
				if numeric == nil && code >= http.StatusBadRequest && (content["application/json"] == nil || content[apirefusal.ProblemContentType] != nil) {
					t.Errorf("%s binds no rule of /api/v2, and its %s lists %v, want application/json alone", name, status, slices.Sorted(maps.Keys(content)))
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
				if referenceOf(content, apirefusal.ProblemContentType) != "Problem" && !slices.Contains(openAPIAnyOfRefs(schema), openAPISchemaPrefix+"Problem") {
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
	if bound == 0 || other == 0 || deleted == 0 {
		t.Fatalf("the document held %d bound operations, %d other /api/v2 operations and %d that declare ARTIFACT_DELETED, want some of each",
			bound, other, deleted)
	}
}
