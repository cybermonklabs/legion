package admit

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func recoverListed(t *testing.T, pool *pgxpool.Pool, admission *Admission, listed []intake.DispatchIssue) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Recover(ctx, tx, listed, intake.NoBarrier(), intake.DispatchConsumerPosition{Idle: true}); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	drainRank(t, pool, admission)
}

// TestARecoveryListingWakesTheParentOfACancelledChildWithNoRecord: a child whose managing parent
// cancelled its close takes no issue row of its own, so recovery finds no record for it. Its
// summary still carries the decision the parent waits for, and the apply path hands it to the
// workflow engine, which ends the parent's wait. Recovery reads the applied sequence of a listed
// summary that admits nothing in one query and decides it with no further read; that shortcut must
// not swallow this summary.
//
// The reading is the engine's own line, which only wakeParentOfCancelledChild writes: the pass that
// follows the recovery returns a parent whose mirror shows every child finished, by another route
// and another line, so the parent's wait alone says nothing about the path under test. The control
// is the same listing with no cancellation sequence, which the engine does not treat as a
// cancellation and which must leave that line unwritten.
func TestARecoveryListingWakesTheParentOfACancelledChildWithNoRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		cancelled int64
		wakes     bool
	}{
		{name: "a cancelled close", cancelled: 3, wakes: true},
		{name: "a close with no cancellation", cancelled: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &testlog.Buffer{}
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(logs, nil)))
			spWaiting(t, pool, spParent, phase.Testing, "children", "its children work", nil)
			spMirror(t, pool, spChild, record.DoneStatus, spParent, 3)
			if waiting := issue(t, pool, spParent); !waiting.WaitsOnChildren() {
				t.Fatalf("the seeded parent waits on no child: %+v", waiting.ChildrenWait)
			}
			if stored := maybeIssue(t, pool, spChild); stored != nil {
				t.Fatalf("the cancelled child has an issue row of its own, so the test would not read the path it stands for: %+v", stored)
			}

			recoverListed(t, pool, admission, []intake.DispatchIssue{{Key: spChild, Seq: 3,
				Status: record.DoneStatus, Parent: spParent, CancelledCloseSeq: tc.cancelled, Listed: true}})

			const woke = "a cancelled child ends its parent's wait"
			if got, want := strings.Count(logs.String(), woke), map[bool]int{true: 1, false: 0}[tc.wakes]; got != want {
				t.Errorf("the recovery told of the wake %d times, want %d:\n%s", got, want, logs.String())
			}
		})
	}
}
