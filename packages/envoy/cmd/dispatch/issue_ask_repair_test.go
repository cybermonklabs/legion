package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/poolguard"
)

// seedClosedBootRepair leaves the older-release condition shared by the boot repair tests.
func seedClosedBootRepair(t *testing.T, ctx context.Context, database *store.Store) (*events.Broker, string) {
	t.Helper()
	for _, query := range []string{
		`insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, closed_at) values ('TEST-1', 'TEST', 1, 'Closed issue', 'done', '{"kind":"user","id":"alice"}', 'U', now() - interval '1 hour')`,
	} {
		if _, err := database.Pool.Exec(ctx, query); err != nil {
			t.Fatalf("seed the closed issue: %v", err)
		}
	}
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, state) values ('TEST-1', '{"kind":"session","id":"planner"}', 'Still open?', 'open') returning id::text
	`).Scan(&ask); err != nil {
		t.Fatalf("seed the open ask: %v", err)
	}
	broker := events.NewBroker()
	issueKey := "TEST-1"
	closer := model.Actor{Kind: "user", ID: "alice"}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	opened := model.NewAskEventPayload(model.Ask{
		ID: ask, IssueKey: &issueKey, Author: model.Actor{Kind: "session", ID: "planner"}, Question: "Still open?", State: "open",
	}, model.ReferenceChanges{}, "")
	for _, event := range []model.Event{
		{IssueKey: &issueKey, Type: "ask.opened", Actor: model.Actor{Kind: "session", ID: "planner"}, Payload: opened},
		{IssueKey: &issueKey, Type: "issue.closed", Actor: closer, Payload: map[string]any{"key": issueKey, "status": "done"}},
	} {
		if _, err := broker.Append(ctx, tx, event); err != nil {
			t.Fatalf("append %s: %v", event.Type, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return broker, ask
}

// The boot's repair withdraws the open ask a close by an older release left on a closed issue,
// naming that close's actor, and logs its counts.
func TestRepairIssueAsksAtBootWithdrawsAndLogsItsCounts(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	broker, ask := seedClosedBootRepair(t, ctx, database)
	issueKey := "TEST-1"
	closer := model.Actor{Kind: "user", ID: "alice"}
	documents := docs.New(docs.Deps{Store: database, Events: broker})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))

	repairIssueAsks(ctx, api.Deps{Store: database, Docs: documents, Events: broker}, issueAskRepairBootTimeout)

	if out := logs.String(); !strings.Contains(out, "repaired the asks of closed and reopened issues") || !strings.Contains(out, "withdrawn=1 restored=0 swept=0") {
		t.Errorf("logged, want the counts withdrawn=1 restored=0 swept=0:\n%s", out)
	}
	var state, kind, actor string
	if err := database.Pool.QueryRow(ctx, `
		select state, resolution->>'kind', resolution->'actor'->>'id' from asks where issue_key = $1
	`, issueKey).Scan(&state, &kind, &actor); err != nil {
		t.Fatalf("read the ask: %v", err)
	}
	if state != "resolved" || kind != "withdrawn" || actor != closer.ID {
		t.Errorf("the ask = %s %s by %s, want resolved withdrawn by %s", state, kind, actor, closer.ID)
	}
	if count := 0; database.Pool.QueryRow(ctx, `select count(*) from events where type = 'ask.resolved' and payload->>'id' = $1`, ask).Scan(&count) != nil || count != 1 {
		t.Errorf("the ask has %d ask.resolved events, want 1", count)
	}
}

func TestRepairIssueAsksAtBootLogsNoDocumentText(t *testing.T) {
	// Not parallel: it replaces the default logger with logtest.SetDefault.
	const address = "person-7@example.com"
	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	broker, ask := seedClosedBootRepair(t, ctx, database)
	var document string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('TEST-1', 'TEST', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&document); err != nil {
		t.Fatalf("seed the stored document: %v", err)
	}
	// The artifact row needs a stored Yjs document before the crafted update can read it.
	tree, err := pmdoc.Parse("Before.\n")
	if err != nil {
		t.Fatalf("parse the initial document: %v", err)
	}
	stored := crdt.New()
	fragment := stored.GetXmlFragment("prosemirror")
	if err := stored.TransactE(func(transaction *crdt.Transaction) error {
		return pmdoc.Update(transaction, fragment, tree)
	}); err != nil {
		t.Fatalf("write the initial document: %v", err)
	}
	if _, err := docs.NewPgVersioned(database).AppendUpdate(ctx, document, crdt.EncodeStateAsUpdateV1(stored, nil)); err != nil {
		t.Fatalf("store the initial document: %v", err)
	}
	if err := docs.AppendStoredChangeForTest(ctx, database, document, func(transaction *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		callout := crdt.NewYXmlElement("callout")
		fragment.InsertElement(transaction, 0, callout)
		callout.SetAttributeValue(transaction, pmdoc.BlockIDAttr, "boot-private-value")
		callout.SetAttributeValue(transaction, "kind", address)
		callout.InsertElement(transaction, 0, crdt.NewYXmlElement("paragraph"))
		return nil
	}); err != nil {
		t.Fatalf("store the private enum value: %v", err)
	}
	documents := docs.New(docs.Deps{Store: database, Events: broker, Settle: time.Hour})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	deps := api.Deps{Store: database, Docs: documents, Events: broker}
	if _, err := api.RepairIssueAsks(ctx, deps, nil); !errors.Is(err, docs.ErrDocNewerContent) || !strings.Contains(err.Error(), address) {
		t.Fatalf("repair returned %v, want the full refusal quoting the stored value", err)
	}
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	repairIssueAsks(ctx, deps, time.Hour)
	boot := 0
	for _, record := range logs.Records() {
		if strings.Contains(record.Message, address) {
			t.Errorf("boot message contains document text: %q", record.Message)
		}
		record.Attrs(func(attribute slog.Attr) bool {
			if strings.Contains(attribute.Value.String(), address) {
				t.Errorf("boot log contains document text in %s: %s", attribute.Key, attribute.Value)
			}
			if record.Message == "dispatch: repair the asks of closed and reopened issues" && attribute.Key == "error" {
				boot++
				class := ""
				if attribute.Value.Kind() == slog.KindGroup {
					for _, field := range attribute.Value.Group() {
						if field.Key == "refusal" {
							class = field.Value.String()
						}
					}
				}
				if class != pmdoc.ErrUnknownElement.Error() {
					t.Errorf("boot repair log omits refusal class: %s", attribute.Value)
				}
			}
			return true
		})
	}
	if boot != 1 {
		t.Errorf("logged %d boot repair errors, want one", boot)
	}
	var state string
	if err := database.Pool.QueryRow(ctx, `select state from asks where id = $1::uuid`, ask).Scan(&state); err != nil || state != "open" {
		t.Fatalf("the refused boot repair left state=%q err=%v, want the ask left open", state, err)
	}
}

func TestBootTaskKeepsNonDocumentErrorDiagnostics(t *testing.T) {
	// Not parallel: it replaces the default logger with logtest.SetDefault.
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	failure := errors.New("storage diagnostic detail")
	bootTask(context.Background(), clock.Real(), time.Hour, "boot task failed", "boot task finished", func(context.Context) ([]any, error) {
		return []any{"changed", 2}, failure
	})
	records := logs.Records()
	if len(records) != 1 {
		t.Fatalf("logged %d boot task records, want one", len(records))
	}
	fields := map[string]slog.Value{}
	records[0].Attrs(func(attribute slog.Attr) bool {
		fields[attribute.Key] = attribute.Value
		return true
	})
	if logged, ok := fields["error"].Any().(error); !ok || logged != failure {
		t.Errorf("non-document boot diagnostic changed: %s", fields["error"])
	}
	if records[0].Message != "boot task failed" || records[0].Level != slog.LevelError || fields["changed"].Int64() != 2 {
		t.Errorf("boot task lost its failure message, level or counts: %+v %v", records[0], fields)
	}
}

// The started server's repair pass judges the form of The Spec as a reopen does (R49: "This holds
// for each route that opens an approval request"). Two issues under the root ACME-1 each hold an
// approval request that a close withdrew, and a release older than the withdrawal reopened both.
// The boot's pass leaves resolved, with the findings, the request whose spec breaks the form, and
// restores the clean one. The process itself builds the dependencies the pass runs on, so only the
// started binary shows which ones the pass gets.
func TestTheStartedServersRepairPassJudgesTheFormOfTheSpec(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	options := dispatchOptions{Env: map[string]string{"DISPATCH_SPEC_ROOTS": "ACME-1"}}
	first := startDispatchProcessWith(t, databaseURL, options)
	first.waitHealthy(t)
	first.createProject(t, "ACME", "Acme")
	if root, _ := first.createIssueIn(t, "ACME", "The root of The Spec", "# The Spec\n\nThe design of the written account.\n"); root != "ACME-1" {
		t.Fatalf("the first issue of ACME is %s, want ACME-1", root)
	}
	broken := first.withdrawnRequestUnderTheRoot(t, "A broken request",
		"Dispatch stores each comment. Dispatch indexes each comment. Dispatch shows each comment.")
	clean := first.withdrawnRequestUnderTheRoot(t, "A clean request", "Dispatch stores each comment.")
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	reopener := model.Actor{Kind: "session", ID: "session-reopener"}
	for _, request := range []withdrawnRequest{broken, clean} {
		reopenAsAnOlderRelease(t, database, request.issue, reopener)
	}
	second := startDispatchProcessWith(t, databaseURL, options)
	second.waitHealthy(t)

	if lines := second.logLines("repaired the asks of closed and reopened issues"); len(lines) != 1 ||
		!holdsAll(lines[0], "restored=1", "left_resolved=1") {
		t.Errorf("the boot's repair logged %q, want one line with restored=1 and left_resolved=1", lines)
	}
	wantReason := "Dispatch did not open this approval request again, because 1 text breaks the form of The Spec.\n" +
		"- statement store-comment in spec.md version 1: it has 3 sentences, and a statement has one or two.\n" +
		"Fix each text, then request approval again."
	if got := second.readRepairedAsk(t, broken.ask); got.State != "resolved" || got.Resolution == nil ||
		got.Resolution.Kind != "resolved" || got.Resolution.Reason != wantReason || got.Resolution.Actor.ID != reopener.ID {
		t.Errorf("the broken request reads %s with resolution %+v, want it left resolved by %s with the reason\n%s",
			got.State, got.Resolution, reopener.ID, wantReason)
	}
	if got := second.readRepairedAsk(t, clean.ask); got.State != "open" || got.Resolution != nil {
		t.Errorf("the clean request reads %s with resolution %+v, want it restored open", got.State, got.Resolution)
	}
}

// The started server's repair pass judges a withdrawn request against the list of terms too
// (R50). The root's terms.md, which the person approved, defines session. Two issues under the
// root each hold an approval request that a close withdrew, and a release older than the
// withdrawal reopened both. The boot's pass leaves resolved, with the finding, the request whose
// spec defines session again, and restores the one whose spec defines a new term.
func TestTheStartedServersRepairPassLeavesASecondDefinitionResolved(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	options := dispatchOptions{Env: map[string]string{"DISPATCH_SPEC_ROOTS": "ACME-1"}}
	first := startDispatchProcessWith(t, databaseURL, options)
	first.waitHealthy(t)
	first.createProject(t, "ACME", "Acme")
	if root, _ := first.createIssueIn(t, "ACME", "The root of The Spec", "# The Spec\n\nThe design of the written account.\n"); root != "ACME-1" {
		t.Fatalf("the first issue of ACME is %s, want ACME-1", root)
	}
	uploaded := first.call(t, http.MethodPost, "/api/v1/issues/ACME-1/artifacts",
		`{"name":"terms.md","content":"# Terms\n\n- **session**: One conversation of an agent, with its id, in which the agent does its work.\n"}`,
		http.StatusCreated)
	var terms struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(uploaded, &terms); err != nil || terms.Artifact.ID == "" {
		t.Fatalf("upload terms.md: %s (%v), want the document's id", uploaded, err)
	}
	first.call(t, http.MethodPost, "/api/v1/artifacts/"+terms.Artifact.ID+"/reviews", `{"state":"approved"}`, http.StatusCreated)
	second := first.withdrawnSpecUnderTheRoot(t, "Defines session again", "# Spec\n\n## Terms\n\n- **session**: The record of one agent process in Envoy.\n")
	clean := first.withdrawnSpecUnderTheRoot(t, "Defines lease", "# Spec\n\n## Terms\n\n- **lease**: The right of one session to one work unit for a time.\n")
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	reopener := model.Actor{Kind: "session", ID: "session-reopener"}
	for _, request := range []withdrawnRequest{second, clean} {
		reopenAsAnOlderRelease(t, database, request.issue, reopener)
	}
	restarted := startDispatchProcessWith(t, databaseURL, options)
	restarted.waitHealthy(t)

	if lines := restarted.logLines("repaired the asks of closed and reopened issues"); len(lines) != 1 ||
		!holdsAll(lines[0], "restored=1", "left_resolved=1") {
		t.Errorf("the boot's repair logged %q, want one line with restored=1 and left_resolved=1", lines)
	}
	wantReason := "Dispatch did not open this approval request again, because 1 text breaks the form of The Spec.\n" +
		"- definition session in spec.md version 1: terms.md version 1 of ACME-1 already defines this term. " +
		"Use that definition, or change it there and request approval of that document. When that issue has the status done, reopen it first.\n" +
		"Fix each text, then request approval again."
	if got := restarted.readRepairedAsk(t, second.ask); got.State != "resolved" || got.Resolution == nil ||
		got.Resolution.Kind != "resolved" || got.Resolution.Reason != wantReason || got.Resolution.Actor.ID != reopener.ID {
		t.Errorf("the request with a second definition reads %s with resolution %+v, want it left resolved by %s with the reason\n%s",
			got.State, got.Resolution, reopener.ID, wantReason)
	}
	if got := restarted.readRepairedAsk(t, clean.ask); got.State != "open" || got.Resolution != nil {
		t.Errorf("the request with a new term reads %s with resolution %+v, want it restored open", got.State, got.Resolution)
	}
}

// The boot's repair of issues' asks and the periodic one run on the dependencies main hands both
// (issueAskRepairDepsOf): every field of the API's own (appCtx.APIDeps), which a reopen runs on,
// with only the store changed to the background pool's, since neither pass is a request's work. A
// set of the store, the document service and the broker alone would leave out every other field,
// among them the form of The Spec a restored approval request is judged by
// (TestTheStartedServersRepairPassJudgesTheFormOfTheSpec), the identity and the GitHub clients.
func TestTheAskRepairsRunOnTheAPIsDependenciesWithOnlyTheStoreChanged(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	appCtx, err := appContextFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database, Events: events.NewBroker()})
	if err != nil {
		t.Fatalf("build the API's dependencies: %v", err)
	}
	background, err := database.Pool.Background()
	if err != nil {
		t.Fatalf("open the background pool: %v", err)
	}
	backgroundStore := &store.Store{Pool: background}

	apiDeps, repairs := appCtx.APIDeps(), issueAskRepairDepsOf(appCtx, backgroundStore)
	if repairs.Store != backgroundStore {
		t.Errorf("the ask repairs' store is %p, want the background pool's %p", repairs.Store, backgroundStore)
	}
	apiFields, repairFields := reflect.ValueOf(apiDeps), reflect.ValueOf(repairs)
	for i := range apiFields.NumField() {
		name := apiFields.Type().Field(i).Name
		if name == "Store" {
			continue
		}
		if !sameValue(apiFields.Field(i), repairFields.Field(i)) {
			t.Errorf("the ask repairs' %s is %#v, want the API's %#v", name, repairFields.Field(i), apiFields.Field(i))
		}
	}
}

// sameValue reports whether a and b are one value: the same function, equal where Go's == compares
// them, and deeply equal otherwise.
func sameValue(a, b reflect.Value) bool {
	switch {
	case a.Kind() == reflect.Func:
		return a.Pointer() == b.Pointer()
	case a.Comparable() && b.Comparable():
		return a.Equal(b)
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

// withdrawnRequest is an issue and the approval request of its spec that its close withdrew.
type withdrawnRequest struct{ issue, ask string }

// withdrawnRequestUnderTheRoot makes an issue outside every root whose spec holds statement, opens
// the approval request of the spec as an agent, moves the issue under ACME-1 and closes it, which
// withdraws the request. Outside the root the request opens whatever the statement says.
func (p *dispatchProcess) withdrawnRequestUnderTheRoot(t *testing.T, title, statement string) withdrawnRequest {
	t.Helper()
	return p.withdrawnSpecUnderTheRoot(t, title, "# Spec\n\n:::requirement{#store-comment}\n"+statement+"\n:::\n")
}

// withdrawnSpecUnderTheRoot is withdrawnRequestUnderTheRoot for an issue whose whole spec is spec.
func (p *dispatchProcess) withdrawnSpecUnderTheRoot(t *testing.T, title, spec string) withdrawnRequest {
	t.Helper()
	key, artifactID := p.createIssueIn(t, "ACME", title, spec)
	answer := p.send(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests",
		`{"actor":{"kind":"session","id":"session-0123456789abcdef"}}`,
		http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
	var opened struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}
	if err := json.Unmarshal(answer.body, &opened); answer.status != http.StatusCreated || err != nil || opened.Ask.ID == "" {
		t.Fatalf("request approval of %s: %s (%v), want 201 with the ask", key, answer, err)
	}
	p.call(t, http.MethodPatch, "/api/v1/issues/"+key, `{"parent":"ACME-1"}`, http.StatusOK)
	p.call(t, http.MethodPatch, "/api/v1/issues/"+key, `{"status":"done"}`, http.StatusOK)
	return withdrawnRequest{issue: key, ask: opened.Ask.ID}
}

// reopenAsAnOlderRelease reopens issue as a release older than the withdrawal did, with no process
// serving: the issue's row reads todo, an issue.updated event names actor, and its withdrawn asks
// stay withdrawn.
func reopenAsAnOlderRelease(t *testing.T, database *store.Store, issue string, actor model.Actor) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(context.Background())
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reopen of %s: %v", issue, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `update issues set status = 'todo', closed_at = null, updated_at = now() where key = $1`, issue); err != nil {
		t.Fatalf("reopen %s: %v", issue, err)
	}
	event := model.Event{IssueKey: &issue, Type: "issue.updated", Actor: actor, Payload: map[string]any{"key": issue, "status": "todo"}}
	if _, err := events.NewBroker().Append(ctx, tx, event); err != nil {
		t.Fatalf("append the issue.updated event of %s: %v", issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the reopen of %s: %v", issue, err)
	}
}

// readRepairedAsk is the ask as the process's API reads it (GET /api/v1/asks/{id}).
func (p *dispatchProcess) readRepairedAsk(t *testing.T, askID string) model.Ask {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/asks/"+askID, "", http.StatusOK)
	var read struct {
		Ask model.Ask `json:"ask"`
	}
	if err := json.Unmarshal(answer, &read); err != nil {
		t.Fatalf("decode ask %s: %v: %s", askID, err, answer)
	}
	return read.Ask
}
