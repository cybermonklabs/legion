package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The start of an architect's next step waits while the agent holds a task that it has not taken. These tests hold what
// becomes of that start when something ends the agent's session meanwhile: the agent is given the step once.

const nextStepTask = "Carry the tree on, part 3."

type waitingStepRig struct {
	*newsRuleRig
	typed []string
}

// newWaitingStepRig starts a typed architect, gives it the task of step 2, which it does not take, and queues the start
// of step 3, which waits for that.
func newWaitingStepRig(t *testing.T) *waitingStepRig {
	t.Helper()
	r := &waitingStepRig{newsRuleRig: newNewsRuleRig(t, false)}
	r.step(2, "Carry the tree on, part 2.")
	r.runs(record.OutboxKindSupervise)
	if held := r.machine.Claim(); held.Pending == nil || !held.Pending.ConfirmedAt.IsZero() || held.GivenEntryOf(claim.RoleArchitect) != 2 {
		t.Fatalf("UNKNOWN: the architect holds %+v at given entry %d, want the untaken task of entry 2", held.Pending, held.GivenEntryOf(claim.RoleArchitect))
	}
	r.step(3, nextStepTask)
	r.runs(record.OutboxKindSupervise)
	if waits := r.waitingSteps(); waits != 1 || r.machine.Claim().GivenEntryOf(claim.RoleArchitect) != 2 {
		t.Fatalf("UNKNOWN: %d starts of step 3 wait, and the architect is given entry %d; want one start, and entry 2", waits,
			r.machine.Claim().GivenEntryOf(claim.RoleArchitect))
	}
	return r
}

func (r *waitingStepRig) step(entry int64, task string) {
	r.t.Helper()
	r.architectRow(entry, task)
	r.queueArchitectStart(record.SuperviseRequest{Task: task, Entry: entry})
}

func (r *waitingStepRig) waitingSteps() int {
	r.t.Helper()
	return len(r.held(startOf(pathRoot, claim.RoleArchitect, false)))
}

