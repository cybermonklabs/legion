package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pause"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// The start of an architect's next step waits while the agent holds a task that it has not taken. These tests hold what
// becomes of that start when something ends the agent's session meanwhile: the agent is given the step once.

// The asks whose answers raise the architect's steps here. A step's task names its ask.
const (
	heldStepAsk  = "ask-part-2"
	nextStepAsk  = "ask-part-3"
	laterStepAsk = "ask-part-4"
)

type waitingStepRig struct {
	*newsRuleRig
	typed []string
}

// newWaitingStepRig starts a typed architect, gives it the task of step 2, which it does not take, and queues the start
// of step 3, which waits for that.
func newWaitingStepRig(t *testing.T) *waitingStepRig {
	t.Helper()
	r := &waitingStepRig{newsRuleRig: newNewsRuleRig(t, false)}
	r.step(heldStepAsk)
	r.runs(record.OutboxKindSupervise)
	if held := r.machine.Claim(); held.Pending == nil || !held.Pending.ConfirmedAt.IsZero() || held.GivenEntryOf(claim.RoleArchitect) != 2 {
		t.Fatalf("UNKNOWN: the architect holds %+v at given entry %d, want the untaken task of entry 2", held.Pending, held.GivenEntryOf(claim.RoleArchitect))
	}
	r.step(nextStepAsk)
	r.runs(record.OutboxKindSupervise)
	if waits := r.waitingSteps(); waits != 1 || r.machine.Claim().GivenEntryOf(claim.RoleArchitect) != 2 {
		t.Fatalf("UNKNOWN: %d starts of step 3 wait, and the architect is given entry %d; want one start, and entry 2", waits,
			r.machine.Claim().GivenEntryOf(claim.RoleArchitect))
	}
	return r
}

// step raises the next step of the root, as a person's answer to its ask does. Its start is queued unless a stop holds,
// which the engine reads from the claims.
func (r *waitingStepRig) step(ask string) {
	r.t.Helper()
	claims, err := r.sup.deps.Store.(*store.Store).PodRecordsOf("LEGION")
	if err != nil {
		r.t.Fatal(err)
	}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Pods: claims}, quietLogger(), workflowtest.Core)
	at := time.Now().UTC()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		root, err := r.records.Issue(ctx, tx, r.root)
		if err != nil {
			return err
		}
		return engine.ResumeAwaitedRoot(ctx, tx, *root, record.Awaiting{Ask: ask, AnsweredBy: record.AnsweredByAsk, AnsweredAt: &at})
	}); err != nil {
		r.t.Fatalf("raise the step that the answer to %s brings: %v", ask, err)
	}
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

// runsTheStartWith runs the start that waits. passed happens once the outbox has read that no stop holds against the start,
// and ends once the outbox has decided that the start is done and before that is stored.
func (r *waitingStepRig) runsTheStartWith(passed, ends func()) {
	r.t.Helper()
	once := func(event *func()) {
		if run := *event; run != nil {
			*event = nil
			run()
		}
	}
	r.runner.passedStartStop = func(context.Context, record.OutboxRow) { once(&passed) }
	r.runner.failFinish = func(record.OutboxRow) error {
		once(&ends)
		return nil
	}
	r.runs(record.OutboxKindSupervise)
	r.runner.passedStartStop, r.runner.failFinish = nil, nil
	if passed != nil || ends != nil {
		r.t.Fatal("UNKNOWN: the start of step 3 did not run, or did not end")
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
		if strings.Contains(task, nextStepAsk) {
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
		"a person's stop, and a retry while the start ends under it": func(r *waitingStepRig) {
			r.aPersonStops()
			r.runsTheStartWith(nil, func() { r.asks(retry(r)) })
		},
		"a person's stop once the start has passed its check, and a retry": func(r *waitingStepRig) {
			r.runsTheStartWith(r.aPersonStops, nil)
			r.asks(retry(r))
		},
		"a person's stop once the start has passed its check, and a retry while it ends": func(r *waitingStepRig) {
			r.runsTheStartWith(r.aPersonStops, func() { r.asks(retry(r)) })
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
			service, err := pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: "LEGION", Log: quietLogger()})
			if err != nil {
				r.t.Fatal(err)
			}
			pauses := &projectPause{service: service, store: st, project: "LEGION", now: time.Now, log: quietLogger()}
			r.sup.deps.Paused, r.sup.deps.PauseStands, r.sup.deps.PauseLaunchOwed = service.Paused, pauses.pauseStands, pauses.launchOwed
			r.boots()
			r.hello(r.machine)
			held, err := service.Pause(r.ctx, pauseOperator, "the model provider is down")
			if err != nil {
				r.t.Fatalf("pause the project: %v", err)
			}
			r.asks(supervise.RequestEnd{Claim: r.token, Pause: held.ID, Reason: "the project is paused"})
			r.runs(record.OutboxKindSupervise)
			if state := r.machine.Claim().State; state != supervise.StateQueued || r.waitingSteps() != 1 {
				r.t.Fatalf("UNKNOWN: under the pause the architect is %s, and %d starts of step 3 wait; want it queued, and the start held", state, r.waitingSteps())
			}
			ended, _, err := service.Resume(r.ctx, pauseOperator)
			if err != nil {
				r.t.Fatalf("resume the project: %v", err)
			}
			r.asks(supervise.ResumePause{Claim: r.token, Pause: ended.ID})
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
	r.step(laterStepAsk)
	if waits := r.waitingSteps(); waits != 0 {
		t.Fatalf("UNKNOWN: %d starts wait for a step that was raised under the stop, want none", waits)
	}
	r.asks(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
	r.works()
	var old, now int
	for _, task := range r.typed {
		if strings.Contains(task, nextStepAsk) {
			old++
		}
		if strings.Contains(task, laterStepAsk) {
			now++
		}
	}
	if old != 0 || now != 1 {
		t.Fatalf("the architect was typed the step that its root left %d times and the step of now %d times, want the step of now once", old, now)
	}
}

// TestAStepThatEndsUnderItsStopAsItsRootMovesOnIsGivenInOrder: the start of a step ends under a person's stop, and before
// that is stored the root moves on to another step and the person retries the architect, in either order. The older start
// then runs again, as it does where no stop came. The architect is given the older step before the step of now, each once.
func TestAStepThatEndsUnderItsStopAsItsRootMovesOnIsGivenInOrder(t *testing.T) {
	t.Parallel()
	for name, retryFirst := range map[string]bool{"the next step, and then the retry": false, "the retry, and then the next step": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWaitingStepRig(t)
			retries := func() { r.asks(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator}) }
			r.aPersonStops()
			r.runsTheStartWith(nil, func() {
				if retryFirst {
					retries()
				}
				r.step(laterStepAsk)
				if !retryFirst {
					retries()
				}
			})
			r.works()
			var order []string
			for _, task := range r.typed {
				for _, ask := range []string{nextStepAsk, laterStepAsk} {
					if strings.Contains(task, ask) {
						order = append(order, ask)
					}
				}
			}
			if want := []string{nextStepAsk, laterStepAsk}; !slices.Equal(order, want) {
				t.Fatalf("the architect was typed the steps %q, want %q: each once, and the older one first", order, want)
			}
			if held := r.machine.Claim(); held.GivenEntryOf(claim.RoleArchitect) != 4 || r.waitingSteps() != 0 {
				t.Fatalf("the architect is given entry %d, and %d starts wait; want entry 4 and no start", held.GivenEntryOf(claim.RoleArchitect), r.waitingSteps())
			}
		})
	}
}

