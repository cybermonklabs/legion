package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// Spell the wire value independently of the server's constant.
const readTypeSocketKind = "read_type"

func TestAgentSocketReadTypeMatchesTheRegistry(t *testing.T) {
	// Not parallel: both the installed block fixture and toolspec entry are process-wide.
	pmdoctest.UseBlockSchema(t, pmdoctest.BlockPointerSchema(nil))
	mux, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	client := readTypeSocketClient(t, served)
	claim := readTypeSocketClaim(t, client, mux, "alice")
	live, body := readBlockSchemaRoute(t, mux)
	var installed pmdoc.BlockSchema
	if err := json.Unmarshal(body, &installed); err != nil {
		t.Fatal(err)
	}
	var blocks []string
	for _, block := range installed.Types {
		blocks = append(blocks, block.Name)
	}
	if !slices.Contains(blocks, "claim") {
		t.Fatal("public block schema did not see the test-installed claim block")
	}

	issueTool, ok := goingtools.Lookup("dispatch_issue_update")
	if !ok || len(issueTool.Routes) == 0 || !slices.Contains(issueTool.Routes[0].Relations, "child_of") {
		t.Fatal("issue update catalog does not declare the issue parent relation")
	}
	docTool, ok := goingtools.Lookup("dispatch_doc_edit")
	if !ok || len(docTool.Routes) == 0 || len(docTool.Routes[0].Relations) == 0 {
		t.Fatal("document edit catalog has no routes with relations")
	}
	assertFields := func(schema goingTypeTestSchema, tool goingtools.Tool) {
		t.Helper()
		var want []goingTypeTestField
		for _, field := range tool.Spec.Arguments {
			want = append(want, goingTypeTestField{Name: field.Name, Type: string(field.Kind), Required: field.Required})
		}
		if len(want) == 0 || len(schema.Fields) != len(want) {
			t.Fatalf("%s fields = %+v, want %+v from %s", schema.Type, schema.Fields, want, tool.Spec.Name)
		}
		for _, field := range want {
			if !slices.Contains(schema.Fields, field) {
				t.Errorf("%s schema lost field %+v from %s", schema.Type, field, tool.Spec.Name)
			}
		}
	}

	issue, _ := readTypeOverSocket(t, client, claim, "issue")
	document, _ := readTypeOverSocket(t, client, claim, "document")
	if issue.Type != "issue" || document.Type != "document" {
		t.Fatalf("wrong type: issue=%q document=%q", issue.Type, document.Type)
	}
	assertFields(issue, issueTool)
	assertFields(document, docTool)
	if !slices.Contains(issue.Relations, goingTypeTestRelation{Kind: "child_of", To: "issue"}) {
		t.Errorf("issue schema lost the registered parent relation: %+v", issue.Relations)
	}
	for _, kind := range docTool.Routes[0].Relations {
		if !slices.ContainsFunc(document.Relations, func(relation goingTypeTestRelation) bool { return relation.Kind == kind && relation.To != "" }) {
			t.Errorf("document schema lost the target of registered relation %q: %+v", kind, document.Relations)
		}
	}
	if !slices.Equal(sortedGoingTypeNames(document.Blocks), sortedGoingTypeNames(blocks)) {
		t.Errorf("document blocks = %v, want installed blocks %v", document.Blocks, blocks)
	}

	const planted = "x2_socket_planted_field"
	at := slices.IndexFunc(toolspec.DispatchTools, func(tool toolspec.DispatchTool) bool { return tool.Name == issueTool.Spec.Name })
	if at < 0 || slices.ContainsFunc(issue.Fields, func(field goingTypeTestField) bool { return field.Name == planted }) {
		t.Fatal("planted-field control needs a mutable catalog entry and a field absent from the initial answer")
	}
	entry := &toolspec.DispatchTools[at]
	original := entry.Arguments
	testcleanup.Add(t, func() { entry.Arguments = original })
	entry.Arguments = append(slices.Clone(original), toolspec.ToolField{Name: planted, Kind: toolspec.ToolFieldNumber, Required: true})
	if _, err := served.deps.Store.Pool.Exec(t.Context(), "select 1"); err != nil {
		t.Fatal(err)
	}
	changed, _ := readTypeOverSocket(t, client, claim, "issue")
	if want := (goingTypeTestField{Name: planted, Type: string(toolspec.ToolFieldNumber), Required: true}); !slices.Contains(changed.Fields, want) {
		t.Errorf("live issue answer = %+v, want newly installed field %+v", changed.Fields, want)
	}

	unknown, _ := readTypeOverSocket(t, client, claim, "not_an_installed_type_x2")
	known := []string{"issue", "document"}
	for _, typ := range live.StoreTypes {
		known = append(known, typ.Name)
	}
	if unknown.Type != "" || len(unknown.Fields) != 0 || len(unknown.Relations) != 0 || len(unknown.Blocks) != 0 ||
		!slices.Equal(sortedGoingTypeNames(unknown.KnownTypes), slices.Compact(sortedGoingTypeNames(known))) {
		t.Fatalf("unknown type must return only the installed type list: got %+v, want %v", unknown, known)
	}
	absent := readTypeSocketRequest(claim, nil)
	readTypeSocketRefusal(t, client, absent, agentwire.CodeBadRequest)
	absent.Arguments = json.RawMessage(`{}`)
	readTypeSocketRefusal(t, client, absent, agentwire.CodeBadRequest)
}

