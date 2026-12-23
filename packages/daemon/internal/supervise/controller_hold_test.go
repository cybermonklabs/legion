package supervise

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestSuspensionRankPutsTheControllerUnderTheOperator(t *testing.T) {
	t.Parallel()
	ordered := []SuspendSource{SuspendedByReleased, SuspendedByProjectRelease, SuspendedByDaemon, SuspendedByController, SuspendedByOperator}
	for i, source := range ordered {
		if got, want := suspensionRank(source), i+1; got != want {
			t.Errorf("suspensionRank(%q) = %d, want %d", source, got, want)
		}
	}
}

func TestARuleHoldErrorNamesTheSuspensionThatHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		by   SuspendSource
		wait error
	}{
		{SuspendedByOperator, ErrHeldByOperator},
		{SuspendedByController, ErrHeldByController},
	} {
		for _, c := range []Claim{
			{State: StateSuspended, SuspendedBy: tc.by},
			{State: StateWorking, SuspensionHeld: true, SuspensionHeldBy: tc.by},
		} {
			err := c.RuleHoldError()
			if want := "the claim is suspended by " + string(tc.by) + ";"; !errors.Is(err, tc.wait) || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("RuleHoldError of a claim %s with a suspension held %t, held by %q, suspended by %q = %v; want it to begin %q and wrap %v",
					c.State, c.SuspensionHeld, c.SuspensionHeldBy, c.SuspendedBy, err, want, tc.wait)
			}
		}
	}
}

func TestTheControllersSuspensionHoldsAsTheOperatorsDoes(t *testing.T) {
	t.Parallel()
	if !SuspendedByController.Holds() || SuspendedByController.RetiresPhaseTask() || SuspendedByController.ByRule() {
		t.Fatalf("the controller's source holds %t, retires the phase's task %t, is the rule's %t; want true, false, false",
			SuspendedByController.Holds(), SuspendedByController.RetiresPhaseTask(), SuspendedByController.ByRule())
	}
	h := newHarness(t)
	suspendedBy(h, SuspendedByController)
	if c := h.claim(); !c.RuleHolds() || c.RuleMayResume() || c.HeldAgainst(SuspendedByController) != nil {
		t.Fatalf("the controller's suspension: rule holds %t, rule may resume %t, held against the controller %v; want true, false, nil",
			c.RuleHolds(), c.RuleMayResume(), c.HeldAgainst(SuspendedByController))
	}
	h.must(RequestRuleResume{Claim: testToken, Reason: "it owns its issue's phase"})
	h.wantState(StateSuspended)
	err := h.handle(RequestDeliver{Claim: testToken, Task: "Test it.", ID: "outbox:7", Phase: "testing", Generation: 1})
	if !errors.Is(err, ErrHeldByController) {
		t.Fatalf("the workflow's task returned %v, want ErrHeldByController", err)
	}
	h.wantState(StateSuspended)
	h.wantCalls("Resume", 0)
}

func TestTheControllersResumeLiftsEverySuspensionButTheOperators(t *testing.T) {
	t.Parallel()
	for _, by := range []SuspendSource{SuspendedByController, SuspendedByDaemon, SuspendedByReleased} {
		t.Run(string(by), func(t *testing.T) {
			h := newHarness(t)
			suspendedBy(h, by)
			h.must(RequestResume{Claim: testToken, By: SuspendedByController})
			h.wantState(StateLaunching)
			h.wantCalls("Resume", 1)
		})
	}

	t.Run("operator", func(t *testing.T) {
		h := newHarness(t)
		suspendedBy(h, SuspendedByOperator)
		err := h.handle(RequestResume{Claim: testToken, By: SuspendedByController})
		var refused *RefusedError
		if !errors.As(err, &refused) || !errors.Is(err, ErrOperatorHolds) {
			t.Fatalf("the controller's resume of the operator's suspension returned %v, want a refusal naming ErrOperatorHolds", err)
		}
		h.wantState(StateSuspended)
		h.wantCalls("Resume", 0)
		if got := h.store.load(testToken).SuspendedBy; got != SuspendedByOperator {
			t.Fatalf("after the refusal the store records %q, want the operator still", got)
		}
	})

	t.Run("the operator's resume of the controller's", func(t *testing.T) {
		h := newHarness(t)
		suspendedBy(h, SuspendedByController)
		h.must(RequestResume{Claim: testToken, By: SuspendedByOperator})
		h.wantState(StateLaunching)
	})
}

