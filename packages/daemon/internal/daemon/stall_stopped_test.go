package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAStoppedRootArchitectWatchCannotQueueAnAlert(t *testing.T) {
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

	body, err := json.Marshal(map[string]any{
		"grantId":    noticeGrant(t, ctx, sup, grants, root, claim.RoleArchitect),
		"toolCallId": "call_abc|fc_123", "tool": "bash", "stop": "exit-cap", "exits": 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/stall/stopped", bytes.NewReader(body)))
	if answer.Code != http.StatusNotFound {
		t.Errorf("stopped-watch report = HTTP %d, want 404", answer.Code)
	}
	if rows := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindControllerNotice); rows != 0 {
		t.Errorf("%d controller notices after a stopped-watch report, want none", rows)
	}
	drainControllerNotices(t, runner)
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Errorf("published to %v, want no controller delivery", got)
	}
	if _, messages := topic.state(); len(messages) != 0 {
		t.Errorf("the alert topic received %d messages, want none", len(messages))
	}
}
