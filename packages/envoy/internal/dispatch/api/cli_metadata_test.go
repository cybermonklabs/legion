package api

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// TestRouteCLIMetadataValidationAndEmission holds the mounted rows to the command binding
// contract and the OpenAPI document to the exact extensions a command generator reads.
func TestRouteCLIMetadataValidationAndEmission(t *testing.T) {
	t.Parallel()

	t.Run("composed-table", func(t *testing.T) {
		routes := (&server{deps: everyRouteDeps()}).routes()
		for _, fault := range validateCLIMetadata(routes) {
			t.Error(fault)
		}
		routes = servedAt(apiV2, routes)
		operations := readCLIMemberOperations(t, apiV2, renderOpenAPI(t, apiV2), len(routes))
		if openAPIHookDocuments > 0 {
			// Hooks have their own document rather than operations in the public one.
			maps.Copy(operations, readCLIMemberOperations(t, apiV2,
				renderOpenAPIAt(t, OpenAPITestHooksDocumentPath), 0))
		}
		for _, route := range routes {
			name := route.Method + " " + route.Pattern
			want := map[string]any{}
			switch {
			case len(route.CLI) > 0:
				want["x-cli"] = map[string]any{"bindings": route.CLI}
			case route.NoCommand != "":
				want["x-cli"] = map[string]any{"no_command": route.NoCommand}
			}
			if len(route.DataChecks) > 0 {
				want["x-data-checks"] = route.DataChecks
			}
			wantJSON, err := json.Marshal(want)
			if err != nil {
				t.Fatalf("%s: marshal row metadata: %v", name, err)
			}
			assertCLIJSON(t, name, operations[name], wantJSON)
		}
	})

	t.Run("emitted", func(t *testing.T) {
		routes := mountedCLIFixtureRows()
		assertCLIFault(t, routes, "")
		operations := cliMemberOperations(t, apiV2, servedAt(apiV2, routes))
		if len(operations) != 8 {
			t.Fatalf("the document describes %d operations, want 8", len(operations))
		}
		for name, want := range map[string]string{
			"PATCH /api/v2/comments/{id}": `{
				"x-cli": {"bindings": [{
					"path": "comment update",
					"fixed": [{"in": "query", "name": "limit", "value": 3}],
					"bind": [{"in": "path", "name": "id", "flag": "--comment"}, {"in": "query", "name": "session", "flag": "--session"}, {"in": "body", "name": "body", "item": true}],
					"examples": ["comment update new --comment c1", "comment update revised --comment c2", "comment update today --comment c3"],
					"text": ["id", "body"],
					"complete": [{"flag": "--comment", "operation": "GET /api/v2/issues/{key}/comments"}]
				}]},
				"x-data-checks": [{"check": "author only", "input": {"in": "path", "name": "id"}, "code": "NOT_AUTHOR"}]
			}`,
			"POST /api/v2/issues/{key}/artifacts": `{"x-cli": {"bindings": [{"path": "artifact upload", "bind": [{"in": "body", "name": "file", "flag": "--file"}], "examples": ["artifact upload --file spec.md", "artifact upload --file log.txt"]}]}}`,
			"GET /api/v2/openapi":                 `{"x-cli": {"no_command": "program-only:document"}}`,
			"GET /api/v2/delivery/measures":       `{"x-cli": {"no_command": "program-only:delivery"}}`,
			"GET /api/v2/delivery/timeline":       `{"x-cli": {"bindings": [{"path": "delivery list", "bind": [{"in": "query", "name": "q", "flag": "--search"}, {"in": "query", "name": "session", "flag": "--session"}], "examples": ["delivery list --search deploy", "delivery list --session s1"]}]}}`,
			"DELETE /api/v2/comments/{id}":        `{"x-data-checks": [{"check": "author only", "input": {"in": "path", "name": "id"}, "code": "NOT_AUTHOR"}]}`,
			"GET /api/v2/issues/{key}/comments":   `{"x-cli": {"bindings": [{"path": "comment list", "bind": [{"in": "path", "name": "key", "flag": "--issue"}], "variant": {"target_flag": "--issue", "flags": ["--issue", "--artifact-filter"], "output": "issue comments"}, "examples": ["comment list --issue ACME-1", "comment list --issue ACME-2"]}]}}`,
			"GET /api/v2/artifacts/{id}/comments": `{"x-cli": {"bindings": [{"path": "comment list", "bind": [{"in": "path", "name": "id", "flag": "--artifact"}], "variant": {"target_flag": "--artifact", "flags": ["--artifact"], "output": "artifact comments"}, "examples": ["comment list --artifact a1", "comment list --artifact a2"]}]}}`,
		} {
			assertCLIJSON(t, name, operations[name], []byte(want))
		}
		legacy := cliMemberOperations(t, apiV1, servedAt(apiV1, routes))
		for _, name := range []string{"PATCH /api/v1/comments/{id}", "GET /api/v1/delivery/measures", "GET /api/v1/delivery/timeline"} {
			assertCLIJSON(t, name, legacy[name], []byte("{}"))
		}
		if !t.Failed() {
			cliMembersFixture(t, operations)
		}
	})

	t.Run("both", func(t *testing.T) {
		row := cliInputRow()
		row.NoCommand = "program-only:test"
		assertCLIFault(t, mountRow(row), "CLI and NoCommand")
	})

	t.Run("undeclared-input", func(t *testing.T) {
		for _, test := range []struct {
			// name identifies the declaration whose inputs the case reads.
			name string
			// change gives the command the input under test.
			change func(*routeRow)
			// fault is the diagnostic fragment, or empty for a valid input.
			fault string
		}{
			{"path", func(r *routeRow) { r.CLI[0].Bind = []cliBind{{cliInput: cliInput{partPath, "key"}, Item: true}} }, `path input "key"`},
			{"query", func(r *routeRow) { r.CLI[0].Bind = []cliBind{{cliInput: cliInput{partQuery, "q"}, Flag: "--search"}} }, `query input "q"`},
			{"delivery-query", func(r *routeRow) {
				r.OfINFRA979, r.Query = true, deliveryWindowQuery{}
				r.CLI[0].Bind = []cliBind{{cliInput: cliInput{partQuery, "search"}, Flag: "--search"}}
			}, `query input "search"`},
			{"body", func(r *routeRow) { r.CLI[0].Bind = []cliBind{{cliInput: cliInput{partBody, "title"}, Item: true}} }, `body input "title"`},
			{"fixed-body", func(r *routeRow) { r.CLI[0].Fixed = []cliFixed{{cliInput{partBody, "title"}, "new"}} }, `body input "title"`},
			{"no-body", func(r *routeRow) {
				r.Body = requestBody{}
				r.CLI[0].Bind = []cliBind{{cliInput: cliInput{partBody, "body"}, Item: true}}
			}, `body input "body"`},
			{"opaque-body", func(r *routeRow) {
				r.Body = requestBody{Kind: bodyBytes, Opaque: "The request contains file bytes."}
				r.CLI[0].Bind = []cliBind{{cliInput: cliInput{partBody, "body"}, Item: true}}
			}, `body input "body"`},
			{"other-state-arm", func(r *routeRow) { selectCLIArm(r, partBody, "state", "open", "reason") }, `body input "reason"`},
			{"selected-state-arm", func(r *routeRow) { selectCLIArm(r, partBody, "state", "closed", "reason") }, ""},
			{"unknown-state", func(r *routeRow) {
				selectCLIArm(r, partBody, "state", "missing", "reason")
				r.CLI[0].Bind = nil
			}, `state "missing"`},
			{"other-kind-arm", func(r *routeRow) { selectCLIArm(r, partPath, "kind", "open", "reason") }, `body input "reason"`},
			{"selected-kind-arm", func(r *routeRow) { selectCLIArm(r, partPath, "kind", "closed", "reason") }, ""},
			{"unknown-path-kind", func(r *routeRow) {
				selectCLIArm(r, partPath, "kind", "missing", "reason")
				r.CLI[0].Bind = nil
			}, `kind "missing"`},
			{"other-body-kind-arm", func(r *routeRow) { selectCLIArm(r, partBody, "kind", "open", "reason") }, `body input "reason"`},
			{"selected-body-kind-arm", func(r *routeRow) { selectCLIArm(r, partBody, "kind", "closed", "reason") }, ""},
			{"unknown-body-kind", func(r *routeRow) {
				selectCLIArm(r, partBody, "kind", "missing", "reason")
				r.CLI[0].Bind = nil
			}, `kind "missing"`},
			{"data-check", func(r *routeRow) {
				r.DataChecks = []dataCheck{{"author only", cliInput{partPath, "key"}, apicode.NotAuthor.Name()}}
			}, `path input "key"`},
			{"empty-check", func(r *routeRow) {
				r.DataChecks = []dataCheck{{"", cliInput{partPath, "id"}, apicode.NotAuthor.Name()}}
			}, "empty check"},
			{"empty-code", func(r *routeRow) { r.DataChecks = []dataCheck{{"author only", cliInput{partPath, "id"}, ""}} }, "empty code"},
		} {
			t.Run(test.name, func(t *testing.T) {
				row := cliInputRow()
				test.change(&row)
				assertCLIFault(t, mountRow(row), test.fault)
			})
		}
	})

	t.Run("long-path", func(t *testing.T) {
		for _, path := range []string{"a b c d", "", "issue  view", "issue\tview"} {
			row := cliInputRow()
			row.CLI[0].Path = path
			assertCLIFault(t, mountRow(row), "command path")
		}
	})

	t.Run("shared-path", func(t *testing.T) {
		for _, test := range []struct {
			// name identifies the kind of path conflict.
			name string
			// sameRow puts both bindings on one operation instead of two.
			sameRow bool
			// left and right are the selectors each binding states, if any.
			left, right *cliVariant
		}{
			{"two-rows", false, nil, nil},
			{"one-row", true, nil, nil},
			{"same-flag", false, &cliVariant{TargetFlag: "--issue"}, &cliVariant{TargetFlag: "--issue"}},
			{"empty-flag", false, &cliVariant{TargetFlag: "--issue"}, &cliVariant{}},
		} {
			t.Run(test.name, func(t *testing.T) {
				left, right := cliInputRow(), cliInputRow()
				left.CLI[0].Path, right.CLI[0].Path = "issue view", "issue view"
				left.CLI[0].Variant, right.CLI[0].Variant = test.left, test.right
				if test.sameRow {
					left.CLI = append(left.CLI, right.CLI...)
					assertCLIFault(t, mountRow(left), "issue view")
					return
				}
				right.Pattern = "/other/{id}"
				assertCLIFault(t, append(mountRow(left), mountRow(right)...), "issue view")
			})
		}
	})

	t.Run("examples", func(t *testing.T) {
		for _, examples := range [][]string{nil, {"comment update first"}, {"comment update first", ""}} {
			row := cliInputRow()
			row.CLI[0].Examples = examples
			assertCLIFault(t, mountRow(row), "examples")
		}
	})

	t.Run("bind-target", func(t *testing.T) {
		for _, bind := range []cliBind{
			{cliInput: cliInput{partBody, "body"}, Item: true, Flag: "--body"},
			{cliInput: cliInput{partBody, "body"}},
		} {
			row := cliInputRow()
			row.CLI[0].Bind = []cliBind{bind}
			assertCLIFault(t, mountRow(row), "item or flag")
		}
	})
}

