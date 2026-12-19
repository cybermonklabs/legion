//go:build basebuild

package api

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/testcheckout"
)

// TestNoRouteOrFieldTheForkPointServedIsGone is the half of c-no-regression that needs the fork
// point's build: every route the table held at the fork point, and every field of every shape
// it declared, read against what this build's table answers.
//
// The fork point is the commit BASELINE_SHA names (testbaseline.Commit): `git merge-base
// origin/main HEAD` for a branch that lands on main, the parent's head for a child stacked on it.
// What it served is each OpenAPI document it committed (openAPIDocumentPathOf), the render
// of that version's route table: a document that differs from its render fails
// declaredShapesUnchanged at the commit that wrote it. This build's side is the render of its
// own table, taken now, so nothing committed beside this test can stand in for what the table
// answers. A route of the fork point that this table no longer serves fails here, and so does a
// schema, a field or a query parameter it no longer declares, a field that is no longer required,
// and any of them whose shape moved. A route, a schema or a field added since the fork point is
// no regression and is not read.
// Only an exact apiRetirements entry permits an operation, schema or field removal; it never
// excuses a change to anything that remains.
//
// Three moves are no regression. One is a field that now names the values it takes, as an `enum`
// over the type it had, where the fork point named none, in a schema this build answers and never
// takes - reachable from no request body and no parameter of its document (requestSchemas). Every
// value such a field is sent is a value of the type a reader of the fork point's document reads,
// so nothing it read is gone; it is logged, naming the schema, the field and the values
// (compareSchemas). The same enum on a schema a request takes refuses values the fork point
// took, and fails as any other move does. The other is an answer the fork point declared as JSON
// of no shape (an Opaque row, opaqueJSON) that this build's table now names a shape for: a reader
// of the fork point's document read it as whatever JSON it was sent, so it reads every answer of
// the shape now named, and it is logged, naming the operation and the shape (compareAnswer). A
// request body the fork point took as JSON of no shape is held as before, since a shape named on
// it refuses bodies the fork point took.
// The third is a scalar query parameter becoming an array of that exact scalar schema, with
// effective form style and explode:true on both sides. Every old request is a one-item list.
// No other parameter metadata or schema constraint may change (compareParameters).
//
// It runs under the build tag `basebuild` because it reads the repository's history: a checkout
// that does not hold the named commit (a shallow clone, an archive) has nothing to read, which is
// the reason cmd/dispatch's older-build test reads its base the same way. git runs at the root of
// the checkout that holds the test's package (testcheckout), not in Bazel's runfiles tree
// (repositoryRoot), which is in no repository. CI runs every API test basebuild adds in
// //packages/envoy/internal/dispatch/api:api_basebuild_test, with BASELINE_SHA set to the commit
// the change lands onto. With the no-base fact CI_COMPARISON_KIND=none, which a run outside
// GitHub Actions carries in place of that commit, there is no fork point: the test skips, naming
// it, as TestRegistryMoves does.
func TestNoRouteOrFieldTheForkPointServedIsGone(t *testing.T) {
	if comparison, set := os.LookupEnv("CI_COMPARISON_KIND"); set {
		if comparison != "none" {
			t.Fatalf("CI_COMPARISON_KIND is %q: a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND", comparison)
		}
		t.Skip("this run has no base (CI_COMPARISON_KIND=none): no fork point's API is compared, and BASELINE_SHA is not read")
	}
	t.Parallel()
	root := gitOutput(t, testcheckout.Dir(t), "rev-parse", "--show-toplevel")
	commit := testbaseline.Commit(t)
	table := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		table[strings.ToLower(route.Method)+" "+route.Pattern] = true
	}
	for _, version := range openAPIVersions {
		t.Run(fmt.Sprintf("api/v%d", version), func(t *testing.T) {
			base := decodeServedDocument(t, "the fork point's document", baselineOpenAPI(t, root, commit, version))
			rendered := renderOpenAPI(t, version)
			now := decodeServedDocument(t, "this build's render", rendered)
			t.Logf("the fork point is %s: %d paths and %d schemas, against %d paths and %d schemas now",
				commit, len(base.paths), len(base.schemas), len(now.paths), len(now.schemas))
			if len(base.paths) < 100 || len(base.schemas) < 100 {
				t.Fatalf("the fork point's document holds %d paths and %d schemas, which is too few to be the document",
					len(base.paths), len(base.schemas))
			}
			failures, allowances := compareServedDocuments(t, version, base, now, table, requestSchemas(t, rendered), apiRetirements)
			for _, allowance := range allowances {
				t.Log(allowance)
			}
			for _, failure := range failures {
				t.Error(failure)
			}
		})
	}
}

