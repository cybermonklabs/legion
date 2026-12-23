package supervise

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const turnBound = 90 * time.Minute

func (h *harness) inATurn() time.Time {
	h.t.Helper()
	h.must(RequestDeliver{Claim: h.token, Task: controllerStart})
	h.advance(time.Second)
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	return h.claim().LastTurnStart
}

func (h *harness) wantNoStartSince(resumes, spawns int) {
	h.t.Helper()
	if gotResumes, gotSpawns := h.startsSoFar(); gotResumes != resumes || gotSpawns != spawns {
		h.t.Fatalf("the runtime was asked for %d resumes and %d spawns since, want none", gotResumes-resumes, gotSpawns-spawns)
	}
}

func (h *harness) wantTurnEnd(want time.Time) {
	h.t.Helper()
	for where, got := range map[string]time.Time{"the machine": h.claim().LastTurnEnd, "the store": h.store.load(h.token).LastTurnEnd} {
		if !got.Equal(want) {
			h.t.Fatalf("%s records the last turn's end at %s, want %s: the end that ended nothing closed the turn", where, got, want)
		}
	}
}

func displacedTurn(h *harness) {
	h.t.Helper()
	h.advance(time.Minute)
	h.must(StreamTurnStart{Claim: h.token})
	started := h.claim().LastTurnStart
	h.observeDisplaced(runtime.Gone)
	h.relaunched()
	if c := h.claim(); !c.LastTurnStart.Equal(started) || !c.LastTurnStart.After(c.LastTurnEnd) {
		h.t.Fatalf("the relaunched claim's turn started %s and the last ended %s, want the cut-off turn's start %s after its end",
			c.LastTurnStart, c.LastTurnEnd, started)
	}
}

