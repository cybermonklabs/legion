//go:build basebuild

package api

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
	"github.com/sjawhar/envoy/internal/testbaseline"
)

// TestNoRouteOrFieldTheForkPointServedIsGone is the half of c-no-regression that needs the fork
// point's build: every route the table held at the fork point, and every field of every shape
// it declared, read against what this build's table answers.
//
// The fork point is the commit BASELINE_SHA names (testbaseline.Commit): `git merge-base
// origin/main HEAD` for a branch that lands on main, the parent's head for a child stacked on it.
// What it served is the OpenAPI document it committed (OpenAPIDocumentPath), which is the render
// of its route table: a document that differs from its render fails declaredShapesUnchanged at
// the commit that wrote it. This build's side is the render of its own table, taken now, so
// nothing committed beside this test can stand in for what the table answers. A route of the
// fork point that this table no longer serves fails here, and so does a schema, a field or a
// query parameter it no longer declares, a field that is no longer required, and any of them
// whose shape moved. A route, a schema or a field added since the fork point is no regression
// and is not read.
//
// Three moves are no regression. One is a field that now names the values it takes, as an `enum`
// over the type it had, where the fork point named none, in a schema this build answers and never
// takes - reachable from no request body and no parameter of its document (carriedSchemas). Every
// value such a field is sent is a value of the type a reader of the fork point's document reads,
// so nothing it read is gone; it is logged, naming the schema, the field and the values
// (compareSchemas). The same enum on a schema a request takes refuses values the fork point
// took, and fails as any other move does. Another is an existing enum widened to a strict superset
// at a field's root or on its direct array items, with no other change of shape, in a schema
// requests take and no answer carries. Every value the fork point took is still taken, and no
// answer sends a reader a value it did not know; it is logged, naming the schema, the field and
// the added values (compareSchemas). The third is an answer the fork point declared as JSON of
// no shape (an Opaque row, opaqueJSON) that this build's table now names a shape for: a reader of
// the fork point's document read it as whatever JSON it was sent, so it reads every answer of the
// shape now named, and it is logged, naming the operation and the shape (compareAnswer). A request
// body the fork point took as JSON of no shape is held as before, since a shape named on it
// refuses bodies the fork point took.
//
// It runs under the build tag `basebuild` because it reads the repository's history: a checkout
// that does not hold the named commit (a shallow clone, an archive) has nothing to read, which is
// the reason cmd/dispatch's older-build test reads its base the same way.
func TestNoRouteOrFieldTheForkPointServedIsGone(t *testing.T) {
	t.Parallel()
	root := gitOutput(t, ".", "rev-parse", "--show-toplevel")
	commit := testbaseline.Commit(t)
	base := decodeServedDocument(t, "the fork point's document", baselineOpenAPI(t, root, commit))
	rendered := renderOpenAPI(t, apiV1)
	now := decodeServedDocument(t, "this build's render", rendered)
	t.Logf("the fork point is %s: %d paths and %d schemas, against %d paths and %d schemas now",
		commit, len(base.paths), len(base.schemas), len(now.paths), len(now.schemas))
	if len(base.paths) < 100 || len(base.schemas) < 100 {
		t.Fatalf("the fork point's document holds %d paths and %d schemas, which is too few to be the document",
			len(base.paths), len(base.schemas))
	}

	table := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		table[strings.ToLower(route.Method)+" "+route.Pattern] = true
	}
	for path, operations := range base.paths {
		for method, served := range operations {
			name := strings.ToUpper(method) + " " + path
			if !table[method+" "+path] {
				t.Errorf("%s was a route of the fork point's table and is no route of this one", name)
			}
			answered, held := now.paths[path][method]
			if !held {
				t.Errorf("%s was served at the fork point and this build's document declares no such operation", name)
				continue
			}
			for parameter, shape := range served.parameters {
				switch current, declared := answered.parameters[parameter]; {
				case !declared:
					t.Errorf("%s took the parameter %s at the fork point and takes it no longer", name, parameter)
				case current != shape:
					t.Errorf("%s's parameter %s was %s at the fork point and is %s now", name, parameter, shape, current)
				}
			}
			if served.body != answered.body {
				t.Errorf("%s took the body %s at the fork point and takes %s now", name, served.body, answered.body)
			}
			for status, shape := range served.responses {
				current, declared := answered.responses[status]
				if !declared {
					t.Errorf("%s answered %s at the fork point and declares no such answer now", name, status)
					continue
				}
				switch failure, narrowing := compareAnswer(name, status, shape, current); {
				case failure != "":
					t.Error(failure)
				case narrowing != "":
					t.Log(narrowing)
				}
			}
		}
	}
	requested, answered := carriedSchemas(t, rendered)
	failures, narrowings, widenings := compareSchemas(t, base, now, requested, answered)
	for _, narrowing := range narrowings {
		t.Log(narrowing)
	}
	for _, widening := range widenings {
		t.Log(widening)
	}
	for _, failure := range failures {
		t.Error(failure)
	}
}

