package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// An interface assertion keeps the old API buildable. Only the real server can satisfy it;
// the test does not provide an implementation of the type reader.
type goingReadTypeTestPort interface {
	goingReadType(context.Context, model.Actor, json.RawMessage) (agentwire.CallAnswer, error)
}

type goingTypeTestField struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

type goingTypeTestRelation struct {
	Kind string `json:"kind"`
	To   string `json:"to"`
}

type goingTypeTestSchema struct {
	Type       string                  `json:"type"`
	Fields     []goingTypeTestField    `json:"fields"`
	Relations  []goingTypeTestRelation `json:"relations"`
	Blocks     []string                `json:"blocks"`
	KnownTypes []string                `json:"known_types"`
}

func goingTypeReaderForTest(t *testing.T, server *server) goingReadTypeTestPort {
	t.Helper()
	reader, ok := any(server).(goingReadTypeTestPort)
	if !ok {
		t.Fatal("the server has no standalone read_type port")
	}
	return reader
}

func readGoingTypeForTest(t *testing.T, reader goingReadTypeTestPort, caller model.Actor, kind string) (goingTypeTestSchema, []byte) {
	t.Helper()
	arguments, err := json.Marshal(map[string]string{"type": kind})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := reader.goingReadType(t.Context(), caller, arguments)
	if err != nil || answer.Status != http.StatusOK || answer.Cut || !json.Valid(answer.Body) {
		t.Fatalf("read_type %q: %d, cut=%t, body=%s, err=%v", kind, answer.Status, answer.Cut, answer.Body, err)
	}
	decode := json.NewDecoder(bytes.NewReader(answer.Body))
	decode.DisallowUnknownFields()
	var schema goingTypeTestSchema
	if err := decode.Decode(&schema); err != nil {
		t.Fatalf("read_type %q returned something other than a schema: %v", kind, err)
	}
	return schema, answer.Body
}

func goingTypeTestActor(t *testing.T, server *server, login string) model.Actor {
	t.Helper()
	actor, human, err := server.optionalActor(newDispatchRequest(t, http.MethodGet, "/api/v1/people", nil, login))
	if err != nil || !human {
		t.Fatalf("resolve signed-in person %s: human=%t, err=%v", login, human, err)
	}
	return actor
}

