package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type eventIDStatements struct {
	mu   sync.Mutex
	sent []eventIDStatement
}

type eventIDStatement struct {
	sql  string
	args []any
}

func (r *eventIDStatements) record(sql string, args []any) {
	if !strings.Contains(sql, store.LatestEventID) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, eventIDStatement{sql: sql, args: slices.Clone(args)})
}

func (r *eventIDStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.record(data.SQL, data.Args)
	return ctx
}

func (r *eventIDStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *eventIDStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *eventIDStatements) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.record(data.SQL, data.Args)
}

func (r *eventIDStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *eventIDStatements) take() []eventIDStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

func eventsScans(t *testing.T, planned *store.Pool, statement eventIDStatement) []planNode {
	t.Helper()
	var planJSON []byte
	if err := planned.QueryRow(context.Background(), "explain (format json) "+statement.sql, statement.args...).Scan(&planJSON); err != nil {
		t.Fatalf("explain %s: %v", statement.sql, err)
	}
	var plans []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal(planJSON, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the plan of %s: %v (%s)", statement.sql, err, planJSON)
	}
	var scans []planNode
	var walk func(node planNode)
	walk = func(node planNode) {
		if node.Relation == "events" && node.NodeType != "ModifyTable" {
			scans = append(scans, node)
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(plans[0].Plan)
	return scans
}

func requireEventsReadByPrimaryKey(t *testing.T, planned *store.Pool, sent []eventIDStatement, markers ...string) map[string]int {
	t.Helper()
	read := make(map[string]int, len(markers))
	for _, statement := range sent {
		scans := eventsScans(t, planned, statement)
		for _, scan := range scans {
			if scan.NodeType != "Index Scan" || scan.IndexName != "events_pkey" {
				t.Errorf("the statement reads events by a %s (index %q), not an index scan of events_pkey:\n%s",
					scan.NodeType, scan.IndexName, statement.sql)
			}
		}
		if len(scans) == 0 {
			continue
		}
		for _, marker := range markers {
			if strings.Contains(statement.sql, marker) {
				read[marker]++
			}
		}
	}
	return read
}

// If this test fails because it is brittle, delete it.
func TestTheStatementsThatFindTheirEventByItsIDReadEventsByItsPrimaryKey(t *testing.T) {
	t.Parallel()
	recorder := &eventIDStatements{}
	database := storetest.Open(t)
	handler, _, _ := newTestServer(t, testServerOptions{store: database, tracer: recorder})
	planned := storetest.Planned(t, database.Pool, storetest.IndexScan)

	issue := createInteractionIssue(t, handler, "EVID", "Approve both by the key", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", "# Verification\n\nOne.\n")
	recorder.take()

	requested := sessionRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
		map[string]any{"actor": sessionActor(), "include_verification": true})
	if requested.Code != http.StatusCreated {
		t.Fatalf("request approval of both: status=%d body=%s", requested.Code, requested.Body.String())
	}
	opened := requireEventsReadByPrimaryKey(t, planned, recorder.take(), "opened_event_id")
	if opened["opened_event_id"] == 0 {
		t.Fatalf("the approval request sent no statement reading events for the ask.opened identity: nothing here was checked")
	}

	approved := dispatchRequest(t, handler, http.MethodPost,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews", map[string]any{"state": "approved"}, "alice")
	if approved.Code != http.StatusCreated {
		t.Fatalf("approve both: status=%d body=%s", approved.Code, approved.Body.String())
	}
	reviewed := requireEventsReadByPrimaryKey(t, planned, recorder.take(), "content_sha256", "set event_seq")
	if reviewed["content_sha256"] < 2 || reviewed["set event_seq"] < 2 {
		t.Fatalf("the approval sent %d digest and %d sequence statements reading events, want one of each per document (2): nothing here was checked",
			reviewed["content_sha256"], reviewed["set event_seq"])
	}
}
