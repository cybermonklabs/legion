package supervise

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// endedSession ends h's idle claim's session with the daemon's end (RequestEnd): the claim is
// queued with its session kept.
func endedSession(h *harness) {
	h.t.Helper()
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: h.token, Reason: "the test ends its session"})
	h.wantState(StateQueued)
}

// The daemon's end of a running claim stops its process, keeps its session and leaves the claim
// queued, in memory and in the store; nothing records who ended it. The next start of the queued
// claim launches it in the session it kept (a Resume, not a Spawn).
//
// The fault it catches: an end that leaves the claim in any state but queued (a stored state that
// keeps the agent stopped), or one that drops the session.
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

// The phase task an end finds the claim holding is retired with the end, so the next start hands
// over the task its own start brings. A restart between the two does not lose that retirement: the
// machine built from the stored claim — queued, launched before, with no process — finds the task
// still there (endRetiresOf) and retires it at its next decision. The control is the same claim
// stored launching, a launch under way whose task is nobody's to retire.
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

// The daemon's end cuts off no turn: an end that meets a claim in a turn answers ErrInTurn and
// changes nothing — no stop, no write, nothing held for the turn's end, which then leaves the claim
// idle and running. The same end asked again once the turn is over ends the session.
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

// A backlog move freezes every writer of its issue within seconds (row 30 of the 2026-12-15
// design), so its end cuts a running turn off (RequestEnd.CutsTurn), as an asked stop does: the
// process is stopped now, the turn's task goes back interrupted and unconfirmed for the next
// launch, the session is kept and the claim queued, and the record tells the next process its turn
// was cut off. The control row is the same end without CutsTurn, which keeps the turn (ErrInTurn).
func TestABacklogsEndCutsTheRunningTurnOff(t *testing.T) {
	t.Parallel()
	for _, cuts := range []bool{true, false} {
		t.Run(map[bool]string{true: "a backlog's end", false: "control: another end"}[cuts], func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateWorking)
			stops := len(h.calls("Stop"))

			err := h.handle(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog", CutsTurn: cuts})

			if !cuts {
				if !errors.Is(err, ErrInTurn) {
					t.Fatalf("an end that keeps the turn = %v, want ErrInTurn", err)
				}
				h.wantState(StateWorking)
				h.wantCalls("Stop", stops)
				return
			}
			if err != nil {
				t.Fatalf("a backlog's end of a claim in a turn = %v, want the session ended now", err)
			}
			h.wantState(StateQueued)
			h.wantCalls("Stop", stops+1)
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
}

// An end of a launch whose agent is not ready lands at once (85b18d4c): the launched process is
// stopped and the claim queued, so a backlog's stop returns the issue's slot though the agent
// never comes up. It waits for no ready, in each state a launch under way passes through.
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

// An end of a claim that runs nothing changes nothing and answers nil.
func TestTheDaemonsEndOfAClaimThatRunsNothingIsNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	endedSession(h)
	stops := len(h.calls("Stop"))
	h.must(RequestEnd{Claim: h.token, Reason: "asked again"})
	h.wantState(StateQueued)
	h.wantCalls("Stop", stops)
}

// The tree root's exit ends its session: the claim is queued with its session kept and its process
// released once the end is written, as a worker's exit releases its process, and nothing suspended.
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

// Every end of a claim's session leaves the claim's message mark in memory as the store's write
// leaves it in the row (store.PutClaim): the move into queued from another state clears it, since
// the start that brings the claim back marks afresh, and a claim already queued keeps it. Each row
// marks the claim for a waiting message, ends its session one way, and reads the claim against its
// stored row; the mark standing before the end is the control that the row has a mark to lose.
//
// The fault it catches: an end that keeps the mark in memory where the store's write clears it, so
// the claim's next wake waits in the message queue until a restart reads the row, and an end that
// clears it in memory where the store keeps it.
func TestEveryEndOfASessionLeavesTheMessageMarkAsTheStoreDoes(t *testing.T) {
	t.Parallel()
	daemonsEnd := func(h *harness) { h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"}) }
	operatorStop := func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) }
	ownExit := func(h *harness) { h.exit() }
	issueClose := func(h *harness) { h.must(RequestIssueClose{Claim: h.token}) }
	for _, row := range []struct {
		name string
		root bool
		// queued is whether an end has already ended the claim's session when the row's end comes.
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

// A queued claim names no unfinished launch, whatever it records: its session was ended or it never
// launched, and the desired state's next start launches it. A live claim with no process recorded
// is the one shape the boot restores and launches again.
//
// The fault it catches: a queued claim that once launched read as a launch the boot released and
// never relaunched, so every ended claim was relaunched at the next boot whatever the desired
// state wanted.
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

// A restart in the middle of a start: a claim the previous daemon left launching with its process
// recorded is that process's, and its agent's registration and ready record it running; one left
// with no process recorded is restored launching with no process, released to queued by the boot once its
// orphan sweep has run, and relaunched; and a queued claim that recorded a session is not released,
// so nothing of the boot's unfinished launches relaunches it.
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
