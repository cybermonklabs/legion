package corerun_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The times a subject's events are applied at never go back, even where the clock steps back an
// hour between two applies: the second apply runs at the first one's time, through Apply and through
// ApplyIn alike. A core's step reads its event at that time (Core.At), so the events of one subject
// reach the step at times that do not decrease. The workflow core stamps each point it keeps of a
// lost worker with that time (workflow.LostWorker.At), so the points of one run come in time order.
//
// The fault it catches is an apply at the clock's own reading, which applies the second event an hour
// before the first.
func TestASubjectsApplyTimeNeverGoesBack(t *testing.T) {
	t.Parallel()
	later := epoch.Add(time.Hour)
	type runner = corerun.Runner[tallyState, tallyEvent, tallyEffect]
	for _, tc := range []struct {
		name  string
		apply func(t *testing.T, r *runner, pool *pgxpool.Pool, key string) corerun.Result[tallyEffect]
	}{
		{name: "Apply", apply: func(t *testing.T, r *runner, _ *pgxpool.Pool, key string) corerun.Result[tallyEffect] {
			return apply(t, r, "s", key, tallyEvent{Kind: "add", N: 1})
		}},
		{name: "ApplyIn", apply: func(t *testing.T, r *runner, pool *pgxpool.Pool, key string) corerun.Result[tallyEffect] {
			var result corerun.Result[tallyEffect]
			err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				result, err = r.ApplyIn(ctx, tx, "s", key, tallyEvent{Kind: "add", N: 1})
				return err
			})
			if err != nil {
				t.Fatalf("ApplyIn s %s: %v", key, err)
			}
			return result
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := tallyPool(t)
			r := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](store.NewPool(pool), tally{}).
				WithClock(&backClock{times: []time.Time{later, epoch}})
			first := tc.apply(t, r, pool, "add-1")
			second := tc.apply(t, r, pool, "add-2")
			if first.At != ms(later) || second.At != first.At || total(t, pool, "s") != 2 {
				t.Fatalf("the two applies ran at %d then %d with total %d; want both at %d, the first one's time, and total 2",
					first.At, second.At, total(t, pool, "s"), ms(later))
			}
		})
	}
}
