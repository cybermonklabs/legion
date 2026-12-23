package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestFlowHeldTaskMergeIsNoDelivery(t *testing.T) {
	t.Parallel()
	pool, engine, root, _ := seedMergeShape(t, mergeShape{tasks: []planTask{atMerge("a", record.TaskRunning), atMerge("b", record.TaskRunning)}})
	heldForSinks(t, pool, engine, root.Key, "before the person's merge", phase.Merging)
	ctx := t.Context()
	var run int64
	if err := pool.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by)
		values ($1, $2, $3, 'admission') returning id`, root.Project, root.Key, stepClock.Add(-time.Hour)).Scan(&run); err != nil {
		t.Fatal(err)
	}
	mustSpend(t, "the person's merge of b's pull request", applyFacts(t, pool, engine)("merged-b",
		intake.PullRequestMerged{Repo: root.Repo, Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b", Base: "main", MergedAt: stepClock}))
	var state record.PullRequestState
	if err := pool.QueryRow(ctx, `select state from pull_requests where repo=$1 and number=45`, root.Repo).Scan(&state); err != nil || state != record.PullRequestMerged {
		t.Fatalf("held task's pull request state: got %q (%v), want merged", state, err)
	}
	var delivered *time.Time
	if err := pool.QueryRow(ctx, `select delivered_at from flow_runs where id=$1`, run).Scan(&delivered); err != nil || delivered != nil {
		t.Fatalf("held task's run %d delivery: got %v (%v), want null", run, delivered, err)
	}
}