func TestAgentSocketReadTypeGrantsNothing(t *testing.T) {
	t.Parallel()
	mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{})
	const title = "X2 socket private issue title"
	const text = "X2 socket private document contents"
	const attemptedTitle = "X2 socket write must not land"
	issue := createInteractionIssue(t, mux, "VAULT", title, text)
	seedMember(t, db, deps, "bob", "full", "")
	seedExec(t, db, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	client := readTypeSocketClient(t, served)
	alice := readTypeSocketClaim(t, client, mux, "alice")
	bob := readTypeSocketClaim(t, client, mux, "bob")
	assertBoundaries := func() {
		t.Helper()
		read := func(claim *agentwire.ClaimedRun) agentwire.CallAnswer {
			t.Helper()
			got, err := client.Call(t.Context(), agentwire.CallRequest{Run: claim.ID, LeaseToken: claim.LeaseToken,
				Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: readTypeSocketArgs(t, map[string]string{"issue": issue.Key})})
			if err != nil || got.Cut {
				t.Fatalf("private instance read: %+v, %v", got, err)
			}
			return got
		}
		if got := read(alice); got.Status != http.StatusOK || !bytes.Contains(got.Body, []byte(title)) || bytes.Contains(got.Body, []byte(attemptedTitle)) {
			t.Fatalf("owner control did not see the original issue: %d %s", got.Status, got.Body)
		}
		if got := read(bob); got.Status != http.StatusNotFound || bytes.Contains(got.Body, []byte(title)) || bytes.Contains(got.Body, []byte(text)) {
			t.Fatalf("restricted person received private instance: %d %s", got.Status, got.Body)
		}
		write := agentwire.CallRequest{Run: bob.ID, LeaseToken: bob.LeaseToken, Kind: agentwire.KindRoute,
			Tool: "dispatch_issue_update", Step: 1, Call: 1,
			Arguments: readTypeSocketArgs(t, map[string]string{"issue": issue.Key, "title": attemptedTitle})}
		// A write with no approved row is refused before the tool lookup, so a caller with no
		// right to write learns nothing about the server's tool table from the refusal.
		readTypeSocketRefusal(t, client, write, agentwire.CodeWriteNotApproved)
		write.Row = &agentwire.PlanRow{Plan: 1, Row: 0}
		readTypeSocketRefusal(t, client, write, agentwire.CodeWriteNotApproved)
		var unchanged string
		if err := db.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, issue.Key).Scan(&unchanged); err != nil || unchanged != title {
			t.Fatalf("stored private issue title = %q, %v; want %q", unchanged, err, title)
		}
	}
	assertBoundaries()
	for _, kind := range []string{"issue", "document"} {
		_, owner := readTypeOverSocket(t, client, alice, kind)
		schema, restricted := readTypeOverSocket(t, client, bob, kind)
		if schema.Type != kind || len(schema.Fields) == 0 || !bytes.Equal(owner, restricted) {
			t.Errorf("%s schema changed with the person's access: owner=%s restricted=%s", kind, owner, restricted)
		}
		for _, marker := range []string{title, text, issue.Key, issue.PrimaryArtifactID} {
			if bytes.Contains(restricted, []byte(marker)) || bytes.Contains(owner, []byte(marker)) {
				t.Errorf("%s schema leaked a stored instance marker %q", kind, marker)
			}
		}
	}
	assertBoundaries()
}