func TestTheArchitectsResumeRefusesAHoldForTheCurrentTurn(t *testing.T) {
	t.Parallel()
	for _, by := range []SuspendSource{SuspendedByController, SuspendedByOperator} {
		t.Run(string(by), func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateWorking)
			if err := h.handle(RequestSuspend{Claim: h.token, By: by, Reason: "hold the agent after its turn"}); !errors.Is(err, ErrSuspendHeld) {
				t.Fatalf("suspend returned %v, want a suspension held for the turn", err)
			}
			before := h.claim()
			if !before.SuspensionHeld || before.Holder() != by {
				t.Fatalf("the working claim does not hold the suspension by %q: %+v", by, before)
			}
			calls := len(h.rt.Calls())

			err := h.handle(RequestResume{Claim: h.token, By: SuspendedByController, Architect: rootToken})
			var refused *RefusedError
			if !errors.As(err, &refused) || refused.State != StateWorking {
				t.Fatalf("resume returned %v, want a refusal of the working claim", err)
			}
			switch by {
			case SuspendedByController:
				var hold *ArchitectResumeHoldError
				if !errors.As(err, &hold) || hold.By != by {
					t.Fatalf("resume returned %v, want the architect's refusal naming the controller's hold", err)
				}
			case SuspendedByOperator:
				if !errors.Is(err, ErrOperatorHolds) {
					t.Fatalf("resume returned %v, want ErrOperatorHolds", err)
				}
			}
			if after := h.claim(); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused resume changed the claim:\nbefore %+v\nafter  %+v", before, after)
			}
			if got := h.rt.Methods()[calls:]; len(got) != 0 {
				t.Errorf("the refused resume reached the runtime: %v", got)
			}
		})
	}
}

type resumeAdmissionProbeKey struct{}

type resumeAdmissionProbe struct{ Store }

func (s resumeAdmissionProbe) AdmitClaim(ctx context.Context, c Claim) (Claim, error) {
	if check, ok := ctx.Value(resumeAdmissionProbeKey{}).(func() error); ok {
		if err := check(); err != nil {
			return Claim{}, err
		}
	}
	return s.Store.AdmitClaim(ctx, c)
}

func TestTheArchitectsResumeRechecksAdmissionAfterTheWriteWindow(t *testing.T) {
	t.Parallel()
	for _, permitted := range []bool{false, true} {
		name := "ownership moved during the window"
		if permitted {
			name = "the owner still holds at admission"
		}
		t.Run(name, func(t *testing.T) {
			c := queuedClaim()
			c.State, c.Generation, c.Session, c.SessionFile, c.SuspendedBy = StateSuspended, 1, session, sessionFile, SuspendedByReleased
			h, s := refusingHarness(t, c, func(h *harness) {
				h.deps.Store = resumeAdmissionProbe{h.deps.Store}
			})
			s.refuseWhere(func(method string, _ Claim) bool { return method == "AdmitClaim" })
			if err := h.handle(RequestResume{Claim: h.token, By: SuspendedByController}); !errors.Is(err, s.err) {
				t.Fatalf("resume that opens the write window answered %v, want the store's refusal", err)
			}
			s.refuseWhere(nil)
			h.advance(testProbe / 2)
			checks := 0
			h.must(RequestResume{
				Claim: h.token, By: SuspendedByController, Architect: rootToken,
				AdmissionContext: func(ctx context.Context) context.Context {
					return context.WithValue(ctx, resumeAdmissionProbeKey{}, func() error {
						checks++
						if !permitted {
							return ErrClaimAdmissionRefused
						}
						return nil
					})
				},
			})
			h.wantCalls("Resume", 0)
			if checks != 0 {
				t.Fatal("authorization ran before the write window ended")
			}

			h.advance(testProbe / 2)
			if checks != 1 {
				t.Fatalf("deferred admission ran the authorization check %d times, want once", checks)
			}
			if permitted {
				h.wantCalls("Resume", 1)
				return
			}
			h.wantCalls("Resume", 0)
			h.wantState(StateSuspended)
			if got := h.store.load(h.token); got.State != StateSuspended || got.SuspendedBy != SuspendedByReleased {
				t.Fatalf("refused admission changed the stored claim: %+v", got)
			}
		})
	}
}