// opaqueJSON is the shape of an answer the document declares as JSON and names no schema for: an
// Opaque row's (routeShape.Opaque), whose bytes the handler writes as they stand. It is not
// "none", the shape of an answer that carries no JSON at all, since an answer that moves from
// another content type to JSON is a move a reader of the fork point's document did not read.
const opaqueJSON = "JSON of no declared shape"

// compareAnswer holds one answer of the operation name, by its status, at the fork point
// (served) to this build's (current): a failure for a shape that moved, and a narrowing, logged,
// for the one move that takes nothing from a reader - an answer the fork point declared as
// opaqueJSON, which this build's table now names a shape for. A reader of the fork point's
// document read that answer as whatever JSON it was sent, and every answer of the shape named now
// is JSON.
func compareAnswer(name, status, served, current string) (failure, narrowing string) {
	switch {
	case current == served:
		return "", ""
	case served == opaqueJSON && current != "none":
		return "", fmt.Sprintf("%s's %s answer was JSON of no declared shape at the fork point and is %s now; a reader of the fork point read it as any JSON, so it reads every answer of that shape",
			name, status, current)
	}
	return fmt.Sprintf("%s's %s answer was %s at the fork point and is %s now", name, status, served, current), ""
}

// TestAnAnswerTheForkPointLeftOpaqueNarrowsAndNoOtherAnswerMoves holds compareAnswer to its one
// allowance, over this build's own render moved by hand: a fork point whose GET
// /api/v1/schema/blocks answer was JSON of no declared shape, as its Opaque row rendered it, reads
// the shape that answer names now as a narrowing, and a fork point whose GET /api/v1/limits
// answer named a shape fails against a build that declares it opaque, against one that declares
// no JSON for it, and against one whose shape moved. It reads no history, so it runs wherever the
// tag is given.
func TestAnAnswerTheForkPointLeftOpaqueNarrowsAndNoOtherAnswerMoves(t *testing.T) {
	t.Parallel()
	rendered := renderOpenAPI(t, apiV1)
	answerOf := func(document map[string]any, path string) map[string]any {
		operation := document["paths"].(map[string]any)[path].(map[string]any)["get"].(map[string]any)
		return operation["responses"].(map[string]any)["200"].(map[string]any)
	}
	moved := func(what string, move func(document map[string]any)) servedDocument {
		var document map[string]any
		if err := json.Unmarshal(rendered, &document); err != nil {
			t.Fatalf("decode the render: %v", err)
		}
		move(document)
		raw, err := json.Marshal(document)
		if err != nil {
			t.Fatalf("encode %s: %v", what, err)
		}
		return decodeServedDocument(t, what, raw)
	}
	opaque := func(path string) func(map[string]any) {
		return func(document map[string]any) {
			answerOf(document, path)["content"] = map[string]any{"application/json": map[string]any{}}
		}
	}
	now := decodeServedDocument(t, "this build's render", rendered)
	compare := func(base, current servedDocument, path string) (string, string) {
		return compareAnswer("GET "+path, "200", base.paths[path]["get"].responses["200"], current.paths[path]["get"].responses["200"])
	}

	const typed = "/api/v1/schema/blocks"
	if shape := now.paths[typed]["get"].responses["200"]; shape == opaqueJSON || shape == "none" {
		t.Fatalf("GET %s answers %s in this build's render, so there is no shape to narrow to", typed, shape)
	}
	failure, narrowing := compare(moved("the fork point", opaque(typed)), now, typed)
	if failure != "" || !strings.HasPrefix(narrowing, "GET "+typed+"'s 200 answer was JSON of no declared shape") {
		t.Errorf("an answer opaque at the fork point and named now fails %q and narrows %q; want a narrowing alone", failure, narrowing)
	}

	const limits = "/api/v1/limits"
	for what, current := range map[string]servedDocument{
		"declares it opaque": moved("this build, opaque", opaque(limits)),
		"declares no JSON":   moved("this build, no JSON", func(document map[string]any) { delete(answerOf(document, limits), "content") }),
		"moves its shape": moved("this build, moved", func(document map[string]any) {
			answerOf(document, limits)["content"] = map[string]any{"application/json": map[string]any{"schema": map[string]any{"type": "string"}}}
		}),
	} {
		if failure, narrowing := compare(now, current, limits); failure == "" || narrowing != "" {
			t.Errorf("an answer named at the fork point, against a build that %s, fails %q and narrows %q; want a failure alone", what, failure, narrowing)
		}
	}
}

