package workflowcore_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestDeferredApprovalRerunIsStoredOnlyAtMergeEntry(t *testing.T) {
	t.Parallel()
	const repo, old, head = "sjawhar/legion", "h2", "h3"
	const reviewer = int64(4)
	r := newRig(t, phase.Retro, nil)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: old, Base: "main",
		Approval: &record.Approval{Yes: true, Head: old}})
	r.seedEntry(claim.RoleImplementer, record.RunEntry{Entry: 2, Task: "Review the plan.", Given: "Review the plan."})
	applyRoundLoadFact(r, "forward-before-merge", intake.PullRequestSynchronized{Repo: repo, Number: 42,
		Before: old, HeadSHA: head, Base: "main", UpdatedAt: r.clock.Now(), Commits: &intake.HeadCommits{From: old, To: head}})

	atRetro := r.load(workflow.Event{})
	if task := atRetro.Tasks[0]; task.Line[task.At-1].Phase != workflow.Retro || len(task.Reruns) != 0 {
		t.Errorf("the reloaded task at retro = %+v; want no stored reruns before the merge", task)
	}
	implementer := runOf(t, atRetro, workflow.Implementer)
	r.clock.Advance(time.Second)
	const retroKey = "finish-retro"
	retro := workflow.Report{Key: retroKey, Task: "default", Claim: implementer.Claim, Role: workflow.Implementer,
		Generation: 7, Serving: 7, Entry: implementer.Entry, Commit: head, Rating: 4, Reason: "the plan fit"}
	result := r.apply(retroKey, workflow.NewReport(workflowcore.TimeOf(r.clock.Now()), retro))
	var reviewStarts int
	for _, e := range workflowEffects(result.Effects) {
		if e.Kind == workflow.EffectRefuse {
			t.Fatalf("retro completion refused: %+v", e.Refuse)
		}
		if e.Kind == workflow.EffectOweTask && e.Owe.Role == workflow.Reviewer && e.Owe.Place == reviewer {
			reviewStarts++
		}
	}
	if reviewStarts != 1 {
		t.Errorf("merge entry owed %d reviewer starts, want one", reviewStarts)
	}
	atMerge := r.load(workflow.Event{})
	if task := atMerge.Tasks[0]; task.Line[task.At-1].Phase != workflow.Merging ||
		!slices.Equal(task.Reruns, []int64{reviewer}) || task.RerunWhy != "no recorded approval names the prior head" {
		t.Fatalf("the reloaded task after merge entry = %+v; want the reviewer rerun and its approval reset reason persisted at the merge", task)
	}
	var current workflow.Run
	for _, run := range atMerge.Runs {
		if run.Task == "default" && run.Place == reviewer && run.Role == workflow.Reviewer && run.Entry > current.Entry {
			current = run
		}
	}
	if current.Entry == 0 || !current.Given {
		t.Fatalf("the reviewer rerun was not recorded: %+v", current)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		pr, err := records.PullRequestByNumber(ctx, tx, repo, 42)
		if err != nil {
			return err
		}
		pr.MergeState = record.MergeStateClean
		return records.PutPullRequest(ctx, tx, *pr)
	})
	r.clock.Advance(time.Second)
	const reviewKey = "approve-after-forward-merge"
	review := workflow.Report{Key: reviewKey, Task: "default", Claim: current.Claim, Role: workflow.Reviewer,
		Generation: 7, Serving: 7, Entry: current.Entry, Commit: head, Verdict: workflow.VerdictPass,
		Body: `{"review":"approved"}`, Record: "review-h3", Version: 1}
	result = r.apply(reviewKey, workflow.NewReport(workflowcore.TimeOf(r.clock.Now()), review))
	if !slices.ContainsFunc(workflowEffects(result.Effects), func(e workflow.Effect) bool {
		return e.Kind == workflow.EffectEndStep && e.Step.Role == workflow.Reviewer && e.Step.Entry == current.Entry && e.Step.Result == workflow.ResultPassed
	}) {
		t.Fatalf("the reviewer did not complete the persisted rerun: %+v", workflowEffects(result.Effects))
	}
	if task := r.load(workflow.Event{}).Tasks[0]; len(task.Reruns) != 0 || task.RerunWhy != "" {
		t.Errorf("the completed rerun is still stored: %v owed for %q", task.Reruns, task.RerunWhy)
	}
}
