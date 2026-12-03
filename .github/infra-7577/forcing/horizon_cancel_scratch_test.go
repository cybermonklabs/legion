package api

// SCRATCH (INFRA-7577, approach A1's forcing arm): never on a branch a pull request holds. It is
// INFRA-7443's TestTheHorizonSurvivesItsCallersCancels (.github/infra-7443/forcing.diff at
// f5b30954474dd8c15a038dc2027fbc87244032ce, its first file) with its loop run until the test
// binary has lived 20 minutes, so it cancels the event horizon's statements and makes, drops and
// checkpoints databases beside the whole package for the whole run, as CI's job 139182217230 did
// around its crash (21 minutes into its tests).

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var (
	horizonCancelScratchRun   atomic.Int64
	horizonCancelScratchStart = time.Now()
)

const horizonCancelScratchFor = 20 * time.Minute

func TestTheHorizonSurvivesItsCallersCancels(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := database.Pool
	horizon := events.NewHorizon(pool)
	run := horizonCancelScratchRun.Add(1)
	ctx := t.Context()
	until := horizonCancelScratchStart.Add(horizonCancelScratchFor)

	base := fmt.Sprintf("horizon_cancel_scratch_%d_%d", time.Now().UnixNano(), run)
	if _, err := pool.Exec(ctx, "create database "+base+" strategy file_copy"); err != nil {
		t.Fatalf("create the copy's template %s: %v", base, err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "drop database if exists "+base+" with (force)"); err != nil {
			t.Logf("drop %s: %v", base, err)
		}
	})

	const callers = 8
	var calls, cancels atomic.Int64
	var done atomic.Bool
	var churn sync.WaitGroup
	churn.Go(func() {
		for i := 0; !done.Load(); i++ {
			name := fmt.Sprintf("%s_c%d", base, i)
			if _, err := pool.Exec(ctx, "create database "+name+" template "+base+" strategy file_copy"); err != nil {
				if ctx.Err() == nil {
					t.Logf("create %s: %v", name, err)
				}
				continue
			}
			if _, err := pool.Exec(ctx, "drop database "+name+" with (force)"); err != nil && ctx.Err() == nil {
				t.Logf("drop %s: %v", name, err)
			}
			if _, err := pool.Exec(ctx, "checkpoint"); err != nil && ctx.Err() == nil {
				t.Logf("checkpoint: %v", err)
			}
		}
	})

	var callersDone sync.WaitGroup
	for c := range callers {
		callersDone.Go(func() {
			for i := 0; time.Now().Before(until) && ctx.Err() == nil; i++ {
				callCtx, cancel := context.WithCancel(ctx)
				timer := time.AfterFunc(rand.N(2*time.Millisecond), func() { cancels.Add(1); cancel() })
				calls.Add(1)
				if (c+i)%2 == 0 {
					_, _ = horizon.Safe(callCtx)
				} else {
					_, _ = horizon.Mark(callCtx)
				}
				timer.Stop()
				cancel()
			}
		})
	}
	callersDone.Wait()
	done.Store(true)
	churn.Wait()
	t.Logf("infra-7577 forcing: calls=%d cancels=%d", calls.Load(), cancels.Load())
}
