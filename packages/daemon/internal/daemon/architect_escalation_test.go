package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestRetiredArchitectRoutesDoNotQueueNotices(t *testing.T) {
	t.Parallel()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, time.Now)
	root := retroRunningTree()
	putOutboxIssue(t, runner.pool, runner.records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	grants := credential.New(nil)
	grant := noticeGrant(t, t.Context(), sup, grants, root, claim.RoleArchitect)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: runner.pool, Record: runner.records, Grants: grants, Log: quietLogger()}).Handler

	for _, tc := range []struct {
		route string
		body  map[string]any
	}{
		{"/legion/v1/escalations", map[string]any{
			"requestId": "0b6f3c1e-4a2d-4f8b-9c7e-1d2a3b4c5d6e", "reason": "Decide how the parent task should expose the schema",
		}},
		{"/legion/v1/stall/stopped", map[string]any{
			"toolCallId": "call_abc|fc_123", "tool": "bash", "stop": "exit-cap", "exits": 3,
		}},
	} {
		tc.body["grantId"] = grant
		body, err := json.Marshal(tc.body)
		if err != nil {
			t.Fatal(err)
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, httptest.NewRequestWithContext(t.Context(), http.MethodPost, tc.route, bytes.NewReader(body)))
		if answer.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d %s, want 404", tc.route, answer.Code, answer.Body)
		}
	}

	if rows := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindControllerNotice); rows != 0 {
		t.Errorf("%d controller-notice rows after the requests, want zero", rows)
	}
	drainControllerNotices(t, runner)
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Errorf("publish attempts to %v, want none", got)
	}
}

func noticeGrant(t *testing.T, ctx context.Context, sup *supervisor, grants *credential.Grants, root record.Issue, role claim.Role) string {
	t.Helper()
	token, err := claim.NewToken(sup.project, root.Key, role)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: sup.project, Tree: root.Tree, Issue: root.Key,
		Role: role, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create the %s's claim: %v", role, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn the %s: %v", role, err)
	}
	readyUpAs(ctx, t, machine, token, "ses-"+string(role))
	grant, err := grants.Mint(machine.Claim())
	if err != nil {
		t.Fatalf("mint the %s's grant: %v", role, err)
	}
	return grant.ID
}

func drainControllerNotices(t *testing.T, runner *outbox) {
	t.Helper()
	ctx := context.Background()
	rows, err := runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindControllerNotice}, time.Now().UTC())
	if err != nil {
		t.Fatalf("list the due controller notices: %v", err)
	}
	for _, row := range rows {
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatalf("run the controller notice row %d: %v", row.ID, err)
		}
	}
}
