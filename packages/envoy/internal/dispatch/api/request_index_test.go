package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var gateAsksCastingTheNodeKeyInTheStatement = inboxsql.GateArtifactsTerms + `
		select a.id::text, a.author, document ->> 'artifact_id', a.approval -> 'documents', ` + inboxsql.WaitingOnExpression + `
		from (
			select a.*, named.document
			from asks a
			cross join lateral jsonb_array_elements(a.approval -> 'documents') named(document)
			where a.kind = 'approval' and a.state = 'open'
			  and named.document ->> 'artifact_id' = any(array(select id::text from gate_artifacts where kind = 'doc'))
			offset 0
		) a` + inboxsql.LastReplyJoin + `
		where a.state = 'open' and case when a.node_kind is null then a.state else coalesce((select f.to_id from (` +
	graphstore.CurrentTupleRead(`t.kind`, `t.to_id, t.asserted`,
		`t.from_kind = 'ask' and t.from_id = a.id::text and t.kind = 'answer_state' and t.to_kind = 'value'`) +
	`) f where f.asserted offset 0), 'open') end = 'open'
	`

func TestTheIndexCheckPassesTheGateReadOfAMountedRouteAndNamesTheOneThatCastsItsKey(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)

	ctx, sent := storetest.WithOwnRequestStatements(t.Context())
	response := httptest.NewRecorder()
	seed.handler.ServeHTTP(response, newDispatchRequest(t, http.MethodGet,
		"/api/v1/me/replies?kind=reply,agent&state=inbox&limit=10", nil, "alice").WithContext(ctx))
	requireGateStatus(t, response, http.StatusOK)
	page := decodeBody[displaymodel.MyRepliesResponse](t, response)
	if !slices.ContainsFunc(page.Rows, func(row displaymodel.MyReplyRow) bool {
		return row.ThreadID == seed.first && len(row.ApprovalGate) != 0
	}) {
		t.Fatalf("the row of the thread %s carries no gate, so the route read none: %+v", seed.first, page.Rows)
	}
	for _, fault := range sent.LostIndexes(t) {
		if fault.Table == "graph_tuples" || fault.Table == "" && fault.Function == "" {
			t.Errorf("the check answered %s, want no fault of graph_tuples and a plan of each statement", fault)
		}
	}

	request := storetest.Request(t, seed.database)
	controlled, control := storetest.WithOwnRequestStatements(store.WithViewer(t.Context(), store.Viewer{Open: true}))
	rows, err := request.Pool.Query(controlled, gateAsksCastingTheNodeKeyInTheStatement, []string{seed.firstIssue})
	if err != nil {
		t.Fatalf("send the control: %v", err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the control: %v", err)
	}
	if faults := control.LostIndexes(t); !slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
		return fault.Refused == nil && fault.Table == "graph_tuples" && slices.Contains(fault.Without, "from_id")
	}) {
		t.Errorf("the check answered %v of the control, want graph_tuples searched without from_id", faults)
	}
}

func TestTheMarkReadsOfAMountedRouteKeepTheIndexOfTheirAnchor(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	artifacts := "/api/v1/issues/" + seed.firstIssue + "/artifacts"
	uploadDocument(t, seed.handler, "/api/v1/issues/"+seed.firstIssue, "notes.md", "# Notes\n\nOne.\n")
	replacement := map[string]any{
		"name": "notes.md", "content": "# Notes\n\nTwo.\n",
		"precondition": uploadBaseNamed(t, seed.handler, artifacts, "notes.md"),
	}

	ctx, sent := storetest.WithOwnRequestStatements(t.Context())
	response := httptest.NewRecorder()
	seed.handler.ServeHTTP(response, newDispatchRequest(t, http.MethodPost, artifacts, replacement, "alice").WithContext(ctx))
	requireGateStatus(t, response, http.StatusCreated)

	lostAnchor := func(faults []storetest.IndexFault, table string) bool {
		return slices.ContainsFunc(faults, func(fault storetest.IndexFault) bool {
			return fault.Refused == nil && fault.Table == table && slices.Contains(fault.Without, "anchor")
		})
	}
	faults := sent.LostIndexes(t)

	// The control sends the route's search of the marks as a request, for which row security gives no index.
	request := storetest.Request(t, seed.database)
	controlled, control := storetest.WithOwnRequestStatements(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}))
	searches := map[string]string{
		"asks":     `select id from asks where anchor is not null and anchor->>'artifact_id' = $1 and ` + store.CanonicalUUID(`anchor->>'artifact_id'`) + ` = $1::uuid and state = 'open'`,
		"comments": `select id from comments where anchor is not null and anchor->>'artifact_id' = $1 and (anchor->>'artifact_id')::uuid = $1::uuid and not resolved`,
	}
	for table, search := range searches {
		rows, err := request.Pool.Query(controlled, search, uuid.NewString())
		if err != nil {
			t.Fatalf("send the control of %s: %v", table, err)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("read the control of %s: %v", table, err)
		}
	}
	controls := control.LostIndexes(t)

	for table := range searches {
		if lostAnchor(faults, table) {
			t.Errorf("the route searches %s without the index of its anchor: %v", table, faults)
		}
		if !lostAnchor(controls, table) {
			t.Errorf("the check named no loss of %s.anchor in the control: %v", table, controls)
		}
	}
}