func TestTheOperatorsSuspensionOutranksTheControllers(t *testing.T) {
	t.Parallel()
	t.Run("the controller's suspend of the operator's landed suspension", func(t *testing.T) {
		h := newHarness(t)
		suspendedBy(h, SuspendedByOperator)
		err := h.handle(RequestSuspend{Claim: testToken, Reason: "the controller suspended it", By: SuspendedByController})
		if !errors.Is(err, ErrOperatorHolds) {
			t.Fatalf("the controller's suspend returned %v, want ErrOperatorHolds", err)
		}
		if got := h.store.load(testToken).SuspendedBy; got != SuspendedByOperator {
			t.Fatalf("after the refusal the store records %q, want the operator still", got)
		}
	})

	t.Run("the controller's suspend of the operator's held suspension", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateWorking)
		if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the operator suspended it", By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the operator's suspend of an agent in a turn returned %v, want it held", err)
		}
		err := h.handle(RequestSuspend{Claim: testToken, Reason: "the controller suspended it", By: SuspendedByController})
		if !errors.Is(err, ErrOperatorHolds) {
			t.Fatalf("the controller's suspend returned %v, want ErrOperatorHolds", err)
		}
		if c := h.claim(); c.State != StateWorking || !c.SuspensionHeld || c.SuspensionHeldBy != SuspendedByOperator {
			t.Fatalf("the claim is %s holding a suspension %t by %q, want it working under the operator's", c.State, c.SuspensionHeld, c.SuspensionHeldBy)
		}
	})

	t.Run("the operator's suspend of the controller's landed suspension", func(t *testing.T) {
		h := newHarness(t)
		suspendedBy(h, SuspendedByController)
		h.must(RequestSuspend{Claim: testToken, Reason: "the operator suspended it", By: SuspendedByOperator})
		if got := h.store.load(testToken).SuspendedBy; got != SuspendedByOperator {
			t.Fatalf("after the operator's suspend the store records %q, want the operator", got)
		}
		if err := h.handle(RequestResume{Claim: testToken, By: SuspendedByController}); !errors.Is(err, ErrOperatorHolds) {
			t.Fatalf("the controller's resume returned %v, want ErrOperatorHolds", err)
		}
		h.wantState(StateSuspended)
	})

	t.Run("the operator's suspend of the controller's held suspension", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateWorking)
		if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the controller suspended it", By: SuspendedByController}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the controller's suspend of an agent in a turn returned %v, want it held", err)
		}
		if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the operator suspended it", By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the operator's suspend of an agent in a turn returned %v, want it held", err)
		}
		if c := h.claim(); !c.SuspensionHeld || c.SuspensionHeldBy != SuspendedByOperator {
			t.Fatalf("the claim holds a suspension %t by %q, want the operator's", c.SuspensionHeld, c.SuspensionHeldBy)
		}
	})

	t.Run("the daemon's suspend of the controller's held suspension", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateWorking)
		if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the controller suspended it", By: SuspendedByController}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the controller's suspend of an agent in a turn returned %v, want it held", err)
		}
		if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the tree lingers", By: SuspendedByDaemon}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the daemon's suspend of an agent in a turn returned %v, want it held", err)
		}
		if c := h.claim(); !c.SuspensionHeld || c.SuspensionHeldBy != SuspendedByController {
			t.Fatalf("the claim holds a suspension %t by %q, want the controller's still", c.SuspensionHeld, c.SuspensionHeldBy)
		}
	})
}

