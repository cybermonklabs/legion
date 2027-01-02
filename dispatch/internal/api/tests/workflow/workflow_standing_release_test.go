//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestTaskStopKeepsItsSelectedPassButRefusesItsLaunchUntilRelease(t *testing.T) {
	t.Parallel()
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	join := apitest.JoinedTask()
	join["needs"] = []string{"work"}
	reviewWork := map[string]any{"id": "review-work", "role": "reviewer", "attests": []string{"work"}}
	f := testserver.NewTaskSettlementFixture(t, work, join, apitest.ReviewOfJoin("review"), reviewWork)
	firstInput := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-implementer")
	reportWork := func(id, sha string) report.Receipt {
		t.Helper()
		return f.ReportFor(t, id, f.ConfirmRevision(t, id, implementer, sha), implementer, report.Facts{Summary: "Made the input", Commit: sha, Body: "{}"})
	}
	produced := reportWork(firstInput, strings.Repeat("a", 40))
	attempt := f.Take(t, "join", f.Team)
	worker := f.Worker(t, "session-joiner")
	binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
	receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	before := f.Workflow(t)
	if old := apitest.TaskAttemptIn(t, before, attempt); !old.Current || !old.PassStands || !apitest.TaskSlotIn(t, before, "review").Ready {
		t.Fatalf("the accepted report did not supply an eligible review before stop: %+v", old)
	}
	closed := testserver.CloseReportedTask(t, f, "join", attempt)
	after := f.Workflow(t)
	old := apitest.TaskAttemptIn(t, after, attempt)
	slot := apitest.TaskSlotIn(t, after, "join")
	if slot.Attempt != attempt || slot.ClosedAt == nil || slot.LaunchReady || old.Current || !old.PassStands || old.Report == nil || old.Report.ID != receipt.ID ||
		!apitest.TaskSlotIn(t, after, "review").Ready {
		t.Errorf("the stopped task did not keep its accepted pass without authorization: attempt=%+v slot=%+v review=%+v", old, slot, apitest.TaskSlotIn(t, after, "review"))
	}
	apitest.WantStatus(t, "the stopped worker cannot receive work", f.Call(t, http.MethodGet,
		"/runs/"+attempt+"/launches/1?task=join", worker, nil), http.StatusConflict)
	newTeam := uuid.NewString()
	apitest.WantStatus(t, "a second team cannot take before exact end proof", f.Call(t, http.MethodPost, "/tasks/join/take", f.Daemon,
		apitest.TakeTaskBody(newTeam, uuid.NewString(), slot.ReadinessRevision)), http.StatusConflict)
	review := f.Take(t, "review", f.Team)
	if input := apitest.TaskAttemptIn(t, f.Workflow(t), review).Inputs; !slices.Equal(input, []workflowstore.AttemptInput{{Attempt: attempt, Attests: true}}) {
		t.Fatalf("review did not take the exact standing stopped attempt: %+v", input)
	}
	reviewer := f.Worker(t, "session-reviewer")
	f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, apitest.TaskWorkflowHead), reviewer, "pass")
	if dependent := apitest.TaskAttemptIn(t, f.Workflow(t), review); !dependent.PassStands || !slices.Equal(dependent.Independent, []string{"default/join"}) {
		t.Fatalf("the dependent's accepted pass did not stand on the stopped input: %+v", dependent)
	}
	ended := slices.Clone(closed.Launches)
	ended[0].BindingID = binding
	apitest.WantStatus(t, "complete release only with the exact launch proof", f.Call(t, http.MethodPost, "/tasks/join/release/open", f.Daemon, map[string]any{
		"team_run": f.Team, "release_id": closed.ReleaseID, "ended": ended,
	}), http.StatusOK)
	path := "/tasks/" + url.PathEscape(slot.Key) + "/release/"
	untaken := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the released slot with its accepted result",
		f.Call(t, http.MethodPost, path+"close", f.Daemon, map[string]any{}), http.StatusOK))
	apitest.WantStatus(t, "explicitly reopen the slot that still has its accepted result", f.Call(t, http.MethodPost, path+"open", f.Daemon, map[string]any{
		"release_id": untaken.ReleaseID, "ended": []any{},
	}), http.StatusOK)
	reopened := f.Workflow(t)
	if kept := apitest.TaskAttemptIn(t, reopened, attempt); kept.Current || !kept.PassStands || kept.Report == nil || kept.Report.ID != receipt.ID {
		t.Fatalf("closing and opening untaken custody detached the accepted result: %+v", kept)
	}
	openSlot := apitest.TaskSlotIn(t, reopened, "join")
	if openSlot.ClosedAt != nil || openSlot.Attempt != "" || openSlot.Ready || !apitest.TaskAttemptIn(t, reopened, review).PassStands {
		t.Fatalf("the open slot must keep its accepted join and dependent pass without owning an attempt: %+v", openSlot)
	}
	apitest.WantStatus(t, "another team cannot retake a task whose pass still stands", f.Call(t, http.MethodPost, "/tasks/join/take", f.Daemon,
		apitest.TakeTaskBody(newTeam, uuid.NewString(), openSlot.ReadinessRevision)), http.StatusConflict)

	check := f.Take(t, "review-work", f.Team)
	inputReviewer := f.Worker(t, "session-input-reviewer")
	failed := f.ReportFor(t, check, f.Confirm(t, check, f.Team, inputReviewer), inputReviewer,
		report.Facts{Summary: "Change the input", Verdict: "fail", Commit: strings.Repeat("a", 40), Body: "{}"})
	f.TaskWorkflowRig.TakeReturned(t, "work", "", produced, []string{failed.ID})
	nextInput := apitest.TaskSlotIn(t, f.Workflow(t), "work").Attempt
	if nextInput == "" || nextInput == firstInput {
		t.Fatalf("failed review did not replace the input attempt %s: %s", firstInput, nextInput)
	}
	reportWork(nextInput, strings.Repeat("b", 40))
	fresh := f.Take(t, "join", newTeam)
	reassigned := f.Workflow(t)
	if retired := apitest.TaskAttemptIn(t, reassigned, attempt); retired.Current || retired.PassStands ||
		apitest.TaskAttemptIn(t, reassigned, review).PassStands || apitest.TaskSlotIn(t, reassigned, "review").LaunchReady ||
		apitest.TaskSlotIn(t, reassigned, "join").Attempt != fresh || fresh == attempt {
		t.Fatalf("the replaced report still supplies standing inputs after reassignment: %+v", reassigned)
	}
}