func TestTheAskReadsKeepTheKeysOfTheirBlockProbes(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	first := createAnswerListAsk(t, seed.handler, seed.firstIssue, "Which way on the deploy?")
	second := createAnswerListAsk(t, seed.handler, seed.secondIssue, "Who signs off?")
	request := storetest.Request(t, seed.database)
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true})
	reader := recordedReader(t, seed.database.Pool, model.BrowserActor("alice"))
	for _, read := range []struct {
		name string
		send func(context.Context, []*model.Ask) error
	}{
		{"attachAskReadFields", func(ctx context.Context, asks []*model.Ask) error {
			return attachAskReadFields(ctx, request.Pool, reader, asks)
		}},
		{"sendAskDetails", func(ctx context.Context, asks []*model.Ask) error {
			return loadAskReadDetails(ctx, request.Pool, reader, asks)
		}},
	} {
		ctx, sent := storetest.WithOwnRequestStatements(viewer)
		for _, asks := range [][]*model.Ask{{&first}, {&first, &second}} {
			if err := read.send(ctx, asks); err != nil {
				t.Fatalf("%s of %d asks: %v", read.name, len(asks), err)
			}
		}
		for _, fault := range sent.LostIndexes(t) {
			if fault.Function == "" && slices.Contains([]string{"", "block_refs", "ask_block_refs", "comment_block_refs", "message_block_refs"}, fault.Table) {
				t.Errorf("%s: the check answered %s, want no fault of a block's links and a plan of each statement", read.name, fault)
			}
		}
	}
}

func TestTheAskEventReadsFindTheirEventsByID(t *testing.T) {
	t.Parallel()
	seed := seedInboxRead(t)
	askID := openAskAs(t, seed.handler, seed.firstIssue, "session-asking", "Which transport?")
	browserAnswer(t, seed.handler, askID, "alice", "Yes", nil)
	event := answerEventIDsOf(t, seed.database, askID)[0]

	ctx, sent := storetest.WithOwnRequestStatements(t.Context())
	for _, request := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, "/api/v1/asks/" + askID + "/agreement", map[string]any{"answer_event_id": event, "agreed": true}},
		{http.MethodGet, "/api/v1/me/agreements", nil},
		{http.MethodGet, "/api/v1/asks/" + askID, nil},
		{http.MethodGet, "/api/v1/issues/" + seed.firstIssue + "/asks?state=all&thread=1", nil},
	} {
		response := httptest.NewRecorder()
		seed.handler.ServeHTTP(response, newDispatchRequest(t, request.method, request.path, request.body, "alice").WithContext(ctx))
		requireGateStatus(t, response, http.StatusOK)
	}
	lostPayload := func(fault storetest.IndexFault) bool {
		return fault.Function == "" && fault.Table == "events" && slices.Contains(fault.Without, "payload")
	}
	readers := []string{"loadAskAnswersByAsk", "loadAskEditsAndRewrite", "readMyAgreements", "writeAnswerAgreement", "sendAskDetails"}
	for _, fault := range sent.LostIndexes(t) {
		if lostPayload(fault) && slices.ContainsFunc(readers, func(reader string) bool { return strings.Contains(fault.Place, reader) }) {
			t.Errorf("a read of an ask's events: %s", fault)
		}
	}

	controlled, control := storetest.WithOwnRequestStatements(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}))
	rows, err := storetest.Request(t, seed.database).Pool.Query(controlled,
		`select e.id from events e where e.type = 'ask.edited' and e.payload->>'id' = any($1::text[])`, []string{askID})
	if err != nil {
		t.Fatalf("send the control: %v", err)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the control: %v", err)
	}
	if faults := control.LostIndexes(t); !slices.ContainsFunc(faults, lostPayload) {
		t.Errorf("the check answered %v of the control, want events searched without payload", faults)
	}
}

func TestTheDecisionsOfAnIssueFindEachAsksNodeByID(t *testing.T) {
	t.Parallel()
	request := storetest.Request(t, storetest.Open(t))
	lostNodes := func(statement string) bool {
		t.Helper()
		ctx, sent := storetest.WithOwnRequestStatements(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Open: true}))
		rows, err := request.Pool.Query(ctx, statement, "CORE-1", refs.VisibilityArg(model.BrowserActor("alice")), entryFactKinds, pmdoc.WaitingTypes())
		if err != nil {
			t.Fatalf("send the statement: %v", err)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("read the statement: %v", err)
		}
		return slices.ContainsFunc(sent.LostIndexes(t), func(fault storetest.IndexFault) bool {
			return fault.Function == "" && fault.Table == "graph_nodes" && slices.Contains(fault.Without, "id")
		})
	}
	if lostNodes(decisionEntriesRead()) {
		t.Error("the read of an issue's decisions searches graph_nodes without id")
	}
	inTheStatement := strings.Replace(decisionEntriesRead(), `g.id = (select q.id::text offset 0)`, `g.id = q.id::text`, 1)
	if inTheStatement == decisionEntriesRead() {
		t.Fatal("the statement holds no key that a control can put back into it")
	}
	if !lostNodes(inTheStatement) {
		t.Error("the check named no search of graph_nodes without id in the control")
	}
}