// compareServedDocuments compares one version's operations and schemas, allowing only the
// exact removals apiRetirements lists and the three compatible shape changes described above.
func compareServedDocuments(t *testing.T, version apiVersion, base, now servedDocument, table, requested map[string]bool, retirements apiRetirementList) (failures, allowances []string) {
	t.Helper()
	for path, operations := range base.paths {
		for method, served := range operations {
			name := strings.ToUpper(method) + " " + path
			answered, held := now.paths[path][method]
			mounted := table[method+" "+path]
			if !held && !mounted && retirements.permits(apiRetirementTarget{version: version, operation: name}) {
				continue
			}
			if !mounted {
				failures = append(failures, fmt.Sprintf("%s was a route of the fork point's table and is no route of this one", name))
			}
			if !held {
				failures = append(failures, fmt.Sprintf("%s was served at the fork point and this build's document declares no such operation", name))
				continue
			}
			parameterFailures, widenings := compareParameters(t, name, served.parameters, answered.parameters)
			failures = append(failures, parameterFailures...)
			allowances = append(allowances, widenings...)
			if served.body != answered.body {
				failures = append(failures, fmt.Sprintf("%s took the body %s at the fork point and takes %s now", name, served.body, answered.body))
			}
			for status, shape := range served.responses {
				current, declared := answered.responses[status]
				if !declared {
					failures = append(failures, fmt.Sprintf("%s answered %s at the fork point and declares no such answer now", name, status))
					continue
				}
				switch failure, narrowing := compareAnswer(name, status, shape, current); {
				case failure != "":
					failures = append(failures, failure)
				case narrowing != "":
					allowances = append(allowances, narrowing)
				}
			}
		}
	}
	schemaFailures, narrowings := compareSchemas(t, version, base, now, requested, retirements)
	failures = append(failures, schemaFailures...)
	allowances = append(allowances, narrowings...)
	return failures, allowances
}