func TestReadTypeMatchesTheRegistry(t *testing.T) {
	// Not parallel: pmdoctest.UseBlockSchema and the generated toolspec entry are process-wide.
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
	handler, _, _, server := newRegisteredTestServer(t, testServerOptions{})
	alice := goingTypeTestActor(t, server, "alice")
	live, body := readBlockSchemaRoute(t, handler)
	var installed pmdoc.BlockSchema
	if err := json.Unmarshal(body, &installed); err != nil {
		t.Fatal(err)
	}
	var blockNames []string
	for _, block := range installed.Types {
		blockNames = append(blockNames, block.Name)
	}
	if !slices.Contains(blockNames, "claim") {
		t.Fatal("public schema did not see the test-installed block")
	}
	storeAt := slices.IndexFunc(live.StoreTypes, func(typ storeTypeRead) bool { return typ.Name == "interaction" })
	if storeAt < 0 || len(live.StoreTypes[storeAt].Attributes) == 0 {
		t.Fatal("public schema did not read the store's interaction attributes")
	}

	issueTool, ok := goingtools.Lookup("dispatch_issue_update")
	if !ok || len(issueTool.Routes) == 0 || !slices.Contains(issueTool.Routes[0].Relations, "child_of") {
		t.Fatal("live issue update metadata does not declare the issue parent relation")
	}
	docTool, ok := goingtools.Lookup("dispatch_doc_edit")
	if !ok || len(docTool.Routes) == 0 {
		t.Fatal("live document edit metadata is not bound")
	}
	reader := goingTypeReaderForTest(t, server)
	issue, _ := readGoingTypeForTest(t, reader, alice, "issue")
	document, _ := readGoingTypeForTest(t, reader, alice, "document")
	if issue.Type != "issue" || document.Type != "document" {
		t.Fatalf("wrong type: issue=%q, document=%q", issue.Type, document.Type)
	}
	assertToolField := func(schema goingTypeTestSchema, tool goingtools.Tool, name string) {
		t.Helper()
		at := slices.IndexFunc(tool.Spec.Arguments, func(arg toolspec.ToolField) bool { return arg.Name == name })
		if at < 0 {
			t.Fatalf("%s does not declare %s", tool.Spec.Name, name)
		}
		arg := tool.Spec.Arguments[at]
		want := goingTypeTestField{arg.Name, string(arg.Kind), arg.Required}
		if !slices.Contains(schema.Fields, want) {
			t.Errorf("%s fields do not contain %+v from %s: %+v", schema.Type, want, tool.Spec.Name, schema.Fields)
		}
	}
	assertToolField(issue, issueTool, "priority")
	assertToolField(issue, issueTool, "parent")
	assertToolField(document, docTool, "ops")
	if !slices.Contains(issue.Relations, goingTypeTestRelation{"child_of", "issue"}) {
		t.Errorf("issue relations lost the registered parent target: %+v", issue.Relations)
	}
	for _, kind := range docTool.Routes[0].Relations {
		if !slices.ContainsFunc(document.Relations, func(relation goingTypeTestRelation) bool { return relation.Kind == kind && relation.To != "" }) {
			t.Errorf("document relations lost target for registered relation %q: %+v", kind, document.Relations)
		}
	}
	if !slices.Equal(sortedGoingTypeNames(document.Blocks), sortedGoingTypeNames(blockNames)) {
		t.Errorf("document blocks = %v, want installed types %v", document.Blocks, blockNames)
	}
	interaction, _ := readGoingTypeForTest(t, reader, alice, "interaction")
	var wantFields []goingTypeTestField
	for _, attribute := range live.StoreTypes[storeAt].Attributes {
		wantFields = append(wantFields, goingTypeTestField{Name: attribute.Name, Type: attribute.Kind})
	}
	if interaction.Type != "interaction" || len(interaction.Fields) != len(wantFields) {
		t.Errorf("interaction schema = %+v, want store fields %+v", interaction, wantFields)
	}
	for _, field := range wantFields {
		if !slices.Contains(interaction.Fields, field) {
			t.Errorf("interaction missing store field %+v", field)
		}
	}

	// Change the actual generated table's live entry after the first read. A copied schema, a
	// cache of Lookup at boot, or an answer that drops the field kind or required bit fails.
	const plantedName = "x2_planted_route_field"
	at := slices.IndexFunc(toolspec.DispatchTools, func(tool toolspec.DispatchTool) bool { return tool.Name == issueTool.Spec.Name })
	if at < 0 || slices.ContainsFunc(issue.Fields, func(field goingTypeTestField) bool { return field.Name == plantedName }) {
		t.Fatal("generated-field control needs a live entry and a field absent from the original answer")
	}
	entry := &toolspec.DispatchTools[at]
	original := entry.Arguments
	testcleanup.Add(t, func() { entry.Arguments = original })
	entry.Arguments = append(slices.Clone(original), toolspec.ToolField{Name: plantedName, Kind: toolspec.ToolFieldNumber, Required: true})
	changedTool, ok := goingtools.Lookup(entry.Name)
	if !ok || !slices.ContainsFunc(changedTool.Spec.Arguments, func(field toolspec.ToolField) bool { return field.Name == plantedName }) {
		t.Fatal("live registry did not see the changed generated field")
	}
	changed, _ := readGoingTypeForTest(t, reader, alice, "issue")
	assertToolField(changed, changedTool, plantedName)

	unknown, _ := readGoingTypeForTest(t, reader, alice, "not_a_registered_type_x2")
	var known []string
	for _, typ := range live.StoreTypes {
		known = append(known, typ.Name)
	}
	known = append(known, "issue", "document")
	for _, kind := range known {
		if !slices.Contains(unknown.KnownTypes, kind) {
			t.Errorf("unknown-type answer is missing the registered type %q: %v", kind, unknown.KnownTypes)
		}
	}
	if unknown.Type != "" || len(unknown.Fields) != 0 || len(unknown.Relations) != 0 || len(unknown.Blocks) != 0 {
		t.Errorf("unknown type returned a schema instead of the known types: %+v", unknown)
	}
	if _, err := reader.goingReadType(t.Context(), alice, json.RawMessage(`{}`)); err == nil {
		t.Error("malformed read_type without a type was not refused")
	}
}