// cliInputRow makes a valid binding on a JSON write. Each refusal test changes only the input
// or binding fact it is checking, and the same write supplies the fixture's richest operation.
func cliInputRow() routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/comments/{id}", Shape: routeShape{Status: http.StatusNoContent},
		Query: struct {
			// Limit is the query key a binding can fix to a JSON number.
			Limit int `query:"limit"`
		}{},
		Body: requestBody{Kind: bodyJSON, Type: struct {
			// Body is a JSON member that may take the command's positional argument.
			Body string `json:"body"`
		}{}},
		CLI: []cliBinding{{Path: "comment update", Examples: []string{"comment update first", "comment update second"}}},
	}
}

// selectCLIArm gives a binding a fixed discriminator and one bound body member, so the test
// can give the same member to the arm that declares it and to an arm that does not.
func selectCLIArm(row *routeRow, in requestPart, name, value, member string) {
	kind := bodyStateUnion
	if name == "kind" {
		kind = bodyKindUnion
	}
	if in == partPath {
		row.Pattern += "/{kind}"
	}
	row.Body = requestBody{Kind: kind, Arms: map[string]any{
		"open": struct{}{},
		"closed": struct {
			// Reason is declared on closed, not on the other arm.
			Reason string `json:"reason"`
		}{},
	}}
	row.CLI[0].Fixed = []cliFixed{{cliInput{in, name}, value}}
	row.CLI[0].Bind = []cliBind{{cliInput: cliInput{partBody, member}, Flag: "--reason"}}
}

