package supervise

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestASuspensionArrivingMidTurnWaitsForTheTurnToEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	loc := h.locator()

	for range 2 {
		if err := h.handle(RequestSuspend{Claim: testToken, Reason: "LEGION-209 left implementing", By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
		}
		h.wantState(StateWorking)
		h.wantCalls("Suspend", 0)
		if c := h.claim(); c.Locator == nil || *c.Locator != loc || c.CapabilityHash == nil {
			t.Fatalf("the waiting claim %+v, want its process and its capability kept until the turn ends", c)
		}
	}

	h.must(StreamTurnEnd{Claim: testToken})

	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != loc {
		t.Errorf("suspended %+v, want the process whose turn ended, %+v", suspend.Locator, loc)
	}
	h.wantState(StateSuspended)
	if lines := h.logs.lines(`msg="supervise: suspended"`, `reason="LEGION-209 left implementing"`); len(lines) != 1 {
		t.Errorf("suspend lines %q, want one naming the reason the suspension was asked for", lines)
	}
	if stored := h.store.load(testToken); stored.State != StateSuspended || stored.Pending != nil {
		t.Errorf("stored %+v, want the suspension persisted and the turn's task retired", stored)
	}
	h.wantPrompts(1)
	h.must(RequestSuspend{Claim: testToken, By: SuspendedByDaemon})
	h.wantCalls("Suspend", 1)
}

func TestALaterDeadlineDoesNotPushBackARefusedStopsRetry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the tree of LEGION-208 lingers", By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}
	h.rt.FailSuspend(errBoom)
	if err := h.handle(StreamTurnEnd{Claim: testToken}); !errors.Is(err, errBoom) {
		t.Fatalf("turn end with a refused stop returned %v, want the runtime's error", err)
	}
	h.wantCalls("Suspend", 1)
	h.rt.FailSuspend(nil)
	h.must(StreamTurnStart{Claim: testToken})
	h.wantState(StateWorking)
	later := RequestSuspend{Claim: testToken, Reason: "LEGION-209 moved from tree LEGION-208 to tree LEGION-209", By: SuspendedByDaemon,
		Deadline: h.clock.Now().Add(testProbe + 15*time.Second)}
	if err := h.handle(later); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the suspend with a later deadline returned %v, want ErrSuspendHeld", err)
	}
	h.advance(testProbe)
	h.wantCalls("Suspend", 2)
	h.wantState(StateSuspended)
}

func TestAnOperatorsSuspensionWhoseTurnNeverEndsStopsTheProcessAtTheStopTimeout(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}

	h.advance(testStop - time.Second)
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the repeated suspend returned %v, want ErrSuspendHeld", err)
	}
	h.wantState(StateWorking)
	h.wantCalls("Suspend", 0)

	h.advance(time.Second)
	h.wantState(StateSuspended)
	h.wantCalls("Suspend", 1)
	if c := h.claim(); c.SuspendedBy != SuspendedByOperator {
		t.Errorf("the claim records %q as who suspended it, want the operator", c.SuspendedBy)
	}

	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateSuspended)
	h.wantCalls("Suspend", 1)
}

func TestTheDaemonsSuspensionWaitsForTheTurnPastTheStopTimeout(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the tree of LEGION-208 lingers", By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}
	h.advance(10 * testStop)
	h.wantState(StateWorking)
	h.wantCalls("Suspend", 0)
	if c := h.claim(); !c.SuspensionHeld || c.SuspensionHeldBy != SuspendedByDaemon {
		t.Fatalf("the claim reports %+v, want the daemon's suspension held", c)
	}

	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the operator suspended it", By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the operator's suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}
	if c := h.claim(); c.SuspensionHeldBy != SuspendedByOperator || !c.RuleHolds() {
		t.Fatalf("the claim reports %+v, want the operator's suspension held", c)
	}
	h.advance(testStop - time.Second)
	h.wantState(StateWorking)
	h.advance(time.Second)
	h.wantState(StateSuspended)
	if c := h.claim(); c.SuspendedBy != SuspendedByOperator {
		t.Errorf("the claim records %q as who suspended it, want the operator", c.SuspendedBy)
	}
}

