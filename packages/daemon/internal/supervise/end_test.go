package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func endedSession(h *harness) {
	h.t.Helper()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, Reason: "the test ends its session"})
	h.wantState(StateQueued)
}

func TestTheDaemonsEndKeepsTheSessionAndLeavesTheClaimQueued(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	stops := len(h.calls("Stop"))

	h.must(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"})

	got := h.claim()
	if got.State != StateQueued || got.Locator != nil || got.Session != session || got.SessionFile != sessionFile {
		t.Fatalf("the ended claim is %s, process %+v, session %q file %q; want queued with no process and its session kept",
			got.State, got.Locator, got.Session, got.SessionFile)
	}
	if stored := h.store.load(h.token); stored.State != StateQueued || stored.Session != session {
		t.Fatalf("the store holds %s with session %q, want queued with the session kept", stored.State, stored.Session)
	}
	h.wantCalls("Stop", stops+1)

	resumes := len(h.calls("Resume"))
	h.must(RequestSpawn{Claim: h.token})
	h.wantState(StateLaunching)
	h.wantCalls("Resume", resumes+1)
}

func TestARestartRetiresThePhaseTaskTheEndLeftOwed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		state   ClaimState
		retired bool
	}{
		{name: "a claim an end left queued", state: StateQueued, retired: true},
		{name: "control: a launch under way", state: StateLaunching},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			stored := queuedClaim()
			stored.State, stored.Generation, stored.Session = tc.state, 1, session
			if _, err := h.store.PutClaim(h.ctx, stored); err != nil {
				t.Fatal(err)
			}
			if err := h.store.PutDelivery(h.ctx, stored.Token, Delivery{ID: "outbox:30", Task: "carry the work on",
				Phase: phase.Implementing, Generation: 1, Entry: 1, QueuedAt: h.clock.Now()}); err != nil {
				t.Fatal(err)
			}
			h.start(h.store.load(stored.Token))

			h.must(MessageMarked{Claim: stored.Token, At: h.clock.Now()})

			if held := h.claim().Pending; (held == nil) != tc.retired {
				t.Fatalf("after the restart the claim holds %+v, want retired %t", held, tc.retired)
			}
		})
	}
}

func TestTheDaemonsEndOfAClaimInATurnChangesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	stops := len(h.calls("Stop"))

	err := h.handle(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"})

	if !errors.Is(err, ErrInTurn) {
		t.Fatalf("the end of a claim in a turn = %v, want ErrInTurn", err)
	}
	h.wantState(StateWorking)
	h.wantCalls("Stop", stops)
	h.must(StreamTurnEnd{Claim: h.token})
	h.wantState(StateIdle)
	h.wantCalls("Stop", stops)

	h.must(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"})
	h.wantState(StateQueued)
	h.wantCalls("Stop", stops+1)
}

func TestABacklogsEndCutsTheRunningTurnOff(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{true, false} {
		t.Run(map[bool]string{true: "a stop's end", false: "control: a close's end"}[release], func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateWorking)
			stops, releases := len(h.calls("Stop")), len(h.calls("Release"))

			if err := h.handle(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog", CutsTurn: true, Release: release}); err != nil {
				t.Fatalf("an end that cuts the turn of a claim in it = %v, want the session ended now", err)
			}

			h.wantState(StateQueued)
			if release {
				h.wantCalls("Stop", stops)
				h.wantCalls("Release", releases+1)
			} else {
				h.wantCalls("Stop", stops+1)
				h.wantCalls("Release", releases)
			}
			got := h.claim()
			if got.Session != session || got.Locator != nil {
				t.Fatalf("the ended claim records session %q and process %+v, want the session kept and no process", got.Session, got.Locator)
			}
			if p := got.Pending; p == nil || !p.Interrupted || !p.ConfirmedAt.IsZero() {
				t.Fatalf("the turn's task after the cut is %+v, want it taken back interrupted and unconfirmed", p)
			}
			if e := got.EndedWork; !e.Turn {
				t.Fatalf("the end records %+v, want the turn it cut off", e)
			}
		})
	}
	t.Run("control: an end that keeps the turn", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateWorking)
		stops, releases := len(h.calls("Stop")), len(h.calls("Release"))
		if err := h.handle(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"}); !errors.Is(err, ErrInTurn) {
			t.Fatalf("an end that keeps the turn = %v, want ErrInTurn", err)
		}
		h.wantState(StateWorking)
		h.wantCalls("Stop", stops)
		h.wantCalls("Release", releases)
	})
}