// mountedCLIFixtureRows mounts rows that give the emitter each extension shape, including an
// undecoded route and both variants of one command. The paths match operations the TypeScript
// test can annotate in the committed document.
func mountedCLIFixtureRows() []apiRoute {
	shape := routeShape{Status: http.StatusNoContent}
	check := []dataCheck{{"author only", cliInput{partPath, "id"}, apicode.NotAuthor.Name()}}
	update := cliInputRow()
	update.CLI[0].Fixed = []cliFixed{{cliInput{partQuery, "limit"}, 3}}
	update.CLI[0].Bind = []cliBind{
		{cliInput: cliInput{partPath, "id"}, Flag: "--comment"},
		{cliInput: cliInput{partQuery, "session"}, Flag: "--session"},
		{cliInput: cliInput{partBody, "body"}, Item: true},
	}
	update.CLI[0].Examples = []string{"comment update new --comment c1", "comment update revised --comment c2", "comment update today --comment c3"}
	update.CLI[0].Text = []string{"id", "body"}
	update.CLI[0].Complete = []cliCompletion{{"--comment", "GET /api/v2/issues/{key}/comments"}}
	update.DataChecks = check

	var routes []apiRoute
	for _, row := range []routeRow{
		update,
		{Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Versions: onlyV2, Shape: shape,
			Body: requestBody{Kind: bodyUpload, Type: jsonArtifactUpload{}}, CLI: []cliBinding{{
				Path: "artifact upload", Bind: []cliBind{{cliInput: cliInput{partBody, "file"}, Flag: "--file"}},
				Examples: []string{"artifact upload --file spec.md", "artifact upload --file log.txt"},
			}}},
		{Method: http.MethodGet, Pattern: "/openapi", Versions: onlyV2, Shape: shape, NoCommand: "program-only:document"},
		{Method: http.MethodGet, Pattern: "/delivery/measures", OfINFRA979: true, Shape: shape, NoCommand: "program-only:delivery"},
		{Method: http.MethodGet, Pattern: "/delivery/timeline", OfINFRA979: true, Query: deliveryWindowQuery{}, Shape: shape,
			CLI: []cliBinding{{Path: "delivery list", Bind: []cliBind{
				{cliInput: cliInput{partQuery, "q"}, Flag: "--search"},
				{cliInput: cliInput{partQuery, "session"}, Flag: "--session"},
			}, Examples: []string{"delivery list --search deploy", "delivery list --session s1"}}}},
		{Method: http.MethodDelete, Pattern: "/comments/{id}", Versions: onlyV2, Shape: shape, DataChecks: check},
		{Method: http.MethodGet, Pattern: "/issues/{key}/comments", Versions: onlyV2, Shape: shape, CLI: []cliBinding{{
			Path: "comment list", Bind: []cliBind{{cliInput: cliInput{partPath, "key"}, Flag: "--issue"}},
			Variant:  &cliVariant{TargetFlag: "--issue", Flags: []string{"--issue", "--artifact-filter"}, Output: "issue comments"},
			Examples: []string{"comment list --issue ACME-1", "comment list --issue ACME-2"},
		}}},
		{Method: http.MethodGet, Pattern: "/artifacts/{id}/comments", Versions: onlyV2, Shape: shape, CLI: []cliBinding{{
			Path: "comment list", Bind: []cliBind{{cliInput: cliInput{partPath, "id"}, Flag: "--artifact"}},
			Variant:  &cliVariant{TargetFlag: "--artifact", Flags: []string{"--artifact"}, Output: "artifact comments"},
			Examples: []string{"comment list --artifact a1", "comment list --artifact a2"},
		}}},
	} {
		routes = append(routes, mountRow(row)...)
	}
	return routes
}