func sortedGoingTypeNames(names []string) []string {
	names = slices.Clone(names)
	slices.Sort(names)
	return names
}

func TestReadTypeGrantsNothing(t *testing.T) {
	t.Parallel()
	handler, database, deps, server := newRegisteredTestServer(t, testServerOptions{})
	const title = "X2 private issue title"
	const text = "X2 private document contents"
	issue := createInteractionIssue(t, handler, "VAULT", title, text)
	seedMember(t, database, deps, "bob", "full", "")
	seedExec(t, database, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	alice := goingTypeTestActor(t, server, "alice")
	bob := goingTypeTestActor(t, server, "bob")
	candidate := func(login string, caller model.Actor, tool string, arguments map[string]string) (agentwire.CallAnswer, error) {
		t.Helper()
		raw, err := json.Marshal(arguments)
		if err != nil {
			t.Fatal(err)
		}
		doer := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet {
				t.Fatalf("candidate %s tried to send a write: %s %s", tool, r.Method, r.URL)
			}
			return dispatchRequest(t, handler, r.Method, r.URL.RequestURI(), nil, login).Result(), nil
		})
		return server.goingCandidateRead(t.Context(), doer, caller, tool, raw)
	}
	assertBoundaries := func() {
		t.Helper()
		for _, target := range []struct {
			tool, marker string
			arguments    map[string]string
		}{
			{"dispatch_read", title, map[string]string{"issue": issue.Key}},
			{"dispatch_doc_read", text, map[string]string{"artifact": issue.PrimaryArtifactID}},
		} {
			got, err := candidate("alice", alice, target.tool, target.arguments)
			if err != nil || got.Status != http.StatusOK || !bytes.Contains(got.Body, []byte(target.marker)) {
				t.Fatalf("owner control for %s did not see seeded data: status=%d body=%s err=%v", target.tool, got.Status, got.Body, err)
			}
			got, err = candidate("bob", bob, target.tool, target.arguments)
			if err != nil || got.Status != http.StatusNotFound || len(got.Body) != 0 {
				t.Fatalf("restricted candidate %s: status=%d body=%s err=%v", target.tool, got.Status, got.Body, err)
			}
		}
		for _, tool := range goingtools.Reads() {
			for _, route := range tool.Routes {
				if route.Method != http.MethodGet {
					t.Errorf("candidate discovery exposes %s %s via %s", route.Method, route.Pattern, tool.Spec.Name)
				}
			}
		}
		if got, err := candidate("bob", bob, "dispatch_issue_update", map[string]string{"issue": issue.Key, "title": "must not land"}); err == nil || len(got.Body) != 0 {
			t.Fatalf("candidate adapter did not refuse a real write tool: %+v, %v", got, err)
		}
	}
	assertBoundaries()
	reader := goingTypeReaderForTest(t, server)
	if answer, err := reader.goingReadType(t.Context(), model.Actor{}, json.RawMessage(`{"type":"issue"}`)); err == nil || len(answer.Body) != 0 {
		t.Fatalf("read_type returned a schema without a resolved person: status=%d body=%s err=%v", answer.Status, answer.Body, err)
	}
	for _, kind := range []string{"issue", "document"} {
		owner, _ := readGoingTypeForTest(t, reader, alice, kind)
		restricted, body := readGoingTypeForTest(t, reader, bob, kind)
		if owner.Type != kind || len(owner.Fields) == 0 || !reflect.DeepEqual(owner, restricted) {
			t.Errorf("%s schema changed with the person's access: owner=%+v restricted=%+v", kind, owner, restricted)
		}
		for _, marker := range []string{title, text, issue.Key, issue.PrimaryArtifactID} {
			if strings.Contains(string(body), marker) {
				t.Errorf("%s schema leaked a stored instance marker %q", kind, marker)
			}
		}
	}
	assertBoundaries()
}