func TestTheControllersStopOfAnAgentTheOperatorHoldsIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("the operator's landed suspension", func(t *testing.T) {
		h := newHarness(t)
		suspendedBy(h, SuspendedByOperator)
		if err := h.handle(RequestStop{Claim: testToken, By: SuspendedByController}); !errors.Is(err, ErrOperatorHolds) {
			t.Fatalf("the controller's stop returned %v, want ErrOperatorHolds", err)
		}
		h.wantState(StateSuspended)
	})

	t.Run("the operator's held suspension", func(t *testing.T) {
		h := newHarness(t)
		h.reach(StateWorking)
		if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the operator suspended it", By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the operator's suspend of an agent in a turn returned %v, want it held", err)
		}
		if err := h.handle(RequestStop{Claim: testToken, By: SuspendedByController}); !errors.Is(err, ErrOperatorHolds) {
			t.Fatalf("the controller's stop returned %v, want ErrOperatorHolds", err)
		}
		h.wantState(StateWorking)
	})

	t.Run("the controller's own suspension", func(t *testing.T) {
		h := newHarness(t)
		suspendedBy(h, SuspendedByController)
		h.must(RequestStop{Claim: testToken, By: SuspendedByController})
		h.wantState(StateRetired)
	})

	t.Run("the operator's stop", func(t *testing.T) {
		h := newHarness(t)
		suspendedBy(h, SuspendedByOperator)
		h.must(RequestStop{Claim: testToken, By: SuspendedByOperator})
		h.wantState(StateRetired)
	})
}

func TestAForgetIsRefusedForAnAgentASuspensionAboveTheAskerTookOver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		asker, holder SuspendSource
		want          error
	}{
		{SuspendedByController, SuspendedByOperator, ErrOperatorHolds},
	} {
		t.Run(string(tc.holder)+" over "+string(tc.asker), func(t *testing.T) {
			h := newHarness(t)
			suspendedBy(h, tc.asker)
			h.must(RequestSuspend{Claim: testToken, Reason: "a suspension above the asker takes the agent over", By: tc.holder})
			recorded := h.claim().Session

			err := h.handle(RequestForgetSession{Claim: testToken, Session: recorded, By: tc.asker})
			var refused *RefusedError
			if !errors.As(err, &refused) || !errors.Is(err, tc.want) {
				t.Fatalf("the %s's forget returned %v, want a refusal naming %v", tc.asker, err, tc.want)
			}
			if got := h.store.load(testToken); got.State != StateSuspended || got.SuspendedBy != tc.holder || got.Session != recorded {
				t.Fatalf("after the refusal the store records %s by %q on session %q, want suspended by %s on %q",
					got.State, got.SuspendedBy, got.Session, tc.holder, recorded)
			}

			h.must(RequestForgetSession{Claim: testToken, Session: recorded, By: tc.holder})
			if got := h.store.load(testToken).Session; got != "" {
				t.Fatalf("after the holder's forget the store records session %q, want none", got)
			}
		})
	}
}

