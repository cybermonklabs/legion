package supervise

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const controllerOperatorTask = "Report the release blockers."

// notReplacedText is the text of sessionNotReplacedLine, written out so a change to the line's words fails these
// tests.
const notReplacedText = "supervise: the controller's session ended two launches in a row and has never finished a turn, so it is not replaced: its next launch resumes it"

func controllerUp(t *testing.T) *harness {
	t.Helper()
	h := newHarnessOf(t, controllerClaim())
	h.reach(StateIdle)
	if run := h.claim().SessionRun; !run.TurnFinished || run.Ends != 0 {
		t.Fatalf("the controller after its first finished turn has the run %+v, want a finished turn and no end", run)
	}
	return h
}

func (h *harness) dies() {
	h.t.Helper()
	h.observe(runtime.Gone)
}

func (h *harness) startsSoFar() (resumes, spawns int) {
	return len(h.calls("Resume")), len(h.calls("Spawn"))
}

func (h *harness) wantResumedSince(resumes, spawns int, session string) {
	h.t.Helper()
	gotResumes, gotSpawns := h.startsSoFar()
	if gotResumes != resumes+1 || gotSpawns != spawns {
		h.t.Fatalf("the runtime was asked for %d resumes and %d spawns since, want one resume and no spawn", gotResumes-resumes, gotSpawns-spawns)
	}
	if c := h.claim(); c.Session != session {
		h.t.Fatalf("the claim records session %q after its relaunch, want %q resumed", c.Session, session)
	}
}

func (h *harness) wantFreshSince(resumes, spawns int, old string) {
	h.t.Helper()
	gotResumes, gotSpawns := h.startsSoFar()
	if gotResumes != resumes || gotSpawns != spawns+1 {
		h.t.Fatalf("the runtime was asked for %d resumes and %d spawns since, want one spawn and no resume", gotResumes-resumes, gotSpawns-spawns)
	}
	spawned := h.calls("Spawn")[gotSpawns-1].Spec
	if spawned.ResumeSessionFile != "" || spawned.ResumeSession != "" {
		h.t.Fatalf("the fresh launch resumes %q / %q, want nothing resumed", spawned.ResumeSessionFile, spawned.ResumeSession)
	}
	c := h.claim()
	if c.Session != "" || c.SessionFile != "" || c.Abandoned.Session != old || !strings.Contains(c.Abandoned.Why, "ended before it finished a turn") {
		h.t.Fatalf("the claim records session %q (%s), abandoned %+v; want no session and %q left behind for its ended launches",
			c.Session, c.SessionFile, c.Abandoned, old)
	}
	if stored := h.store.load(h.token); stored.Session != "" || stored.Abandoned.Session != old {
		h.t.Fatalf("the store records session %q, abandoned %q; want the replacement written", stored.Session, stored.Abandoned.Session)
	}
}

func (h *harness) wantEnds(want int) {
	h.t.Helper()
	for where, got := range map[string]SessionRun{"the machine": h.claim().SessionRun, "the store": h.store.load(h.token).SessionRun} {
		if got.Ends != want {
			h.t.Fatalf("%s counts %d ends of the session's launches (%+v), want %d", where, got.Ends, got, want)
		}
	}
}

func TestControllerRestartDropsOnlyTheOldAutomaticStartupTask(t *testing.T) {
	t.Parallel()
	const startup = "Legion controller start: read your open records and the live state, as step 1 of your role's Workflow says. Then end the turn."
	for _, tc := range []struct {
		name   string
		reason string
		want   int
	}{
		{name: "legacy automatic startup"},
		{name: "operator intentionally submits the same text", reason: "operator task", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := controllerClaim()
			c.Pending = &Delivery{ID: "delivery-1", Task: startup, Reason: tc.reason, QueuedAt: epoch}
			h := newHarnessOf(t, c)
			h.reach(StateReady)
			prompts := h.wantPrompts(tc.want)
			if tc.want == 0 {
				if pending := h.store.load(h.token).Pending; pending != nil {
					t.Fatalf("the retired startup task remains in the store: %+v", pending)
				}
			} else if prompts[0].Message != startup {
				t.Fatalf("the operator's task was delivered as %q", prompts[0].Message)
			}
		})
	}
}