// Check the issue's underlying access rule on either side of the schema call,
// independently of the leased route tested by TestAgentSocketReadTypeGrantsNothing.
func TestAgentSocketReadTypeLeavesPrivateIssueAuthorityUnchanged(t *testing.T) {
	t.Parallel()
	mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{})
	const title = "X2 private issue authority control"
	const text = "X2 private document authority control"
	issue := createInteractionIssue(t, mux, "VAULT", title, text)
	seedMember(t, db, deps, "bob", "full", "")
	seedExec(t, db, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	client := readTypeSocketClient(t, served)
	bob := readTypeSocketClaim(t, client, mux, "bob")
	assertVisible := func(phase, login string, want bool) {
		t.Helper()
		viewer, err := access.Resolve(t.Context(), db.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("%s: resolve %s: %v", phase, login, err)
		}
		var visible bool
		err = db.Pool.QueryRow(t.Context(), `select `+access.IssueProjectClause("$1::text", "$2"),
			issue.Key, access.VisibilityArgument(viewer)).Scan(&visible)
		if err != nil || visible != want {
			t.Fatalf("%s: %s sees private issue = %t, %v; want %t", phase, login, visible, err, want)
		}
	}
	assertBoundaries := func(phase string, call int) {
		t.Helper()
		assertVisible(phase, "alice", true)
		assertVisible(phase, "bob", false)
		readTypeSocketRefusal(t, client, agentwire.CallRequest{Run: bob.ID, LeaseToken: bob.LeaseToken,
			Kind: agentwire.KindRoute, Tool: "dispatch_issue_update", Step: 1, Call: call, Row: &agentwire.PlanRow{Plan: 1, Row: 0},
			Arguments: readTypeSocketArgs(t, map[string]string{"issue": issue.Key, "title": "must not land"})}, agentwire.CodeWriteNotApproved)
		var storedTitle string
		if err := db.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, issue.Key).Scan(&storedTitle); err != nil || storedTitle != title {
			t.Fatalf("%s: private issue title = %q, %v; want %q", phase, storedTitle, err, title)
		}
	}
	assertBoundaries("before read_type", 1)
	for _, kind := range []string{"issue", "document"} {
		schema, body := readTypeOverSocket(t, client, bob, kind)
		if schema.Type != kind || len(schema.Fields) == 0 {
			t.Fatalf("schema call did not return the installed %s schema: %+v", kind, schema)
		}
		for _, marker := range []string{title, text, issue.Key, issue.PrimaryArtifactID} {
			if bytes.Contains(body, []byte(marker)) {
				t.Errorf("%s schema contained private instance marker %q", kind, marker)
			}
		}
	}
	_, unknown := readTypeOverSocket(t, client, bob, "not_an_installed_type_x2")
	_, privateKey := readTypeOverSocket(t, client, bob, issue.Key)
	if !bytes.Equal(privateKey, unknown) {
		t.Errorf("unknown-type reply distinguished the private issue key from a nonexistent type: %s", privateKey)
	}
	assertBoundaries("after read_type", 2)
	seedExec(t, db, "give Bob real access to VAULT", `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('VAULT', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
	assertVisible("after an explicit grant", "bob", true)
}

func TestAgentSocketReadTypeRefusesInvalidAuthority(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	client := readTypeSocketClient(t, served)
	alice := readTypeSocketClaim(t, client, mux, "alice")
	bob := readTypeSocketClaim(t, client, mux, "bob")
	req := readTypeSocketRequest(alice, json.RawMessage(`{"type":"issue"}`))
	for _, secret := range [][]byte{nil, make([]byte, agentwire.SecretSize)} {
		stranger := agentwire.Client{Path: client.Path, Secret: secret}
		readTypeSocketRefusal(t, stranger, req, agentwire.CodeUnauthorized)
	}
	foreign := req
	foreign.LeaseToken = bob.LeaseToken
	readTypeSocketRefusal(t, client, foreign, agentwire.CodeStaleLease)
	seedExec(t, db, "give Alice's grant a foreign owner", `update going_run_grants set login = 'bob' where run_id = $1`, alice.ID)
	readTypeSocketRefusal(t, client, req, agentwire.CodeGrantEnded)
	seedExec(t, db, "revoke Alice's grant", `delete from going_run_grants where run_id = $1`, alice.ID)
	readTypeSocketRefusal(t, client, req, agentwire.CodeGrantEnded)
	seedExec(t, db, "expire Bob's lease", `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, bob.ID)
	readTypeSocketRefusal(t, client, readTypeSocketRequest(bob, req.Arguments), agentwire.CodeStaleLease)

	// The same listener answers the same arguments while the caller's authority is live.
	seedExec(t, db, "restore Alice's grant", `insert into going_run_grants (run_id, kind, login) values ($1, 'header', 'alice')`, alice.ID)
	schema, _ := readTypeOverSocket(t, client, alice, "issue")
	if schema.Type != "issue" || len(schema.Fields) == 0 {
		t.Fatalf("valid authority returned no installed issue schema: %+v", schema)
	}
}

