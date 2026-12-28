package supervise

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func heldClaim(class string) Claim {
	c := queuedClaim()
	c.Held = class
	return c
}

func TestAHeldClaimLaunchesForNoAskerUntilItsHoldIsConsumed(t *testing.T) {
	t.Parallel()
	for _, ask := range []struct {
		name  string
		event func(h *harness) Event
	}{
		{"a spawn", func(h *harness) Event { return RequestSpawn{Claim: h.token, Exempt: true} }},
		{"a retry", func(h *harness) Event { return RequestAskedRetry{Claim: h.token, By: AskedByOperator} }},
	} {
		t.Run(ask.name, func(t *testing.T) {
			t.Parallel()
			t.Run("held", func(t *testing.T) {
				t.Parallel()
				h := newHarnessOf(t, heldClaim("operator"))
				h.must(ask.event(h))
				h.wantStarts(h.token, 0)

				h.must(ConsumeHold{Claim: h.token})
				h.wantStarts(h.token, 1)
				if got := h.claim().Held; got != "" {
					t.Fatalf("the claim is held by %q after its hold is consumed, want no hold", got)
				}
			})
			t.Run("control: no hold", func(t *testing.T) {
				t.Parallel()
				h := newHarnessOf(t, heldClaim(""))
				h.must(ask.event(h))
				h.wantStarts(h.token, 1)
			})
		})
	}
}

func TestTheFirstDecisionAfterARebuildKeepsAHeldClaimsPhaseTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		class   string
		retired bool
	}{
		{name: "held", class: "operator"},
		{name: "control: no hold", retired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			stored := queuedClaim()
			stored.State, stored.Generation, stored.Session, stored.Held = StateQueued, 1, session, tc.class
			if _, err := h.store.PutClaim(h.ctx, stored); err != nil {
				t.Fatal(err)
			}
			if err := h.store.PutDelivery(h.ctx, stored.Token, Delivery{ID: "outbox:30", Task: "carry the work on",
				Phase: phase.Implementing, Generation: 1, Entry: 1, QueuedAt: h.clock.Now()}); err != nil {
				t.Fatal(err)
			}
			h.start(h.store.load(stored.Token))

			h.must(MessageMarked{Claim: stored.Token, At: h.clock.Now()})

			for where, got := range map[string]Claim{"the machine": h.claim(), "the store": h.store.load(stored.Token)} {
				if owed := got.Pending; (owed == nil) != tc.retired {
					t.Fatalf("%s holds %+v after the first decision over the rebuilt claim, want the phase's task retired=%t",
						where, owed, tc.retired)
				}
			}
		})
	}
}

func TestAHeldClaimStartsNothingAtItsWakesTurnOrAfterARebuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		class  string
		starts int
	}{
		{name: "held", class: "controller"},
		{name: "control: no hold", starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			t.Run("its turn in the wake pacing comes", func(t *testing.T) {
				t.Parallel()
				h := newBareHarness(t)
				h.pace = pacedDeps(wakeRate)
				h.pace(&h.deps)
				c := heldClaim(tc.class)
				if _, err := h.store.PutClaim(h.ctx, c); err != nil {
					t.Fatal(err)
				}
				h.start(c)
				ahead := h.machineFor(wakeClaim(secondToken, StateQueued))
				h.mustPostTo(ahead, RequestSpawn{Claim: secondToken})

				h.must(RequestSpawn{Claim: h.token})

				h.wantWaitingWake(WakeLaunch)
				h.wantStarts(h.token, 0)

				h.advance(wakeInterval + wakePart)

				h.wantStarts(h.token, tc.starts)
				row := h.store.load(h.token)
				if tc.class == "" {
					return
				}
				if row.State != StateLaunching || row.Locator != nil || row.Held != tc.class {
					t.Fatalf("the row of the held claim whose turn came is %s with process %+v, held by %q; want it launching with no process and still held",
						row.State, row.Locator, row.Held)
				}
			})
			t.Run("a rebuild over the row its park left", func(t *testing.T) {
				t.Parallel()
				h := newBareHarness(t)
				parked := queuedClaim()
				parked.State, parked.Generation, parked.Session, parked.SessionFile, parked.Held =
					StateLaunching, 1, session, sessionFile, tc.class
				if _, err := h.store.PutClaim(h.ctx, parked); err != nil {
					t.Fatal(err)
				}
				h.start(h.store.load(parked.Token))

				released, err := h.m.ReleaseUnfinishedLaunch(h.ctx)
				if err != nil || !released {
					t.Fatalf("the boot's release of the unfinished launch = %t, %v; want it released", released, err)
				}
				h.must(RequestSpawn{Claim: h.token, Unfinished: true})

				h.wantStarts(h.token, tc.starts)
				if got := h.claim().Locator; (got == nil) != (tc.starts == 0) {
					t.Fatalf("the rebuilt claim records process %+v after the boot's relaunch, want %d starts", got, tc.starts)
				}
			})
		})
	}
}