// The retirement entries below belong only to the fixture. Every case uses the same operation,
// table and schema comparison as the history-backed test.
func TestAPIRetirementsPermitOnlyTheExactListedRemoval(t *testing.T) {
	t.Parallel()
	for _, version := range openAPIVersions {
		t.Run(fmt.Sprintf("api/v%d", version), func(t *testing.T) {
			document := []byte(fmt.Sprintf(`{
				"paths": {
					"/api/v%[1]d/widgets": {
						"get": {
							"parameters": [{"in":"query","name":"q","schema":{"type":"string"}}],
							"responses": {"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Widget"}}}}}
						},
						"post": {
							"requestBody": {"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Widget"}}}},
							"responses": {"201":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Widget"}}}}}
						}
					},
					"/api/v%[1]d/widgets/{id}": {"get":{"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Other"}}}}}}}
				},
				"components": {"schemas": {
					"Widget": {"type":"object","properties":{"old":{"type":"string"},"sibling":{"type":"string"}},"required":["old","sibling"]},
					"Other": {"type":"object","properties":{"old":{"type":"string"}},"required":["old"]}
				}}
			}`, version))
			base := decodeServedDocument(t, "the fixture baseline", document)
			requested := requestSchemas(t, document)
			path := fmt.Sprintf("/api/v%d/widgets", version)
			adjacent := path + "/{id}"
			listedOperation := apiRetirementTarget{version: version, operation: "GET " + path}
			listedField := apiRetirementTarget{version: version, schema: "Widget", field: "old"}
			listedSchema := apiRetirementTarget{version: version, schema: "Widget"}
			list := func(target apiRetirementTarget) apiRetirementList {
				return apiRetirementList{target: {
					requirement: "the fixture's API retirement requirement",
					check:       "TestAPIRetirementsPermitOnlyTheExactListedRemoval",
				}}
			}
			otherVersion := apiV1
			if version == apiV1 {
				otherVersion = apiV2
			}
			wrongOperationVersion, wrongFieldVersion, wrongSchemaVersion := listedOperation, listedField, listedSchema
			wrongOperationVersion.version, wrongFieldVersion.version, wrongSchemaVersion.version = otherVersion, otherVersion, otherVersion
			removeOperation := func(method, path string) func(servedDocument, map[string]bool) {
				return func(now servedDocument, table map[string]bool) {
					delete(now.paths[path], method)
					delete(table, method+" "+path)
				}
			}
			removeField := func(schema, field string) func(servedDocument, map[string]bool) {
				return func(now servedDocument, _ map[string]bool) {
					current := now.schemas[schema]
					delete(current.properties, field)
					current.required = slices.DeleteFunc(current.required, func(name string) bool { return name == field })
					now.schemas[schema] = current
				}
			}
			missingOperation := func(method, path string) []string {
				name := strings.ToUpper(method) + " " + path
				return []string{
					name + " was a route of the fork point's table and is no route of this one",
					name + " was served at the fork point and this build's document declares no such operation",
				}
			}
			missingField := func(schema, field string) []string {
				return []string{
					schema + "." + field + " was a field at the fork point and has disappeared",
					schema + "." + field + " was required at the fork point and is required no longer",
				}
			}
			for _, row := range []struct {
				name        string
				retirements apiRetirementList
				move        func(servedDocument, map[string]bool)
				failures    []string
			}{
				{name: "unchanged"},
				{name: "listed operation", retirements: list(listedOperation), move: removeOperation("get", path)},
				{name: "unlisted operation", move: removeOperation("get", path), failures: missingOperation("get", path)},
				{name: "another method", retirements: list(listedOperation), move: removeOperation("post", path), failures: missingOperation("post", path)},
				{name: "adjacent path", retirements: list(listedOperation), move: removeOperation("get", adjacent), failures: missingOperation("get", adjacent)},
				{name: "another operation version", retirements: list(wrongOperationVersion), move: removeOperation("get", path), failures: missingOperation("get", path)},
				{name: "listed and sibling operations", retirements: list(listedOperation), move: func(now servedDocument, table map[string]bool) {
					removeOperation("get", path)(now, table)
					removeOperation("post", path)(now, table)
				}, failures: missingOperation("post", path)},
				{name: "listed operation still documented", retirements: list(listedOperation), move: func(_ servedDocument, table map[string]bool) {
					delete(table, "get "+path)
				}, failures: missingOperation("get", path)[:1]},
				{name: "listed operation still served", retirements: list(listedOperation), move: func(now servedDocument, _ map[string]bool) {
					delete(now.paths[path], "get")
				}, failures: missingOperation("get", path)[1:]},
				{name: "surviving operation body", retirements: list(listedOperation), move: func(now servedDocument, _ map[string]bool) {
					current := now.paths[path]["get"]
					current.body = `{"type":"string"}`
					now.paths[path]["get"] = current
				}, failures: []string{"GET " + path + ` took the body  at the fork point and takes {"type":"string"} now`}},
				{name: "surviving operation parameter", retirements: list(listedOperation), move: func(now servedDocument, _ map[string]bool) {
					delete(now.paths[path]["get"].parameters, "query q")
				}, failures: []string{"GET " + path + " took the parameter query q at the fork point and takes it no longer"}},
				{name: "surviving operation response", retirements: list(listedOperation), move: func(now servedDocument, _ map[string]bool) {
					delete(now.paths[path]["get"].responses, "200")
				}, failures: []string{"GET " + path + " answered 200 at the fork point and declares no such answer now"}},
				{name: "listed required field", retirements: list(listedField), move: removeField("Widget", "old")},
				{name: "unlisted field", move: removeField("Widget", "old"), failures: missingField("Widget", "old")},
				{name: "sibling field", retirements: list(listedField), move: removeField("Widget", "sibling"), failures: missingField("Widget", "sibling")},
				{name: "same field in another schema", retirements: list(listedField), move: removeField("Other", "old"), failures: missingField("Other", "old")},
				{name: "another field version", retirements: list(wrongFieldVersion), move: removeField("Widget", "old"), failures: missingField("Widget", "old")},
				{name: "listed and sibling fields", retirements: list(listedField), move: func(now servedDocument, table map[string]bool) {
					removeField("Widget", "old")(now, table)
					removeField("Widget", "sibling")(now, table)
				}, failures: missingField("Widget", "sibling")},
				{name: "surviving field shape", retirements: list(listedField), move: func(now servedDocument, _ map[string]bool) {
					now.schemas["Widget"].properties["old"] = `{"type":"integer"}`
				}, failures: []string{`Widget.old was {"type":"string"} at the fork point and is {"type":"integer"} now`}},
				{name: "surviving field requiredness", retirements: list(listedField), move: func(now servedDocument, _ map[string]bool) {
					current := now.schemas["Widget"]
					current.required = []string{"sibling"}
					now.schemas["Widget"] = current
				}, failures: []string{"Widget.old was required at the fork point and is required no longer"}},
				{name: "whole schema", retirements: list(listedField), move: func(now servedDocument, _ map[string]bool) {
					delete(now.schemas, "Widget")
				}, failures: []string{"the schema Widget was declared at the fork point and is declared no longer"}},
				{name: "listed whole schema", retirements: list(listedSchema), move: func(now servedDocument, _ map[string]bool) {
					delete(now.schemas, "Widget")
				}},
				{name: "another schema version", retirements: list(wrongSchemaVersion), move: func(now servedDocument, _ map[string]bool) {
					delete(now.schemas, "Widget")
				}, failures: []string{"the schema Widget was declared at the fork point and is declared no longer"}},
				{name: "schema entry cannot retire one of its fields", retirements: list(listedSchema), move: removeField("Widget", "old"), failures: missingField("Widget", "old")},
				{name: "schema entry cannot retire another schema", retirements: list(listedSchema), move: func(now servedDocument, _ map[string]bool) {
					delete(now.schemas, "Other")
				}, failures: []string{"the schema Other was declared at the fork point and is declared no longer"}},
				{name: "operation entry cannot retire a field", retirements: list(listedOperation), move: removeField("Widget", "old"), failures: missingField("Widget", "old")},
				{name: "field entry cannot retire an operation", retirements: list(listedField), move: removeOperation("get", path), failures: missingOperation("get", path)},
				{name: "missing requirement", retirements: apiRetirementList{listedField: {check: "the proving check"}}, move: removeField("Widget", "old"), failures: missingField("Widget", "old")},
				{name: "missing check", retirements: apiRetirementList{listedField: {requirement: "the retirement requirement"}}, move: removeField("Widget", "old"), failures: missingField("Widget", "old")},
			} {
				t.Run(row.name, func(t *testing.T) {
					now := decodeServedDocument(t, "the fixture build", document)
					table := map[string]bool{}
					for path, operations := range base.paths {
						for method := range operations {
							table[method+" "+path] = true
						}
					}
					if row.move != nil {
						row.move(now, table)
					}
					failures, allowances := compareServedDocuments(t, version, base, now, table, requested, row.retirements)
					if len(failures) != len(row.failures) || len(allowances) != 0 {
						t.Fatalf("failures %v, allowances %v; want failures %v and no shape allowances", failures, allowances, row.failures)
					}
					for _, want := range row.failures {
						if !slices.ContainsFunc(failures, func(failure string) bool { return strings.HasPrefix(failure, want) }) {
							t.Errorf("failures %v do not name %q", failures, want)
						}
					}
				})
			}
		})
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
		t.Helper()
		paths, ok := document["paths"].(map[string]any)
		if !ok {
			t.Fatal("this build's render declares no paths object")
		}
		operations, ok := paths[path].(map[string]any)
		if !ok {
			t.Fatalf("this build's render declares no path %s", path)
		}
		operation, ok := operations["get"].(map[string]any)
		if !ok {
			t.Fatalf("this build's render declares no GET operation for %s", path)
		}
		responses, ok := operation["responses"].(map[string]any)
		if !ok {
			t.Fatalf("GET %s's render declares no responses object", path)
		}
		answer, ok := responses["200"].(map[string]any)
		if !ok {
			t.Fatalf("GET %s's render declares no object for its 200 answer", path)
		}
		return answer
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

// TestAnEnumNarrowsAnAnsweredFieldAndFailsARequestedOne holds compareSchemas to its one allowance
// both ways, over this build's own render moved by hand: a fork point whose GraphNode.kind and
// GraphNodeRead.kind named no values reads the enum they name now as narrowings, logged, and the
// same enum added to a string field of a schema a request takes fails, naming that field. It
// reads no history, so it runs wherever the tag is given.
func TestAnEnumNarrowsAnAnsweredFieldAndFailsARequestedOne(t *testing.T) {
	t.Parallel()
	rendered := renderOpenAPI(t, apiV1)
	requested := requestSchemas(t, rendered)
	if len(requested) == 0 {
		t.Fatal("no schema is reachable from a request body or a parameter, so the walk read nothing")
	}
	answered := []string{"GraphNode", "GraphNodeRead"}
	for _, name := range answered {
		if requested[name] {
			t.Fatalf("%s is reachable from a request, so it is no answered-only schema to narrow", name)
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
	failures, narrowings := compareSchemas(t, apiV1, encode("the fork point", before), encode("this build", after), requested, nil)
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
}

// compareParameters keeps every parameter the fork point served, including its serialization
// and metadata. The only widening is a scalar query becoming a list that still takes that scalar.
func compareParameters(t *testing.T, name string, base, now map[string]string) (failures, widenings []string) {
	t.Helper()
	for _, parameter := range slices.Sorted(maps.Keys(base)) {
		shape := base[parameter]
		current, declared := now[parameter]
		switch {
		case !declared:
			failures = append(failures, fmt.Sprintf("%s took the parameter %s at the fork point and takes it no longer", name, parameter))
		case current == shape:
		case scalarQueryToList(shape, current):
			widenings = append(widenings, fmt.Sprintf("%s's parameter %s widened from a scalar to a form-style array with explode:true and the same item schema; a scalar request is still one item", name, parameter))
		default:
			failures = append(failures, fmt.Sprintf("%s's parameter %s was %s at the fork point and is %s now", name, parameter, shape, current))
		}
	}
	return failures, widenings
}

// scalarQueryToList reads canonical parameter shapes (schemaShape). Apart from descriptions,
// the parameter stays the same, its exact scalar schema becoming items. Only array bounds that
// accept a singleton may be added. Omitted query style and explode mean form and true.
func scalarQueryToList(base, current string) bool {
	var was, is map[string]json.RawMessage
	if json.Unmarshal([]byte(base), &was) != nil || json.Unmarshal([]byte(current), &is) != nil {
		return false
	}
	for _, parameter := range []map[string]json.RawMessage{was, is} {
		if string(parameter["in"]) != `"query"` {
			return false
		}
		if style, named := parameter["style"]; named && string(style) != `"form"` {
			return false
		}
		if explode, named := parameter["explode"]; named && string(explode) != "true" {
			return false
		}
		delete(parameter, "style")
		delete(parameter, "explode")
	}
	var scalar, array map[string]json.RawMessage
	if json.Unmarshal(was["schema"], &scalar) != nil || json.Unmarshal(is["schema"], &array) != nil {
		return false
	}
	switch string(scalar["type"]) {
	case `"string"`, `"integer"`, `"number"`, `"boolean"`:
	default:
		return false
	}
	if string(array["type"]) != `"array"` || !bytes.Equal(array["items"], was["schema"]) {
		return false
	}
	for key, value := range array {
		switch key {
		case "type", "items":
		case "minItems", "maxItems":
			var bound uint64
			if json.Unmarshal(value, &bound) != nil || (key == "minItems" && bound > 1) || (key == "maxItems" && bound < 1) {
				return false
			}
		default:
			return false
		}
	}
	delete(was, "schema")
	delete(is, "schema")
	return maps.EqualFunc(was, is, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) })
}

func TestAScalarQueryParameterWidensToAListAndNoOtherParameterMoves(t *testing.T) {
	t.Parallel()
	rendered := renderOpenAPI(t, apiV1)
	const path = "/api/v1/search"
	const name = "GET " + path
	const key = "query q"
	list := func(parameter map[string]any) {
		parameter["schema"] = map[string]any{"type": "array", "items": parameter["schema"]}
	}
	scalar := func(kind string) func(map[string]any) {
		return func(parameter map[string]any) { parameter["schema"] = map[string]any{"type": kind} }
	}
	typedList := func(kind string) func(map[string]any) {
		return func(parameter map[string]any) { scalar(kind)(parameter); list(parameter) }
	}
	explicit := func(parameter map[string]any) {
		parameter["style"], parameter["explode"] = "form", true
	}
	moved := func(what string, move func(map[string]any), remove bool) servedOperation {
		var document map[string]any
		if err := json.Unmarshal(rendered, &document); err != nil {
			t.Fatalf("decode the render: %v", err)
		}
		operation := document["paths"].(map[string]any)[path].(map[string]any)["get"].(map[string]any)
		parameters := operation["parameters"].([]any)
		index := slices.IndexFunc(parameters, func(value any) bool {
			parameter := value.(map[string]any)
			return parameter["name"] == "q" && parameter["in"] == "query"
		})
		if index < 0 {
			t.Fatal("the render declares no query q on " + name)
		}
		parameter := parameters[index].(map[string]any)
		parameter["schema"] = map[string]any{
			"type": "string", "format": "email", "pattern": "@", "minLength": 3,
			"maxLength": 100, "enum": []any{"a@b", "c@d"},
		}
		parameter["required"], parameter["allowReserved"] = true, false
		if move != nil {
			move(parameter)
		}
		if remove {
			operation["parameters"] = slices.Delete(parameters, index, index+1)
		}
		raw, err := json.Marshal(document)
		if err != nil {
			t.Fatalf("encode %s: %v", what, err)
		}
		return decodeServedDocument(t, what, raw).paths[path]["get"]
	}
	for _, row := range []struct {
		name          string
		before, after func(map[string]any)
		remove        bool
		widening      bool
	}{
		{name: "implicit defaults and exact constrained string", after: list, widening: true},
		{name: "explicit current defaults", after: func(p map[string]any) { list(p); explicit(p) }, widening: true},
		{name: "explicit baseline defaults", before: explicit, after: list, widening: true},
		{name: "bounds keep a singleton", after: func(p map[string]any) {
			list(p)
			array := p["schema"].(map[string]any)
			array["minItems"], array["maxItems"] = 1, 1
		}, widening: true},
		{name: "integer", before: scalar("integer"), after: typedList("integer"), widening: true},
		{name: "exact large integer bound", before: func(p map[string]any) {
			p["schema"] = map[string]any{"type": "integer", "minimum": json.Number("9007199254740992")}
		}, after: func(p map[string]any) {
			p["schema"] = map[string]any{"type": "integer", "minimum": json.Number("9007199254740992")}
			list(p)
		}, widening: true},
		{name: "large integer bound changed", before: func(p map[string]any) {
			p["schema"] = map[string]any{"type": "integer", "minimum": json.Number("9007199254740992")}
		}, after: func(p map[string]any) {
			p["schema"] = map[string]any{"type": "integer", "minimum": json.Number("9007199254740993")}
			list(p)
		}},
		{name: "number", before: scalar("number"), after: typedList("number"), widening: true},
		{name: "boolean", before: scalar("boolean"), after: typedList("boolean"), widening: true},
		{name: "list to scalar", before: list},
		{name: "different item type", after: typedList("integer")},
		{name: "non-form current style", after: func(p map[string]any) { list(p); p["style"] = "pipeDelimited" }},
		{name: "non-form baseline style", before: func(p map[string]any) { p["style"] = "spaceDelimited" }, after: list},
		{name: "explode false now", after: func(p map[string]any) { list(p); p["explode"] = false }},
		{name: "explode false before", before: func(p map[string]any) { p["explode"] = false }, after: list},
		{name: "required added", before: func(p map[string]any) { p["required"] = false }, after: list},
		{name: "allowReserved changed", after: func(p map[string]any) { list(p); p["allowReserved"] = true }},
		{name: "item format changed", after: func(p map[string]any) { p["schema"].(map[string]any)["format"] = "uuid"; list(p) }},
		{name: "item pattern changed", after: func(p map[string]any) { p["schema"].(map[string]any)["pattern"] = "^[a-z]+$"; list(p) }},
		{name: "item bound changed", after: func(p map[string]any) { p["schema"].(map[string]any)["maxLength"] = 10; list(p) }},
		{name: "item enum changed", after: func(p map[string]any) { p["schema"].(map[string]any)["enum"] = []any{"a@b"}; list(p) }},
		{name: "array bound added", after: func(p map[string]any) { list(p); p["schema"].(map[string]any)["minItems"] = 2 }},
		{name: "array maximum rejects a singleton", after: func(p map[string]any) { list(p); p["schema"].(map[string]any)["maxItems"] = 0 }},
		{name: "array uniqueness added", after: func(p map[string]any) { list(p); p["schema"].(map[string]any)["uniqueItems"] = true }},
		{name: "object is not scalar", before: scalar("object"), after: typedList("object")},
		{name: "removed parameter", remove: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := moved("the fork point", row.before, false)
			now := moved("this build", row.after, row.remove)
			failures, widenings := compareParameters(t, name, base.parameters, now.parameters)
			if row.widening {
				if len(failures) != 0 || len(widenings) != 1 || !strings.HasPrefix(widenings[0], name+"'s parameter "+key+" widened ") {
					t.Errorf("failures %v, widenings %v; want one widening naming %s and %s", failures, widenings, name, key)
				}
			} else if len(failures) != 1 || len(widenings) != 0 || !strings.Contains(failures[0], name) || !strings.Contains(failures[0], key) {
				t.Errorf("failures %v, widenings %v; want one failure naming %s and %s", failures, widenings, name, key)
			}
		})
	}
}

// compareSchemas holds every schema the fork point declared to this build's (now), field by
// field: a failure for each schema, field or requirement that is gone and each shape that moved,
// and apart from them each narrowing, a field of a schema no request takes (requested names
// those a request does) whose shape is the fork point's with an enum added (narrowedToEnum).
func compareSchemas(t *testing.T, version apiVersion, base, now servedDocument, requested map[string]bool, retirements apiRetirementList) (failures, narrowings []string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(base.schemas)) {
		declared := base.schemas[name]
		answered, held := now.schemas[name]
		if !held {
			if !retirements.permits(apiRetirementTarget{version: version, schema: name}) {
				failures = append(failures, fmt.Sprintf("the schema %s was declared at the fork point and is declared no longer", name))
			}
			continue
		}
		if len(declared.properties) == 0 && declared.whole != answered.whole {
			failures = append(failures, fmt.Sprintf("the schema %s was %s at the fork point and is %s now", name, declared.whole, answered.whole))
		}
		for _, field := range slices.Sorted(maps.Keys(declared.properties)) {
			shape := declared.properties[field]
			current, kept := answered.properties[field]
			if !kept && retirements.permits(apiRetirementTarget{version: version, schema: name, field: field}) {
				continue
			}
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
				failures = append(failures, fmt.Sprintf("%s.%s was %s at the fork point and is %s now", name, field, shape, current))
			}
		}
		for _, field := range declared.required {
			if _, kept := answered.properties[field]; !kept && retirements.permits(apiRetirementTarget{version: version, schema: name, field: field}) {
				continue
			}
			if !slices.Contains(answered.required, field) {
				failures = append(failures, fmt.Sprintf("%s.%s was required at the fork point and is required no longer", name, field))
			}
		}
	}
	return failures, narrowings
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

