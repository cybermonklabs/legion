package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
)

func TestRouteCLIMetadataValidationAndEmission(t *testing.T) {
	t.Parallel()

	t.Run("composed-table", func(t *testing.T) {
		routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
		for _, fault := range validateCLIMetadata(routes) {
			t.Error(fault)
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
			"GET /api/v2/settings/delivery":       `{"x-cli": {"no_command": "program-only:delivery"}}`,
			"GET /api/v2/delivery-rank":           `{"x-cli": {"bindings": [{"path": "delivery list", "bind": [{"in": "query", "name": "q", "flag": "--search"}, {"in": "query", "name": "session", "flag": "--session"}], "examples": ["delivery list --search deploy", "delivery list --session s1"]}]}}`,
			"DELETE /api/v2/comments/{id}":        `{"x-data-checks": [{"check": "author only", "input": {"in": "path", "name": "id"}, "code": "NOT_AUTHOR"}]}`,
			"GET /api/v2/issues/{key}/comments":   `{"x-cli": {"bindings": [{"path": "comment list", "bind": [{"in": "path", "name": "key", "flag": "--issue"}], "variant": {"target_flag": "--issue", "flags": ["--issue", "--artifact-filter"], "output": "issue comments"}, "examples": ["comment list --issue ACME-1", "comment list --issue ACME-2"]}]}}`,
			"GET /api/v2/artifacts/{id}/comments": `{"x-cli": {"bindings": [{"path": "comment list", "bind": [{"in": "path", "name": "id", "flag": "--artifact"}], "variant": {"target_flag": "--artifact", "flags": ["--artifact"], "output": "artifact comments"}, "examples": ["comment list --artifact a1", "comment list --artifact a2"]}]}}`,
		} {
			assertCLIJSON(t, name, operations[name], []byte(want))
		}
		legacy := cliMemberOperations(t, apiV1, servedAt(apiV1, routes))
		for _, name := range []string{"PATCH /api/v1/comments/{id}", "GET /api/v1/settings/delivery", "GET /api/v1/delivery-rank"} {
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
			name   string
			change func(*routeRow)
			fault  string
		}{
			{"path", func(r *routeRow) {
				r.CLI[0].Bind = []CLIBind{{CLIInput: CLIInput{In: PartPath, Name: "key"}, Item: true}}
			}, `path input "key"`},
			{"query", func(r *routeRow) {
				r.CLI[0].Bind = []CLIBind{{CLIInput: CLIInput{In: PartQuery, Name: "q"}, Flag: "--search"}}
			}, `query input "q"`},
			{"delivery-query", func(r *routeRow) {
				r.OfINFRA979, r.Query = true, cliRankQuery{}
				r.CLI[0].Bind = []CLIBind{{CLIInput: CLIInput{In: PartQuery, Name: "search"}, Flag: "--search"}}
			}, `query input "search"`},
			{"body", func(r *routeRow) {
				r.CLI[0].Bind = []CLIBind{{CLIInput: CLIInput{In: PartBody, Name: "title"}, Item: true}}
			}, `body input "title"`},
			{"fixed-body", func(r *routeRow) {
				r.CLI[0].Fixed = []CLIFixed{{CLIInput: CLIInput{In: PartBody, Name: "title"}, Value: "new"}}
			}, `body input "title"`},
			{"no-body", func(r *routeRow) {
				r.Body = requestBody{}
				r.CLI[0].Bind = []CLIBind{{CLIInput: CLIInput{In: PartBody, Name: "body"}, Item: true}}
			}, `body input "body"`},
			{"opaque-body", func(r *routeRow) {
				r.Body = requestBody{Kind: BodyBytes, Opaque: "The request contains file bytes."}
				r.CLI[0].Bind = []CLIBind{{CLIInput: CLIInput{In: PartBody, Name: "body"}, Item: true}}
			}, `body input "body"`},
			{"other-state-arm", func(r *routeRow) { selectCLIArm(r, PartBody, "state", "open", "reason") }, `body input "reason"`},
			{"selected-state-arm", func(r *routeRow) { selectCLIArm(r, PartBody, "state", "closed", "reason") }, ""},
			{"unknown-state", func(r *routeRow) {
				selectCLIArm(r, PartBody, "state", "missing", "reason")
				r.CLI[0].Bind = nil
			}, `state "missing"`},
			{"other-kind-arm", func(r *routeRow) { selectCLIArm(r, PartPath, "kind", "open", "reason") }, `body input "reason"`},
			{"selected-kind-arm", func(r *routeRow) { selectCLIArm(r, PartPath, "kind", "closed", "reason") }, ""},
			{"unknown-path-kind", func(r *routeRow) {
				selectCLIArm(r, PartPath, "kind", "missing", "reason")
				r.CLI[0].Bind = nil
			}, `kind "missing"`},
			{"other-body-kind-arm", func(r *routeRow) { selectCLIArm(r, PartBody, "kind", "open", "reason") }, `body input "reason"`},
			{"selected-body-kind-arm", func(r *routeRow) { selectCLIArm(r, PartBody, "kind", "closed", "reason") }, ""},
			{"unknown-body-kind", func(r *routeRow) {
				selectCLIArm(r, PartBody, "kind", "missing", "reason")
				r.CLI[0].Bind = nil
			}, `kind "missing"`},
			{"data-check", func(r *routeRow) {
				r.DataChecks = []dataCheck{{Check: "author only", Input: CLIInput{In: PartPath, Name: "key"}, Code: apicode.NotAuthor.Name()}}
			}, `path input "key"`},
			{"empty-check", func(r *routeRow) {
				r.DataChecks = []dataCheck{{Check: "", Input: CLIInput{In: PartPath, Name: "id"}, Code: apicode.NotAuthor.Name()}}
			}, "empty check"},
			{"empty-code", func(r *routeRow) {
				r.DataChecks = []dataCheck{{Check: "author only", Input: CLIInput{In: PartPath, Name: "id"}, Code: ""}}
			}, "empty code"},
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
			name        string
			sameRow     bool
			left, right *CLIVariant
		}{
			{"two-rows", false, nil, nil},
			{"one-row", true, nil, nil},
			{"same-flag", false, &CLIVariant{TargetFlag: "--issue"}, &CLIVariant{TargetFlag: "--issue"}},
			{"empty-flag", false, &CLIVariant{TargetFlag: "--issue"}, &CLIVariant{}},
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
		for _, bind := range []CLIBind{
			{CLIInput: CLIInput{In: PartBody, Name: "body"}, Item: true, Flag: "--body"},
			{CLIInput: CLIInput{In: PartBody, Name: "body"}},
		} {
			row := cliInputRow()
			row.CLI[0].Bind = []CLIBind{bind}
			assertCLIFault(t, mountRow(row), "item or flag")
		}
	})
}

func cliInputRow() routeRow {
	return routeRow{
		Method: http.MethodPatch, Pattern: "/comments/{id}", Shape: routeShape{Status: http.StatusNoContent},
		Query: struct {
			Limit int `query:"limit"`
		}{},
		Body: requestBody{Kind: bodyJSON, Type: struct {
			Body string `json:"body"`
		}{}},
		CLI: []cliBinding{{Path: "comment update", Examples: []string{"comment update first", "comment update second"}}},
	}
}

func selectCLIArm(row *routeRow, in requestPart, name, value, member string) {
	kind := bodyStateUnion
	if name == "kind" {
		kind = bodyKindUnion
	}
	if in == PartPath {
		row.Pattern += "/{kind}"
	}
	row.Body = requestBody{Kind: kind, Arms: map[string]any{
		"open": struct{}{},
		"closed": struct {
			Reason string `json:"reason"`
		}{},
	}}
	row.CLI[0].Fixed = []CLIFixed{{CLIInput: CLIInput{In: in, Name: name}, Value: value}}
	row.CLI[0].Bind = []CLIBind{{CLIInput: CLIInput{In: PartBody, Name: member}, Flag: "--reason"}}
}

func mountedCLIFixtureRows() []apiRoute {
	shape := routeShape{Status: http.StatusNoContent}
	check := []dataCheck{{Check: "author only", Input: CLIInput{In: PartPath, Name: "id"}, Code: apicode.NotAuthor.Name()}}
	update := cliInputRow()
	update.CLI[0].Fixed = []CLIFixed{{CLIInput: CLIInput{In: PartQuery, Name: "limit"}, Value: 3}}
	update.CLI[0].Bind = []CLIBind{
		{CLIInput: CLIInput{In: PartPath, Name: "id"}, Flag: "--comment"},
		{CLIInput: CLIInput{In: PartQuery, Name: "session"}, Flag: "--session"},
		{CLIInput: CLIInput{In: PartBody, Name: "body"}, Item: true},
	}
	update.CLI[0].Examples = []string{"comment update new --comment c1", "comment update revised --comment c2", "comment update today --comment c3"}
	update.CLI[0].Text = []string{"id", "body"}
	update.CLI[0].Complete = []CLICompletion{{Flag: "--comment", Operation: "GET /api/v2/issues/{key}/comments"}}
	update.DataChecks = check

	var routes []apiRoute
	for _, row := range []routeRow{
		update,
		{Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Versions: onlyV2, Shape: shape,
			Body: requestBody{Kind: bodyUpload, Type: jsonArtifactUpload{}}, CLI: []cliBinding{{
				Path: "artifact upload", Bind: []CLIBind{{CLIInput: CLIInput{In: PartBody, Name: "file"}, Flag: "--file"}},
				Examples: []string{"artifact upload --file spec.md", "artifact upload --file log.txt"},
			}}},
		{Method: http.MethodGet, Pattern: "/openapi", Versions: onlyV2, Shape: shape, NoCommand: "program-only:document"},
		{Method: http.MethodGet, Pattern: "/settings/delivery", OfINFRA979: true, Shape: shape, NoCommand: "program-only:delivery"},
		{Method: http.MethodGet, Pattern: "/delivery-rank", OfINFRA979: true, Query: cliRankQuery{}, Shape: shape,
			CLI: []cliBinding{{Path: "delivery list", Bind: []CLIBind{
				{CLIInput: CLIInput{In: PartQuery, Name: "q"}, Flag: "--search"},
				{CLIInput: CLIInput{In: PartQuery, Name: "session"}, Flag: "--session"},
			}, Examples: []string{"delivery list --search deploy", "delivery list --session s1"}}}},
		{Method: http.MethodDelete, Pattern: "/comments/{id}", Versions: onlyV2, Shape: shape, DataChecks: check},
		{Method: http.MethodGet, Pattern: "/issues/{key}/comments", Versions: onlyV2, Shape: shape, CLI: []cliBinding{{
			Path: "comment list", Bind: []CLIBind{{CLIInput: CLIInput{In: PartPath, Name: "key"}, Flag: "--issue"}},
			Variant:  &CLIVariant{TargetFlag: "--issue", Flags: []string{"--issue", "--artifact-filter"}, Output: "issue comments"},
			Examples: []string{"comment list --issue ACME-1", "comment list --issue ACME-2"},
		}}},
		{Method: http.MethodGet, Pattern: "/artifacts/{id}/comments", Versions: onlyV2, Shape: shape, CLI: []cliBinding{{
			Path: "comment list", Bind: []CLIBind{{CLIInput: CLIInput{In: PartPath, Name: "id"}, Flag: "--artifact"}},
			Variant:  &CLIVariant{TargetFlag: "--artifact", Flags: []string{"--artifact"}, Output: "artifact comments"},
			Examples: []string{"comment list --artifact a1", "comment list --artifact a2"},
		}}},
	} {
		routes = append(routes, mountRow(row)...)
	}
	return routes
}

type cliRankQuery struct {
	Q       string   `query:"q"`
	Session []string `query:"session"`
}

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

func readCLIMemberOperations(t *testing.T, version apiVersion, raw []byte, routeCount int) map[string]map[string]json.RawMessage {
	t.Helper()
	var document struct {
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