func TestTaskStoppedPassLosesStandingWhenItsInputChanges(t *testing.T) {
	t.Parallel()
	work := map[string]any{"id": "work", "role": "implementer", "merges": false}
	join := apitest.JoinedTask()
	join["needs"] = []string{"work"}
	reviewWork := map[string]any{"id": "review-work", "role": "reviewer", "attests": []string{"work"}}
	f := testserver.NewTaskSettlementFixture(t, work, join, reviewWork, apitest.ReviewOfJoin("review-join"))
	original := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-implementer")
	reportWork := func(id, sha string) report.Receipt {
		t.Helper()
		return f.ReportFor(t, id, f.Confirm(t, id, f.Team, implementer), implementer, report.Facts{Summary: "Made the input", Commit: sha, Body: "{}"})
	}
	produced := reportWork(original, strings.Repeat("a", 40))
	joined := f.Take(t, "join", f.Team)
	f.ReportJoin(t, joined, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	testserver.CloseReportedTask(t, f, "join", joined)
	if stopped := f.Workflow(t); !apitest.TaskAttemptIn(t, stopped, joined).PassStands || !apitest.TaskSlotIn(t, stopped, "review-join").Ready {
		t.Errorf("the stopped join lost its pass before any input changed: %+v", stopped)
	}
	check := f.Take(t, "review-work", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	failed := f.ReportFor(t, check, f.Confirm(t, check, f.Team, reviewer), reviewer, report.Facts{
		Summary: "Change the input", Verdict: "fail", Commit: strings.Repeat("a", 40), Body: "{}",
	})
	f.TaskWorkflowRig.TakeReturned(t, "work", "", produced, []string{failed.ID})
	changed := apitest.TaskSlotIn(t, f.Workflow(t), "work").Attempt
	if changed == "" || changed == original {
		t.Fatalf("the real failed review did not replace the input: %s", changed)
	}
	reportWork(changed, strings.Repeat("b", 40))
	stale := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, stale, joined); got.Current || got.PassStands || got.Report == nil || apitest.TaskSlotIn(t, stale, "review-join").Ready {
		t.Fatalf("an accepted report on the stopped join still stood after its original input was replaced: %+v", stale)
	}
}

func TestTaskStoppedPassLosesStandingWhenTheSelectedPlanCancelsIt(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
	part := f.Take(t, "join", f.Team)
	f.ReportJoin(t, part, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	review := f.Take(t, "review", f.Team)
	worker := f.Worker(t, "session-reviewer")
	receipt := f.ReportReview(t, review, f.ConfirmAt(t, review, worker, apitest.TaskWorkflowHead), worker, "pass")
	testserver.CloseReportedTask(t, f, "review", review)
	if stopped := apitest.TaskAttemptIn(t, f.Workflow(t), review); !stopped.PassStands || stopped.Current || len(stopped.Independent) != 1 {
		t.Errorf("the closed reviewer lost its independent pass before cancellation: %+v", stopped)
	}
	apitest.WantStatus(t, "remove the stopped reviewer from the selected plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": []map[string]any{apitest.JoinedTask()},
	}), http.StatusOK)
	cancelled := f.Workflow(t)
	if got := apitest.TaskAttemptIn(t, cancelled, review); got.Current || got.PassStands || len(got.Independent) != 0 || got.Report == nil || got.Report.ID != receipt.ID ||
		!apitest.TaskSlotIn(t, cancelled, "review").Cancelled {
		t.Fatalf("cancellation kept the old pass in standing evidence or lost its historical receipt: %+v", cancelled)
	}
}