// TestARetryGivesNoStepToARootThatDispatchStopped: a person stops the architect while the start of its next step waits,
// and Dispatch stops its root, before the retry or after it. The retry lifts the stop of the claim alone, so no agent
// runs for the root and no step is given out.
func TestARetryGivesNoStepToARootThatDispatchStopped(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]intake.Fact{
		"a person's move to the backlog": intake.DispatchIssue{Key: pathRoot, ResolvedRepo: "acme/widgets", Seq: 50, Type: "issue.updated",
			Status: "backlog", StatusChanged: true, Title: pathRoot, Rank: "A0", HandedOver: true, PersonActor: "smoke"},
		"the removal of its label":  intake.StopReached{Issue: pathRoot, By: pathRoot, Cause: record.StopLabelRemoved, BySeq: 50, Seq: 50},
		"the stop of another issue": intake.StopReached{Issue: pathRoot, By: "OTHER-1", Cause: record.StopBacklog, BySeq: 50, Seq: 50},
	} {
		for _, order := range []string{"before the retry", "before the retry, while its slot is not given back", "after the retry"} {
			t.Run(name+" "+order, func(t *testing.T) {
				t.Parallel()
				r := newWaitingStepRig(t)
				launches := &workflowRuntime{pool: r.pool, records: r.records, dispatch: r.client, dispatchProject: "LEGION", log: quietLogger()}
				r.sup.deps.Store = gateLaunch(r.sup.deps.Store, nil, launches.checkArchitectProcessStart)
				r.boots()
				r.hello(r.machine)
				r.aPersonStops()
				r.theStopEndsTheStart()
				dispatchStops := func() {
					t.Helper()
					handlers := []intake.Handler{r.engine, r.admission}
					if order == "before the retry, while its slot is not given back" {
						handlers = handlers[:1]
					}
					applyFact(t, r.pool, "dispatch", "the-stop-of-the-root", stop, handlers...)
					r.runs(record.OutboxKindSupervise)
					testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
				}
				retries := func() {
					t.Helper()
					r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
					if err := r.machine.Handle(r.ctx, supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator}); err != nil {
						t.Logf("OBSERVED: the retry is refused: %v", err)
					}
					testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
				}
				if order == "after the retry" {
					retries()
					if waits := r.waitingSteps(); waits != 1 {
						t.Fatalf("UNKNOWN: %d starts of step 3 wait after the retry, want one for the stop of the root to end", waits)
					}
				}
				dispatchStops()
				retries()
				if waits := r.waitingSteps(); waits != 0 {
					t.Errorf("the lift of the stop of the claim queued %d starts of step 3 for a root that Dispatch stopped, want none", waits)
				}
				r.works()

				held := r.machine.Claim()
				if held.StopHolds() {
					t.Fatal("UNKNOWN: the stop of the claim still holds, so nothing here shows what its lift does")
				}
				if held.Locator != nil || held.State != supervise.StateQueued {
					t.Errorf("the architect of a root that Dispatch stopped is %s with session %v, want no agent", held.State, held.Locator)
				}
				for _, task := range r.typed {
					if strings.Contains(task, nextStepAsk) {
						t.Errorf("the architect of a root that Dispatch stopped was typed %.200q, want no step", task)
					}
				}
				if waits := r.waitingSteps(); waits != 0 {
					t.Errorf("%d starts of step 3 wait for a root that Dispatch stopped, want none", waits)
				}
			})
		}
	}
}
