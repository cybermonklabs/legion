package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A report of the step a stop of its task ended moves nothing, and the workflow core takes no
// report of a stopped task, so the route refuses it 409 TASK_STOPPED before it writes the report's
// record or applies a fact. The plan of LEGION-210 holds one task, a, stopped by its owner at the
// tester's step and its issue held from testing for the stop: the tester's report of testing is
// refused in the stopped words, records nothing, spends no key and writes no handoff record. Its
// twin, the same report of the same task running at the tester's step, is taken. A report of
// another step of the stopped task, the implementer's, is not the stopped step's and goes on.
func TestAReportOfTheStepAStopEndedIsRefusedTaskStopped(t *testing.T) {
	const issue = "LEGION-210"
	report := func(h *harness, role claim.Role, word string) (liveClaim, HandoffCompleteRequest) {
		c := newLiveClaim(t, h, issue, role)
		req := HandoffCompleteRequest{GrantID: c.grant(t), Summary: word + " done", Report: c.report(word, 1)}
		if role == claim.RoleTester {
			req.Verdict = "pass"
		} else {
			req.Commit = headSHA
		}
		return c, req
	}

	t.Run("the stopped step's report", func(t *testing.T) {
		h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		seedTaskPlan(t, h, issue, taskStanding{task: "a", state: record.TaskStopped, place: 2, pass: 4})
		holdForTheStop(t, h, issue)
		_, req := report(h, claim.RoleTester, "test")
		refusedSaying(t, h.complete(req), http.StatusConflict, "TASK_STOPPED",
			"task a of LEGION-210 was stopped by its owner. Step 2 (tester) has ended. This report moved nothing. dispatch steps --issue LEGION-210 shows how that run ended.")
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("facts after the refusal = %#v, want none", got)
		}
		if keys := completionKeys(t, h, issue); len(keys) != 0 {
			t.Fatalf("the completion keys after the refusal = %q, want none", keys)
		}
		if written := h.handoffs.written; len(written) != 0 {
			t.Fatalf("the daemon wrote %+v for the refused report, want no record", written)
		}
	})

	t.Run("the same report of the task running", func(t *testing.T) {
		h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		seedTaskPlan(t, h, issue, taskStanding{task: "a", state: record.TaskRunning, place: 2, pass: 4})
		seedIssueAt(t, h, issue, phase.Testing)
		_, req := report(h, claim.RoleTester, "test")
		completion(t, h.complete(req))
		if fact := lastCompletion(t, facts); fact.Role != claim.RoleTester || fact.Task != "a" {
			t.Fatalf("the completion = %+v, want the tester's of task a", fact)
		}
	})

	t.Run("another step's report of the stopped task", func(t *testing.T) {
		h, _ := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
		seedTaskPlan(t, h, issue, taskStanding{task: "a", state: record.TaskStopped, place: 2, pass: 4})
		holdForTheStop(t, h, issue)
		_, req := report(h, claim.RoleImplementer, "implement")
		if answer := h.complete(req); strings.Contains(answer.Body.String(), `"TASK_STOPPED"`) {
			t.Fatalf("the implementer's report of a task stopped at the tester's step = %d %s, want no TASK_STOPPED: its step is not the one the stop ended", answer.Code, answer.Body)
		}
	})
}