func (r *waitingStepRig) asks(request supervise.Event) {
	r.t.Helper()
	r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	if err := r.machine.Handle(r.ctx, request); err != nil {
		r.t.Fatalf("%T: %v", request, err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
}

func (r *waitingStepRig) aPersonStops() {
	r.t.Helper()
	r.asks(supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true})
	if held := r.machine.Claim(); held.State != supervise.StateQueued || !held.StopHolds() {
		r.t.Fatalf("UNKNOWN: the stop left the architect %s, and holds: %t; want it queued under the stop", held.State, held.StopHolds())
	}
}

// boots starts the daemon again over what is stored.
func (r *waitingStepRig) boots() {
	r.t.Helper()
	r.restartDaemon()
	r.machine, _ = r.reconnect(pathRoot, claim.RoleArchitect, false)
}

// theStopEndsTheStart runs the rows under a person's stop.
func (r *waitingStepRig) theStopEndsTheStart() {
	r.t.Helper()
	r.runs(record.OutboxKindSupervise)
	if waits := r.waitingSteps(); waits != 0 {
		r.t.Fatalf("UNKNOWN: %d starts of step 3 wait under the stop, want none: the stop cancels them", waits)
	}
	if held := r.machine.Claim(); !held.StopHolds() {
		r.t.Fatal("UNKNOWN: the start of step 3 lifted a person's stop that is newer")
	}
}

// works lets each session that is launched answer and say that it is ready, lets each typed task become a turn, and runs
// the rows that wait, until nothing is left to do.
func (r *waitingStepRig) works() {
	r.t.Helper()
	for range 8 {
		testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
		if held := r.machine.Claim(); held.State == supervise.StateLaunching {
			r.connect(pathRoot, claim.RoleArchitect)
			launch := r.machine.Claim().Generation
			applyFact(r.t, r.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", r.token, launch),
				intake.ClaimReady{Issue: pathRoot, Role: claim.RoleArchitect, Launch: launch}, r.engine, r.admission)
			testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
		}
		held := r.machine.Claim()
		runs := held.State == supervise.StateReady || held.State == supervise.StateIdle
		if p := held.Pending; runs && p != nil && !p.DeliveredAt.IsZero() && p.ConfirmedAt.IsZero() {
			r.t.Logf("OBSERVED: it is typed %.200q", p.Task)
			r.typed = append(r.typed, p.Task)
			r.startTurn(r.machine)
			endTurn(r.ctx, r.t, r.machine, r.token)
		}
		r.runs(record.OutboxKindSupervise, record.OutboxKindDesignChanges, record.OutboxKindAgentMessage)
	}
}

func (r *waitingStepRig) wantsStepOnce(after string) {
	r.t.Helper()
	given := 0
	for _, task := range r.typed {
		if strings.Contains(task, nextStepTask) {
			given++
		}
	}
	held := r.machine.Claim()
	if given != 1 || held.GivenEntryOf(claim.RoleArchitect) != 3 || r.waitingSteps() != 0 {
		r.t.Fatalf("after %s the architect is %s, was typed the task of step 3 %d times, is given entry %d, and %d starts wait; want the task once, entry 3 and no start",
			after, held.State, given, held.GivenEntryOf(claim.RoleArchitect), r.waitingSteps())
	}
}

func TestAnArchitectsNextStepThatWaitsOutlivesTheEndOfItsSession(t *testing.T) {
	t.Parallel()
	retry := func(r *waitingStepRig) supervise.Event {
		return supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator}
	}
	fresh := func(r *waitingStepRig) supervise.Event {
		return supervise.RequestFreshSession{Claim: r.token, By: supervise.AskedByOperator}
	}
	for name, event := range map[string]func(r *waitingStepRig){
		"a person's stop, and a retry": func(r *waitingStepRig) {
			r.aPersonStops()
			r.theStopEndsTheStart()
			r.asks(retry(r))
		},
		"a person's stop, and a fresh session": func(r *waitingStepRig) {
			r.aPersonStops()
			r.theStopEndsTheStart()
			r.asks(fresh(r))
		},
		"a person's stop, and a retry before the start ran under it": func(r *waitingStepRig) {
			r.aPersonStops()
			r.asks(retry(r))
		},
		"two stops and two retries in a row": func(r *waitingStepRig) {
			for range 2 {
				r.aPersonStops()
				r.theStopEndsTheStart()
				r.asks(retry(r))
			}
		},
		"a person's stop, and two retries": func(r *waitingStepRig) {
			r.aPersonStops()
			r.theStopEndsTheStart()
			r.asks(retry(r))
			if err := r.machine.Handle(r.ctx, retry(r)); err != nil {
				r.t.Logf("OBSERVED: the second retry is refused: %v", err)
			}
			if waits := r.waitingSteps(); waits != 1 {
				r.t.Fatalf("%d starts of step 3 wait after two retries, want the one that the first queued", waits)
			}
		},
		"a person's stop, a restart of the daemon, and a retry": func(r *waitingStepRig) {
			r.aPersonStops()
			r.theStopEndsTheStart()
			r.boots()
			if !r.machine.Claim().StopHolds() || r.waitingSteps() != 0 {
				r.t.Fatalf("after a restart a person's stop holds: %t, and %d starts of step 3 wait; want it to hold, and no start", r.machine.Claim().StopHolds(), r.waitingSteps())
			}
			r.asks(retry(r))
		},
		"a person's stop, and a retry whose daemon dies once the lift is stored": func(r *waitingStepRig) {
			r.aPersonStops()
			r.theStopEndsTheStart()
			if err := r.sup.deps.LiftStop(r.ctx, r.token, r.machine.Claim().StoppedStartRow); err != nil {
				r.t.Fatal(err)
			}
			if waits := r.waitingSteps(); waits != 1 {
				r.t.Fatalf("%d starts of step 3 wait once the lift is stored, want one: it is stored with the lift", waits)
			}
			r.boots()
		},
		"a person's stop, and a retry that never hears that the lift is stored": func(r *waitingStepRig) {
			lift, lost := r.sup.deps.LiftStop, errors.New("the connection broke after the commit")
			unheard := true
			r.sup.deps.LiftStop = func(ctx context.Context, token claim.Token, mark int64) error {
				if err := lift(ctx, token, mark); err != nil || !unheard {
					return err
				}
				unheard = false
				return lost
			}
			r.boots()
			r.hello(r.machine)
			r.aPersonStops()
			r.theStopEndsTheStart()
			if err := r.machine.Handle(r.ctx, retry(r)); !errors.Is(err, lost) {
				r.t.Fatalf("UNKNOWN: the retry whose lift is not heard of returned %v, want %v", err, lost)
			}
			r.asks(retry(r))
			if waits := r.waitingSteps(); waits != 1 {
				r.t.Fatalf("%d starts of step 3 wait after a lift that was not heard of and one more retry, want one", waits)
			}
		},
		"a failure, and a retry": func(r *waitingStepRig) {
			r.anErrorThatCannotClearFailsIt()
			r.asks(retry(r))
		},
		"the daemon's own end of the session": func(r *waitingStepRig) {
			r.asks(supervise.RequestEnd{Claim: r.token, Reason: "its pod is replaced"})
			if held := r.machine.Claim(); held.State != supervise.StateQueued || held.StopHolds() {
				r.t.Fatalf("UNKNOWN: the daemon's end left the architect %s, and a stop holds: %t", held.State, held.StopHolds())
			}
		},
		"the death of the process": func(r *waitingStepRig) {
			r.asks(supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *r.machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
		},
		"a pause of the project, and its resume": func(r *waitingStepRig) {
			st := r.sup.deps.Store.(*store.Store)
			held, _, err := st.Pause(r.ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator,
				Reason: "the model provider is down", At: time.Now(), StopRow: pause.StopRow})
			if err != nil {
				r.t.Fatalf("pause the project: %v", err)
			}
			r.asks(supervise.RequestEnd{Claim: r.token, Pause: held.ID, Reason: "the project is paused"})
			r.runs(record.OutboxKindSupervise)
			if state := r.machine.Claim().State; state != supervise.StateQueued || r.waitingSteps() != 1 {
				r.t.Fatalf("UNKNOWN: under the pause the architect is %s, and %d starts of step 3 wait; want it queued, and the start held", state, r.waitingSteps())
			}
			ended, err := st.Resume(r.ctx, store.ResumeRequest{Project: "LEGION", By: pauseOperator, At: time.Now()})
			if err != nil {
				r.t.Fatalf("resume the project: %v", err)
			}
			r.asks(supervise.ResumePause{Claim: r.token, Pause: ended.Pause.ID})
		},
		"a restart of the daemon": func(r *waitingStepRig) {
			r.boots()
			r.hello(r.machine)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWaitingStepRig(t)
			event(r)
			r.works()
			r.wantsStepOnce(name)

			r.aPersonStops()
			r.runs(record.OutboxKindSupervise)
			r.asks(retry(r))
			r.works()
			r.wantsStepOnce(name + ", and then a stop and a retry of an agent that has the step")
		})
	}
}

// TestAStepThatAStopCancelledIsNotBroughtBackOnceTheRootLeftIt: a person stops the architect, and the root moves on to
// another step before the retry. The retry brings the step of now, and not the one that the stop cancelled.
func TestAStepThatAStopCancelledIsNotBroughtBackOnceTheRootLeftIt(t *testing.T) {
	t.Parallel()
	r := newWaitingStepRig(t)
	r.aPersonStops()
	r.theStopEndsTheStart()
	const later = "Carry the tree on, part 4."
	r.architectRow(4, later)
	r.asks(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
	r.works()
	var old, now int
	for _, task := range r.typed {
		if strings.Contains(task, nextStepTask) {
			old++
		}
		if strings.Contains(task, later) {
			now++
		}
	}
	if old != 0 || now != 1 {
		t.Fatalf("the architect was typed the step that its root left %d times and the step of now %d times, want the step of now once", old, now)
	}
}