// The machine's half of dispatch://INFRA-2045 R2, on the harness's moved clock: a controller turn
// open longer than its bound is ended when the keeper says so (TurnPastBound), whether or not steps
// still arrive in it, and the end counts under R1; the machine re-reads the turn first, and leaves
// alone a turn inside the bound, a turn that ended, and a turn begun since the keeper's read.
// internal/daemon's test of the same name holds the keeper's half, and internal/config's the
// default of 90. The control: on main no such event exists, so the test cannot compile there.
func TestAControllerTurnOpenPastItsBoundIsEnded(t *testing.T) {
	t.Parallel()
	t.Run("a: a turn open one minute past the bound, steps still arriving, is ended and counted, and the session resumed", func(t *testing.T) {
		h := controllerUp(t)
		start := h.inATurn()
		h.advance(45 * time.Minute)
		h.stepped("bash", "toolu_long_1", `{"command":"sleep 1"}`, false)
		h.advance(46 * time.Minute)
		h.stepped("bash", "toolu_long_1", `{"command":"sleep 1"}`, true)
		resumes, spawns := h.startsSoFar()
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})

		h.wantResumedSince(resumes, spawns, session)
		h.wantEnds(1)
		if p := h.claim().Pending; p == nil || p.Task != controllerStart {
			t.Fatalf("the relaunched controller holds %+v, want the task its ended turn served still owed", p)
		}
	})

	t.Run("b: a second such end in a row makes the next launch fresh", func(t *testing.T) {
		h := controllerUp(t)
		start := h.inATurn()
		h.advance(turnBound + time.Minute)
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
		h.relaunched()
		h.advance(time.Second)
		h.must(StreamTurnStart{Claim: h.token})
		start = h.claim().LastTurnStart
		h.advance(turnBound + time.Minute)
		resumes, spawns := h.startsSoFar()
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})

		h.wantFreshSince(resumes, spawns, session)
	})

	t.Run("c: a turn that ends one minute before the bound changes nothing", func(t *testing.T) {
		h := controllerUp(t)
		start := h.inATurn()
		h.advance(turnBound - time.Minute)
		h.must(StreamTurnEnd{Claim: h.token})
		h.wantState(StateIdle)
		h.advance(2 * time.Minute)
		resumes, spawns := h.startsSoFar()
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})

		h.wantState(StateIdle)
		h.wantNoStartSince(resumes, spawns)
		h.wantEnds(0)
	})

	t.Run("the machine re-reads the turn: one inside the bound, and one begun since the keeper's read, are left alone", func(t *testing.T) {
		h := controllerUp(t)
		start := h.inATurn()
		h.advance(turnBound - time.Minute)
		resumes, spawns := h.startsSoFar()
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
		h.wantState(StateWorking)

		h.must(StreamTurnEnd{Claim: h.token})
		h.must(RequestDeliver{Claim: h.token, Task: "the next wake"})
		h.must(StreamTurnStart{Claim: h.token})
		h.advance(turnBound + time.Minute)
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})

		h.wantState(StateWorking)
		h.wantNoStartSince(resumes, spawns)
		h.wantEnds(0)
	})

	t.Run("a refused take-back ends nothing and counts nothing, and the next post counts the turn once", func(t *testing.T) {
		h := controllerUp(t)
		start := h.inATurn()
		ended := h.claim().LastTurnEnd
		h.advance(turnBound + time.Minute)
		resumes, spawns := h.startsSoFar()
		h.store.fail("PutDelivery", errBoom)
		_ = h.handle(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
		h.wantState(StateWorking)
		h.wantNoStartSince(resumes, spawns)
		h.wantEnds(0)
		h.wantTurnEnd(ended)

		h.store.fail("PutDelivery", nil)
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
		h.wantResumedSince(resumes, spawns, session)
		h.wantEnds(1)
	})

	t.Run("a launch the lifecycle refused after the take-back wrote the claim is taken back in the store too", func(t *testing.T) {
		h := controllerUp(t)
		h.inATurn()
		h.advance(time.Minute)
		h.observeDisplaced(runtime.Gone)
		h.relaunched()
		h.must(StreamTurnStart{Claim: h.token})
		c := h.claim()
		if c.Pending == nil || !c.EndedWork.Told || c.EndedWork.ToldBy != c.Pending.ID {
			t.Fatalf("the relaunched controller holds %+v and the record %+v, want the task's confirmed prompt the one that told the record", c.Pending, c.EndedWork)
		}
		start, ended := c.LastTurnStart, c.LastTurnEnd
		h.advance(turnBound + time.Minute)
		resumes, spawns := h.startsSoFar()
		store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
		h.m.deps.Store = store
		_ = h.handle(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
		h.wantState(StateWorking)
		h.wantNoStartSince(resumes, spawns)
		h.wantEnds(0)
		h.wantTurnEnd(ended)

		store.failing = false
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
		h.wantResumedSince(resumes, spawns, session)
		h.wantEnds(1)
	})

	for _, tc := range []struct {
		name      string
		abandoned string
	}{
		{name: "the controller's first session"},
		{name: "a fresh session", abandoned: "ses_left_behind"},
	} {
		t.Run("the R1 Error line of an end a take-back undid is written once, when the end stands, naming the session, both endings and the session it replaced though the relaunch lost the session: "+tc.name, func(t *testing.T) {
			c := controllerClaim()
			if tc.abandoned != "" {
				c.Abandoned = AbandonedSession{Session: tc.abandoned, Why: "its launches ended before it finished a turn", At: epoch.Add(-time.Hour), Told: true}
			}
			h := newHarnessOf(t, c)
			h.reach(StateReady)
			h.dies()
			h.relaunched()
			h.wantEnds(1)
			if h.claim().SessionRun.TurnFinished {
				t.Fatal("the controller's session reads as having finished a turn, want one that never has")
			}
			start := h.inATurn()
			h.advance(turnBound + time.Minute)
			resumes, spawns := h.startsSoFar()
			h.store.fail("PutDelivery", errBoom)
			_ = h.handle(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
			h.wantEnds(1)
			if lines := h.records.of(sessionNotReplacedLine); len(lines) != 0 {
				t.Fatalf("the refused take-back wrote %d lines that say the session is not replaced, want none", len(lines))
			}

			h.store.fail("PutDelivery", nil)
			h.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: no OMP session anywhere", h.token, runtime.ErrSessionFileMissing)})
			h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})
			if got, gotSpawns := h.startsSoFar(); got != resumes+1 || gotSpawns != spawns+1 {
				t.Fatalf("the relaunch made %d resumes and %d spawns, want the one resume the runtime refused and one fresh spawn", got-resumes, gotSpawns-spawns)
			}
			if c := h.claim(); c.Session != "" || c.SessionRun.Ends != 0 || c.Abandoned.Session != session {
				t.Fatalf("after the lost session's relaunch the claim records session %q with the run %+v and abandoned %q, want both cleared and %q left behind",
					c.Session, c.SessionRun, c.Abandoned.Session, session)
			}
			lines := h.records.of(sessionNotReplacedLine)
			if len(lines) != 1 || lines[0].level != slog.LevelError {
				t.Fatalf("the lines that say the session is not replaced are %+v, want one at Error", lines)
			}
			if got, _ := lines[0].attr("session"); got.String() != session {
				t.Errorf("the Error line names session %q, want %q", got, session)
			}
			if got, ok := lines[0].attr("oldSession"); !ok || got.String() != tc.abandoned {
				t.Errorf("the Error line names oldSession %q (present %t), want %q", got, ok, tc.abandoned)
			}
			endings, _ := lines[0].attr("endings")
			for _, want := range []string{"died after the controller was ready", "its turn stayed open longer than 1h30m0s"} {
				if !strings.Contains(endings.String(), want) {
					t.Errorf("the Error line names the endings %q, want one that says %q", endings, want)
				}
			}
		})
	}

	t.Run("a turn begun under a compaction is ended past the bound after a daemon restart", func(t *testing.T) {
		h := controllerUp(t)
		release, compacted := h.compactHeld()
		h.advance(time.Minute)
		h.must(StreamTurnStart{Claim: h.token})
		began := h.claim().LastTurnStart
		h.restart()
		if c := h.claim(); c.State != StateWorking || !c.LastTurnStart.Equal(began) {
			t.Fatalf("the restarted machine reads the claim %s with its turn started %s, want working in the turn begun at %s", c.State, c.LastTurnStart, began)
		}
		h.advance(turnBound + time.Minute)
		resumes, spawns := h.startsSoFar()
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: h.claim().LastTurnStart})

		h.wantResumedSince(resumes, spawns, session)
		h.wantEnds(1)
		release()
		testwait.Receive(t, "the compaction's answer", compacted)
	})

	t.Run("a compaction with no turn under it is left alone after a daemon restart", func(t *testing.T) {
		h := controllerUp(t)
		h.must(StreamTurnStart{Claim: h.token})
		h.advance(time.Minute)
		h.must(StreamTurnEnd{Claim: h.token})
		h.wantState(StateIdle)
		release, compacted := h.compactHeld()
		h.restart()
		if c := h.claim(); c.State != StateWorking || !c.LastTurnStart.Before(c.LastTurnEnd) {
			t.Fatalf("the restarted machine reads the claim %s, its turn started %s and the last ended %s; want working with a start before the end",
				c.State, c.LastTurnStart, c.LastTurnEnd)
		}
		h.advance(turnBound + time.Minute)
		resumes, spawns := h.startsSoFar()
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: h.claim().LastTurnStart})

		h.wantState(StateWorking)
		h.wantNoStartSince(resumes, spawns)
		h.wantEnds(0)
		release()
		testwait.Receive(t, "the compaction's answer", compacted)
	})

	t.Run("after a displacement, a compaction with no turn under it is left alone after a daemon restart", func(t *testing.T) {
		h := controllerUp(t)
		h.advance(time.Minute)
		h.must(StreamTurnStart{Claim: h.token})
		cutOff := h.claim().LastTurnStart
		h.observeDisplaced(runtime.Gone)
		h.relaunched()
		if c := h.claim(); !c.LastTurnStart.Equal(cutOff) || !c.LastTurnStart.After(c.LastTurnEnd) {
			t.Fatalf("the relaunched controller's turn started %s and the last ended %s, want the cut-off turn's start %s after its end",
				c.LastTurnStart, c.LastTurnEnd, cutOff)
		}
		h.advance(turnBound + time.Minute)
		release, compacted := h.compactHeld()
		defer func() {
			release()
			testwait.Receive(t, "the compaction's answer", compacted)
		}()
		h.restart()
		if c := h.claim(); c.State != StateWorking || !c.LastTurnStart.Before(c.LastTurnEnd) {
			t.Errorf("the restarted machine reads the claim %s, its turn started %s and the last ended %s; want working with the cut-off turn closed",
				c.State, c.LastTurnStart, c.LastTurnEnd)
		}
		resumes, spawns := h.startsSoFar()
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: cutOff})

		c, stored := h.claim(), h.store.load(h.token)
		gotResumes, gotSpawns := h.startsSoFar()
		if c.State != StateWorking || gotResumes != resumes || gotSpawns != spawns || c.SessionRun.Ends != 0 || stored.SessionRun.Ends != 0 {
			t.Fatalf("R2 left the claim %s after %d resumes and %d spawns, with %d ends counted (%d stored); want it working, nothing started and no end counted",
				c.State, gotResumes-resumes, gotSpawns-spawns, c.SessionRun.Ends, stored.SessionRun.Ends)
		}
	})

	for _, before := range []struct {
		name string
		turn func(h *harness)
	}{
		{"after a finished turn", func(h *harness) {
			h.must(StreamTurnStart{Claim: h.token})
			h.advance(time.Minute)
			h.must(StreamTurnEnd{Claim: h.token})
			h.wantState(StateIdle)
		}},
		{"after a displaced turn", displacedTurn},
	} {
		t.Run("a follow-up turn under a compaction a daemon restart forgot is dated and ended past the bound, "+before.name, func(t *testing.T) {
			h := controllerUp(t)
			before.turn(h)
			h.advance(time.Minute)
			release, compacted := h.compactHeld()
			defer func() {
				release()
				testwait.Receive(t, "the compaction's answer", compacted)
			}()
			h.restart()
			h.conn.SetStreaming(true)
			h.connect()
			h.advance(time.Minute)
			began := h.clock.Now()
			h.must(StreamTurnStart{Claim: h.token})
			for where, got := range map[string]Claim{"the machine": h.claim(), "the store": h.store.load(h.token)} {
				if !got.LastTurnStart.Equal(began) || !got.LastTurnStart.After(got.LastTurnEnd) {
					t.Errorf("%s dates the follow-up turn %s with the last turn ended %s, want it dated %s", where, got.LastTurnStart, got.LastTurnEnd, began)
				}
			}
			h.advance(turnBound + time.Minute)
			resumes, spawns := h.startsSoFar()
			h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: h.claim().LastTurnStart})

			h.wantResumedSince(resumes, spawns, session)
			h.wantEnds(1)
		})
	}

	t.Run("an operator's compaction past the bound is left alone and counts nothing", func(t *testing.T) {
		h := controllerUp(t)
		start := h.claim().LastTurnStart
		release, compacted := h.compactHeld()
		h.wantState(StateWorking)
		h.advance(turnBound + time.Minute)
		resumes, spawns := h.startsSoFar()
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: start})

		h.wantState(StateWorking)
		h.wantNoStartSince(resumes, spawns)
		h.wantEnds(0)
		release()
		if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
			t.Fatalf("the compaction answered %v, want it run to its end", err)
		}
	})

	t.Run("a turn that starts under an operator's compaction is dated from its own start, and ended past the bound", func(t *testing.T) {
		h := controllerUp(t)
		release, compacted := h.compactHeld()
		h.advance(time.Minute)
		began := h.clock.Now()
		h.must(StreamTurnStart{Claim: h.token})
		release()
		if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
			t.Fatalf("the compaction answered %v, want it run to its end", err)
		}
		c := h.claim()
		if c.State != StateWorking || !c.LastTurnStart.Equal(began) || !c.LastTurnStart.After(c.LastTurnEnd) {
			t.Fatalf("after the compaction the claim is %s, its turn started %s and the last ended %s; want working in the turn that began at %s",
				c.State, c.LastTurnStart, c.LastTurnEnd, began)
		}
		if stored := h.store.load(h.token); !stored.LastTurnStart.Equal(began) {
			t.Fatalf("the store dates the claim's turn %s, want %s", stored.LastTurnStart, began)
		}
		h.advance(turnBound + time.Minute)
		resumes, spawns := h.startsSoFar()
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: c.LastTurnStart})

		h.wantResumedSince(resumes, spawns, session)
		h.wantEnds(1)
	})

	t.Run("after a displacement, an operator's compaction and the turn under it are not ended for the turn the displacement cut off", func(t *testing.T) {
		h := controllerUp(t)
		h.advance(time.Minute)
		h.must(StreamTurnStart{Claim: h.token})
		before := h.claim().LastTurnStart
		h.observeDisplaced(runtime.Gone)
		h.relaunched()
		if c := h.claim(); !c.LastTurnStart.Equal(before) || !c.LastTurnStart.After(c.LastTurnEnd) {
			t.Fatalf("the relaunched controller's turn started %s and the last ended %s, want the displaced turn's start %s after its end",
				c.LastTurnStart, c.LastTurnEnd, before)
		}
		h.advance(turnBound + time.Minute)
		release, compacted := h.compactHeld()
		resumes, spawns := h.startsSoFar()
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: before})
		h.must(StreamTurnStart{Claim: h.token})
		if got := h.claim().LastTurnStart; !got.After(before) {
			t.Fatalf("the turn that began under the compaction is dated %s, want after the displaced turn's %s", got, before)
		}
		h.must(TurnPastBound{Claim: h.token, Bound: turnBound, TurnStart: before})

		h.wantState(StateWorking)
		h.wantNoStartSince(resumes, spawns)
		h.wantEnds(0)
		release()
		if err := testwait.Receive(t, "the compaction's answer", compacted); err != nil {
			t.Fatalf("the compaction answered %v, want it run to its end", err)
		}
	})
}
