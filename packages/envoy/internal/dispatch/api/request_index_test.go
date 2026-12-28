package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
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