// TestAStoppedTaskStaysClosedWhenItsIssueClosesBeforeTheOpen closes a held task, as a stop does, and the
// issue closes before the executing daemon opens the task with the exact launch end. Dispatch refuses
// the open as ISSUE_CLOSED and the task keeps its close: closed work needs no open task.
func TestAStoppedTaskStaysClosedWhenItsIssueClosesBeforeTheOpen(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer", "merges": false})
	attempt := f.Take(t, "work", f.Team)
	worker := f.Worker(t, "session-implementer")
	binding := f.Confirm(t, attempt, f.Team, worker)
	closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the held task", f.Call(t, http.MethodPost,
		"/tasks/work/release/close", f.Daemon, map[string]string{"team_run": f.Team, "attempt": attempt}), http.StatusOK))
	if _, err := f.Database.Pool.Exec(t.Context(), `update issues set status = 'done', closed_at = now() where key = $1`, f.Issue.Key); err != nil {
		t.Fatalf("close the issue between the read and the open: %v", err)
	}
	open := map[string]any{"team_run": f.Team, "release_id": closed.ReleaseID,
		"ended": []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1, BindingID: binding}}}
	apitest.AssertRefusedOnClosedIssue(t, "open the stopped task", f.Call(t, http.MethodPost, "/tasks/work/release/open", f.Daemon, open))
	var closedAt *time.Time
	var held string
	if err := f.Database.Pool.QueryRow(t.Context(), `select closed_at, coalesce(attempt::text, '') from workflow_task_slots
		where issue_key = $1 and task_key = $2`, f.Issue.Key, closed.Task).Scan(&closedAt, &held); err != nil {
		t.Fatal(err)
	}
	if closedAt == nil || held != attempt {
		t.Fatalf("the refused open changed the closed task: closed at %v, attempt %q, want closed and held by %s", closedAt, held, attempt)
	}
}
