package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Each assertion reads the identity committed by a real foreground route, not a constructor's
// fields. A body that claims proof cannot supply it; the broker's verified session can. The
// personal token's arm answers an ask, whose answer is written on the ask's node: a review that
// answers no approval request writes no node, so it opens no graph transaction to read.
func TestForegroundDocumentTransactionsRecordTheirResolvedWriter(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, rig.handler, "GPROV", "Document transaction provenance", "The original passage.\n")
	personal := mintPersonalToken(t, rig.handler, "alice", actingTokenName, nil)
	// Opened before any arm runs, so the answer's transaction is the only one its arm commits.
	askID := openAskAs(t, rig.handler, issue.Key, "session-asking", "Which option?")
	caller := newBrokerCaller(t)
	const brokerToken = "graph-writer-broker-token-secret"
	rig.broker.Says(brokerToken, personScopedTokenAnswer(caller.jkt))
	edit := func(find, replacement string, actor any) map[string]any {
		body := map[string]any{"ops": []map[string]string{{"op": "replace", "find": find, "with": replacement}}}
		if actor != nil {
			body["actor"] = actor
		}
		return body
	}
	path := "/api/v1/artifacts/" + issue.PrimaryArtifactID
	for _, test := range []struct {
		name       string
		send       func() *httptest.ResponseRecorder
		status     int
		kind       string
		person     string
		session    string
		credential string
		proven     bool
	}{
		{"browser edit", func() *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodPost, path+"/edits", edit("The original passage.", "A browser's passage.", nil), "alice")
		}, http.StatusOK, "person", "alice", "", "", false},
		{"personal token answer", func() *httptest.ResponseRecorder {
			return answerAsToken(t, rig.handler, askID, personal.Token, actingSession, map[string]any{"selected": []string{"Yes"}})
		}, http.StatusOK, "person", "alice", actingSession, personal.ID, false},
		{"broker session edit", func() *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, http.MethodPost, path+"/edits", brokerToken, edit("A browser's passage.", "A verified session's passage.", nil)))
		}, http.StatusOK, "session", brokerTestPerson, brokerTestSession, "", true},
		{"claimed session edit cannot forge proof", func() *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodPost, path+"/edits", edit("A verified session's passage.", "A claimed session's passage.", map[string]any{
				"kind": "session", "id": "claimed-graph-session", "proven": true,
				"act": map[string]any{"session": "claimed-graph-session", "session_proven": true},
			}), "agent-token")
		}, http.StatusOK, "session", "", "claimed-graph-session", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := graphTransactionIDs(t, rig.database)
			response := test.send()
			if response.Code != test.status {
				t.Fatalf("%s: status=%d body=%s", test.name, response.Code, response.Body.String())
			}
			var count, protocol int
			var kind, person, session, credential, service, discovery, record string
			var proven bool
			if err := rig.database.Pool.QueryRow(context.Background(), `
				select count(*) over (), writer_kind, coalesce(person_id,''), coalesce(session_id,''),
				       session_proven, coalesce(acting_credential_id,''), coalesce(service,''), protocol,
				       discovery, row_to_json(g)::text
				from graph_transactions g where id::text <> all($1::text[])
			`, before).Scan(&count, &kind, &person, &session, &proven, &credential, &service, &protocol, &discovery, &record); err != nil {
				t.Fatal(err)
			}
			if count != 1 || kind != test.kind || person != test.person || session != test.session || proven != test.proven || credential != test.credential || service != "" || protocol != 0 || discovery != "scan" {
				t.Fatalf("foreground transaction metadata = %s (count %d); want kind=%s person=%q session=%q proven=%t credential=%q and protocol 0 scan", record, count, test.kind, test.person, test.session, test.proven, test.credential)
			}
			for _, secret := range []string{personal.Token, brokerToken} {
				if strings.Contains(record, secret) {
					t.Fatal("the graph transaction stored a credential secret")
				}
			}
		})
	}
}

// An issue create writes its node, its spec document and their tuples in one graph transaction,
// whose seal moves the issue node's revision to that transaction.
func TestAnIssueCreateWritesOneGraphTransaction(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{settle: time.Hour})
	before := graphTransactionIDs(t, rig.database)
	issue := createInteractionIssue(t, rig.handler, "GONE", "One graph transaction", "The spec.\n")
	var created []string
	if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(array_agg(id::text), '{}'::text[]) from graph_transactions where id::text <> all($1::text[])`, before).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 {
		t.Fatalf("the issue create committed %d graph transactions %v; want one", len(created), created)
	}
	var summary string
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select coalesce(summary, '') from graph_transactions where id::text = $1`, created[0],
	).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	if summary != "Create issue" {
		t.Fatalf("the issue create's graph transaction recorded summary %q, want Create issue", summary)
	}
	revision, err := graphstore.NodeRevision(context.Background(), rig.database.Pool, graphstore.KindIssue, issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	if revision != created[0] {
		t.Fatalf("issue %s's revision = %q; want its create's graph transaction %s", issue.Key, revision, created[0])
	}
}

// A settle writes the node's state in one graph transaction whose commit tail moves the node's
// revision, so a revision read before the settle no longer matches after it, as a proposal moved
// it before. The settlement window is an hour, so no document settlement commits a graph
// transaction of its own beside the settle's.
func TestASettleMovesTheNodesRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createInteractionIssue(t, handler, "SRV", "A settled revision", ":::requirement{#r1}\nEvery write is idempotent.\n:::\n")
	address := refs.BlockRef("dispatch://"+issue.Key+"/spec", "r1")
	var node string
	if err := database.Pool.QueryRow(ctx, `select ref_key || '#r1' from artifacts where id = $1::uuid`, issue.PrimaryArtifactID).Scan(&node); err != nil {
		t.Fatal(err)
	}
	revision := func() string {
		t.Helper()
		revision, err := graphstore.NodeRevision(ctx, database.Pool, refs.BlockNodeKind, node)
		if err != nil {
			t.Fatal(err)
		}
		return revision
	}
	if response := writeStateAs(t, handler, issue.Key, address, graphstore.StateProposed, "alice"); response.Code != http.StatusOK {
		t.Fatalf("propose %s: status=%d body=%s", address, response.Code, response.Body.String())
	}
	proposed := revision()
	if proposed == "" {
		t.Fatalf("the proposal of %s left it no revision", address)
	}
	before := graphTransactionIDs(t, database)
	if response := dispatchRequest(t, handler, http.MethodPost, statePath(issue.Key, address, "settle"), nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("settle %s: status=%d body=%s", address, response.Code, response.Body.String())
	}
	var created []string
	if err := database.Pool.QueryRow(ctx, `select coalesce(array_agg(id::text), '{}'::text[]) from graph_transactions where id::text <> all($1::text[])`, before).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 {
		t.Fatalf("the settle committed %d graph transactions %v; want one", len(created), created)
	}
	settle := created[0]
	if got := revision(); got != settle || got == proposed {
		t.Fatalf("%s's revision after the settle = %q; want the settle's transaction %s, not the proposal's %s", address, got, settle, proposed)
	}
}

func graphTransactionIDs(t *testing.T, database *store.Store) []string {
	t.Helper()
	var ids []string
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(array_agg(id::text), '{}'::text[]) from graph_transactions`).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}
