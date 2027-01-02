package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const bootCheckStateHead = "0123456789abcdef0123456789abcdef01234567"

// TestTheBootActsOnACheckStateDispatchRecordedWhileTheDaemonWasDown boots the daemon through run over two task issues
// whose test task waits on the required check "unit". While the daemon was down, Dispatch recorded check.state_changed
// for the first issue: the check passed, so Dispatch's task workflow now shows the test result's pass standing at
// revision 12. The second issue's check is still pending, so its result's pass does not stand. No event arrives after
// the boot, so only the boot's read of the current workflow can carry the check state into the daemon: the daemon asks
// Dispatch to close the first issue at revision 12 and leaves the second open, and it reads no event log page to do so.
func TestTheBootActsOnACheckStateDispatchRecordedWhileTheDaemonWasDown(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	passed, pending := r.key(1), r.key(2)
	for _, key := range []string{passed, pending} {
		r.board.show(key, "in_progress")
	}
	r.board.listing()
	r.board.logEvents(passed, bootCheckStateEvent(passed, 12, "yes"))
	r.board.logEvents(pending, bootCheckStateEvent(pending, 12, "unknown"))
	r.board.showWorkflow(passed, bootCheckStateWorkflow(r.cfg.Project, passed, "yes", true))
	r.board.showWorkflow(pending, bootCheckStateWorkflow(r.cfg.Project, pending, "unknown", false))

	var mu sync.Mutex
	closes := map[string][]dispatch.CloseRequest{}
	var logReads []string
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		key := issueOfDispatchPath(req.URL.Path)
		switch {
		case req.Method == http.MethodPost && key != "" && req.URL.Path == "/api/v2/issues/"+key+"/close":
			var request dispatch.CloseRequest
			if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
				t.Errorf("read the close request of %s: %v", key, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			closes[key] = append(closes[key], request)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(dispatch.CloseRecord{Issue: key, RequestID: request.RequestID,
				ExpectedRevision: request.ExpectedRevision, Outcome: "closed", Revision: request.ExpectedRevision + 1})
			return
		case req.Method == http.MethodGet && key != "" && strings.HasPrefix(req.URL.Path, "/api/v2/issues/"+key+"/events"):
			mu.Lock()
			logReads = append(logReads, req.URL.Path+"?"+req.URL.RawQuery)
			mu.Unlock()
		}
		r.board.ServeHTTP(w, req)
	}))
	t.Cleanup(front.Close)
	r.cfg.DispatchURL = front.URL
	closesOf := func(key string) []dispatch.CloseRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]dispatch.CloseRequest(nil), closes[key]...)
	}

	r.boot()
	testwait.Eventually(t, "the daemon's boot to end", func() bool { return len(r.lines("legion daemon started", nil)) == 1 })

	if !testwait.Holds(time.Minute, testwait.Poll, func() bool { return len(closesOf(passed)) > 0 }) {
		t.Fatalf("a minute after the boot, with no event since, the daemon asked Dispatch for no close of %s; want the check state "+
			"Dispatch recorded while the daemon was down (check unit passed at %s, revision 12) honoured through the workflow read",
			passed, bootCheckStateHead)
	}
	if got := closesOf(passed)[0].ExpectedRevision; got != 12 {
		t.Fatalf("the close of %s expects revision %d, want 12, the workflow revision that holds the passed check", passed, got)
	}
	if testwait.Holds(5*time.Second, testwait.Poll, func() bool { return len(closesOf(pending)) > 0 }) {
		t.Fatalf("the daemon asked Dispatch to close %s, whose check unit is still pending; want it left open: %v", pending, closesOf(pending))
	}
	mu.Lock()
	reads := append([]string(nil), logReads...)
	mu.Unlock()
	if len(reads) > 0 {
		t.Fatalf("the boot read the event log of the task issues: %v; want the check state taken from the workflow read, with no replay", reads)
	}
}

func bootCheckStateWorkflow(project, key, state string, stands bool) dispatch.WorkflowSnapshot {
	return dispatch.WorkflowSnapshot{
		Issue: key, Project: project, Revision: 12, Open: true, Labeled: true, Status: "in_progress",
		Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{
			{ID: "implement", Role: "implementer"}, {ID: "test", Role: "tester"},
		}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "implement", Key: "code", Role: "implementer", Attempt: "attempt-implementation"},
			{ID: "test", Key: "test", Role: "tester", Attempt: "attempt-test"},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "attempt-implementation", Task: "implement", TaskKey: "code", Current: true,
				Decision: "pass", PassStands: true, Report: &report.Receipt{ID: "implementation-result", Status: report.Applied}},
			{ID: "attempt-test", Task: "test", TaskKey: "test", Current: true, CheckSerial: 12,
				Decision: "pass", PassStands: stands, Report: &report.Receipt{ID: "test-result", Status: report.Accepted}},
		},
		Checks: []dispatch.WorkflowCheckSet{{Repository: liveRepo, Head: bootCheckStateHead, Serial: 12, Current: true,
			Checks: []dispatch.WorkflowCheck{{ID: "unit", State: state, Reason: "ci", Cursor: 12}}}},
	}
}

func bootCheckStateEvent(key string, seq int64, state string) json.RawMessage {
	raw, err := json.Marshal(map[string]any{"seq": seq, "type": "check.state_changed", "issue_key": key, "payload": map[string]any{
		"issue": key, "repo": liveRepo, "head": bootCheckStateHead, "check": "unit", "state": state, "checks": []string{"unit"}, "reason": "ci",
	}})
	if err != nil {
		panic(err)
	}
	return raw
}
