package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestANativeWaitReasonReachesOtherReadersOnlyAsDispatchLetsItsProjectSeeIt(t *testing.T) {
	t.Parallel()
	w := newNativeWaitWorker(t)
	const hidden = "PRIV-7"
	const private = "Waiting on " + hidden + " to merge"
	const public = "Waiting on the build result"
	now := time.Now().UTC().Truncate(time.Microsecond)
	standing := func(id, reason, shown string) report.TaskWait {
		return report.TaskWait{ID: id, Task: w.launch.Task, Attempt: nativeWaitAttempt, Launch: w.launch.Launch, Session: w.worker.session,
			WaitingOn: reason, ShownWaitingOn: shown, DeclaredAt: now, WakeAt: now.Add(time.Hour), Current: true}
	}
	waits := []report.TaskWait{
		standing("withheld-reason", private, report.WaitReasonWithheld),
		standing("older-dispatch", private, ""),
		standing("shown-reason", public, public),
	}
	want := map[string]string{"withheld-reason": report.WaitReasonWithheld, "older-dispatch": report.WaitReasonWithheld, "shown-reason": public}
	rows := make([]dispatch.WorkflowWait, len(waits))
	for i := range waits {
		rows[i] = dispatch.WorkflowWait{ID: waits[i].ID, Current: true, TaskWait: &waits[i]}
	}
	w.authority.mu.Lock()
	w.authority.rest.People = &dispatch.WorkflowPeople{Waits: rows}
	w.authority.mu.Unlock()
	opts := w.h.pauseOptions(w.h.svc)
	opts.Dispatch = &waitCandidateAuthority{taskWaitAuthority: w.authority, candidates: []string{nativeWaitIssue}}
	opts.State = fakeSource{state: State{Issues: map[string]Issue{nativeWaitIssue: {Key: nativeWaitIssue, Status: "in_progress"}}}}
	opts.StateTransactions = w.h.store.Pool()
	w.h.harness.serveWith(opts)

	for _, read := range []struct {
		name, path string
		issue      func(*httptest.ResponseRecorder) Issue
	}{
		{"the issue record", "/legion/v1/issues/" + nativeWaitIssue + "/record", func(response *httptest.ResponseRecorder) Issue {
			var issue Issue
			decodeInto(t, response, &issue)
			return issue
		}},
		{"the project state", "/legion/v1/state", func(response *httptest.ResponseRecorder) Issue {
			var state State
			decodeInto(t, response, &state)
			return state.Issues[nativeWaitIssue]
		}},
	} {
		response := w.h.operator(http.MethodGet, read.path, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("read %s = %d %s, want 200", read.name, response.Code, response.Body)
		}
		if strings.Contains(response.Body.String(), hidden) {
			t.Errorf("%s names %s from a reason that Dispatch withheld or did not hold: %s", read.name, hidden, response.Body)
		}
		issue := read.issue(response)
		got := make(map[string]string)
		for _, wait := range issue.Waits {
			if wait.Kind == "task" {
				got[wait.ID] = wait.WaitingOn
			}
		}
		if issue.TaskWaitsUnavailable || !maps.Equal(got, want) {
			t.Errorf("%s shows the native wait reasons %v (incomplete %t), want %v", read.name, got, issue.TaskWaitsUnavailable, want)
		}
	}
}