func TestTheDaemonsSuspensionTakesOverNoSourceThatHolds(t *testing.T) {
	t.Parallel()
	daemons := RequestSuspend{Claim: testToken, Reason: "the tree lingers", By: SuspendedByDaemon}
	for _, by := range []SuspendSource{SuspendedByController, SuspendedByOperator} {
		t.Run(string(by), func(t *testing.T) {
			h := newHarness(t)
			suspendedBy(h, by)
			h.must(daemons)
			if got := h.store.load(testToken); got.State != StateSuspended || got.SuspendedBy != by {
				t.Fatalf("after the daemon's suspend the store records %s by %q, want suspended by %q", got.State, got.SuspendedBy, by)
			}
			h.must(RequestResume{Claim: testToken, By: by})
			h.wantState(StateLaunching)
		})
	}
	t.Run("released", func(t *testing.T) {
		h := newHarness(t)
		suspendedBy(h, SuspendedByReleased)
		h.must(daemons)
		if got := h.store.load(testToken).SuspendedBy; got != SuspendedByDaemon {
			t.Fatalf("after the daemon's suspend the store records the released agent suspended by %q, want the daemon", got)
		}
	})
}

func startInFlight(t *testing.T, h *harness) *int {
	t.Helper()
	cancelled := 0
	h.m.startMu.Lock()
	h.m.cancelStart, h.m.startStopped = func(error) { cancelled++ }, false
	h.m.startMu.Unlock()
	t.Cleanup(func() {
		h.m.startMu.Lock()
		h.m.cancelStart, h.m.startStopped = nil, false
		h.m.startMu.Unlock()
	})
	return &cancelled
}

func TestTheControllersRefusedSuspensionCancelsNoStartInFlight(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		hold func(h *harness)
	}{
		{"the operator's landed suspension", func(h *harness) { suspendedBy(h, SuspendedByOperator) }},
		{"the operator's held suspension", func(h *harness) {
			h.reach(StateWorking)
			if err := h.handle(RequestSuspend{Claim: testToken, Reason: "the operator suspended it", By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
				h.t.Fatalf("the operator's suspend of an agent in a turn returned %v, want it held", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			tc.hold(h)
			cancelled := startInFlight(t, h)

			err := h.handle(RequestSuspend{Claim: testToken, Reason: "the controller suspended it", By: SuspendedByController})

			if !errors.Is(err, ErrOperatorHolds) {
				t.Fatalf("the controller's suspend returned %v, want ErrOperatorHolds", err)
			}
			if *cancelled != 0 {
				t.Fatalf("the refused suspension cancelled the start in flight %d times, want none", *cancelled)
			}
			if h.m.stoppedAStart() {
				t.Fatal("the refused suspension left a stopped start for the next suspension to read")
			}

			startInFlight(t, h)
			_ = h.handle(RequestSuspend{Claim: testToken, Reason: "the operator suspended it", By: SuspendedByOperator})
			if !h.m.stoppedAStart() {
				t.Fatal("the operator's suspension cancelled no start in flight, want it cancelled at its arrival")
			}
		})
	}
}

func TestAnOperatorsStopOfTheControllerCancelsNoStartInFlight(t *testing.T) {
	t.Parallel()
	controller := newHarnessOf(t, controllerClaim())
	cancelled := startInFlight(t, controller)
	_ = controller.handle(RequestStop{Claim: controller.token, By: SuspendedByOperator, Asked: true})
	if *cancelled != 0 {
		t.Fatalf("the operator's stop of the controller cancelled its start in flight %d times, want none", *cancelled)
	}

	worker := newHarness(t)
	cancelled = startInFlight(t, worker)
	_ = worker.handle(RequestStop{Claim: worker.token, By: SuspendedByOperator, Asked: true})
	if *cancelled != 1 {
		t.Fatalf("the operator's stop of a workflow role cancelled its start in flight %d times, want once", *cancelled)
	}
}

func TestAStopWhoseQueueMarkFailsCutsNoStartInFlight(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cancelled := startInFlight(t, h)
	h.store.fail("NextRetirementMark", errBoom)

	err := h.handle(RequestStop{Claim: testToken, By: SuspendedByController, Asked: true})

	if *cancelled != 0 {
		t.Errorf("the stop cancelled the start %d times without reserving a queue mark", *cancelled)
	}
	if err != nil {
		t.Fatalf("the stop after a failed reservation: %v", err)
	}
	h.wantState(StateRetired)
}
