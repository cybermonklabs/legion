package api

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The workflow engine's GitHub review path no longer decides a review round. These tests hold
// its two outcomes on the native task path, where the reviewer's own report at its bound head
// decides: an approval standing on a merged head ends the review round and moves the issue to
// its acceptance, and an independent rejection of merged work records one defect and never
// reopens the merge.

func requireNativeMergeKept(t *testing.T, stage string, w workflowstore.TaskWorkflow, producer, producerReceipt string) {
	t.Helper()
	kept := taskAttemptIn(t, w, producer)
	joins := 0
	for _, attempt := range w.Attempts {
		if attempt.Task == "join" {
			joins++
		}
	}
	pull := slices.IndexFunc(w.PullRequests, func(p workflowstore.TaskPull) bool {
		return strings.EqualFold(p.Repository, settlementRepo) && p.Number == settlementPull
	})
	if !kept.Delivered || kept.Report == nil || kept.Report.ID != producerReceipt ||
		taskSlotIn(t, w, "join").Attempt != producer || joins != 1 ||
		pull < 0 || w.PullRequests[pull].State != "merged" || w.PullRequests[pull].Merge != mergeCommit {
		t.Fatalf("%s reopened or replaced the merged work %s: %+v", stage, producer, w)
	}
	if slices.ContainsFunc(w.FailureRounds, func(round workflowstore.TaskFailureRound) bool {
		return slices.Contains(round.Failed, producer) || slices.Contains(round.Inputs, producer)
	}) {
		t.Fatalf("%s opened a failure round on the merged work %s: %+v", stage, producer, w.FailureRounds)
	}
}

func TestNativeApprovalStandingOnAMergedHeadEndsTheReviewRound(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"),
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"review"}})
	f.recordCurrentPullProof(t, taskWorkflowHead)
	producer := f.take(t, "join", f.team)
	f.reportJoin(t, producer, taskWorkflowHead, taskWorkflowHead)
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-merged-head-reviewer")
	binding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)

	before := f.workflow(t)
	merged := taskAttemptIn(t, before, producer)
	if open := taskAttemptIn(t, before, review); !merged.Delivered || merged.Report == nil ||
		!open.Current || open.Report != nil || taskSlotIn(t, before, "accept").Ready {
		t.Fatalf("fixture needs merged work under an open review, with acceptance not yet ready: %+v", before)
	}

	approval := f.reportFor(t, review, binding, reviewer, report.Facts{
		Summary: "Approved the merged head", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}",
	})
	after := f.workflow(t)
	decided := taskAttemptIn(t, after, review)
	if decided.Report == nil || decided.Report.ID != approval.ID || decided.Report.Commit != taskWorkflowHead ||
		decided.Decision != "pass" || !decided.PassStands || taskSlotIn(t, after, "review").Attempt != review {
		t.Fatalf("the approval standing on the merged head did not end the review round: %+v", decided)
	}
	if accept := taskSlotIn(t, after, "accept"); accept.Role != "acceptance" || !accept.Ready || accept.Attempt != "" {
		t.Fatalf("the review round ended without moving the issue to its acceptance: %+v", accept)
	}
	if len(after.Defects) != 0 {
		t.Fatalf("an approval recorded defects: %+v", after.Defects)
	}
	requireNativeMergeKept(t, "the approval", after, producer, merged.Report.ID)
}