func TestADaemonSuspensionWithADeadlineStopsATurnThatNeverEndsAtTheDeadline(t *testing.T) {
	t.Parallel()
	const linger = 17 * time.Minute
	for _, tc := range []struct {
		name    string
		before  *RequestSuspend
		earlier time.Duration
	}{
		{"with nothing held before it", nil, 0},
		{"over the daemon's unbounded hold", &RequestSuspend{Claim: testToken, Reason: "the tree of LEGION-208 lingers", By: SuspendedByDaemon}, 0},
		{"moved earlier by a second deadline", nil, 5 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateWorking)
			if tc.before != nil {
				if err := h.handle(*tc.before); !errors.Is(err, ErrSuspendHeld) {
					t.Fatalf("the unbounded suspend mid-turn returned %v, want ErrSuspendHeld", err)
				}
			}
			deadline := h.clock.Now().Add(linger)
			carried := RequestSuspend{Claim: testToken, Reason: "LEGION-209 moved from tree LEGION-208 to tree LEGION-209", By: SuspendedByDaemon, Deadline: deadline}
			if err := h.handle(carried); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("the suspend with a deadline mid-turn returned %v, want ErrSuspendHeld", err)
			}
			h.advance(10 * testStop)
			h.wantState(StateWorking)
			later := carried
			later.Deadline = deadline.Add(time.Hour)
			if err := h.handle(later); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("the suspend with a later deadline returned %v, want ErrSuspendHeld", err)
			}
			stopAt := linger
			if tc.earlier > 0 {
				sooner := carried
				sooner.Deadline = deadline.Add(-tc.earlier)
				if err := h.handle(sooner); !errors.Is(err, ErrSuspendHeld) {
					t.Fatalf("the suspend with an earlier deadline returned %v, want ErrSuspendHeld", err)
				}
				stopAt -= tc.earlier
			}
			h.advance(stopAt - 10*testStop - time.Second)
			h.wantState(StateWorking)
			h.wantCalls("Suspend", 0)
			h.advance(time.Second)
			h.wantState(StateSuspended)
			h.wantCalls("Suspend", 1)
			c := h.claim()
			if c.SuspendedBy != SuspendedByDaemon || c.Session != session || c.SessionFile == "" {
				t.Errorf("the claim after the deadline = %+v, want it suspended by the daemon with its session kept", c)
			}
			if c.RuleHolds() {
				t.Errorf("the claim after the deadline holds against the rule, want it resumable by its new tree")
			}
		})
	}
}

func TestTheOperatorsSuspensionMovesADaemonsDeadlineEarlierAndTakesTheHoldOver(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	carried := RequestSuspend{Claim: testToken, Reason: "LEGION-209 moved from tree LEGION-208 to tree LEGION-209", By: SuspendedByDaemon,
		Deadline: h.clock.Now().Add(time.Hour)}
	if err := h.handle(carried); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the daemon's suspend with a deadline returned %v, want ErrSuspendHeld", err)
	}
	if err := h.handle(RequestSuspend{Claim: testToken, Reason: "drain", By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the operator's suspend over it returned %v, want ErrSuspendHeld", err)
	}
	if err := h.handle(carried); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the daemon's suspend again returned %v, want ErrSuspendHeld", err)
	}
	h.advance(testStop - time.Second)
	h.wantState(StateWorking)
	h.advance(time.Second)
	h.wantState(StateSuspended)
	if c := h.claim(); c.SuspendedBy != SuspendedByOperator {
		t.Errorf("the claim is suspended by %q, want the operator, who took the hold over", c.SuspendedBy)
	}
}

func TestAHeldSuspensionWhoseStopFailsIsTriedAgainUntilItLands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(h *harness)
		held ClaimState
	}{
		{"at the stop timeout", func(h *harness) { h.advance(testStop) }, StateWorking},
		{"at the turn's end", func(h *harness) {
			if err := h.handle(StreamTurnEnd{Claim: testToken}); !errors.Is(err, errBoom) {
				h.t.Fatalf("turn end with a failing stop returned %v, want the runtime's error", err)
			}
		}, StateIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateWorking)
			if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
			}
			h.rt.FailSuspend(errBoom)

			tc.stop(h)
			h.wantState(tc.held)
			if tc.held == StateIdle {
				h.must(RequestDeliver{Claim: testToken, Task: "an operator's task"})
			}
			h.observe(runtime.Alive)
			h.wantPrompts(1)

			h.rt.FailSuspend(nil)
			h.advance(testProbe)
			h.wantState(StateSuspended)
			h.wantPrompts(1)
		})
	}
}

func TestAHeldSuspensionWhoseStopLandsButWhoseWriteFailsStaysSuspended(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}
	h.store.fail("PutClaim", errBoom)

	if err := h.handle(StreamTurnEnd{Claim: testToken}); !errors.Is(err, errBoom) {
		t.Fatalf("turn end with a failing write returned %v, want the store's error", err)
	}
	h.store.fail("PutClaim", nil)
	h.must(StreamClosed{Claim: testToken})

	h.wantState(StateSuspended)
	h.wantCalls("Suspend", 1)
	h.wantCalls("Probe", 0)
}

func TestAStartRunAgainstTheClaimDropsTheSuspensionWaitingForItsTurn(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}

	if err := h.m.StartedBy(h.ctx, 42, nil, nil); err != nil {
		t.Fatalf("record the start: %v", err)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	h.advance(testStop)

	h.wantState(StateIdle)
	h.wantCalls("Suspend", 0)
}

func TestAStartWaitsOutTheOperatorsSuspension(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}

	if err := h.m.StartedBy(h.ctx, 42, nil, nil); !errors.Is(err, ErrHeldByOperator) {
		t.Fatalf("a start against the held operator's suspension returned %v, want ErrHeldByOperator", err)
	}
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateSuspended)
	if err := h.m.StartedBy(h.ctx, 42, nil, nil); !errors.Is(err, ErrHeldByOperator) {
		t.Fatalf("a start against the operator's suspension returned %v, want ErrHeldByOperator", err)
	}
	if got := h.claim().LastStartRow; got != 0 {
		t.Fatalf("the claim recorded start row %d, want none while the operator's suspension holds", got)
	}
	h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
	if err := h.m.StartedBy(h.ctx, 42, nil, nil); err != nil {
		t.Fatalf("the start after the operator's resume: %v", err)
	}
}

