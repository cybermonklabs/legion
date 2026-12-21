package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// backlogStopSettleBound bounds the wait for a backlog stop to end once nothing holds it back any
// more: the stop row that waited runs again on its backoff (fault.Backoff, up to 64 seconds).
const backlogStopSettleBound = 2 * time.Minute

// A backlog stop suspends the issue's pod without waiting for the ends of its claims, and gives
// the admission slot back only once no claim of the issue runs, on the real scratch Dispatch with
// the whole daemon over a fake runtime that suspends an issue's pod as the Sandbox runtime does
// (runtime.IssueSuspender). A labelled root is admitted and its architect is ready; a person moves
// it to backlog.
//
// "an end held in its stop": the runtime's stop of the architect's process waits until the test
// lets it go, as a stop that waits for its launcher does. Within ten seconds of the move the pod
// must be suspended while that end still waits, and the stop must not be written ended nor the
// slot given back before it. Once the stop goes on, the stop ends with the slot given back.
//
// "an end the runtime refuses": every stop of a process fails, so the architect's end changes
// nothing and its claim still runs. The pod is still suspended within ten seconds, but while the
// architect's claim runs the stop stays open and the slot stays held; once the runtime stops
// processes again, the stop row's next run ends the claim, then the stop, and gives the slot back.
func TestABacklogStopSuspendsThePodBeforeItsEndsAndKeepsTheSlotWhileAClaimRuns(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name     string
		failStop bool
	}{
		{"an end held in its stop", false},
		{"an end the runtime refuses", true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			backlogStopOverAnEnd(t, arm.failStop)
		})
	}
}

func backlogStopOverAnEnd(t *testing.T, failStop bool) {
	r := newPersonHandoverRig(t, 2)
	var suspending *suspendingRuntime
	r.tuneRuntime = func(rt *fake.Runtime) runtime.Runtime {
		suspending = &suspendingRuntime{Runtime: rt}
		return suspending
	}
	r.boot()
	reached, release := make(chan struct{}), make(chan struct{})
	var reach, let sync.Once
	// Registered after the boot's own cleanup, so they run first: the daemon's stop stops its
	// processes through a runtime that stops them again.
	t.Cleanup(func() {
		let.Do(func() { close(release) })
		r.rt.FailStop(nil)
	})

	root := r.create(asSession, "Rebuild the harbour wall", map[string]any{"labels": []string{"legion"}})
	r.admit(root.Key)
	r.ready(root.Key)
	architect := r.architectToken(root.Key)
	if held := r.d.claim(architect); held.Locator == nil || !slotHeld(t, r.pool, root.Key) || len(suspending.of(root.Key)) != 0 {
		t.Fatalf("fixture: %s's architect runs %+v, the slot held %t, and the pod was suspended %d times; want a running architect in a slot and no suspension",
			root.Key, held.Locator, slotHeld(t, r.pool, root.Key), len(suspending.of(root.Key)))
	}
	if failStop {
		r.rt.FailStop(errors.New("the launcher refuses the stop"))
	} else {
		r.rt.HoldStop(func(loc runtime.Locator) {
			if loc.Claim != architect {
				return
			}
			reach.Do(func() { close(reached) })
			<-release
		})
	}

	moved := time.Now()
	r.setStatus(root.Key, "backlog")
	suspended := func() bool {
		for _, s := range suspending.of(root.Key) {
			if s.authorized {
				return true
			}
		}
		return false
	}
	if !testwait.Holds(backlogWritersBound-time.Since(moved), 20*time.Millisecond, suspended) {
		t.Fatalf("within %s of the person's move of %s to backlog the runtime suspended its pod %d times, none of them authorized by the stop; want it suspended without waiting for the architect's end",
			backlogWritersBound, root.Key, len(suspending.of(root.Key)))
	}
	t.Logf("%s's pod was suspended %s after the move", root.Key, suspending.of(root.Key)[0].at.Sub(moved).Round(time.Millisecond))
	if !failStop {
		select {
		case <-reached:
		case <-time.After(backlogWritersBound - time.Since(moved)):
			t.Fatalf("within %s of the person's move of %s to backlog its architect's end never reached the runtime's stop; want the stop asked of the architect too",
				backlogWritersBound, root.Key)
		}
		if ended, held := r.backlogStopped(root.Key), slotHeld(t, r.pool, root.Key); ended || !held {
			t.Fatalf("while the end of %s's architect waited in its stop, the backlog stop was written ended (%t) and the slot held (%t); want the stop open and the slot kept until the end answers",
				root.Key, ended, held)
		}
		let.Do(func() { close(release) })
	} else {
		var stirred string
		if testwait.Holds(heldLaunchQuiet, 100*time.Millisecond, func() bool {
			running := r.d.claim(architect).Locator
			if running == nil {
				stirred = fmt.Sprintf("the architect of %s stopped although every stop of the runtime fails", root.Key)
			} else if ended, held := r.backlogStopped(root.Key), slotHeld(t, r.pool, root.Key); ended || !held {
				stirred = fmt.Sprintf("while %s's architect still ran process %s after its end failed, the backlog stop was written ended (%t) and the slot held (%t); want the stop open and the slot kept until no claim of the issue runs",
					root.Key, running.Incarnation, ended, held)
			}
			return stirred != ""
		}) {
			t.Fatal(stirred)
		}
		r.rt.FailStop(nil)
	}

	testwait.WithinPolling(t, backlogStopSettleBound, 100*time.Millisecond, "the backlog stop of "+root.Key+" to end, its architect stopped and its slot given back", func() bool {
		return r.backlogStopped(root.Key) && !slotHeld(t, r.pool, root.Key) && r.d.claim(architect).Locator == nil && stoppedProcessOf(r.rt, architect)
	})
}

// suspendingRuntime is the fake runtime with an issue suspender, as the Sandbox runtime has one
// (runtime.IssueSuspender): each SuspendIssue asks its authorize, records the issue, when it was
// asked and the answer, and stops nothing of the fake.
type suspendingRuntime struct {
	*fake.Runtime
	mu        sync.Mutex
	suspended []issueSuspension
}

// issueSuspension is one SuspendIssue: its issue, when it was asked, and whether its authorize
// answered that the suspension acts.
type issueSuspension struct {
	issue      string
	at         time.Time
	authorized bool
}

func (s *suspendingRuntime) SuspendIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error)) error {
	at := time.Now()
	authorized, err := authorize(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.suspended = append(s.suspended, issueSuspension{issue: issue, at: at, authorized: authorized})
	return nil
}

// of is every suspension of issue so far, in order.
func (s *suspendingRuntime) of(issue string) []issueSuspension {
	s.mu.Lock()
	defer s.mu.Unlock()
	var of []issueSuspension
	for _, suspension := range s.suspended {
		if suspension.issue == issue {
			of = append(of, suspension)
		}
	}
	return of
}

// backlogStopped is whether the daemon records key's backlog stop ended (issues.backlog_stopped).
func (r *personHandoverRig) backlogStopped(key string) bool {
	r.t.Helper()
	var stopped bool
	if err := r.pool.QueryRow(r.t.Context(), `select backlog_stopped from issues where key = $1`, key).Scan(&stopped); err != nil {
		r.t.Fatalf("read whether the backlog stop of %s ended: %v", key, err)
	}
	return stopped
}