func TestAConsumedHoldUnderAnOpenPauseLeavesItsLaunchOwedToThePause(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	t.Run("an open pause covers the claim", func(t *testing.T) {
		t.Parallel()
		h, flag := pauseHarness(t, heldClaim("operator"))
		h.must(RequestSpawn{Claim: h.token})
		h.wantStarts(h.token, 0)
		parked := h.generation()
		flag.set(pause)

		h.must(ConsumeHold{Claim: h.token})

		h.wantStarts(h.token, 0)
		if got := h.claim().Held; got != "" {
			t.Fatalf("the claim is held by %q after its hold is consumed under the pause, want no hold", got)
		}
		if !h.armed(TimerPause) {
			t.Fatal("the launch the consumed hold let out is owed to no pause's gate, want the pause holding it")
		}
		if got := h.generation(); got != parked {
			t.Fatalf("the consumption under the open pause moved the claim from generation %d to %d, want no launch tried while the pause holds it",
				parked, got)
		}

		flag.set(0)
		h.must(ResumePause{Claim: h.token, Pause: pause})

		h.wantStarts(h.token, 1)
		h.must(ResumePause{Claim: h.token, Pause: pause})
		h.advance(0)
		h.wantStarts(h.token, 1)
	})
	t.Run("control: no pause", func(t *testing.T) {
		t.Parallel()
		h, _ := pauseHarness(t, heldClaim("operator"))
		h.must(RequestSpawn{Claim: h.token})
		h.wantStarts(h.token, 0)

		h.must(ConsumeHold{Claim: h.token})

		h.wantStarts(h.token, 1)
		if h.armed(TimerPause) {
			t.Fatal("the launch the consumed hold let out is owed to a pause's gate, want it started under no pause")
		}
	})
}

func TestASecondConsumptionOrOneOfAClaimWithNoHoldStartsNothing(t *testing.T) {
	t.Parallel()
	t.Run("a second consumption of the same claim", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, heldClaim("operator"))
		h.must(RequestSpawn{Claim: h.token})
		h.wantStarts(h.token, 0)
		h.must(ConsumeHold{Claim: h.token})
		h.wantStarts(h.token, 1)

		h.must(ConsumeHold{Claim: h.token})

		h.wantStarts(h.token, 1)
	})
	t.Run("a claim no hold stands on", func(t *testing.T) {
		t.Parallel()
		h := newHarnessOf(t, heldClaim(""))

		h.must(ConsumeHold{Claim: h.token})

		h.wantStarts(h.token, 0)
		h.must(RequestSpawn{Claim: h.token})
		h.wantStarts(h.token, 1)
	})
}

func heldAtGeneration3(t *testing.T, class string, state ClaimState, paced bool) *harness {
	t.Helper()
	h := newBareHarness(t)
	if paced {
		h.pace = pacedDeps(wakeRate)
		h.pace(&h.deps)
	}
	c := heldClaim(class)
	c.State, c.Generation = state, 3
	if state == StateLaunching {
		c.Session, c.SessionFile = session, sessionFile
	}
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	if paced {
		ahead := h.machineFor(wakeClaim(secondToken, StateQueued))
		h.mustPostTo(ahead, RequestSpawn{Claim: secondToken})
	}
	return h
}