// TestAnEnumNarrowsAnAnsweredFieldAndFailsARequestedOne holds compareSchemas to its narrowing
// allowance both ways, over this build's own render moved by hand: a fork point whose
// GraphNode.kind and GraphNodeRead.kind named no values reads the enum they name now as
// narrowings, logged, and the same enum added to a string field of a schema a request takes
// fails, naming that field. It reads no history, so it runs wherever the tag is given.
func TestAnEnumNarrowsAnAnsweredFieldAndFailsARequestedOne(t *testing.T) {
	t.Parallel()
	rendered := renderOpenAPI(t, apiV1)
	requested, responses := carriedSchemas(t, rendered)
	if len(requested) == 0 {
		t.Fatal("no schema is reachable from a request body or a parameter, so the walk read nothing")
	}
	answered := []string{"GraphNode", "GraphNodeRead"}
	for _, name := range answered {
		if requested[name] || !responses[name] {
			t.Fatalf("%s is not reachable only from answers, so it is no answered-only schema to narrow", name)
		}
	}
	documentSchemas := func(document map[string]any) map[string]any {
		return document["components"].(map[string]any)["schemas"].(map[string]any)
	}
	var before, after map[string]any
	for _, document := range []*map[string]any{&before, &after} {
		if err := json.Unmarshal(rendered, document); err != nil {
			t.Fatalf("decode the render: %v", err)
		}
	}
	// The fork point as a build before the enum rendered it.
	for _, name := range answered {
		kind := documentSchemas(before)[name].(map[string]any)["properties"].(map[string]any)["kind"].(map[string]any)
		if _, named := kind["enum"]; !named {
			t.Fatalf("%s.kind names no enum in this build's render", name)
		}
		delete(kind, "enum")
	}
	// A string field a request takes, gaining an enum: the first, by schema and field name.
	var taken, field string
	for _, name := range slices.Sorted(maps.Keys(requested)) {
		properties, _ := documentSchemas(after)[name].(map[string]any)["properties"].(map[string]any)
		for _, candidate := range slices.Sorted(maps.Keys(properties)) {
			property, _ := properties[candidate].(map[string]any)
			if _, named := property["enum"]; property["type"] == "string" && !named {
				taken, field = name, candidate
				property["enum"] = []any{"one", "two"}
				break
			}
		}
		if taken != "" {
			break
		}
	}
	if taken == "" {
		t.Fatal("no schema a request takes has a string field to narrow")
	}
	encode := func(what string, document map[string]any) servedDocument {
		raw, err := json.Marshal(document)
		if err != nil {
			t.Fatalf("encode %s: %v", what, err)
		}
		return decodeServedDocument(t, what, raw)
	}
	failures, narrowings, widenings := compareSchemas(t, encode("the fork point", before), encode("this build", after), requested, responses)
	for _, narrowing := range narrowings {
		t.Log(narrowing)
	}
	for _, failure := range failures {
		t.Log(failure)
	}
	if len(failures) != 1 || !strings.HasPrefix(failures[0], taken+"."+field+" was ") {
		t.Errorf("an enum added to %s.%s, which a request takes, fails %v; want that one field named", taken, field, failures)
	}
	for _, name := range answered {
		if !slices.ContainsFunc(narrowings, func(line string) bool { return strings.HasPrefix(line, name+".kind was ") }) {
			t.Errorf("the enum %s.kind names is no narrowing: %v", name, narrowings)
		}
	}
	if len(narrowings) != len(answered) {
		t.Errorf("compareSchemas reads %d narrowings, want the %d of %v: %v", len(narrowings), len(answered), answered, narrowings)
	}
	if len(widenings) != 0 {
		t.Errorf("an enum added where the fork point named none is no widening: %v", widenings)
	}
}