func TestAProcessThatDiesWhileItsSuspensionWaitsIsSuspendedNotRelaunched(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	loc := h.locator()
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}

	h.observe(runtime.Gone)

	h.wantState(StateSuspended)
	h.wantCalls("Spawn", 1)
	h.wantCalls("Resume", 0)
	if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != loc {
		t.Errorf("suspended %+v, want the dead process's %+v", suspend.Locator, loc)
	}
	h.wantBudgets(Budgets{})
	if p := h.pending(); !p.ConfirmedAt.IsZero() || !p.Interrupted {
		t.Errorf("pending %+v, want the dead turn's task back unconfirmed and marked interrupted", p)
	}
	h.advance(testStop)
	h.wantCalls("Suspend", 1)
}

// A failed publish cannot spend the last take budget while a suspension waits. The turn's
// terminal end still runs the held stop.
func TestAFailedPublishLeavesAWorkingClaimsHeldSuspensionInPlace(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.deps.Limits = Limits{LaunchFailures: 3, PromptFailures: 1, PromptRetires: 1}
	if err := h.store.PutClaim(h.ctx, queuedClaim()); err != nil {
		t.Fatal(err)
	}
	h.start(queuedClaim())
	h.reach(StateReady)
	gated := h.tasks.holdPublishes()
	failPublishes(h, errBoom)
	if err := h.m.Handle(h.ctx, RequestDeliver{Claim: testToken, Task: "the task", Phase: phase.Implementing}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the send", gated.entered)
	if err := h.m.Handle(h.ctx, StreamTurnStart{Claim: testToken}); err != nil {
		t.Fatal(err)
	}
	if err := h.m.Handle(h.ctx, RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}
	gated.release <- struct{}{}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)

	h.wantState(StateWorking)
	if c := h.claim(); !c.SuspensionHeld || c.Locator == nil {
		t.Fatalf("after the failed publish the claim is %+v, want its process and held suspension", c)
	}
	h.wantCalls("Suspend", 0)
	h.must(StreamTurnEnd{Claim: testToken})
	h.wantState(StateSuspended)
	h.wantCalls("Suspend", 1)
	h.wantCalls("Resume", 0)
	h.wantBudgets(Budgets{})
}

//nolint:paralleltest // it changes table, a variable of the whole test binary.
func TestOnlyAHeldSuspensionLetsARowEndSuspendedWithoutNamingIt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   ClaimState
		prepare func(h *harness)
		refused bool
	}{
		{"an idle claim holding none", StateIdle, func(h *harness) {
			h.must(RequestDeliver{Claim: testToken, Task: "the next task", Phase: phase.Testing, Generation: 7})
		}, true},
		{"a ready claim", StateReady, func(*harness) {}, true},
		{"a working claim holding one", StateWorking, func(h *harness) {
			if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
				h.t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(tc.state)
			tc.prepare(h)
			k := key{tc.state, onObservation}
			saved := table[k]
			t.Cleanup(func() { table[k] = saved })
			table[k] = rule{name: "a rogue row", to: saved.to, act: func(m *Machine, ctx context.Context, _ Event) error {
				return m.suspendNow(ctx, RequestSuspend{Claim: testToken, By: SuspendedByOperator}, false)
			}}

			err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Alive, At: h.clock.Now()}})

			if refused := err != nil && strings.Contains(err.Error(), "a rogue row"); refused != tc.refused {
				t.Fatalf("the rogue suspension returned %v, want refused = %v", err, tc.refused)
			}
			h.wantState(StateSuspended)
		})
	}
}

func TestASuspensionAskedAgainAfterARestartRunsWhenTheShimFindsTheTurnOver(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend mid-turn returned %v, want ErrSuspendHeld", err)
	}
	h.restart()
	h.wantState(StateWorking)
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("suspend after the restart returned %v, want ErrSuspendHeld", err)
	}

	h.conn.SetStreaming(false)
	h.must(StreamHello{Claim: testToken, Generation: h.generation()})

	h.wantState(StateSuspended)
	h.wantCalls("Suspend", 1)
}

func TestASuspensionThatIsNeverHeldIsRefusedMidTurnAndHoldsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)

	err := h.handle(RequestSuspend{Claim: testToken, Reason: "a fresh session was asked for",
		By: SuspendedByOperator, NeverHold: true})

	var refused *RefusedError
	if !errors.As(err, &refused) || refused.State != StateWorking {
		t.Fatalf("the suspension returned %v, want a refusal naming %s", err, StateWorking)
	}
	if c := h.claim(); c.SuspensionHeld {
		t.Fatalf("the claim reports %+v, want nothing held for the turn's end", c)
	}
	h.wantState(StateWorking)
	h.wantCalls("Suspend", 0)

	h.must(StreamTurnEnd{Claim: testToken})

	h.wantState(StateIdle)
	h.wantCalls("Suspend", 0)
}
