//go:build testhooks

package architecture

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/legion"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const raisedSyncFence = 2

func fencedSync(epoch int64, steps *atomic.Int32) context.Context {
	step := legion.TransactionStep("CORE", epoch, func(string, *legion.StaleEpochError) {
		steps.Add(1)
	}, legion.StepHooks{})
	return store.WithFenceStep(context.Background(), step)
}

func raiseSyncFence(t *testing.T, database *store.Store) {
	t.Helper()
	result, err := legion.RaiseFence(t.Context(), database.Pool, "CORE", raisedSyncFence, "legion-daemon:CORE", legion.RaiseHooks{})
	if err != nil || !result.Raised || result.Fence.Epoch != raisedSyncFence {
		t.Fatalf("raise CORE's fence: %+v, err %v; want epoch %d", result, err, raisedSyncFence)
	}
}

func syncRefusedAtEpoch(err error, epoch int64) bool {
	var stale *legion.StaleEpochError
	return errors.As(err, &stale) && stale.Project == "CORE" && stale.Epoch == epoch && stale.Fence == raisedSyncFence
}

func TestASyncRefusedAtItsStartersFenceAnswersNoOtherCaller(t *testing.T) {
	t.Parallel()
	for _, shared := range []struct {
		name  string
		ended bool
	}{{"joined while it runs", false}, {"looked up once it ended", true}} {
		for _, caller := range []struct {
			name   string
			fenced bool
			epoch  int64
		}{{"a daemon at the fence's epoch", true, raisedSyncFence}, {"a person", false, 0}, {"another deposed daemon", true, 0}} {
			t.Run(shared.name+"/"+caller.name, func(t *testing.T) {
				t.Parallel()
				rig := newRefusersRig(t, 0)
				installation := rig.holdNextInstallation(t)
				var stamped, starterSteps, callerSteps atomic.Int32
				callerStamped, held := make(chan struct{}), make(chan struct{})
				releaseCaller := sync.OnceFunc(func() { close(held) })
				t.Cleanup(releaseCaller)
				rig.process.afterCalledAt = func() {
					if stamped.Add(1) == 2 {
						close(callerStamped)
						if shared.ended {
							<-held
						}
					}
				}
				syncUnder := func(ctx context.Context) <-chan syncAnswer {
					answer := make(chan syncAnswer, 1)
					go func() {
						source, err := rig.process.Sync(ctx, "CORE", archRepo)
						answer <- syncAnswer{source: source, err: err}
					}()
					return answer
				}

				starter := syncUnder(fencedSync(1, &starterSteps))
				arrived, _ := installation.channels(t)
				receiveBeforeTheDeadline(t, "the starter's run to reach its installation lookup", arrived)
				ctx := context.Background()
				if caller.fenced {
					ctx = fencedSync(caller.epoch, &callerSteps)
				}
				later := syncUnder(ctx)
				receiveBeforeTheDeadline(t, "the later caller to stamp its call", callerStamped)
				if !shared.ended {
					testwait.WithinPolling(t, beforeTheDeadline(t), testwait.Poll, "the later caller to join the starter's run",
						func() bool { return rig.taken.Load() >= 2 })
				}
				raiseSyncFence(t, rig.database)
				installation.releaseHeld(t)
				if answer := receiveBeforeTheDeadline(t, "the starter's answer", starter); !syncRefusedAtEpoch(answer.err, 1) {
					t.Fatalf("the starter answered %+v (err %v); want its own refusal", answer.source, answer.err)
				}
				if shared.ended {
					waitForPushWorkers(t, rig.process)
					if commit := recordedImport(t, rig.database); commit != commitOne {
						t.Fatalf("the independent wake imported %q; want %s before the later caller can use its answer", commit, commitOne)
					}
				}
				releaseCaller()
				answer := receiveBeforeTheDeadline(t, "the later caller's answer", later)
				if caller.fenced && caller.epoch < raisedSyncFence {
					if !syncRefusedAtEpoch(answer.err, caller.epoch) {
						t.Fatalf("the later caller answered err %v; want its own refusal at epoch %d", answer.err, caller.epoch)
					}
				} else if answer.err != nil || commitOf(answer) != commitOne {
					t.Fatalf("the later caller answered commit %s, err %v; want %s with no error", commitOf(answer), answer.err, commitOne)
				}
				if got := callerSteps.Load(); (got > 0) != caller.fenced {
					t.Fatalf("the later caller's own fence step ran %d times; fenced: %t", got, caller.fenced)
				}
				if starterSteps.Load() == 0 {
					t.Fatal("the starter's fence step never ran, so nothing refused its run")
				}
			})
		}
	}
}

func TestAPushThatJoinsASyncRefusedAtItsStartersFenceIsImported(t *testing.T) {
	t.Parallel()
	rig := newRefusersRig(t, 0)
	installation := rig.holdNextInstallation(t)
	var steps atomic.Int32
	starter := make(chan syncAnswer, 1)
	go func() {
		source, err := rig.process.Sync(fencedSync(1, &steps), "CORE", archRepo)
		starter <- syncAnswer{source: source, err: err}
	}()
	arrived, _ := installation.channels(t)
	receiveBeforeTheDeadline(t, "the starter's run to reach its installation lookup", arrived)
	mark := claimAndMarksOf(t, rig.database)
	if err := handPush(context.Background(), rig.process, archRepo, "main"); err != nil {
		t.Fatal(err)
	}
	if pushed := claimAndMarksOf(t, rig.database); pushed.claim != mark.claim || pushed.marks != mark.marks+1 {
		t.Fatalf("the push left %+v; want the held claim and one more mark than %+v", pushed, mark)
	}
	raiseSyncFence(t, rig.database)
	installation.releaseHeld(t)
	if answer := receiveBeforeTheDeadline(t, "the starter's answer", starter); !syncRefusedAtEpoch(answer.err, 1) {
		t.Fatalf("the starter answered %+v (err %v); want its own refusal", answer.source, answer.err)
	}
	waitForPushWorkers(t, rig.process)
	if commit := recordedImport(t, rig.database); commit != commitOne {
		t.Fatalf("the push left the source at %q; want it imported at %s", commit, commitOne)
	}
}