func TestAParkedLaunchOfAHeldClaimWritesNoTryAndItsConsumptionWritesOne(t *testing.T) {
	t.Parallel()
	for _, park := range []struct {
		name   string
		stored ClaimState
		paced  bool
		ask    func(h *harness)
		parked ClaimState
	}{
		{name: "a spawn", stored: StateQueued, parked: StateQueued, ask: func(h *harness) {
			h.must(RequestSpawn{Claim: h.token})
		}},
		{name: "a retry", stored: StateQueued, parked: StateQueued, ask: func(h *harness) {
			h.must(RequestAskedRetry{Claim: h.token, By: AskedByController})
		}},
		{name: "a boot relaunch", stored: StateLaunching, parked: StateQueued, ask: func(h *harness) {
			if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !released {
				h.t.Fatalf("the boot's release of the unfinished launch = %t, %v; want it released", released, err)
			}
			h.must(RequestSpawn{Claim: h.token, Unfinished: true})
		}},
		{name: "its turn in the wake pacing", stored: StateQueued, paced: true, parked: StateLaunching, ask: func(h *harness) {
			h.must(RequestSpawn{Claim: h.token})
			h.advance(wakeInterval + wakePart)
		}},
	} {
		t.Run(park.name, func(t *testing.T) {
			t.Parallel()
			t.Run("held", func(t *testing.T) {
				t.Parallel()
				h := heldAtGeneration3(t, "operator", park.stored, park.paced)
				park.ask(h)
				h.wantStarts(h.token, 0)
				for where, got := range map[string]Claim{"the machine": h.claim(), "the store": h.store.load(h.token)} {
					if got.Generation != 3 || got.State != park.parked {
						t.Fatalf("%s holds the parked claim at generation %d, %s; want generation 3, %s: a parked launch writes no try",
							where, got.Generation, got.State, park.parked)
					}
				}

				h.must(ConsumeHold{Claim: h.token, By: AskedByOperator})

				h.wantStarts(h.token, 1)
				if got := h.store.load(h.token).Generation; got != 4 {
					t.Fatalf("the consumed hold's launch left the claim at generation %d, want 4: one try", got)
				}
			})
			t.Run("control: no hold", func(t *testing.T) {
				t.Parallel()
				h := heldAtGeneration3(t, "", park.stored, park.paced)
				park.ask(h)
				h.wantStarts(h.token, 1)
				if got := h.store.load(h.token).Generation; got != 4 {
					t.Fatalf("the launch left the claim at generation %d, want 4", got)
				}
			})
		})
	}
}

func TestAConsumedHoldLaunchesNothingForAStartItsIssueHasLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		left   bool
		starts int
	}{
		{name: "the issue left the start's phase while the hold stood", left: true},
		{name: "control: the start still stands", starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, heldClaim("operator"))
			stands := true
			h.m.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return stands, nil }
			h.must(RequestSpawn{Claim: h.token, Start: StartWork{Phase: phase.Implementing, Generation: 1}})
			h.wantStarts(h.token, 0)
			stands = !tc.left

			err := h.handle(ConsumeHold{Claim: h.token, By: AskedByOperator})

			if tc.left != errors.Is(err, ErrStartLeft) || !tc.left && err != nil {
				t.Fatalf("the consumption answered %v, want ErrStartLeft=%t", err, tc.left)
			}
			h.wantStarts(h.token, tc.starts)
		})
	}
}

func TestAnOwedLetOutLaunchesNothingForAClaimThatLaunchedAfterTheConsumption(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		launch bool
	}{
		{name: "the claim launched and was stopped back to queued before the let-out", launch: true},
		{name: "control: no launch since"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := heldAtGeneration3(t, "", StateQueued, false)
			read := h.store.load(h.token)
			if tc.launch {
				h.must(RequestSpawn{Claim: h.token})
				h.wantStarts(h.token, 1)
				if err := h.handle(RequestStop{Claim: h.token, By: AskedByOperator, Asked: true}); err != nil {
					t.Fatalf("the operator's stop answered %v", err)
				}
				if got := h.store.load(h.token); got.State != StateQueued || got.Generation == read.Generation {
					t.Fatalf("after the launch and the stop the store holds the claim %s at generation %d, want it queued past generation %d",
						got.State, got.Generation, read.Generation)
				}
			}

			err := h.handle(ConsumeHold{Claim: h.token, By: AskedByOperator, Owed: true, Hold: 1, Generation: read.Generation})

			h.wantStarts(h.token, 1)
			if tc.launch != errors.Is(err, ErrHoldLaunchMade) || !tc.launch && err != nil {
				t.Fatalf("the owed let-out answered %v, want ErrHoldLaunchMade=%t", err, tc.launch)
			}
		})
	}
}