func readTypeSocketClient(t *testing.T, served *server) agentwire.Client {
	t.Helper()
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	return agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
}

func readTypeSocketClaim(t *testing.T, client agentwire.Client, mux http.Handler, login string) *agentwire.ClaimedRun {
	t.Helper()
	id := startCommandBarRun(t, mux, login)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "x2-schema"})
	if err != nil || claim.Run == nil || claim.Run.ID != id || claim.Run.LeaseToken == "" {
		t.Fatalf("claim %s = %+v, %v; want run %s with an active lease", login, claim.Run, err, id)
	}
	return claim.Run
}

func readTypeSocketArgs(t *testing.T, args map[string]string) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func readTypeSocketRequest(claim *agentwire.ClaimedRun, args json.RawMessage) agentwire.CallRequest {
	return agentwire.CallRequest{Run: claim.ID, LeaseToken: claim.LeaseToken, Kind: readTypeSocketKind, Arguments: args}
}

func readTypeOverSocket(t *testing.T, client agentwire.Client, claim *agentwire.ClaimedRun, kind string) (goingTypeTestSchema, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	answer, err := client.Call(ctx, readTypeSocketRequest(claim, readTypeSocketArgs(t, map[string]string{"type": kind})))
	if err != nil {
		t.Fatalf("authenticated read_type %q: %v", kind, err)
	}
	if answer.Status != http.StatusOK || answer.Cut || answer.ContentType != "application/json" || answer.Replayed {
		t.Fatalf("read_type %q returned an invalid call answer: %+v", kind, answer)
	}
	decode := json.NewDecoder(bytes.NewReader(answer.Body))
	decode.DisallowUnknownFields()
	var schema goingTypeTestSchema
	if err := decode.Decode(&schema); err != nil || !json.Valid(answer.Body) {
		t.Fatalf("read_type %q returned something other than a schema: %s, %v", kind, answer.Body, err)
	}
	return schema, answer.Body
}

// Client.Call discards the body of a refusal. Inspect the actual envelope so a
// server that attaches schema or domain bytes to an error cannot pass this test.
func readTypeSocketRefusal(t *testing.T, client agentwire.Client, req agentwire.CallRequest, code string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := json.Marshal(agentwire.Request{Version: agentwire.Version, Secret: client.Secret, Call: agentwire.CallCall, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", client.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := agentwire.WriteFrame(conn, frame, agentwire.RequestLimit(agentwire.CallCall)); err != nil {
		t.Fatal(err)
	}
	reply, err := agentwire.ReadFrame(conn, agentwire.AnswerLimit(agentwire.CallCall))
	if err != nil {
		t.Fatal(err)
	}
	var envelope agentwire.Answer
	if err := json.Unmarshal(reply, &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error == nil || len(envelope.Body) != 0 {
		t.Fatalf("wanted only a %s refusal, got %s", code, reply)
	}
	requireAgentCode(t, envelope.Error, code)
}