// TestAnEnumWidensOnlyARequestOnlyFieldAtItsRootOrDirectItems holds compareSchemas to its
// widening allowance over this build's own render moved by hand. An existing enum can take
// more values only on a request-only schema, only at the field's root or direct array items,
// and with no other change of shape. It reads no history, so it runs wherever the tag is given.
func TestAnEnumWidensOnlyARequestOnlyFieldAtItsRootOrDirectItems(t *testing.T) {
	t.Parallel()
	rendered := renderOpenAPI(t, apiV1)
	requested, answered := carriedSchemas(t, rendered)
	for _, name := range []string{"CreateAgentTokenInput", "UpdateAgentTokenScopesInput"} {
		if !requested[name] || answered[name] {
			t.Fatalf("%s must be reachable from requests and no answers before widening scopes", name)
		}
	}
	if !answered["GraphNode"] || requested["GraphNode"] {
		t.Fatal("GraphNode must be reachable from answers and no requests for the answered-field control")
	}
	decode := func(t *testing.T) map[string]any {
		t.Helper()
		var document map[string]any
		if err := json.Unmarshal(rendered, &document); err != nil {
			t.Fatalf("decode this build's render: %v", err)
		}
		return document
	}
	encode := func(t *testing.T, document map[string]any) []byte {
		t.Helper()
		raw, err := json.Marshal(document)
		if err != nil {
			t.Fatalf("encode a moved document: %v", err)
		}
		return raw
	}
	property := func(document map[string]any, name, field string) map[string]any {
		return openAPIAt(document, "components", "schemas", name, "properties", field)
	}
	dropForceStart := func(t *testing.T, enum map[string]any) {
		t.Helper()
		values, _ := enum["enum"].([]any)
		index := slices.IndexFunc(values, func(value any) bool { return value == "force-start" })
		if index < 0 {
			t.Fatal("the scopes enum must name force-start before the fork point drops it")
		}
		enum["enum"] = append(values[:index:index], values[index+1:]...)
	}
	// Prefer a field the table already declares, in schema and field order.
	document := decode(t)
	var rootSchema, rootField string
	for _, name := range slices.Sorted(maps.Keys(requested)) {
		if answered[name] {
			continue
		}
		properties := openAPIAt(document, "components", "schemas", name, "properties")
		for _, field := range slices.Sorted(maps.Keys(properties)) {
			values, _ := property(document, name, field)["enum"].([]any)
			if len(values) >= 2 {
				rootSchema, rootField = name, field
				break
			}
		}
		if rootSchema != "" {
			break
		}
	}
	syntheticRoot := rootSchema == ""
	if syntheticRoot {
		rootSchema, rootField = "CreateAgentTokenInput", "comparator_enum"
	}
	addAnswer := func(t *testing.T, document map[string]any) {
		t.Helper()
		paths := openAPIAt(document, "paths")
		for _, path := range slices.Sorted(maps.Keys(paths)) {
			item := openAPIAt(paths, path)
			for _, method := range slices.Sorted(maps.Keys(item)) {
				operation := openAPIAt(item, method)
				if responses := openAPIAt(operation, "responses"); responses != nil {
					responses["299"] = map[string]any{
						"description": "A schema shared with a request.",
						"content": map[string]any{"application/json": map[string]any{
							"schema": map[string]any{"$ref": "#/components/schemas/CreateAgentTokenInput"},
						}},
					}
					return
				}
			}
		}
		t.Fatal("no operation has responses for the shared-schema control")
	}
	for _, row := range []struct {
		name      string
		schema    string
		field     string
		move      func(t *testing.T, before, after map[string]any)
		widening  bool
		shared    bool
		assertion string
	}{
		{
			name: "array_items", schema: "CreateAgentTokenInput", field: "scopes", widening: true,
			move: func(t *testing.T, before, _ map[string]any) {
				dropForceStart(t, openAPIAt(property(before, "CreateAgentTokenInput", "scopes"), "items"))
			},
			assertion: "direct array-items expansion must be a widening and no failure",
		},
		{
			name: "updated_array_items", schema: "UpdateAgentTokenScopesInput", field: "scopes", widening: true,
			move: func(t *testing.T, before, _ map[string]any) {
				dropForceStart(t, openAPIAt(property(before, "UpdateAgentTokenScopesInput", "scopes"), "items"))
			},
			assertion: "updated token scopes expansion must be a widening and no failure",
		},
		{
			name: "root_enum", schema: rootSchema, field: rootField, widening: true,
			move: func(t *testing.T, before, after map[string]any) {
				if syntheticRoot {
					for _, document := range []map[string]any{before, after} {
						openAPIAt(document, "components", "schemas", rootSchema, "properties")[rootField] =
							map[string]any{"type": "string", "enum": []any{"one", "two"}}
					}
				}
				field := property(before, rootSchema, rootField)
				values := field["enum"].([]any)
				field["enum"] = values[:len(values)-1]
			},
			assertion: "root enum expansion must be a widening and no failure",
		},
		{
			name: "answered_field_control", schema: "GraphNode", field: "kind",
			move: func(t *testing.T, before, _ map[string]any) {
				field := property(before, "GraphNode", "kind")
				values, _ := field["enum"].([]any)
				if len(values) < 2 {
					t.Fatal("GraphNode.kind must have at least two enum values for the answered-field control")
				}
				field["enum"] = values[:len(values)-1]
			},
			assertion: "answered-field expansion must fail and report no widening",
		},
		{
			name: "shared_request_and_answer", schema: "CreateAgentTokenInput", field: "scopes", shared: true,
			move: func(t *testing.T, before, after map[string]any) {
				addAnswer(t, before)
				addAnswer(t, after)
				dropForceStart(t, openAPIAt(property(before, "CreateAgentTokenInput", "scopes"), "items"))
			},
			assertion: "shared request/answer expansion must fail and report no widening",
		},
		{
			name: "removed_value", schema: "CreateAgentTokenInput", field: "scopes",
			move: func(t *testing.T, _, after map[string]any) {
				dropForceStart(t, openAPIAt(property(after, "CreateAgentTokenInput", "scopes"), "items"))
			},
			assertion: "removing a requested enum value must fail and report no widening",
		},
		{
			name: "replaced_value", schema: "CreateAgentTokenInput", field: "scopes",
			move: func(t *testing.T, _, after map[string]any) {
				items := openAPIAt(property(after, "CreateAgentTokenInput", "scopes"), "items")
				dropForceStart(t, items)
				items["enum"] = append(items["enum"].([]any), "another-scope")
			},
			assertion: "adding a value while removing another must fail and report no widening",
		},
		{
			name: "new_items_enum", schema: "CreateAgentTokenInput", field: "scopes",
			move: func(t *testing.T, before, _ map[string]any) {
				delete(openAPIAt(property(before, "CreateAgentTokenInput", "scopes"), "items"), "enum")
			},
			assertion: "a newly added array-items enum must fail and report no widening",
		},
		{
			name: "reordered_only", schema: "CreateAgentTokenInput", field: "scopes",
			move: func(t *testing.T, _, after map[string]any) {
				slices.Reverse(openAPIAt(property(after, "CreateAgentTokenInput", "scopes"), "items")["enum"].([]any))
			},
			assertion: "reordering without an added value must fail and report no widening",
		},
		{
			name: "duplicate_only", schema: "CreateAgentTokenInput", field: "scopes",
			move: func(t *testing.T, _, after map[string]any) {
				items := openAPIAt(property(after, "CreateAgentTokenInput", "scopes"), "items")
				values := items["enum"].([]any)
				items["enum"] = append(values, values[0])
			},
			assertion: "duplicating an enum value must fail and report no widening",
		},
		{
			name: "items_items", schema: "CreateAgentTokenInput", field: "scopes",
			move: func(t *testing.T, before, after map[string]any) {
				for _, document := range []map[string]any{before, after} {
					field := property(document, "CreateAgentTokenInput", "scopes")
					field["items"] = map[string]any{"type": "array", "items": field["items"]}
				}
				dropForceStart(t, openAPIAt(property(before, "CreateAgentTokenInput", "scopes"), "items", "items"))
			},
			assertion: "items.items enum expansion must fail and report no widening",
		},
		{
			name: "items_property", schema: "CreateAgentTokenInput", field: "scopes",
			move: func(t *testing.T, before, after map[string]any) {
				for _, document := range []map[string]any{before, after} {
					field := property(document, "CreateAgentTokenInput", "scopes")
					field["items"] = map[string]any{"type": "object", "properties": map[string]any{"scope": field["items"]}}
				}
				dropForceStart(t, openAPIAt(property(before, "CreateAgentTokenInput", "scopes"), "items", "properties", "scope"))
			},
			assertion: "an enum under a property of items must fail and report no widening",
		},
		{
			name: "oneOf_member", schema: "CreateAgentTokenInput", field: "scopes",
			move: func(t *testing.T, before, after map[string]any) {
				dropForceStart(t, openAPIAt(property(before, "CreateAgentTokenInput", "scopes"), "items"))
				for _, document := range []map[string]any{before, after} {
					field := property(document, "CreateAgentTokenInput", "scopes")
					field["items"] = map[string]any{"oneOf": []any{field["items"]}}
				}
			},
			assertion: "an enum in a oneOf member must fail and report no widening",
		},
		{
			name: "superset_and_format", schema: "CreateAgentTokenInput", field: "scopes",
			move: func(t *testing.T, before, after map[string]any) {
				dropForceStart(t, openAPIAt(property(before, "CreateAgentTokenInput", "scopes"), "items"))
				openAPIAt(property(after, "CreateAgentTokenInput", "scopes"), "items")["format"] = "scope"
			},
			assertion: "a superset with another shape change must fail and report no widening",
		},
		{
			name: "JSON_values_reordered", schema: "CreateAgentTokenInput", field: "comparator_enum", widening: true,
			move: func(t *testing.T, before, after map[string]any) {
				values := []any{nil, false, float64(1), "1", []any{"one", "two"}, map[string]any{"one": float64(1), "two": float64(2)}}
				openAPIAt(before, "components", "schemas", "CreateAgentTokenInput", "properties")["comparator_enum"] =
					map[string]any{"enum": values}
				current := slices.Clone(values)
				slices.Reverse(current)
				openAPIAt(after, "components", "schemas", "CreateAgentTokenInput", "properties")["comparator_enum"] =
					map[string]any{"enum": append(current, true)}
			},
			assertion: "a strict superset must compare JSON values rather than enum positions",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before, after := decode(t), decode(t)
			row.move(t, before, after)
			baseRaw, nowRaw := encode(t, before), encode(t, after)
			requested, answered := carriedSchemas(t, nowRaw)
			if row.shared {
				baseRequested, baseAnswered := carriedSchemas(t, baseRaw)
				if !baseRequested[row.schema] || !baseAnswered[row.schema] || !requested[row.schema] || !answered[row.schema] {
					t.Fatal("the shared-schema control must be reachable from requests and answers in both moved documents")
				}
			}
			failures, narrowings, widenings := compareSchemas(t,
				decodeServedDocument(t, "the fork point", baseRaw),
				decodeServedDocument(t, "this build", nowRaw), requested, answered)
			if row.widening {
				if len(failures) != 0 || len(widenings) != 1 || !strings.HasPrefix(widenings[0], row.schema+"."+row.field+" adds enum values ") {
					t.Errorf("%s: failures %v; widenings %v", row.assertion, failures, widenings)
				}
				if row.field == "scopes" && (len(widenings) != 1 || !strings.Contains(widenings[0], `["force-start"]`)) {
					t.Errorf("%s: the widening must name the added force-start value: %v", row.assertion, widenings)
				}
			} else if len(failures) != 1 || !strings.HasPrefix(failures[0], row.schema+"."+row.field+" was ") || len(widenings) != 0 {
				t.Errorf("%s: failures %v; widenings %v", row.assertion, failures, widenings)
			}
			if len(narrowings) != 0 {
				t.Errorf("%s: an existing enum change is no narrowing: %v", row.assertion, narrowings)
			}
		})
	}
}