func TestAStopsEndOfAClaimBetweenTurnsReleasesItsProcess(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{true, false} {
		t.Run(map[bool]string{true: "a stop's end", false: "control: a close's end"}[release], func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			stops, releases := len(h.calls("Stop")), len(h.calls("Release"))

			h.must(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog", CutsTurn: true, Release: release})

			h.wantState(StateQueued)
			if got := h.claim(); got.Session != session || got.Locator != nil {
				t.Fatalf("the ended claim records session %q and process %+v, want the session kept and no process", got.Session, got.Locator)
			}
			if release {
				h.wantCalls("Stop", stops)
				h.wantCalls("Release", releases+1)
				return
			}
			h.wantCalls("Stop", stops+1)
			h.wantCalls("Release", releases)
		})
	}
}

func TestAnEndOfALaunchWhoseAgentIsNotReadyLandsAtOnce(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateLaunching, StateShimConnected, StateRegistered} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(state)
			stops := len(h.calls("Stop"))

			if err := h.handle(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"}); err != nil {
				t.Fatalf("the end of a launch in %s = %v, want it ended now", state, err)
			}

			if got := h.claim(); got.State != StateQueued || got.Locator != nil {
				t.Fatalf("the claim is %s with process %+v, want queued with no process", got.State, got.Locator)
			}
			h.wantCalls("Stop", stops+1)
		})
	}
}

func TestAnOldLaunchTakesNoFirstWorkAfterABacklogsEndOrItsRelaunch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateRegistered)
	h.must(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog", CutsTurn: true})
	h.wantState(StateQueued)
	register := RequestRegister{Claim: h.token, Generation: 1, Session: session, SessionFile: sessionFile}
	ready := RequestReady{Claim: h.token, Generation: 1, Session: session}
	for _, old := range []Event{register, ready} {
		if err := h.handle(old); err == nil {
			t.Fatalf("%T of the launch the backlog's end stopped was accepted, want it refused", old)
		}
	}
	h.wantState(StateQueued)

	h.must(RequestSpawn{Claim: h.token})
	h.wantState(StateLaunching)
	for _, old := range []Event{register, ready} {
		if err := h.handle(old); !errors.Is(err, claim.StaleGeneration) {
			t.Fatalf("%T of the stopped launch after the relaunch = %v, want the stale-generation refusal", old, err)
		}
	}
	h.wantState(StateLaunching)
	if p := h.claim().Pending; p != nil && !p.DeliveredAt.IsZero() {
		t.Fatalf("the claim delivered %+v to a launch, want no work delivered before the new launch is ready", p)
	}
}

func TestTheDaemonsEndOfAClaimThatRunsNothingIsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	endedSession(h)
	stops := len(h.calls("Stop"))
	h.must(RequestEnd{Claim: h.token, Reason: "asked again"})
	h.wantState(StateQueued)
	h.wantCalls("Stop", stops)
}

