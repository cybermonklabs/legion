package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestConfiguredReviewApprovalQueuesMergeStateRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := withDeployment(returnEngine())
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"critic": "review"}, "implementer", "critic", "acceptance:owner")
	seedPR(t, pool, record.PullRequest{Issue: root.Key, Task: "a", Repo: root.Repo, Number: 42, Branch: claim.IssueBranch(root.Key),
		State: record.PullRequestOpen, HeadSHA: stepCommitX, MergeState: record.MergeStateBlocked})
	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.start(ctx, tx, s, "critic", record.WaitedStart{}, taskPull{})
	})
	deliverStart(t, pool, root.Key, "a", "critic")
	run := taskRoleRun(t, pool, engine, root.Key, "a", "critic")
	var reads []PullRequestKey
	engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }
	mustTake(t, "the critic's approving completion", complete(t, pool, engine, "critic-approved", reviewCompletionOfRun(root.Key, run, stepCommitX, "pass")))
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
	want := []PullRequestKey{{Repo: root.Repo, Number: 42}}
	if !slices.Equal(reads, want) {
		t.Errorf("merge-state reads = %v; want %v after the critic approves", reads, want)
	}
}
