//go:build testhooks

package workflow_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func TestTaskCIFailureReassignsAReportedFixWhileItsReviewIsOwed(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("owed"))
	join := f.Take(t, "join", f.Team)
	joiner := f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	owed := f.Take(t, "owed", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	binding := f.ConfirmAt(t, owed, reviewer, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	first := f.Workflow(t)
	if len(first.CIFailures) != 1 || len(first.FailureRounds) != 1 || !slices.Contains(first.FailureRounds[0].Members, owed) {
		t.Fatalf("the first CI failure did not leave the overlapping review owed: %+v", first)
	}
	original := first.CIFailures[0]
	if original.Fix != "" {
		t.Fatalf("the first CI failure created a repair before any daemon take: %+v", original)
	}
	originalReceipt := *apitest.TaskAttemptIn(t, first, join).Report
	original.Fix = f.TaskWorkflowRig.TakeReturned(t, "join", "", originalReceipt, nil, "build")
	fixed := f.ReportFor(t, original.Fix, f.ConfirmAt(t, original.Fix, joiner, apitest.TaskWorkflowHead), joiner,
		report.Facts{Summary: "First CI fix", Verdict: "pass", Commit: apitest.LifecycleNextHead})
	before := f.Workflow(t)
	if len(before.FailureRounds) != 1 || before.FailureRounds[0].ID != original.Round {
		t.Fatalf("the overlapping check no longer holds the original round: %+v", before.FailureRounds)
	}
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
	f.PublishAt(t, apitest.LifecycleNextHead, nil, testserver.FailedBuild())
	f.PublishAt(t, apitest.LifecycleNextHead, nil, testserver.FailedBuild())
	after := f.Workflow(t)
	if len(after.CIFailures) != 2 || len(after.FailureRounds) != 1 {
		t.Fatalf("two distinct failures with one owed review require two failures and one round: %+v", after)
	}
	newFailure := after.CIFailures[1]
	if newFailure.Fix != "" || newFailure.Source != original.Fix {
		t.Fatalf("the later CI failure changed the selected attempt before a daemon take: %+v", newFailure)
	}
	second := f.TaskWorkflowRig.TakeReturned(t, "join", "", fixed, nil, "build")
	after = f.Workflow(t)
	newFailure = after.CIFailures[1]
	slot := apitest.TaskSlotIn(t, after, "join")
	active := apitest.TaskAttemptIn(t, after, slot.Attempt)
	if after.CIFailures[0].Head != apitest.TaskWorkflowHead || after.CIFailures[0].Fix != original.Fix ||
		newFailure.Head != apitest.LifecycleNextHead || newFailure.Round != original.Round || newFailure.Source != original.Fix ||
		newFailure.Fix != second || slot.Attempt != second || slot.Attempt == original.Fix || slot.TeamRun != f.Team || !slot.LaunchReady ||
		active.Report != nil || !slices.Contains(active.Findings, fixed.ID) || !slices.Contains(after.FailureRounds[0].Members, owed) ||
		!slices.Contains(after.FailureRounds[0].Members, active.ID) {
		t.Fatalf("the new CI failure has no newly assigned fix with both rounds of evidence: failure=%+v slot=%+v attempt=%+v members=%+v", newFailure, slot, active, after.FailureRounds[0].Members)
	}
	f.ReportReview(t, owed, binding, reviewer, "pass")
	f.ReportFor(t, active.ID, f.ConfirmAt(t, active.ID, joiner, apitest.LifecycleNextHead), joiner,
		report.Facts{Summary: "Second CI fix", Verdict: "pass", Commit: strings.Repeat("b", 40)})
	finished := f.Workflow(t)
	if len(finished.FailureRounds) != 0 || apitest.TaskSlotIn(t, finished, "join").Attempt != active.ID {
		t.Fatalf("the second fix and owed review did not finish the one round: %+v", finished)
	}
}

func TestTaskReviewFailureAfterCIReportReopensTheFinishedFix(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("owed"))
	join := f.Take(t, "join", f.Team)
	joiner := f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	owed := f.Take(t, "owed", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	binding := f.ConfirmAt(t, owed, reviewer, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	first := f.Workflow(t)
	if len(first.CIFailures) != 1 || len(first.FailureRounds) != 1 || !slices.Contains(first.FailureRounds[0].Members, owed) {
		t.Fatalf("the first CI failure did not capture the pending review: %+v", first)
	}
	if first.CIFailures[0].Fix != "" {
		t.Fatalf("CI started a repair before a daemon take: %+v", first.CIFailures)
	}
	originalReceipt := *apitest.TaskAttemptIn(t, first, join).Report
	fix := f.TaskWorkflowRig.TakeReturned(t, "join", "", originalReceipt, nil, "build")
	fixed := f.ReportFor(t, fix, f.ConfirmAt(t, fix, joiner, apitest.TaskWorkflowHead), joiner,
		report.Facts{Summary: "Fixed the build", Verdict: "pass", Commit: apitest.LifecycleNextHead})
	failure := f.ReportReview(t, owed, binding, reviewer, "fail")
	stillHeld := f.Workflow(t)
	if slot := apitest.TaskSlotIn(t, stillHeld, "join"); slot.Attempt != fix {
		t.Fatalf("report settlement replaced repair %s before a daemon take: %+v", fix, slot)
	}
	replacement := f.TaskWorkflowRig.TakeReturned(t, "join", "", fixed, []string{failure.ID})
	after := f.Workflow(t)
	slot := apitest.TaskSlotIn(t, after, "join")
	current := apitest.TaskAttemptIn(t, after, slot.Attempt)
	if slot.Attempt != replacement || slot.Attempt == join || slot.Attempt == fix || slot.TeamRun != f.Team || !slot.LaunchReady || current.Report != nil ||
		!slices.Contains(current.Findings, failure.ID) || !slices.Contains(current.Findings, fixed.ID) || len(after.FailureRounds) != 0 {
		t.Fatalf("the late failed review did not reopen the finished fix with the exact finding: slot=%+v attempt=%+v rounds=%+v", slot, current, after.FailureRounds)
	}
}

func TestTaskRetakeTransfersActiveCIFixAndItsFindings(t *testing.T) {
	t.Parallel()
	contributor := map[string]any{"id": "work", "role": "implementer", "merges": false}
	joinTask := apitest.JoinedTask()
	joinTask["needs"] = []string{"work"}
	reviewWork := map[string]any{"id": "review-work", "role": "reviewer", "attests": []string{"work"}}
	f := testserver.NewTaskSettlementFixture(t, contributor, joinTask, reviewWork, apitest.ReviewOfJoin("review-join"))
	firstWork := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-implementer")
	workReceipt := f.ReportFor(t, firstWork, f.Confirm(t, firstWork, f.Team, implementer), implementer,
		report.Facts{Summary: "First input", Commit: strings.Repeat("a", 40), Body: "{}"})
	join := f.Take(t, "join", f.Team)
	joiner := f.Worker(t, "session-joiner")
	joinReceipt := f.ReportFor(t, join, f.ConfirmAt(t, join, joiner, apitest.TaskWorkflowHead), joiner,
		report.Facts{Summary: "First join", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	owed := f.Take(t, "review-join", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	owedBinding := f.ConfirmAt(t, owed, reviewer, apitest.TaskWorkflowHead)
	f.PublishAt(t, apitest.TaskWorkflowHead, nil, testserver.FailedBuild())
	before := f.Workflow(t)
	if len(before.CIFailures) != 1 || before.CIFailures[0].Source != join || before.CIFailures[0].Fix != "" || len(before.FailureRounds) != 1 {
		t.Fatalf("CI did not record exactly one pending return for the held join: %+v", before)
	}
	oldFix := f.TaskWorkflowRig.TakeReturned(t, "join", "", joinReceipt, nil, "build")
	started := f.Workflow(t)
	attempt := apitest.TaskAttemptIn(t, started, oldFix)
	if attempt.Report != nil || len(attempt.Launches) != 0 || attempt.Previous != join ||
		apitest.TaskSlotIn(t, started, "join").Attempt != oldFix || len(started.CIFailures) != 1 || started.CIFailures[0].Fix != oldFix {
		t.Fatalf("original fix is not the assigned unstarted replacement for %s: %+v", join, attempt)
	}
	if !slices.Contains(attempt.Findings, joinReceipt.ID) {
		t.Errorf("original fix %s is missing the exact join receipt %s: %v", oldFix, joinReceipt.ID, attempt.Findings)
	}
	workCheck := f.Take(t, "review-work", f.Team)
	workFinding := f.ReportFor(t, workCheck, f.Confirm(t, workCheck, f.Team, reviewer), reviewer,
		report.Facts{Summary: "Input needs work", Verdict: "fail", Commit: strings.Repeat("a", 40), Body: "{}"})
	returnedWork := f.TaskWorkflowRig.TakeReturned(t, "work", "", workReceipt, []string{workFinding.ID})
	nextWork := apitest.TaskSlotIn(t, f.Workflow(t), "work").Attempt
	if nextWork == "" || nextWork == firstWork || nextWork != returnedWork {
		t.Fatalf("the independent failed review did not reopen the input: %s", nextWork)
	}
	f.ReportFor(t, nextWork, f.Confirm(t, nextWork, f.Team, implementer), implementer,
		report.Facts{Summary: "Changed input", Commit: strings.Repeat("b", 40), Body: "{}"})
	newFix := f.Take(t, "join", f.Team)
	if newFix == oldFix {
		t.Fatalf("take restored the old fix's immutable input: %s", oldFix)
	}
	after := f.Workflow(t)
	replacement := apitest.TaskAttemptIn(t, after, newFix)
	if len(after.FailureRounds) != 1 || slices.Contains(after.FailureRounds[0].Members, oldFix) ||
		!slices.Contains(after.FailureRounds[0].Members, newFix) || len(after.CIFailures) != 1 || after.CIFailures[0].Fix != newFix ||
		!slices.Equal(replacement.Inputs, []workflowstore.AttemptInput{{Attempt: nextWork}}) || !slices.Equal(replacement.Findings, []string{joinReceipt.ID}) {
		t.Errorf("replacement %+v did not inherit the exact open fix and finding: rounds=%+v CI=%+v", replacement, after.FailureRounds, after.CIFailures)
	}
	f.ReportReview(t, owed, owedBinding, reviewer, "pass")
	f.ReportFor(t, newFix, f.ConfirmAt(t, newFix, joiner, apitest.TaskWorkflowHead), joiner,
		report.Facts{Summary: "Fixed the build for the changed input", Verdict: "pass", Commit: apitest.LifecycleNextHead})
	if finished := f.Workflow(t); len(finished.FailureRounds) != 0 || apitest.TaskSlotIn(t, finished, "join").Attempt != newFix {
		t.Fatalf("the superseded unreported fix still blocks round completion: %+v", finished.FailureRounds)
	}
}

func TestTaskRetakeKeepsTheClosedRoundFindingAfterInputReplacement(t *testing.T) {
	contributor := map[string]any{"id": "work", "role": "implementer", "merges": false}
	joinTask := apitest.JoinedTask()
	joinTask["needs"] = []string{"work"}
	reviewTask := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work", "join"}}
	f := testserver.NewTaskSettlementFixture(t, contributor, joinTask, reviewTask, apitest.ReviewOfJoin("peer"))
	work := f.Take(t, "work", f.Team)
	implementer := f.Worker(t, "session-implementer")
	reportWork := func(id, head string) report.Receipt {
		t.Helper()
		return f.ReportFor(t, id, f.Confirm(t, id, f.Team, implementer), implementer,
			report.Facts{Summary: "Work for the join", Commit: head, Body: "{}"})
	}
	workReceipt := reportWork(work, strings.Repeat("a", 40))
	join := f.Take(t, "join", f.Team)
	f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	joinReceipt := *apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
	peer := f.Take(t, "peer", f.Team)
	peerReviewer := f.Worker(t, "session-peer-reviewer")
	peerBinding := f.ConfirmAt(t, peer, peerReviewer, apitest.TaskWorkflowHead)
	review := f.Take(t, "review", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	receipt := f.ReportFor(t, review, f.Confirm(t, review, f.Team, reviewer), reviewer, report.Facts{
		Summary: "Both changes need work", Verdict: "fail", Commit: apitest.TaskWorkflowHead, Body: "{}", FailedTasks: []string{"work", "join"},
	})
	passed := f.ReportReview(t, peer, peerBinding, peerReviewer, "pass")
	settled := f.Workflow(t)
	if len(settled.FailureRounds) != 1 || !slices.Contains(settled.FailureRounds[0].Reports, passed.ID) {
		t.Fatalf("the confirmed peer's passing report did not settle in the same round: %+v", settled.FailureRounds)
	}
	findings := []string{receipt.ID}
	joinFindings := []string{receipt.ID, passed.ID}
	pendingJoin := f.TaskWorkflowRig.TakeReturned(t, "join", "", joinReceipt, findings)
	newWork := f.TaskWorkflowRig.TakeReturned(t, "work", "", workReceipt, findings)
	closed := f.Workflow(t)
	pending := apitest.TaskAttemptIn(t, closed, pendingJoin)
	if len(closed.FailureRounds) != 0 || apitest.TaskSlotIn(t, closed, "work").Attempt != newWork ||
		apitest.TaskSlotIn(t, closed, "join").Attempt != pendingJoin || pending.Previous != join ||
		!slices.Equal(pending.Inputs, []workflowstore.AttemptInput{{Attempt: work}}) || !slices.Equal(pending.Findings, joinFindings) {
		t.Fatalf("the signed returns did not close the round with the original join input and both receipts %v: %+v", joinFindings, pending)
	}
	if returned := apitest.TaskAttemptIn(t, closed, newWork); !slices.Equal(returned.Findings, findings) {
		t.Fatalf("the passing peer's receipt entered the work's findings: %+v", returned)
	}
	reportWork(newWork, strings.Repeat("b", 40))
	replacement := f.Take(t, "join", f.Team)
	after := apitest.TaskAttemptIn(t, f.Workflow(t), replacement)
	if after.ID == pendingJoin || after.Previous != pendingJoin || !slices.Equal(after.Findings, joinFindings) ||
		!slices.Equal(after.Inputs, []workflowstore.AttemptInput{{Attempt: newWork}}) {
		t.Fatalf("retaking the unopened join did not keep its original receipts %v with the new input: %+v", joinFindings, after)
	}
}