// assertCLIFault requires one diagnostic for the given fault, naming every /api/v2 row involved,
// or no fault when the command is valid. A /api/v1 mount is not a second command.
func assertCLIFault(t *testing.T, routes []apiRoute, want string) {
	t.Helper()
	faults := validateCLIMetadata(routes)
	if want == "" {
		if len(faults) != 0 {
			t.Fatalf("valid command metadata refused: %v", faults)
		}
		return
	}
	if len(faults) != 1 || !strings.Contains(faults[0], want) {
		t.Fatalf("faults = %v, want one fault containing %q", faults, want)
	}
	for _, route := range routes {
		if name := route.Method + " " + route.Pattern; route.Version == apiV2 && !strings.Contains(faults[0], name) {
			t.Errorf("fault %q does not name %s", faults[0], name)
		}
	}
}

func cliMemberOperations(t *testing.T, version apiVersion, routes []apiRoute) map[string]map[string]json.RawMessage {
	t.Helper()
	emitter, spec, err := openAPIDocumentFor(version, routes)
	if err != nil {
		t.Fatal(err)
	}
	if len(emitter.failures) > 0 {
		t.Fatalf("emit /api/v%d: %v", version, emitter.failures)
	}
	raw, err := encodeOpenAPISpec(version, spec)
	if err != nil {
		t.Fatal(err)
	}
	return readCLIMemberOperations(t, version, raw, len(routes))
}

