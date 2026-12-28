package daemon

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestMergeDoesNotQueueSiblingPullRequestCloses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "b", needs: []string{"a"}})
	const repo = "acme/widgets"
	for i, task := range []string{"a", "b"} {
		number := i + 1
		pr := record.PullRequest{Issue: taskBranchIssue.Key, Repo: repo, Number: number, Branch: rig.branch(t, task), Base: "main",
			HeadSHA: fmt.Sprintf("%040x", number), Failing: []string{}, State: record.PullRequestOpen, MergeState: record.MergeStateClean}
		if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error { return rig.records.PutPullRequest(ctx, tx, pr) }); err != nil {
			t.Fatalf("record pull request #%d: %v", number, err)
		}
	}

	applyFact(t, rig.pool, "test", "merged-2",
		intake.PullRequestMerged{Repo: repo, Number: 2, MergeSHA: "merge-2"}, rig.runner.handlers...)

	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		for i, want := range []record.PullRequestState{record.PullRequestOpen, record.PullRequestMerged} {
			number := i + 1
			pr, err := rig.records.PullRequestRowByNumber(ctx, tx, repo, number)
			if err != nil {
				return err
			}
			if pr == nil || pr.State != want {
				return fmt.Errorf("pull request #%d after the merge = %+v, want state %s", number, pr, want)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if closes := outboxRowsOfKindAnywhere(t, rig.pool, record.OutboxKind("task_pull_requests_close")); closes != 0 {
		t.Fatalf("after #2 merged with #1 still open, the outbox held %d sibling pull request close rows, want none", closes)
	}
}
