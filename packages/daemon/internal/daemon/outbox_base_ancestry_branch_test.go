package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestBaseAncestryReadsTheTasksPullRequestBase(t *testing.T) {
	t.Parallel()
	r := newTaskBranchRig(t, plannedTask{id: "a"}, plannedTask{id: "c", needs: []string{"a"}}, plannedTask{id: "d", needs: []string{"c"}})
	head := r.github.Commit(t, r.branch(t, "c"), map[string]string{"c.txt": "work"}, "c")
	fixturegit.Isolated(t, t.TempDir()).Run(r.github.Dir(), "git", "update-ref", "refs/heads/"+r.branch(t, "a"), head)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.SetPassedHead(ctx, tx, taskBranchIssue.Key, 1, "c", head)
	}); err != nil {
		t.Fatal(err)
	}
	row, err := record.NewOutboxRow(taskBranchIssue.Key, record.BaseAncestryRead{Generation: 1}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	row.ID = 432
	if err := r.runner.run(t.Context(), row); err != nil {
		t.Fatalf("read task base: %v", err)
	}
	if got := r.task(t, "c").PassedHeadOnBase; got != head {
		t.Fatalf("c's base-held head = %q, want %q on a's branch, which main does not hold", got, head)
	}
}