func TestARootsExitEndsItsSessionAndLeavesItQueued(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.reach(StateIdle)
	stops, releases := len(h.calls("Stop")), len(h.calls("Release"))

	h.exit()

	if got := h.claim(); got.State != StateQueued || got.Locator != nil || got.Session != session {
		t.Fatalf("the root after its exit is %s with process %+v and session %q, want queued with its session kept",
			got.State, got.Locator, got.Session)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", h.m.Wait)
	h.wantCalls("Stop", stops)
	h.wantCalls("Release", releases+1)
}

func TestEveryEndOfASessionLeavesTheMessageMarkAsTheStoreDoes(t *testing.T) {
	t.Parallel()
	daemonsEnd := func(h *harness) { h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"}) }
	operatorStop := func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) }
	ownExit := func(h *harness) { h.exit() }
	issueClose := func(h *harness) { h.must(RequestIssueClose{Claim: h.token}) }
	for _, row := range []struct {
		name   string
		root   bool
		queued bool
		end    func(h *harness)
	}{
		{name: "the daemon's end", end: daemonsEnd},
		{name: "a worker's stop", end: operatorStop},
		{name: "the root's stop", root: true, end: operatorStop},
		{name: "a worker's exit", end: ownExit},
		{name: "the root's exit", root: true, end: ownExit},
		{name: "the close of an issue", end: issueClose},
		{name: "the daemon's end of a claim already queued", queued: true, end: daemonsEnd},
		{name: "the close of a claim already queued", queued: true, end: issueClose},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := queuedClaim()
			if row.root {
				c = rootClaim()
			}
			h := newHarnessOf(t, c)
			if row.queued {
				endedSession(h)
			} else {
				h.reach(StateIdle)
			}
			h.clock.Advance(time.Second)
			mark := h.clock.Now()
			h.markMessage(h.m, mark)
			if c := h.claim(); !c.MessageMarked() || !c.MessageMarkAt.Equal(mark) {
				t.Fatalf("control: the claim holds message mark %s, standing %t; want %s standing", c.MessageMarkAt, c.MessageMarked(), mark)
			}

			row.end(h)

			h.wantState(StateQueued)
			want := time.Time{}
			if row.queued {
				want = mark
			}
			got, stored := h.claim().MessageMarkAt, h.store.load(h.token).MessageMarkAt
			if !got.Equal(stored) || !got.Equal(want) {
				t.Fatalf("after the end the claim holds message mark %s and its row %s; want both %s", got, stored, want)
			}
		})
	}
}

func TestAQueuedClaimIsNoUnfinishedLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		claim      Claim
		unfinished bool
	}{
		{"queued, never launched", Claim{State: StateQueued}, false},
		{"queued after a launch, its session kept", Claim{State: StateQueued, Generation: 3, Session: session, SessionFile: sessionFile}, false},
		{"launching with no process", Claim{State: StateLaunching, Generation: 3}, true},
		{"ready with no process", Claim{State: StateReady, Generation: 3, Session: session}, true},
		{"launching with its process", Claim{State: StateLaunching, Generation: 3, Locator: &runtime.Locator{Incarnation: "4242:1"}}, false},
	} {
		if got := tc.claim.UnfinishedLaunch(); got != tc.unfinished {
			t.Errorf("%s: UnfinishedLaunch = %t, want %t", tc.name, got, tc.unfinished)
		}
	}
}

func TestARestartMidStartRecordsTheProcessOrRelaunchesTheLaunch(t *testing.T) {
	t.Parallel()

	t.Run("the process the start recorded registers and runs", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.launch()
		h.restart()
		h.wantState(StateLaunching)
		h.connect()
		h.register()
		h.ready()
		h.wantState(StateReady)
	})

	t.Run("a start that recorded no process is released and relaunched", func(t *testing.T) {
		t.Parallel()
		c := queuedClaim()
		c.State, c.Generation = StateLaunching, 2
		h := newHarnessOf(t, c)
		spawns := len(h.calls("Spawn"))
		released, err := h.m.ReleaseUnfinishedLaunch(h.ctx)
		if err != nil || !released {
			t.Fatalf("the release = %t, %v; want the unfinished launch released", released, err)
		}
		h.wantState(StateQueued)
		h.must(RequestSpawn{Claim: h.token, Unfinished: true})
		h.wantState(StateLaunching)
		h.wantCalls("Spawn", spawns+1)
	})

	t.Run("a queued claim with a recorded session is not released", func(t *testing.T) {
		t.Parallel()
		c := queuedClaim()
		c.Generation, c.Session, c.SessionFile = 2, session, sessionFile
		h := newHarnessOf(t, c)
		released, err := h.m.ReleaseUnfinishedLaunch(h.ctx)
		if err != nil || released {
			t.Fatalf("the release of a queued claim = %t, %v; want nothing released", released, err)
		}
		h.wantState(StateQueued)
		if c.UnfinishedLaunch() {
			t.Fatal("the queued claim reads as an unfinished launch the boot would relaunch")
		}
	})
}