// readCLIMemberOperations keeps even operations with neither command extension, so absence is
// distinguishable from null.
func readCLIMemberOperations(t *testing.T, version apiVersion, raw []byte, routeCount int) map[string]map[string]json.RawMessage {
	t.Helper()
	var document struct {
		// Paths holds each operation's wire fields, so the test can inspect arbitrary extensions.
		Paths map[string]map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("read the emitted /api/v%d document: %v", version, err)
	}
	operations := make(map[string]map[string]json.RawMessage, routeCount)
	for pattern, item := range document.Paths {
		for method, operation := range item {
			members := map[string]json.RawMessage{}
			for _, key := range []string{"x-cli", "x-data-checks"} {
				if member, ok := operation[key]; ok {
					members[key] = member
				}
			}
			operations[strings.ToUpper(method)+" "+pattern] = members
		}
	}
	return operations
}

// assertCLIJSON compares extension values and member presence independently of JSON key order.
func assertCLIJSON(t *testing.T, name string, got map[string]json.RawMessage, want []byte) {
	t.Helper()
	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var actual, expected any
	if err := json.Unmarshal(encoded, &actual); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Errorf("%s: command metadata = %s, want %s", name, encoded, want)
	}
}

// cliMembersFixture writes or compares the emitter's extension bytes by operation. The
// generator reads the committed file, so -update writes those bytes rather than the test's literals.
func cliMembersFixture(t *testing.T, operations map[string]map[string]json.RawMessage) {
	t.Helper()
	path := filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-openapi-v2-cli-members.json")
	raw, err := json.MarshalIndent(operations, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	if *updateFixtures {
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Errorf("the emitter's command metadata differs from %s; rerun with -update after checking the change", path)
	}
}
