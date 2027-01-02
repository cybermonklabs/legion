//go:build testhooks

package cireconcile

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
	"github.com/cybermonklabs/legion/dispatch/internal/delivery/deliverytest"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestTheRecordsOfAHeadWaitForItWithNoConnection(t *testing.T) {
	t.Parallel()
	for _, same := range []bool{true, false} {
		name, from, count := "the pull requests of the waiting head writes", 1, storetest.FullPlaces
		if !same {
			name, from, count = "others that another process has", 101, 3
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, database := t.Context(), storetest.Open(t)
			numbers := make([]int64, count)
			for index := range numbers {
				numbers[index] = int64(from + index)
				if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, deliverytest.OpenHead(gitHubRepository, from+index, "")); err != nil {
					t.Fatal(err)
				}
			}
			var written atomic.Int64
			storetest.RequireWaitBesideFullPlaces(t, database, gitHubRepository, func(ctx context.Context, tx pgx.Tx) error {
				if same {
					return nil
				}
				return store.LockPullRequestHeads(ctx, tx, gitHubRepository, numbers)
			}, func(ctx context.Context, pool *store.Pool, number int, issue string) error {
				return delivery.UpsertPullRequestHead(ctx, pool, events.NewBroker(), deliverytest.OpenHead(gitHubRepository, number, issue))
			}, func(pool *store.Pool) []func(ctx context.Context) error {
				r := &Reconciler{Pool: pool}
				writes := make([]func(ctx context.Context) error, count)
				for index := range writes {
					head := deliverytest.OpenHead(gitHubRepository, from+index, "")
					writes[index] = func(ctx context.Context) error {
						wrote, err := r.writeUnderHeadLock(ctx, head.Repo, head.Number, head.HeadSHA, func(ctx context.Context, tx pgx.Tx) (bool, error) {
							return r.stillCurrent(ctx, tx, unreadHead{repo: head.Repo, number: head.Number, sha: head.HeadSHA})
						}, func(context.Context) { written.Add(1) })
						if err == nil && !wrote {
							err = errors.New("the records of a head that did not move are not written")
						}
						return err
					}
				}
				return writes
			})
			if got := written.Load(); got != int64(count) {
				t.Errorf("the records are written %d times, want once for each of %d heads", got, count)
			}
		})
	}
}

func TestAHeadsRecordsMayTakeLongerThanAStepKeepsItsLocks(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	const hold = time.Second
	h.slowHeads(func(ctx context.Context, write int) error {
		if write == 1 {
			testwait.Within(ctx.Done(), hold+hold/5)
		}
		return ctx.Err()
	})
	limits := h.reconciler.Pool.TurnLimits()
	limits.Hold = hold
	h.reconciler.Pool.SetTurnLimitsForTest(limits)

	h.pass()

	h.requireBothSuites()
}