func TestAControllerSessionIsReplacedAfterTwoLaunchesEndBeforeAFinishedTurn(t *testing.T) {
	t.Parallel()
	t.Run("a: a resumed session dies before ready twice", func(t *testing.T) {
		h := controllerUp(t)
		h.must(RequestEnd{Claim: h.token})
		h.must(RequestSpawn{Claim: h.token, Exempt: true})
		h.wantState(StateLaunching)
		h.wantEnds(0)

		h.dies()
		h.wantEnds(1)
		resumes, spawns := h.startsSoFar()
		h.wantState(StateLaunching)
		h.dies()

		h.wantFreshSince(resumes, spawns, session)
		h.wantState(StateLaunching)
		h.registerFresh()
		if c := h.claim(); c.Session != replacingSession {
			t.Fatalf("the fresh launch registered as %q, want a session id of its own, %q", c.Session, replacingSession)
		}
	})

	t.Run("b: a pending operator task survives replacement", func(t *testing.T) {
		h := controllerUp(t)
		h.must(RequestDeliver{Claim: h.token, Task: controllerOperatorTask})
		h.dies()
		h.wantEnds(1)
		h.relaunched()
		if p := h.claim().Pending; p == nil || p.Task != controllerOperatorTask {
			t.Fatalf("the relaunched controller holds %+v, want the operator's task still waiting", p)
		}
		resumes, spawns := h.startsSoFar()
		h.dies()

		h.wantFreshSince(resumes, spawns, session)
		base := len(h.prompts())
		h.registerFresh()
		if got := h.wantPrompts(base + 1)[base].Message; got != controllerOperatorTask {
			t.Fatalf("the fresh controller was prompted %q, want the pending operator task alone: %q", got, controllerOperatorTask)
		}
	})

	t.Run("c: ready alone does not reset the count", func(t *testing.T) {
		h := controllerUp(t)
		h.dies()
		h.relaunched()
		h.wantState(StateReady)
		h.wantEnds(1)
		resumes, spawns := h.startsSoFar()
		h.dies()

		h.wantFreshSince(resumes, spawns, session)
	})

	t.Run("d: a finished turn resets the count", func(t *testing.T) {
		h := controllerUp(t)
		h.dies()
		h.relaunched()
		h.must(RequestDeliver{Claim: h.token, Task: controllerOperatorTask})
		h.must(StreamTurnStart{Claim: h.token})
		h.must(StreamTurnEnd{Claim: h.token})
		h.wantEnds(0)
		resumes, spawns := h.startsSoFar()
		h.dies()

		h.wantResumedSince(resumes, spawns, session)
		h.wantEnds(1)
	})

	t.Run("e: the stale-plugin relaunch and the daemon's end of the session are not counted", func(t *testing.T) {
		h := controllerUp(t)
		h.deps.PluginRelaunchable = true
		h.restart()
		h.dies()
		h.wantEnds(1)

		resumes, spawns := h.startsSoFar()
		h.connect()
		if err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: sessionFile,
			CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract - 1}); err == nil {
			t.Fatal("the stale registration was accepted, want it refused and relaunched")
		}
		h.wantResumedSince(resumes, spawns, session)
		h.wantEnds(1)

		h.relaunched()
		h.must(RequestEnd{Claim: h.token})
		h.wantState(StateQueued)
		resumes, spawns = h.startsSoFar()
		h.must(RequestSpawn{Claim: h.token, Exempt: true})

		h.wantResumedSince(resumes, spawns, session)
		h.wantEnds(1)
	})

	t.Run("g: a daemon restart between the two ends keeps the count", func(t *testing.T) {
		h := controllerUp(t)
		h.dies()
		h.relaunched()
		h.wantEnds(1)

		h.restart()
		h.wantEnds(1)
		resumes, spawns := h.startsSoFar()
		h.dies()

		h.wantFreshSince(resumes, spawns, session)
	})

	t.Run("f: a fresh session that never finished a turn is not replaced again", func(t *testing.T) {
		h := controllerUp(t)
		h.dies()
		h.relaunched()
		h.dies()
		h.registerFresh()
		h.must(RequestDeliver{Claim: h.token, Task: controllerOperatorTask})

		// The fresh session's run stays up for an hour, so its death starts the launch failure count over.
		h.clock.setNow(h.clock.Now().Add(61 * time.Minute))
		h.dies()
		resumes, spawns := h.startsSoFar()
		h.dies()

		h.wantResumedSince(resumes, spawns, replacingSession)
		h.wantEnds(2)
		lines := h.records.of(notReplacedText)
		if len(lines) != 1 || lines[0].level != slog.LevelError {
			t.Fatalf("the lines that say the session is not replaced are %+v, want one at Error", lines)
		}
		if got, _ := lines[0].attr("session"); got.String() != replacingSession {
			t.Errorf("the Error line names session %q, want the fresh one, %q", got, replacingSession)
		}
		if got, ok := lines[0].attr("oldSession"); !ok || got.String() != session {
			t.Errorf("the Error line names oldSession %q (present %t), want %q", got, ok, session)
		}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		for !IsGone(h.state()) {
=======
		for h.claim().Locator != nil {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
			h.dies()
		}
		resumes, spawns = h.startsSoFar()
		h.advance(time.Hour)
		h.wantResumedSince(resumes, spawns, replacingSession)
		if lines := h.records.of(notReplacedText); len(lines) != 1 {
			t.Errorf("%d lines say the session is not replaced, want the one", len(lines))
		}
		if lines := h.records.of(sessionReplacedLine); len(lines) != 1 {
			t.Errorf("%d replacement lines, want the one of the first session", len(lines))
		}
	})

	t.Run("f: the controller's first session that never finished a turn is not replaced, and its Error line names no oldSession", func(t *testing.T) {
		h := newHarnessOf(t, controllerClaim())
		h.reach(StateReady)
		if c := h.claim(); c.SessionRun.TurnFinished || c.Abandoned.Session != "" {
			t.Fatalf("the controller's session reads finished %t with abandoned %q, want its first session, which never finished a turn", c.SessionRun.TurnFinished, c.Abandoned.Session)
		}
		h.dies()
		h.relaunched()
		resumes, spawns := h.startsSoFar()
		h.dies()

		h.wantResumedSince(resumes, spawns, session)
		h.wantEnds(2)
		lines := h.records.of(notReplacedText)
		if len(lines) != 1 || lines[0].level != slog.LevelError {
			t.Fatalf("the lines that say the session is not replaced are %+v, want one at Error", lines)
		}
		if got, _ := lines[0].attr("session"); got.String() != session {
			t.Errorf("the Error line names session %q, want the first one, %q", got, session)
		}
		if got, ok := lines[0].attr("oldSession"); !ok || got.String() != "" {
			t.Errorf("the Error line names oldSession %q (present %t), want it empty: %q replaced none", got, ok, session)
		}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
		for !IsGone(h.state()) {
=======
		for h.claim().Locator != nil {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
			h.dies()
		}
		resumes, spawns = h.startsSoFar()
		h.advance(time.Hour)
		h.wantResumedSince(resumes, spawns, session)
		if lines := h.records.of(sessionReplacedLine); len(lines) != 0 {
			t.Errorf("%d replacement lines, want none: the first session is never replaced", len(lines))
		}
	})
}

func TestAReplacedControllerSessionGetsNoPreface(t *testing.T) {
	t.Parallel()
	h := controllerUp(t)
	h.dies()
	h.wantState(StateLaunching)
	h.dies()

	lines := h.records.of(sessionReplacedLine)
	if len(lines) != 1 || lines[0].level != slog.LevelWarn {
		t.Fatalf("the replacement lines are %+v, want one at Warn", lines)
	}
	line := lines[0]
	for key, want := range map[string]string{"claim": string(h.token), "session": session, "requirement": "R1"} {
		if got, ok := line.attr(key); !ok || got.String() != want {
			t.Errorf("the replacement line's %s is %q, want %q", key, got, want)
		}
	}
	reason, _ := line.attr("reason")
	endings, _ := line.attr("endings")
	for _, ended := range []string{"died after the controller was ready", "died before the controller was ready"} {
		if !strings.Contains(endings.String(), ended) || !strings.Contains(reason.String(), ended) {
			t.Errorf("the replacement line names endings %q and reason %q, want each to say the launch %s", endings, reason, ended)
		}
	}

	h.registerFresh()
	ready := h.records.of(freshSessionReadyLine)
	if len(ready) != 1 {
		t.Fatalf("the fresh session's ready lines are %+v, want one", ready)
	}
	for key, want := range map[string]string{"claim": string(h.token), "oldSession": session, "newSession": replacingSession} {
		if got, ok := ready[0].attr(key); !ok || got.String() != want {
			t.Errorf("the ready line's %s is %q, want %q", key, got, want)
		}
	}

	base := len(h.prompts())
	h.must(RequestDeliver{Claim: h.token, Task: controllerOperatorTask})
	if got := h.wantPrompts(base + 1)[base].Message; got != controllerOperatorTask {
		t.Fatalf("the fresh controller was prompted %q, want the operator's task alone: %q", got, controllerOperatorTask)
	}

	// The fresh session's run stays up for an hour, so its death starts the launch failure count over.
	h.clock.setNow(h.clock.Now().Add(61 * time.Minute))
	h.dies()
	h.registerFresh()
	if ready := h.records.of(freshSessionReadyLine); len(ready) != 1 {
		t.Fatalf("the fresh session's ready lines after its relaunch are %d, want the one", len(ready))
	}
}

func TestAReplacementControllerGetsTheInterruptionOfItsOwnTask(t *testing.T) {
	t.Parallel()
	h := controllerUp(t)
	h.dies()
	h.dies()
	h.registerFresh()
	h.advance(time.Second)
	base := len(h.prompts())
	h.must(RequestDeliver{Claim: h.token, Task: controllerOperatorTask})
	original := h.wantPrompts(base + 1)[base]
	if original.Message != controllerOperatorTask {
		t.Fatalf("initial prompt = %q, want only the addressed task", original.Message)
	}
	h.must(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	// The fresh session's run stays up for an hour, so its death starts the launch failure count over.
	h.clock.setNow(h.clock.Now().Add(61 * time.Minute))
	h.dies()
	h.registerFresh()
	resent := h.wantPrompts(base + 2)[base+1]
	stored := h.store.load(h.token)
	if stored.Pending == nil || stored.Pending.ID != original.DeliveryID ||
		stored.Pending.Task != controllerOperatorTask || !stored.Pending.Interrupted ||
		resent.DeliveryID != original.DeliveryID {
		t.Fatalf("durable task = %+v and prompt = %+v, want original interrupted delivery %s", stored.Pending, resent, original.DeliveryID)
	}
	if !strings.Contains(resent.Message, "interrupted") ||
		!strings.HasSuffix(resent.Message, controllerOperatorTask) {
		t.Fatalf("replayed task = %q, want the interruption note and the original addressed task", resent.Message)
	}
}

func TestAToldReplacementAnEarlierReleaseRecordedNamesNoFreshSession(t *testing.T) {
	t.Parallel()
	c := controllerClaim()
	c.Abandoned = AbandonedSession{Session: "ses_forgotten_by_hand", Why: "an operator cleared it with `legion claims forget-session`, so this claim starts fresh",
		At: epoch.Add(-time.Hour), Told: true}
	h := newHarnessOf(t, c)
	h.reach(StateReady)
	if ready := h.records.of(freshSessionReadyLine); len(ready) != 0 {
		t.Fatalf("the ready of a controller whose replacement was told before this release wrote %+v, want no line", ready)
	}
}
