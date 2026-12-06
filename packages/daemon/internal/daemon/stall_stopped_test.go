package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A root architect whose stall watch stopped short of the step that would free a stuck call
// reports it on the daemon's typed route (api's stallStopped, POST /legion/v1/stall/stopped): the
// call's id and tool and which stop it was, never words of the architect's. The daemon queues one
// controller notice of kind stall-stopped on the architect's issue, an alert, whose text the
// daemon writes from those fields; with an alert topic, the outbox delivers it there and publishes
// nothing to the controller (controller_notice_routes_test.go holds the route with no topic). The
// same report sent again queues nothing more. Another role's grant and a
// stop the route does not know are refused, and queue nothing.
//
// The control is the daemon before this route: the catch-all answers the report 404, and the
// stopped ladder reached nobody, since the controller's inbound filter drops an agent's message.
func TestAStoppedRootArchitectLadderIsAnAlertAndNeverReachesTheController(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, time.Now)
	topic := &alertTopic{}
	runner.alerts = alertRouteTo(t, &logged, topic)
	root := retroRunningTree()
	putOutboxIssue(t, runner.pool, runner.records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	grants := credential.New(nil)
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: runner.pool, Record: runner.records, Grants: grants, Log: quietLogger()}).Handler

	grantOf := func(role claim.Role) string {
		t.Helper()
		token := mustClaimToken(t, root.Key, role)
		machine, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: root.Tree, Issue: root.Key,
			Role: role, State: supervise.StateQueued}, "")
		if err != nil {
			t.Fatalf("create the %s's claim: %v", role, err)
		}
		sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
		if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
			t.Fatalf("spawn the %s: %v", role, err)
		}
		machine.Wait()
		generation := machine.Claim().Generation
		session := "ses-" + string(role)
		for _, ev := range []supervise.Event{
			supervise.StreamHello{Claim: token, Generation: generation},
			supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: "/tmp/" + session + ".jsonl",
				CapabilityHash: []byte("capability-of-" + session)},
			supervise.RequestReady{Claim: token, Generation: generation, Session: session},
		} {
			if err := machine.Handle(ctx, ev); err != nil {
				t.Fatalf("bring up the %s: handle %T: %v", role, ev, err)
			}
		}
		machine.Wait()
		grant, err := grants.Mint(machine.Claim())
		if err != nil {
			t.Fatalf("mint the %s's grant: %v", role, err)
		}
		return grant.ID
	}
	report := func(request api.StallStoppedRequest) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/stall/stopped", bytes.NewReader(body)))
		return recorder
	}
	queued := func() int {
		t.Helper()
		var rows int
		if err := runner.pool.QueryRow(ctx, "select count(*) from outbox where kind = $1",
			string(record.OutboxKindControllerNotice)).Scan(&rows); err != nil {
			t.Fatalf("count the queued controller notices: %v", err)
		}
		return rows
	}
	refusal := func(answer *httptest.ResponseRecorder) (int, string) {
		t.Helper()
		var failure api.Failure
		_ = json.Unmarshal(answer.Body.Bytes(), &failure)
		return answer.Code, failure.Code
	}

	stopped := api.StallStoppedRequest{ToolCallID: "call_abc|fc_123", Tool: "bash", Stop: "exit-cap", Exits: 3}
	implementer := stopped
	implementer.GrantID = grantOf(claim.RoleImplementer)
	if code, failure := refusal(report(implementer)); code != http.StatusForbidden || failure != "ARCHITECT_REQUIRED" {
		t.Fatalf("the implementer's report = %d %s, want 403 ARCHITECT_REQUIRED", code, failure)
	}
	architect := grantOf(claim.RoleArchitect)
	unknown := stopped
	unknown.GrantID, unknown.Stop = architect, "the architect's own words"
	if code, failure := refusal(report(unknown)); code != http.StatusBadRequest || failure != "INVALID_STALL_STOP" {
		t.Fatalf("a report of a stop the route does not know = %d %s, want 400 INVALID_STALL_STOP", code, failure)
	}
	if rows := queued(); rows != 0 {
		t.Fatalf("%d controller notices queued after two refused reports, want none", rows)
	}

	stopped.GrantID = architect
	for attempt := range 2 {
		if answer := report(stopped); answer.Code != http.StatusOK {
			t.Fatalf("attempt %d of the architect's report = %d %s, want 200", attempt+1, answer.Code, answer.Body)
		}
	}
	if rows := queued(); rows != 1 {
		t.Fatalf("%d controller notices queued after two attempts of one report, want one", rows)
	}
	rows, err := runner.listDue(ctx, "", []record.OutboxKind{record.OutboxKindControllerNotice}, time.Now().UTC())
	if err != nil {
		t.Fatalf("list the due controller notices: %v", err)
	}
	for _, row := range rows {
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatalf("run the controller notice row %d: %v", row.ID, err)
		}
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("published to %v, want the stopped ladder to reach no controller", got)
	}
	_, messages := topic.state()
	if len(messages) != 1 {
		t.Fatalf("the alert topic took %v, want the stopped ladder's alert once", messages)
	}
	if want := "stall-stopped on " + root.Key + ", role architect"; messages[0]["summary"] != want {
		t.Errorf("the alert's summary is %q, want %q", messages[0]["summary"], want)
	}
	for _, words := range []string{"`bash` call call_abc|fc_123", "ended itself 3 times", "cap"} {
		if !strings.Contains(messages[0]["instructions"], words) {
			t.Errorf("the alert's text %q does not carry %q", messages[0]["instructions"], words)
		}
	}
	if answer := report(stopped); answer.Code != http.StatusOK || queued() != 0 {
		t.Fatalf("the report sent again after its alert = %d, %d rows queued; want 200 and none", answer.Code, queued())
	}
}