func TestNativeRejectionOfMergedWorkRecordsOneDefectAndNeverReopensIt(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"),
		map[string]any{"id": "dependent", "role": "reviewer", "needs": []string{"join"}})
	f.recordCurrentPullProof(t, taskWorkflowHead)
	producer := f.take(t, "join", f.team)
	joiner := f.reportJoin(t, producer, taskWorkflowHead, taskWorkflowHead)
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-independent-reviewer")
	binding := f.confirmAt(t, review, reviewer, taskWorkflowHead)
	dependent := f.take(t, "dependent", f.team)
	dependentWorker := f.worker(t, "session-dependent-reviewer")
	dependentBinding := f.confirmAt(t, dependent, dependentWorker, taskWorkflowHead)
	recordHistoricalDefectTestDelivery(t, f, taskWorkflowHead)

	before := f.workflow(t)
	merged := taskAttemptIn(t, before, producer)
	if !merged.Delivered || merged.Report == nil || len(before.Defects) != 0 ||
		!slices.Equal(taskAttemptIn(t, before, review).Inputs, []workflowstore.AttemptInput{{Attempt: producer, Attests: true}}) ||
		!slices.Equal(taskAttemptIn(t, before, dependent).Inputs, []workflowstore.AttemptInput{{Attempt: producer}}) {
		t.Fatalf("fixture needs merged work, a reviewer that attests it and a reviewer that only needs it: %+v", before)
	}
	producerReceipt := merged.Report.ID
	requireDefects := func(stage string, want []workflowstore.TaskDefect) workflowstore.TaskWorkflow {
		t.Helper()
		w := f.workflow(t)
		var rows int64
		if err := f.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_defects where issue_key = $1`,
			f.issue.Key).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(w.Defects, want) || rows != int64(len(want)) {
			t.Fatalf("%s: defects %+v in %d rows, want exactly %+v", stage, w.Defects, rows, want)
		}
		requireNativeMergeKept(t, stage, w, producer, producerReceipt)
		return w
	}

	rejection := report.Facts{Summary: "Review found a defect in the merged work", Verdict: "fail",
		Commit: taskWorkflowHead, Body: "{}", FailedTasks: []string{"join"}}
	notAttested := rejection
	notAttested.FailedTasks = []string{"dependent"}
	assertRankRouteRefusal(t, f.submit(t, review, binding, reviewer, notAttested), http.StatusBadRequest, "RUN_REPORT_INPUT")
	otherHead := rejection
	otherHead.Commit = lifecycleNextHead
	assertRankRouteRefusal(t, f.submit(t, review, binding, reviewer, otherHead), http.StatusBadRequest, "RUN_REPORT_INPUT")
	withoutCommit := rejection
	withoutCommit.Commit = ""
	assertRankRouteRefusal(t, f.submit(t, review, binding, reviewer, withoutCommit), http.StatusBadRequest, "RUN_REPORT_INPUT")
	wantStatus(t, "refuse the author's rejection through the reviewer's launch",
		f.submit(t, review, binding, joiner, rejection), http.StatusForbidden)
	requireDefects("the refused rejections", nil)

	receipt := f.reportFor(t, review, binding, reviewer, rejection)
	want := []workflowstore.TaskDefect{{Attempt: producer, Receipt: receipt.ID}}
	after := requireDefects("the independent rejection", want)
	if decided := taskAttemptIn(t, after, review); decided.Report == nil || decided.Report.ID != receipt.ID ||
		decided.Decision != "pass" || !decided.PassStands {
		t.Fatalf("a rejection of only merged work must proceed as after a pass: %+v", decided)
	}

	replay := decodeBody[report.Receipt](t, wantStatus(t, "repeat the identical rejection",
		f.submit(t, review, binding, reviewer, rejection), http.StatusOK))
	repeated := requireDefects("the identical repeat", want)
	if replay.ID != receipt.ID || !reflect.DeepEqual(repeated.Attempts, after.Attempts) ||
		!reflect.DeepEqual(repeated.FailureRounds, after.FailureRounds) {
		t.Fatalf("the identical repeat recorded something new: receipt %+v, want %s; before %+v, after %+v",
			replay, receipt.ID, after, repeated)
	}
	changed := rejection
	changed.Summary = "Another account of the same rejection"
	assertRankRouteRefusal(t, f.submit(t, review, binding, reviewer, changed), http.StatusConflict, "RUN_REPORT_CONFLICT")
	requireDefects("a changed repeat", want)

	assertRankRouteRefusal(t, f.submit(t, dependent, dependentBinding, dependentWorker, rejection),
		http.StatusBadRequest, "RUN_REPORT_INPUT")
	requireDefects("the dependent's rejection naming the merged work", want)
	own := f.reportFor(t, dependent, dependentBinding, dependentWorker, report.Facts{
		Summary: "The dependent review failed its own task", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}",
	})
	if final := requireDefects("the dependent's own failure", want); taskAttemptIn(t, final, dependent).Report == nil ||
		taskAttemptIn(t, final, dependent).Report.ID != own.ID {
		t.Fatalf("the dependent's own failure lost its receipt %s: %+v", own.ID, final)
	}
}