// requestSchemas is every component schema a request of document may carry: each one a `$ref`
// of an operation's parameters or request body reaches, through the `$ref`s of every component
// it reaches in turn. A schema outside it is one this build only answers.
func requestSchemas(t *testing.T, document []byte) map[string]bool {
	t.Helper()
	var raw struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components map[string]map[string]json.RawMessage `json:"components"`
	}
	if err := json.Unmarshal(document, &raw); err != nil {
		t.Fatalf("decode the document for the schemas a request takes: %v", err)
	}
	var pending []json.RawMessage
	for _, item := range raw.Paths {
		for key, value := range item {
			if key == "parameters" {
				// Parameters a path item declares for every operation under it.
				pending = append(pending, value)
				continue
			}
			var operation struct {
				Parameters  json.RawMessage `json:"parameters"`
				RequestBody json.RawMessage `json:"requestBody"`
			}
			if err := json.Unmarshal(value, &operation); err != nil {
				continue
			}
			pending = append(pending, operation.Parameters, operation.RequestBody)
		}
	}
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
			t.Fatalf("decode a part of the document a request carries: %v", err)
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

func baselineOpenAPI(t *testing.T, root, commit string, version apiVersion) []byte {
	t.Helper()
	path := openAPIDocumentPathOf(version)
	// Releases before the entry layout keep a complete document.
	if gitOutput(t, root, "ls-tree", "--name-only", commit, "--", path) != "" {
		return []byte(gitOutput(t, root, "show", commit+":"+path))
	}
	directory := openapifiles.Directory(path)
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

// servedOperation is one method of one path: its parameters by "<in> <name>", including their
// schemas and metadata, its request body's shape, and its answers' shapes by status.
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
				Parameters  []json.RawMessage `json:"parameters"`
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
				var key struct {
					Name string `json:"name"`
					In   string `json:"in"`
				}
				if err := json.Unmarshal(parameter, &key); err != nil {
					t.Fatalf("decode a parameter of %s %s: %v", method, path, err)
				}
				read.parameters[key.In+" "+key.Name] = schemaShape(t, parameter)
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

// schemaShape is a JSON schema or parameter as its shape: with every description taken out,
// in the one spelling json.Marshal gives it (object keys sorted). A description is prose,
// not part of what a request sends or a reader decodes; every other constraint stays.
func schemaShape(t *testing.T, schema json.RawMessage) string {
	t.Helper()
	if len(schema) == 0 {
		return "none"
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(schema))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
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
