package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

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