// compareSchemas holds every schema the fork point declared to this build's (now), field by
// field: a failure for each schema, field or requirement that is gone and each shape that moved.
// Apart from them it reports each narrowing, a field of a schema no request takes whose shape is
// the fork point's with an enum added (narrowedToEnum), and each widening, an existing enum at a
// field's root or on its direct array items that is now a strict superset with no other change.
// A widening qualifies only when requested names the schema and answered does not: this build
// still takes every value the fork point took, and sends no reader an answer with an unknown value.
func compareSchemas(t *testing.T, base, now servedDocument, requested, answered map[string]bool) (failures, narrowings, widenings []string) {
	t.Helper()
	widenedEnum := func(base, current string) (string, bool) {
		var was, is map[string]any
		if err := json.Unmarshal([]byte(base), &was); err != nil {
			return "", false
		}
		if err := json.Unmarshal([]byte(current), &is); err != nil {
			return "", false
		}
		encode := func(value any) string {
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatalf("encode an enum or its shape: %v", err)
			}
			return string(encoded)
		}
		wasItems, _ := was["items"].(map[string]any)
		isItems, _ := is["items"].(map[string]any)
		locations := [][2]map[string]any{{was, is}, {wasItems, isItems}}
		for _, location := range locations {
			before, beforeNamed := location[0]["enum"].([]any)
			after, afterNamed := location[1]["enum"].([]any)
			if !beforeNamed || !afterNamed {
				continue
			}
			oldValues, newValues := map[string]bool{}, map[string]bool{}
			for _, value := range before {
				oldValues[encode(value)] = true
			}
			var added []any
			for _, value := range after {
				key := encode(value)
				if !oldValues[key] && !newValues[key] {
					added = append(added, value)
				}
				newValues[key] = true
			}
			if len(added) == 0 {
				continue
			}
			missing := false
			for value := range oldValues {
				if !newValues[value] {
					missing = true
					break
				}
			}
			if missing {
				continue
			}
			delete(location[0], "enum")
			delete(location[1], "enum")
			equal := encode(was) == encode(is)
			location[0]["enum"], location[1]["enum"] = before, after
			if equal {
				return encode(added), true
			}
		}
		return "", false
	}
	for _, name := range slices.Sorted(maps.Keys(base.schemas)) {
		declared := base.schemas[name]
		currentSchema, held := now.schemas[name]
		if !held {
			failures = append(failures, fmt.Sprintf("the schema %s was declared at the fork point and is declared no longer", name))
			continue
		}
		if len(declared.properties) == 0 && declared.whole != currentSchema.whole {
			failures = append(failures, fmt.Sprintf("the schema %s was %s at the fork point and is %s now", name, declared.whole, currentSchema.whole))
		}
		for _, field := range slices.Sorted(maps.Keys(declared.properties)) {
			shape := declared.properties[field]
			current, kept := currentSchema.properties[field]
			switch {
			case !kept:
				failures = append(failures, fmt.Sprintf("%s.%s was a field at the fork point and has disappeared", name, field))
			case current == shape:
			default:
				if enum, narrowed := narrowedToEnum(t, shape, current); narrowed && !requested[name] {
					narrowings = append(narrowings, fmt.Sprintf("%s.%s was %s at the fork point and names its values now, %s; no request takes %s, so a reader of the fork point reads every value it is sent",
						name, field, shape, enum, name))
					continue
				}
				if requested[name] && !answered[name] {
					if added, widened := widenedEnum(shape, current); widened {
						widenings = append(widenings, fmt.Sprintf("%s.%s adds enum values %s to the fork point's shape; requests still take every value the fork point took and no answer carries %s, so a reader of the fork point loses nothing",
							name, field, added, name))
						continue
					}
				}
				failures = append(failures, fmt.Sprintf("%s.%s was %s at the fork point and is %s now", name, field, shape, current))
			}
		}
		for _, field := range declared.required {
			if !slices.Contains(currentSchema.required, field) {
				failures = append(failures, fmt.Sprintf("%s.%s was required at the fork point and is required no longer", name, field))
			}
		}
	}
	return failures, narrowings, widenings
}

