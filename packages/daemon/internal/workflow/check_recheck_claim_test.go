package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ClaimRow can lease a successor while its predecessor remains leased. Neither completing row
// stands for the newer work still owed by a read that omits its triggering run.
func TestReview3FollowupOverlappingSameBasisRows(t *testing.T) {
	t.Parallel()
	for _, keepOlder := range []bool{false, true} {
		name := "older-row-finished-control"
		if keepOlder {
			name = "older-row-remains-during-successor"
		}
		t.Run(name, func(t *testing.T) {
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
			since := armedSeed(t, pool)
			missing := intake.CheckStartRead{Issue: "LEGION-208", Number: 42, Head: conflictHead, Since: since,
				Required: []string{"build"}, Missing: []intake.MissingCheck{{Context: "build", App: 99, Runs: []int64{73}}}}
			applyRefusingNothing(t, pool, readsAfter(15*time.Minute), missing)
			applyRefusingNothing(t, pool, readsAfter(16*time.Minute), progressOf(conflictHead, []intake.ProgressCheck{checkRun("build", 74, "queued", "", 16*time.Minute)}))
			var older int64
			if err := pool.QueryRow(t.Context(), `select id from outbox where kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&older); err != nil {
				t.Fatal(err)
			}
			stale := missing
			stale.Recheck = true
			stale.RowID = older
			stale.RetryAt = firstConflictRead.Add(18 * time.Minute)
			applyRefusingNothing(t, pool, readsAfter(17*time.Minute), stale)
			var newer int64
			if err := pool.QueryRow(t.Context(), `select id from outbox where kind='stall_read' and payload->>'what'='check_recheck' and id<>$1`, older).Scan(&newer); err != nil {
				t.Fatal(err)
			}
			if !keepOlder {
				if _, err := pool.Exec(t.Context(), `delete from outbox where id=$1`, older); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := pool.Exec(t.Context(), `update outbox set lease_token='overlap-older-runner',lease_until=$2 where id=$1`, older, firstConflictRead.Add(20*time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				_, claimed, err := record.NewStore().ClaimRow(ctx, tx, newer, firstConflictRead.Add(18*time.Minute), 30*time.Second)
				if err != nil {
					return err
				}
				if !claimed {
					t.Fatal("the real scheduler did not permit the successor beside its predecessor")
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			stale.RowID = newer
			stale.RetryAt = firstConflictRead.Add(19 * time.Minute)
			applyRefusingNothing(t, pool, readsAfter(18*time.Minute), stale)
			// A repeated unresolved observation must coalesce with the new successor, not add a
			// row per application. This also controls a predicate that simply sees no queued row.
			applyRefusingNothing(t, pool, readsAfter(18*time.Minute), stale)
			if _, err := pool.Exec(t.Context(), `delete from outbox where id=any($1::bigint[])`, []int64{older, newer}); err != nil {
				t.Fatal(err)
			}
			if len(recordedPR(t, pool, "LEGION-208").StallNotices) == 0 {
				t.Fatal("the App-less observation must not clear debt")
			}
			if got := len(checkRechecks(t, pool)); got != 1 {
				t.Fatalf("after both completed rows finish, successor count=%d, want 1", got)
			}
			var nextID int64
			var nextAt time.Time
			if err := pool.QueryRow(t.Context(), `select id,next_at from outbox where kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&nextID, &nextAt); err != nil {
				t.Fatal(err)
			}
			if nextID <= newer || !nextAt.Equal(stale.RetryAt) {
				t.Fatalf("successor row=%d due=%s, want row newer than %d due=%s", nextID, nextAt, newer, stale.RetryAt)
			}
		})
	}
}
