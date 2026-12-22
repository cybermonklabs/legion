package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// takeTimes records when each take a test names acquired (treelock.Hooks.AfterTake), by name.
type takeTimes struct {
	mu   sync.Mutex
	took map[string]time.Time
}

func (r *takeTimes) note(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.took == nil {
		r.took = map[string]time.Time{}
	}
	if _, seen := r.took[name]; !seen {
		r.took[name] = time.Now()
	}
}

func (r *takeTimes) at(name string) (time.Time, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.took[name]
	return at, ok
}

// adoptOutside applies an adoption of no children on pool, outside the daemon, its context marked
// name for the take holds, and answers its result when it ends. No handler runs: the adoption takes
// the barrier as its scope says (intake.ScopeOf) and writes its mark alone.
func adoptOutside(r *treesRig, name string) <-chan factOutcome {
	pool := r.outsidePool()
	done := make(chan factOutcome, 1)
	go func() {
		done <- factOutcome{err: applyOutside(markHold(context.Background(), name), pool, "trees-test", name, intake.ChildAdoption{Tree: r.roots[0].key})}
	}()
	return done
}

// waitOn waits for a backend that waits on the barrier in mode, and answers it.
func (r *treesRig) waitOn(mode, what string) int32 {
	r.t.Helper()
	var pid int32
	testwait.Until(r.t, what+" never waited on the barrier in "+mode, func() (map[int32]string, bool) {
		waiters := r.barrierWaiters()
		for waiter, asked := range waiters {
			if asked == mode {
				pid = waiter
				return waiters, true
			}
		}
		return waiters, false
	})
	return pid
}

// An adoption holds the project barrier in exclusive mode, held by a hook after its take. A fact
// of a tree the adoption does not touch asks for the barrier in shared mode and waits in pg_locks,
// holding no tree key, with none in common with the adoption, which holds none; it acquires only
// after the adoption commits. The negative control lets the adoption take the barrier in shared
// mode: the fact then acquires while the adoption is held, and the test fails.
func TestTheExclusiveBarrierBlocksAnUnrelatedTree(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	r := newTreesRig(t, 2, phase.Implementing)
	c := r.roots[1]
	adoption := newTreesTakeHold(marked("adoption"))
	defer adoption.let()
	useTakeHolds(t, nil, adoption)
	r.boot(nil)

	adopted := adoptOutside(r, "adoption")
	adoption.await(t, "the adoption")
	checks := r.publishChecks(c, 1)
	var waiter int32
	testwait.Until(t, "the unrelated settlement to wait on the barrier or commit", func() (map[int32]string, bool) {
		waiters := r.barrierWaiters()
		for pid, mode := range waiters {
			if mode == "ShareLock" {
				waiter = pid
				return waiters, true
			}
		}
		return waiters, r.applied("github", checks)
	})
	if waiter == 0 {
		t.Fatalf("the settlement of %s committed while the adoption held the barrier", c.key)
	}
	if keys := r.treeKeysOf(waiter); len(keys) != 0 {
		t.Fatalf("the waiting fact holds tree keys %v, want none while it waits on the barrier", keys)
	}
	if r.applied("github", checks) {
		t.Fatalf("the settlement of %s committed while the adoption held the barrier", c.key)
	}
	adoption.let()
	if outcome := <-adopted; outcome.err != nil {
		t.Fatalf("the adoption: %v", outcome.err)
	}
	r.awaitApplied("github", checks)
}

// A fact holds the barrier in shared mode. A cross-tree operation asks for it in exclusive mode,
// and the test waits until pg_locks shows that request waiting; then a fact of a third tree asks
// for it in shared mode and waits too. Once the first fact commits, the exclusive operation
// acquires before the later shared request, as the times of their takes show. The control,
// without the exclusive request, is that the third tree's fact acquires at once.
func TestAWaitingExclusiveGoesBeforeALaterShared(t *testing.T) {
	// Not parallel: treelock.UseHooks sets the process's one hook.
	for _, tc := range []struct {
		name      string
		exclusive bool
	}{
		{"an exclusive request waits", true},
		{"control: no exclusive request", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTreesRig(t, 3, phase.Implementing)
			a, c := r.roots[0], r.roots[2]
			times := &takeTimes{}
			useTakeHolds(t, func(ctx context.Context, scope treelock.Scope, roots []string) error {
				if name, _ := ctx.Value(holdKey{}).(string); name == "exclusive" {
					times.note("exclusive")
				}
				if scope.Kind == treelock.KindTrees && len(roots) == 1 && roots[0] == c.key {
					times.note("third")
				}
				return nil
			})
			first := newTreesFactHold(checksOf(a))
			defer first.let()
			r.boot(func(o *overrides) { o.afterFactHandlers = afterFactHolds(t, first) })

			held := r.publishChecks(a, 1)
			first.await(t, "the settlement of "+a.key)
			var adopted <-chan factOutcome
			if tc.exclusive {
				adopted = adoptOutside(r, "exclusive")
				r.waitOn("ExclusiveLock", "the cross-tree operation")
			}
			// The third tree's fact comes on the Dispatch consumer: the GitHub consumer applies
			// one message at a time, so a second settlement would wait behind the held one there.
			third := r.publishIssue(c, "in_progress")
			if !tc.exclusive {
				testwait.Until(r.t, "the third tree's fact did not commit while the first fact was held, with no exclusive request",
					func() (map[int32]string, bool) { return r.barrierWaiters(), r.applied("dispatch", third) })
				first.let()
				r.awaitApplied("github", held)
				return
			}
			r.waitOn("ShareLock", "the third tree's fact")
			first.let()
			if outcome := <-adopted; outcome.err != nil {
				t.Fatalf("the cross-tree operation: %v", outcome.err)
			}
			r.awaitApplied("dispatch", third)
			exclusive, ok := times.at("exclusive")
			later, laterOK := times.at("third")
			if !ok || !laterOK {
				t.Fatalf("the takes acquired: exclusive %v, third %v; want both", ok, laterOK)
			}
			if !exclusive.Before(later) {
				t.Fatalf("the later shared request acquired at %s, before the waiting exclusive one at %s", later.Format(time.RFC3339Nano), exclusive.Format(time.RFC3339Nano))
			}
		})
	}
}
