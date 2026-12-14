package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The implementer's task names the task whose pull request the per-issue read judges only where the
// implementer's runs at the generation are of one task. CAPTURE-1's tasks a and b each stand at
// their implementer's step, a on the implementer's claim and b on implementer-2's: neither run names
// the task, so the read judges the task that merges, not a by the store's order of the runs.
func TestTheImplementersTaskIsNoneWhereItWorksTwoTasks(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedTasks(t, pool, []string{"a", "b"}, "")
	var issue *record.Issue
	var runs []record.Run
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = record.NewStore().Issue(ctx, tx, "CAPTURE-1"); err != nil {
			return err
		}
		runs, err = record.NewStore().Runs(ctx, tx, []string{"CAPTURE-1"})
		return err
	}); err != nil {
		t.Fatalf("read CAPTURE-1 and its runs: %v", err)
	}
	if issue == nil {
		t.Fatal("CAPTURE-1 is not recorded")
	}
	if got := implementerTask(*issue, runs); got != "" {
		t.Fatalf("the implementer's task of CAPTURE-1 = %q with runs %+v, want none: the implementer works tasks a and b", got, runs)
	}
}