// narrowedToEnum reports whether current, a field's shape now (schemaShape), is base, its shape at
// the fork point, with an `enum` added and nothing else: base names no enum, and current without
// its enum is base. It answers the enum current names, as the document spells it.
func narrowedToEnum(t *testing.T, base, current string) (string, bool) {
	t.Helper()
	var was, is map[string]any
	if err := json.Unmarshal([]byte(base), &was); err != nil {
		return "", false
	}
	if err := json.Unmarshal([]byte(current), &is); err != nil {
		return "", false
	}
	enum, named := is["enum"]
	if _, before := was["enum"]; before || !named {
		return "", false
	}
	delete(is, "enum")
	without, err := json.Marshal(is)
	if err != nil {
		t.Fatalf("encode a shape without its enum: %v", err)
	}
	if string(without) != base {
		return "", false
	}
	values, err := json.Marshal(enum)
	if err != nil {
		t.Fatalf("encode an enum: %v", err)
	}
	return string(values), true
}

// carriedSchemas is every component schema requests and answers of document may carry, kept
// apart: each one a `$ref` of an operation's parameters and request body, or responses, reaches,
// through the `$ref`s of every component it reaches in turn. A request-only schema is reached
// from a parameter or request body and from no answer.
func carriedSchemas(t *testing.T, document []byte) (requested, answered map[string]bool) {
	t.Helper()
	var raw struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components map[string]map[string]json.RawMessage `json:"components"`
	}
	if err := json.Unmarshal(document, &raw); err != nil {
		t.Fatalf("decode the document for the schemas requests and answers carry: %v", err)
	}
	var requests, responses []json.RawMessage
	for _, item := range raw.Paths {
		for key, value := range item {
			if key == "parameters" {
				// Parameters a path item declares for every operation under it.
				requests = append(requests, value)
				continue
			}
			var operation struct {
				Parameters  json.RawMessage `json:"parameters"`
				RequestBody json.RawMessage `json:"requestBody"`
				Responses   json.RawMessage `json:"responses"`
			}
			if err := json.Unmarshal(value, &operation); err != nil {
				continue
			}
			requests = append(requests, operation.Parameters, operation.RequestBody)
			responses = append(responses, operation.Responses)
		}
	}
	reach := func(pending []json.RawMessage) map[string]bool {
		reached := map[string]bool{}
		seen := map[string]bool{}
		for len(pending) > 0 {
			next := pending[len(pending)-1]
			pending = pending[:len(pending)-1]
			if len(next) == 0 {
				continue
			}
			var value any
			if err := json.Unmarshal(next, &value); err != nil {
				t.Fatalf("decode a part of the document a request or answer carries: %v", err)
			}
			walkOpenAPI(value, "", func(_ string, object map[string]any) {
				ref, isRef := object["$ref"].(string)
				if !isRef {
					return
				}
				section, name, found := strings.Cut(strings.TrimPrefix(ref, "#/components/"), "/")
				if !found || seen[ref] {
					return
				}
				seen[ref] = true
				if section == "schemas" {
					reached[name] = true
				}
				pending = append(pending, raw.Components[section][name])
			})
		}
		return reached
	}
	return reach(requests), reach(responses)
}

