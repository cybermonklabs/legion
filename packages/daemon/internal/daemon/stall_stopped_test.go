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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAStoppedRootArchitectLadderIsAnAlertAndNeverReachesTheController(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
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

	grantOf := func(role claim.Role) string { return noticeGrant(t, ctx, sup, grants, root, role) }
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
	queued := func() int { return outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindControllerNotice) }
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
	drainControllerNotices(t, runner)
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
