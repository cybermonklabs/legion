//go:build basebuild

package api

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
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
// What it served is the OpenAPI document baselineOpenAPIAt reads from the committed aggregate
// (OpenAPIDocumentPath) for older baselines or assembles from committed entries for newer ones.
// A document that differs from its route table's render fails declaredShapesUnchanged at the
// commit that wrote it. This build's side is the render of its own table, taken now, so
// nothing committed beside this test can stand in for what the table answers. A route of the
// fork point that this table no longer serves fails here, and so does a schema, a field or a
// query parameter it no longer declares, a field that is no longer required, and any of them
// whose shape moved. A route, a schema or a field added since the fork point is no regression
// and is not read.
//
// Three moves are no regression. One is a field that now names the values it takes, as an `enum`
// over the type it had, where the fork point named none, in a schema this build answers and never
// takes - reachable from no request body and no parameter of its document (requestSchemas). Every
// value such a field is sent is a value of the type a reader of the fork point's document reads,
// so nothing it read is gone; it is logged, naming the schema, the field and the values
// (compareSchemas). The same enum on a schema a request takes refuses values the fork point
// took, and fails as any other move does. Another is a field of such a schema that names another
// component where the fork point's named one, at any depth (the field itself, its items, a member
// of a union), and the component it names keeps every field of the fork point's at the same shape
// under the same rule, every member it required and its own keywords, such as its type, or, for a
// component of no fields, its whole shape (renamedComponents): a reader of the fork point's
// document reads every value it is sent, and it is logged, naming each component and the one it
// stands for. The new component may lack write_recipients where this build declares that member in
// place on the old one, a component a write answers (declareInPlace): a write's handler sends it on
// its top-level answer alone, so no answer that names the old component in a field carried it. The
// third is an answer the fork point declared as JSON of no shape (an Opaque row, opaqueJSON) that
// this build's table now names a shape for: a reader of the fork point's document read it as
// whatever JSON it was sent, so it reads every answer of the shape now named, and it is logged,
// naming the operation and the shape (compareAnswer). A request body the fork point took as JSON of
// no shape is held as before, since a shape named on it refuses bodies the fork point took.
//
// The test hooks have a document of their own, which only the testhooks build renders
// (OpenAPITestHooksDocumentPath), and a fork point holds them in one of two shapes. An older fork
// point's public document holds them, each operation marked x-test-hook: each operation it
// marked, and each schema only those operations reached, is read as a test hook. A fork point
// that holds the hooks' own document, as committed entries or as a complete file, has each of
// that document's operations and schemas read as a test hook, whatever its marks. A test hook is
// held to this build's hooks' document in the testhooks build, to everything above as a route
// is, and is skipped, counted in the log, in the production build, which serves no hook. The log
// names how many operations and schemas the fork point's own hooks' document held, or that the
// fork point holds none.
//
// It runs under the build tag `basebuild` because it reads the repository's history: a checkout
// that does not hold the named commit (a shallow clone, an archive) has nothing to read, which is
// the reason cmd/dispatch's older-build test reads its base the same way.
func TestNoRouteOrFieldTheForkPointServedIsGone(t *testing.T) {
	t.Parallel()
	root := testbaseline.Git(t, ".", "rev-parse", "--show-toplevel")
	commit := testbaseline.Commit(t)
	baseServed, held := baselineOpenAPIAt(t, root, commit, OpenAPIDocumentPath)
	if !held {
		t.Fatalf("the fork point %s holds neither %s nor the entries under %s",
			commit, OpenAPIDocumentPath, openapifiles.Directory(OpenAPIDocumentPath))
	}
	base := decodeServedDocument(t, "the fork point's document", baseServed)
	rendered := renderOpenAPI(t, apiV1)
	now := decodeServedDocument(t, "this build's render", rendered)
	t.Logf("the fork point is %s: %d paths and %d schemas, against %d paths and %d schemas now",
		commit, len(base.paths), len(base.schemas), len(now.paths), len(now.schemas))
	if len(base.paths) < 100 || len(base.schemas) < 100 {
		t.Fatalf("the fork point's document holds %d paths and %d schemas, which is too few to be the document",
			len(base.paths), len(base.schemas))
	}

	var hooks *servedDocument
	var hooksRendered []byte
	if openAPIHookDocuments > 0 {
		hooksRendered = renderOpenAPIAt(t, OpenAPITestHooksDocumentPath)
		decoded := decodeServedDocument(t, "this build's test hooks' document", hooksRendered)
		hooks = &decoded
	}
	// Every operation of the fork point's own test hooks' document is a test hook, whatever it is
	// marked, so each is held to this build's hooks' document as a marked one is.
	var forkHooks servedDocument
	forkHooksServed, forkHasHooks := baselineOpenAPIAt(t, root, commit, OpenAPITestHooksDocumentPath)
	if forkHasHooks {
		forkHooks = decodeServedDocument(t, "the fork point's test hooks' document", forkHooksServed)
		forkHookOperations := 0
		for _, operations := range forkHooks.paths {
			for method, operation := range operations {
				operation.testHook = true
				operations[method] = operation
				forkHookOperations++
			}
		}
		t.Logf("the fork point's own test hooks' document holds %d operations and %d schemas",
			forkHookOperations, len(forkHooks.schemas))
	} else {
		t.Logf("the fork point holds no test hooks' document of its own at %s", OpenAPITestHooksDocumentPath)
	}
	hookOnly := base.hookOnlySchemas()
	skippedOperations, skippedSchemas := 0, 0
	table := map[string]bool{}
	for _, route := range (&server{deps: everyRouteDeps()}).routes() {
		table[strings.ToLower(route.Method)+" "+route.Pattern] = true
	}
	// holdOperations holds each operation of fork, a document of the fork point, to this build's:
	// a test hook to the hooks' document where this build renders one, skipped and counted where it
	// renders none, and every other operation to the public render.
	holdOperations := func(fork servedDocument) {
		for path, operations := range fork.paths {
			for method, served := range operations {
				name := strings.ToUpper(method) + " " + path
				document := now
				if served.testHook {
					if hooks == nil {
						skippedOperations++
						continue
					}
					document = *hooks
				}
				if !table[method+" "+path] {
					t.Errorf("%s was a route of the fork point's table and is no route of this one", name)
				}
				answered, held := document.paths[path][method]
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
	}
	holdOperations(base)
	if forkHasHooks {
		holdOperations(forkHooks)
	}
	// The schemas only the fork point's hook operations reached are held to the hooks' document,
	// as those operations are, and the rest to the public render; so is every schema of the fork
	// point's own test hooks' document.
	publicBase, hookBase := base, base
	publicBase.schemas, hookBase.schemas = map[string]servedSchema{}, map[string]servedSchema{}
	for name, schema := range base.schemas {
		if hookOnly[name] {
			hookBase.schemas[name] = schema
		} else {
			publicBase.schemas[name] = schema
		}
	}
	emitter, _, err := openAPIDocument(apiV1)
	if err != nil {
		t.Fatalf("emit this build's document: %v", err)
	}
	failures, narrowings := compareSchemas(t, publicBase, now, requestSchemas(t, rendered), emitter.writeAnswers)
	if hooks != nil {
		requested := requestSchemas(t, hooksRendered)
		hookFailures, hookNarrowings := compareSchemas(t, hookBase, *hooks, requested, nil)
		failures, narrowings = append(failures, hookFailures...), append(narrowings, hookNarrowings...)
		if forkHasHooks {
			hookFailures, hookNarrowings = compareSchemas(t, forkHooks, *hooks, requested, nil)
			failures, narrowings = append(failures, hookFailures...), append(narrowings, hookNarrowings...)
		}
	} else {
		skippedSchemas = len(hookBase.schemas) + len(forkHooks.schemas)
	}
	for _, narrowing := range narrowings {
		t.Log(narrowing)
	}
	for _, failure := range failures {
		t.Error(failure)
	}
	if skippedOperations > 0 || skippedSchemas > 0 {
		t.Logf("this build renders no test hooks' document, so %d operations and %d schemas of the fork point's "+
			"test hooks were not read", skippedOperations, skippedSchemas)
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
	failures, narrowings := compareSchemas(t, encode("the fork point", before), encode("this build", after), requested, nil)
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

// TestAComponentKeepingTheForkPointsIsLoggedInItsPlaceAndAnyOtherFails holds compareSchemas to its
// allowance for a field that names another component, on documents written here. A field of a
// schema no request takes may name, itself, as its items or as a member of a union, a component
// that keeps every field, requirement and own keyword of the fork point's, nested ones read the
// same way, and a component of no fields that keeps its whole shape; each is logged, naming the
// component and the one it stands for. A component that drops a field or a requirement, or moves a
// field's shape or its own type, or one of no fields whose whole shape moved, fails; so does any
// such field of a schema a request takes; and the new component may lack write_recipients only
// where a write answers the old one (writeAnswers). It reads no history, so it runs wherever the
// tag is set.
func TestAComponentKeepingTheForkPointsIsLoggedInItsPlaceAndAnyOtherFails(t *testing.T) {
	t.Parallel()
	ref := func(name string) map[string]any { return map[string]any{"$ref": openAPISchemaPrefix + name} }
	object := func(required []any, fields map[string]any) map[string]any {
		schema := map[string]any{"type": "object", "properties": fields}
		if required != nil {
			schema["required"] = required
		}
		return schema
	}
	text := func() map[string]any { return map[string]any{"type": "string"} }
	holder := func(node, kind, written string) map[string]any {
		return object(nil, map[string]any{
			"node":    ref(node),
			"nodes":   map[string]any{"type": "array", "items": ref(node)},
			"maybe":   map[string]any{"anyOf": []any{ref(node), map[string]any{"type": "null"}}},
			"kind":    ref(kind),
			"written": ref(written),
		})
	}
	// forkPoint is the fork point's schemas: Holder, which only a GET answers, names Node, Kind and
	// Written, and Taken, which a POST takes, names Node.
	forkPoint := func() map[string]any {
		return map[string]any{
			"Node":       object([]any{"id"}, map[string]any{"id": text(), "label": text(), "pin": ref("Pin")}),
			"Pin":        object(nil, map[string]any{"at": text()}),
			"Kind":       map[string]any{"type": "string", "enum": []any{"one", "two"}},
			"Written":    object(nil, map[string]any{"id": text(), "write_recipients": ref("Recipients")}),
			"Recipients": object(nil, map[string]any{"names": map[string]any{"type": "array", "items": text()}}),
			"Holder":     holder("Node", "Kind", "Written"),
			"Taken":      object(nil, map[string]any{"node": ref("Node")}),
		}
	}
	// renamed is this build's schemas: the fork point's, with Holder naming components that add an
	// optional field to Node and Pin, keep Kind's whole shape, and drop the write_recipients the
	// emitter declares in place on Written.
	renamed := func() map[string]any {
		schemas := forkPoint()
		schemas["NodeRead"] = object([]any{"id"}, map[string]any{"id": text(), "label": text(), "pin": ref("PinRead"), "text_tree": text()})
		schemas["PinRead"] = object(nil, map[string]any{"at": text(), "text_tree": text()})
		schemas["KindRead"] = map[string]any{"type": "string", "enum": []any{"one", "two"}}
		schemas["WrittenRead"] = object(nil, map[string]any{"id": text()})
		schemas["Holder"] = holder("NodeRead", "KindRead", "WrittenRead")
		return schemas
	}
	document := func(what string, schemas map[string]any) (servedDocument, []byte) {
		body := func(name string) map[string]any {
			return map[string]any{"content": map[string]any{"application/json": map[string]any{"schema": ref(name)}}}
		}
		raw, err := json.Marshal(map[string]any{
			"paths": map[string]any{"/holder": map[string]any{
				"get":  map[string]any{"responses": map[string]any{"200": body("Holder")}},
				"post": map[string]any{"requestBody": body("Taken"), "responses": map[string]any{"204": map[string]any{}}},
			}},
			"components": map[string]any{"schemas": schemas},
		})
		if err != nil {
			t.Fatalf("encode %s: %v", what, err)
		}
		return decodeServedDocument(t, what, raw), raw
	}
	base, _ := document("the fork point", forkPoint())
	compare := func(schemas map[string]any, writeAnswers map[string]bool) (failures, narrowings []string) {
		now, raw := document("this build", schemas)
		return compareSchemas(t, base, now, requestSchemas(t, raw), writeAnswers)
	}
	written := map[string]bool{"Written": true}

	failures, narrowings := compare(renamed(), written)
	if len(failures) != 0 {
		t.Errorf("components that keep the fork point's fail %v; want no failure", failures)
	}
	for field, components := range map[string]string{
		"node": "NodeRead for Node, PinRead for Pin", "nodes": "NodeRead for Node, PinRead for Pin",
		"maybe": "NodeRead for Node, PinRead for Pin", "kind": "KindRead for Kind", "written": "WrittenRead for Written",
	} {
		if !slices.ContainsFunc(narrowings, func(line string) bool { return strings.HasPrefix(line, "Holder."+field+" names "+components+" now;") }) {
			t.Errorf("Holder.%s, naming %s, is not logged so: %v", field, components, narrowings)
		}
	}
	if len(narrowings) != 5 {
		t.Errorf("compareSchemas logs %d fields, want Holder's five: %v", len(narrowings), narrowings)
	}

	for _, control := range []struct {
		name         string
		change       func(schemas map[string]any)
		writeAnswers map[string]bool
		fails        string
	}{
		{"a component that drops a field", func(schemas map[string]any) {
			delete(schemas["NodeRead"].(map[string]any)["properties"].(map[string]any), "label")
		}, written, "Holder.node was "},
		{"a component that no longer requires a member", func(schemas map[string]any) {
			delete(schemas["NodeRead"].(map[string]any), "required")
		}, written, "Holder.node was "},
		{"a component whose field's shape moved", func(schemas map[string]any) {
			schemas["NodeRead"].(map[string]any)["properties"].(map[string]any)["label"] = map[string]any{"type": "integer"}
		}, written, "Holder.node was "},
		{"a component whose own type moved", func(schemas map[string]any) {
			schemas["NodeRead"].(map[string]any)["type"] = []any{"object", "null"}
		}, written, "Holder.node was "},
		{"a nested component that drops a field", func(schemas map[string]any) {
			delete(schemas["PinRead"].(map[string]any)["properties"].(map[string]any), "at")
		}, written, "Holder.nodes was "},
		{"a component of no fields whose whole shape moved", func(schemas map[string]any) {
			schemas["KindRead"] = map[string]any{"type": "string", "enum": []any{"one", "two", "three"}}
		}, written, "Holder.kind was "},
		{"write_recipients dropped where no write answers the old component", func(map[string]any) {}, nil, "Holder.written was "},
		{"a component in place of the fork point's in a schema a request takes", func(schemas map[string]any) {
			schemas["Taken"] = object(nil, map[string]any{"node": ref("NodeRead")})
		}, written, "Taken.node was "},
	} {
		schemas := renamed()
		control.change(schemas)
		failures, _ := compare(schemas, control.writeAnswers)
		if !slices.ContainsFunc(failures, func(line string) bool { return strings.HasPrefix(line, control.fails) }) {
			t.Errorf("%s fails %v; want a failure naming %s", control.name, failures, strings.TrimSuffix(control.fails, " was "))
		}
	}
}

// compareSchemas holds every schema the fork point declared to this build's (now), field by
// field: a failure for each schema, field or requirement that is gone and each shape that moved,
// and apart from them each narrowing, a field of a schema no request takes (requested names
// those a request does) whose shape is the fork point's with an enum added (narrowedToEnum) or
// with a component that keeps the one it named in its place (renamedComponents, which reads
// writeAnswers, the components this build declares write_recipients on in place).
func compareSchemas(t *testing.T, base, now servedDocument, requested, writeAnswers map[string]bool) (failures, narrowings []string) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(base.schemas)) {
		declared := base.schemas[name]
		answered, held := now.schemas[name]
		if !held {
			failures = append(failures, fmt.Sprintf("the schema %s was declared at the fork point and is declared no longer", name))
			continue
		}
		if len(declared.properties) == 0 && declared.whole != answered.whole {
			failures = append(failures, fmt.Sprintf("the schema %s was %s at the fork point and is %s now", name, declared.whole, answered.whole))
		}
		for _, field := range slices.Sorted(maps.Keys(declared.properties)) {
			shape := declared.properties[field]
			current, kept := answered.properties[field]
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
				if !requested[name] {
					if renamed, kept := renamedComponents(t, base, now, writeAnswers, shape, current); kept {
						narrowings = append(narrowings, fmt.Sprintf("%s.%s names %s now; each keeps every field, requirement and own keyword of the component it stands for, and no request takes %s, so a reader of the fork point reads every value it is sent",
							name, field, strings.Join(renamed, ", "), name))
						continue
					}
				}
				failures = append(failures, fmt.Sprintf("%s.%s was %s at the fork point and is %s now", name, field, shape, current))
			}
		}
		for _, field := range declared.required {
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

// renamedComponents reports whether current, a field's shape now (schemaShape), is was, its shape
// at the fork point, but for the components it names: wherever was names a component, current names
// that one or one that keeps it (componentReader.keeps), at any depth. It answers each component
// current names in place of another as "<new> for <old>", sorted, and false where it names none.
func renamedComponents(t *testing.T, base, now servedDocument, writeAnswers map[string]bool, was, current string) ([]string, bool) {
	t.Helper()
	reader := componentReader{t: t, base: base, now: now, writeAnswers: writeAnswers, reading: map[[2]string]bool{}, renamed: map[string]bool{}}
	if !reader.sameShapes(was, current) || len(reader.renamed) == 0 {
		return nil, false
	}
	return slices.Sorted(maps.Keys(reader.renamed)), true
}

// componentReader compares two shapes as renamedComponents does. reading holds each pair of
// components whose comparison is under way, so a component that names itself through others is
// read once; renamed gathers each pair it found to keep under another name.
type componentReader struct {
	t            *testing.T
	base, now    servedDocument
	writeAnswers map[string]bool
	reading      map[[2]string]bool
	renamed      map[string]bool
}

func (r *componentReader) sameShapes(was, is string) bool {
	decode := func(shape string) any {
		var value any
		if err := json.Unmarshal([]byte(shape), &value); err != nil {
			r.t.Fatalf("decode a schema's shape: %v", err)
		}
		return value
	}
	return r.same(decode(was), decode(is))
}

// same reports whether is, a part of a schema now, is was, the same part at the fork point, where
// each component was names is the one is names or one that keeps it.
func (r *componentReader) same(was, is any) bool {
	switch old := was.(type) {
	case map[string]any:
		current, ok := is.(map[string]any)
		if !ok {
			return false
		}
		if from, named := componentOf(old); named {
			to, still := componentOf(current)
			return still && (from == to || r.keeps(from, to))
		}
		if len(old) != len(current) {
			return false
		}
		for key, value := range old {
			if other, held := current[key]; !held || !r.same(value, other) {
				return false
			}
		}
		return true
	case []any:
		current, ok := is.([]any)
		if !ok || len(old) != len(current) {
			return false
		}
		for index := range old {
			if !r.same(old[index], current[index]) {
				return false
			}
		}
		return true
	default:
		return was == is
	}
}

// keeps reports whether the component this build declares as to keeps the one the fork point
// declared as from: every field of from at the same shape (same), every member it required and its
// own keywords (ownKeywords), or, where from has no fields, its whole shape, as compareSchemas
// compares such a component. to may lack write_recipients where this build declares it in place on
// from (writeAnswers): a write's handler sends that member on its top-level answer alone, so no
// answer that names from in a field carried it, and the write that answers from still sends it.
func (r *componentReader) keeps(from, to string) bool {
	pair := [2]string{from, to}
	if r.reading[pair] {
		return true
	}
	declared, wasDeclared := r.base.schemas[from]
	held, isDeclared := r.now.schemas[to]
	if !wasDeclared || !isDeclared {
		return false
	}
	r.reading[pair] = true
	defer delete(r.reading, pair)
	if len(declared.properties) == 0 {
		if !r.sameShapes(declared.whole, held.whole) {
			return false
		}
	} else if !r.sameShapes(r.ownKeywords(declared.whole), r.ownKeywords(held.whole)) {
		return false
	}
	for field, shape := range declared.properties {
		current, kept := held.properties[field]
		if !kept {
			if field == "write_recipients" && r.writeAnswers[from] {
				continue
			}
			return false
		}
		if !r.sameShapes(shape, current) {
			return false
		}
	}
	for _, field := range declared.required {
		if !slices.Contains(held.required, field) {
			return false
		}
	}
	r.renamed[to+" for "+from] = true
	return true
}

// ownKeywords is shape, a component's whole shape (schemaShape), without its fields and the members
// it requires, which keeps holds one by one: what is left is the component's own keywords, such as
// a type that a replacement widened to allow null.
func (r *componentReader) ownKeywords(shape string) string {
	var schema map[string]json.RawMessage
	if err := json.Unmarshal([]byte(shape), &schema); err != nil {
		r.t.Fatalf("decode a component's shape: %v", err)
	}
	delete(schema, "properties")
	delete(schema, "required")
	own, err := json.Marshal(schema)
	if err != nil {
		r.t.Fatalf("encode a component's own keywords: %v", err)
	}
	return string(own)
}

// componentOf answers the component a schema names, where the schema is that reference alone.
func componentOf(schema map[string]any) (string, bool) {
	reference, ok := schema["$ref"].(string)
	if !ok || len(schema) != 1 {
		return "", false
	}
	return strings.CutPrefix(reference, openAPISchemaPrefix)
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

// baselineOpenAPIAt reads the OpenAPI document committed at path as commit held it: the complete
// file where commit holds one, or else the document the entries under openapifiles.Directory(path)
// assemble to. It answers false where commit holds neither.
func baselineOpenAPIAt(t *testing.T, root, commit, path string) ([]byte, bool) {
	t.Helper()
	// Releases before the entry layout keep a complete document.
	if testbaseline.Git(t, root, "ls-tree", "--name-only", commit, "--", path) != "" {
		return []byte(testbaseline.Git(t, root, "show", commit+":"+path)), true
	}
	directory := openapifiles.Directory(path)
	if testbaseline.Git(t, root, "ls-tree", "--name-only", commit, "--", directory+"/metadata.json") == "" {
		return nil, false
	}
	archive := tar.NewReader(strings.NewReader(testbaseline.Git(t, root, "archive", commit, "--", directory)))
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
		t.Fatalf("assemble the fork point's OpenAPI entries under %s: %v", directory, err)
	}
	return bytes.TrimSpace(data), true
}

// servedDocument is an OpenAPI document as this test compares two of them: each operation's
// parameters, body and answers, and each schema's fields, every one as its shape.
type servedDocument struct {
	paths   map[string]map[string]servedOperation
	schemas map[string]servedSchema
}

// servedOperation is one method of one path: its parameters by "<in> <name>", its request body's
// shape, and its answers' shapes by status; whether it is a test hook, marked x-test-hook or read
// from the fork point's own test hooks' document; and the schemas it refers to.
type servedOperation struct {
	parameters map[string]string
	body       string
	responses  map[string]string
	testHook   bool
	refs       []string
}

// servedSchema is one component schema: the shape of each field, the fields it requires, and
// the shape of the whole schema, which is what a schema of no fields is compared by; and the
// schemas it refers to.
type servedSchema struct {
	properties map[string]string
	required   []string
	whole      string
	refs       []string
}

// servedSchemaRef is a reference to a component schema, as an emitted document writes one.
var servedSchemaRef = regexp.MustCompile(`"\$ref":\s*"#/components/schemas/([^"]+)"`)

// servedRefs are the names of the component schemas a schema or an operation refers to.
func servedRefs(raw json.RawMessage) []string {
	var names []string
	for _, match := range servedSchemaRef.FindAllSubmatch(raw, -1) {
		names = append(names, string(match[1]))
	}
	return names
}

// hookOnlySchemas names each schema of the document that its operations marked x-test-hook reach,
// through every reference on the way, and no other operation reaches.
func (d servedDocument) hookOnlySchemas() map[string]bool {
	hook, public := map[string]bool{}, map[string]bool{}
	var reach func(name string, into map[string]bool)
	reach = func(name string, into map[string]bool) {
		if into[name] {
			return
		}
		into[name] = true
		for _, next := range d.schemas[name].refs {
			reach(next, into)
		}
	}
	for _, operations := range d.paths {
		for _, operation := range operations {
			into := public
			if operation.testHook {
				into = hook
			}
			for _, name := range operation.refs {
				reach(name, into)
			}
		}
	}
	only := map[string]bool{}
	for name := range hook {
		if !public[name] {
			only[name] = true
		}
	}
	return only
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
				TestHook   bool `json:"x-test-hook"`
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
			read := servedOperation{parameters: map[string]string{}, responses: map[string]string{}, testHook: operation.TestHook, refs: servedRefs(body)}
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
		read := servedSchema{properties: map[string]string{}, required: schema.Required, whole: schemaShape(t, body), refs: servedRefs(body)}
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