func baselineOpenAPI(t *testing.T, root, commit string) []byte {
	t.Helper()
	// Releases before the entry layout keep a complete document.
	if gitOutput(t, root, "ls-tree", "--name-only", commit, "--", OpenAPIDocumentPath) != "" {
		return []byte(gitOutput(t, root, "show", commit+":"+OpenAPIDocumentPath))
	}
	directory := openapifiles.Directory(OpenAPIDocumentPath)
	archive := tar.NewReader(strings.NewReader(gitOutput(t, root, "archive", commit, "--", directory)))
	files := map[string][]byte{}
	for {
		header, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(archive)
		if err != nil {
			t.Fatal(err)
		}
		files[strings.TrimPrefix(header.Name, directory+"/")] = data
	}
	data, err := openapifiles.Assemble(files)
	if err != nil {
		t.Fatalf("assemble the fork point's OpenAPI entries: %v", err)
	}
	return bytes.TrimSpace(data)
}

// servedDocument is an OpenAPI document as this test compares two of them: each operation's
// parameters, body and answers, and each schema's fields, every one as its shape.
type servedDocument struct {
	paths   map[string]map[string]servedOperation
	schemas map[string]servedSchema
}

// servedOperation is one method of one path: its parameters by "<in> <name>", its request body's
// shape, and its answers' shapes by status.
type servedOperation struct {
	parameters map[string]string
	body       string
	responses  map[string]string
}

