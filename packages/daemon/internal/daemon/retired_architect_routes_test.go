package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestARetiredArchitectRouteQueuesNothing(t *testing.T) {
	t.Parallel()
	for route, fields := range map[string]map[string]any{
		"/legion/v1/stall/stopped": {"toolCallId": "call_abc|fc_123", "tool": "bash", "stop": "exit-cap", "exits": 3},
		"/legion/v1/escalations":   {"requestId": "0b6f3c1e-4a2d-4f8b-9c7e-1d2a3b4c5d6e", "reason": "Decide whether the runner can change its network policy"},
	} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, time.Now)
			topic := &pubsubStandin{}
			runner.alerts = alertRouteTo(t, &logged, topic)
			root := retroRunningTree()
			putOutboxIssue(t, runner.pool, runner.records, root)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			grants := credential.New(nil)
			handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
				Pool: runner.pool, Record: runner.records, Grants: grants, Log: quietLogger()}).Handler

			fields["grantId"] = noticeGrant(t, ctx, sup, grants, root, claim.RoleArchitect)
			body, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, httptest.NewRequestWithContext(ctx, http.MethodPost, route, bytes.NewReader(body)))
			if answer.Code != http.StatusNotFound {
				t.Errorf("POST %s = HTTP %d %s, want 404", route, answer.Code, answer.Body)
			}
			if rows := outboxRows(t, runner.pool); rows != 0 {
				t.Errorf("%d outbox rows after POST %s, want none", rows, route)
			}
			drainControllerNotices(t, runner)
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Errorf("published to %v, want no delivery", got)
			}
			if _, messages := topic.state(); len(messages) != 0 {
				t.Errorf("the alert topic received %d messages, want none", len(messages))
			}
		})
	}
}

// A daemon of an earlier release can queue a row of either kind until its own project upgrades,
// and no migration deletes them, so the sender is where each project retires its own. The rows
// here are queued after this release's migrations ran, as a daemon of an earlier release queues
// them, and one of them no longer decodes under this release's shapes.
func TestTheSenderDropsAReleasedEscalationOrStallRowUnsent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, time.Now)
	topic := &pubsubStandin{}
	runner.alerts = alertRouteTo(t, &logged, topic)
	var wantKept []string
	for _, seeded := range []struct {
		kind    record.NoticeKind
		reason  string
		payload string
		decodes bool
	}{
		{record.ArchitectEscalationNotice, "stop the implementer of LEGION-208: it rewrites the schema the spec keeps",
			`{"kind":"architect-escalation","role":"architect","reason":"stop the implementer of LEGION-208: it rewrites the schema the spec keeps"}`, true},
		{record.StallStoppedNotice, "the architect of LEGION-208 has a `bash` call call_abc that its stall watch cannot recover from on its own",
			`{"kind":"stall-stopped","role":"architect","reason":"the architect of LEGION-208 has a ` + "`bash`" + ` call call_abc that its stall watch cannot recover from on its own"}`, true},
		{record.ArchitectEscalationNotice, "the implementer of LEGION-208 reopened the question the person settled",
			`{"kind":"architect-escalation","role":"architect","reason":"the implementer of LEGION-208 reopened the question the person settled","custody":"LEGION","requestId":"4a1c"}`, false},
	} {
		row := record.OutboxRow{Kind: record.OutboxKindControllerNotice, Issue: "LEGION-208", Payload: []byte(seeded.payload), NextAt: time.Now()}
		_, err := record.DecodeOutboxPayload(row)
		if seeded.decodes && err != nil {
			t.Fatalf("the row legion-v34.1.0 writes, %s, does not decode: %v", seeded.payload, err)
		}
		if !seeded.decodes && err == nil {
			t.Fatalf("the row of fields this release dropped, %s, still decodes; it can no longer stand for one that does not", seeded.payload)
		}
		if record.RetiredNoticeHasNoOtherReader(seeded.kind) {
			wantKept = append(wantKept, string(seeded.kind)+": "+seeded.reason)
		}
		enqueueOutbox(t, runner.pool, runner.records, row)
	}
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION", record.ControllerNotice{Kind: record.WorkspaceKeptNotice}, time.Now()))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	var kinds []string
	for _, published := range listener.publishes() {
		var payload map[string]any
		if published.Payload == nil || json.Unmarshal([]byte(*published.Payload), &payload) != nil {
			t.Fatalf("published %+v, want a notice payload", published)
		}
		kind, _ := payload["kind"].(string)
		kinds = append(kinds, kind)
	}
	if want := []string{string(record.WorkspaceKeptNotice)}; !slices.Equal(kinds, want) {
		t.Errorf("the controller was sent %v, want only the ordinary %v", kinds, want)
	}
	if _, messages := topic.state(); len(messages) != 0 {
		t.Errorf("the alert topic received %d messages, want none", len(messages))
	}
	if rows := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindControllerNotice); rows != 0 {
		t.Errorf("%d controller notice rows left, want none: a retired row is retired, not refused or tried again", rows)
	}
	var reasons []string
	for _, line := range loggedMessages(t, logged.String(), retiredNoticeDropped) {
		reason, _ := line["reason"].(string)
		kind, _ := line["kind"].(string)
		reasons = append(reasons, kind+": "+reason)
	}
	slices.Sort(reasons)
	slices.Sort(wantKept)
	if !slices.Equal(reasons, wantKept) {
		t.Errorf("the log kept %q of the rows it dropped, want the words of each row whose kind has no other reader: %q", reasons, wantKept)
	}
}

func noticeGrant(t *testing.T, ctx context.Context, sup *supervisor, grants *credential.Grants, root record.Issue, role claim.Role) string {
	t.Helper()
	token, err := claim.NewToken(sup.project, root.Key, role)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: sup.project, Tree: root.Tree, Issue: root.Key,
		Role: role, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the %s's claim: %v", role, err)
	}
	sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn the %s: %v", role, err)
	}
	readyUpAs(ctx, t, machine, token, "ses-"+root.Key+"-"+string(role))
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