// servedSchema is one component schema: the shape of each field, the fields it requires, and
// the shape of the whole schema, which is what a schema of no fields is compared by.
type servedSchema struct {
	properties map[string]string
	required   []string
	whole      string
}

// decodeServedDocument reads one OpenAPI document into the shapes it declares.
func decodeServedDocument(t *testing.T, what string, document []byte) servedDocument {
	t.Helper()
	var raw struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(document, &raw); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	served := servedDocument{paths: map[string]map[string]servedOperation{}, schemas: map[string]servedSchema{}}
	for path, operations := range raw.Paths {
		served.paths[path] = map[string]servedOperation{}
		for method, body := range operations {
			var operation struct {
				Parameters []struct {
					Name   string          `json:"name"`
					In     string          `json:"in"`
					Schema json.RawMessage `json:"schema"`
				} `json:"parameters"`
				RequestBody *struct {
					Content map[string]struct {
						Schema json.RawMessage `json:"schema"`
					} `json:"content"`
				} `json:"requestBody"`
				Responses map[string]struct {
					Content map[string]struct {
						Schema json.RawMessage `json:"schema"`
					} `json:"content"`
				} `json:"responses"`
			}
			if err := json.Unmarshal(body, &operation); err != nil {
				t.Fatalf("decode %s %s of %s: %v", method, path, what, err)
			}
			read := servedOperation{parameters: map[string]string{}, responses: map[string]string{}}
			for _, parameter := range operation.Parameters {
				read.parameters[parameter.In+" "+parameter.Name] = schemaShape(t, parameter.Schema)
			}
			if operation.RequestBody != nil {
				read.body = schemaShape(t, operation.RequestBody.Content["application/json"].Schema)
			}
			for status, response := range operation.Responses {
				content, carried := response.Content["application/json"]
				if carried && len(content.Schema) == 0 {
					read.responses[status] = opaqueJSON
					continue
				}
				read.responses[status] = schemaShape(t, content.Schema)
			}
			served.paths[path][method] = read
		}
	}
	for name, body := range raw.Components.Schemas {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if err := json.Unmarshal(body, &schema); err != nil {
			t.Fatalf("decode the schema %s of %s: %v", name, what, err)
		}
		read := servedSchema{properties: map[string]string{}, required: schema.Required, whole: schemaShape(t, body)}
		for field, shape := range schema.Properties {
			read.properties[field] = schemaShape(t, shape)
		}
		served.schemas[name] = read
	}
	return served
}

// schemaShape is a JSON schema as its shape: the schema with every description taken out, in
// the one spelling json.Marshal gives it (object keys sorted). A description is prose about a
// field and no part of what a reader of it decodes, so rewording one is no change of shape.
func schemaShape(t *testing.T, schema json.RawMessage) string {
	t.Helper()
	if len(schema) == 0 {
		return "none"
	}
	var value any
	if err := json.Unmarshal(schema, &value); err != nil {
		t.Fatalf("decode a schema: %v", err)
	}
	var strip func(any) any
	strip = func(value any) any {
		switch typed := value.(type) {
		case map[string]any:
			delete(typed, "description")
			for key, inner := range typed {
				typed[key] = strip(inner)
			}
		case []any:
			for index, inner := range typed {
				typed[index] = strip(inner)
			}
		}
		return value
	}
	shape, err := json.Marshal(strip(value))
	if err != nil {
		t.Fatalf("encode a schema's shape: %v", err)
	}
	return string(shape)
}

// gitOutput runs one git command in dir and answers what it printed, trimmed, as
// cmd/dispatch's older-build test reads the commit it builds.
func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}
