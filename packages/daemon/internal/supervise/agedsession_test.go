package supervise

import (
	"fmt"
	"testing"
	"time"
)

func agedSession(now time.Time, age time.Duration) string {
	ms := now.Add(-age).UnixMilli()
	return fmt.Sprintf("%08x-%04x-7abc-8def-0123456789ab", ms>>16, ms&0xffff)
}

func (h *harness) withSessionAge(maxAge time.Duration) {
	h.t.Helper()
	h.deps.ControllerSessionMaxAge = maxAge
	h.m.deps.ControllerSessionMaxAge = maxAge
}

func (h *harness) upOn(id string) {
	h.t.Helper()
	h.launch()
	h.wantState(StateLaunching)
	h.connect()
	h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: id, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
	h.must(RequestReady{Claim: h.token, Generation: h.generation(), Session: id})
	h.wantState(StateReady)
}

func TestTheAgeRuleIsTheControllersAndSaysOnceItCannotReadAnAge(t *testing.T) {
	t.Parallel()
	t.Run("a worker's session 73 hours old is resumed at its relaunch", func(t *testing.T) {
		h := newHarness(t)
		h.withSessionAge(72 * time.Hour)
		old := agedSession(h.clock.Now(), 73*time.Hour)
		h.upOn(old)
		resumes, spawns := h.startsSoFar()
		h.dies()

		h.wantResumedSince(resumes, spawns, old)
		if lines := h.records.of(sessionAgedOutLine); len(lines) != 0 {
			t.Fatalf("the worker's relaunch wrote %d R3 lines, want none", len(lines))
		}
	})

	t.Run("a controller session with no recorded start, whose id carries no time, is resumed and named once", func(t *testing.T) {
		c := controllerClaim()
		c.Session, c.SessionFile, c.SessionRun = session, sessionFile, SessionRun{TurnFinished: true}
		h := newHarnessOf(t, c)
		h.withSessionAge(72 * time.Hour)
		h.advance(73 * time.Hour)
		resumes, spawns := h.startsSoFar()
		h.launch()

		h.wantResumedSince(resumes, spawns, session)
		if lines := h.records.of(sessionUnagedLine); len(lines) != 1 {
			t.Fatalf("the lines for a session the rule reads no age off are %d, want one", len(lines))
		}
		if lines := h.records.of(sessionAgedOutLine); len(lines) != 0 {
			t.Fatalf("the relaunch of a session with no recorded start wrote %d R3 lines, want none", len(lines))
		}
	})
}

func TestAControllerSessionsAgeIsReadFromItsRecordedStart(t *testing.T) {
	t.Parallel()
	t.Run("a session whose id carries no time is replaced once it is older than the limit", func(t *testing.T) {
		h := controllerUp(t)
		h.withSessionAge(72 * time.Hour)
		h.advance(73 * time.Hour)
		resumes, spawns := h.startsSoFar()
		h.dies()

		gotResumes, gotSpawns := h.startsSoFar()
		if gotResumes != resumes || gotSpawns != spawns+1 {
			t.Fatalf("the relaunch asked for %d resumes and %d spawns, want one spawn and no resume", gotResumes-resumes, gotSpawns-spawns)
		}
		if c := h.claim(); c.Session != "" || c.Abandoned.Session != session {
			t.Fatalf("the claim records session %q, abandoned %q; want %q left behind for its age", c.Session, c.Abandoned.Session, session)
		}
		lines := h.records.of(sessionAgedOutLine)
		if len(lines) != 1 {
			t.Fatalf("the relaunch of a session 73 hours old wrote %d R3 lines, want one", len(lines))
		}
		if got, _ := lines[0].attr("session"); got.String() != session {
			t.Errorf("the R3 line names session %q, want %q", got, session)
		}
	})

	t.Run("a process that registers again with the session it already has keeps its recorded start", func(t *testing.T) {
		h := controllerUp(t)
		if got := h.claim().SessionRun.Started; got != epoch {
			t.Fatalf("the registered session's recorded start is %s, want the registration's clock %s", got, epoch)
		}
		h.advance(time.Hour)
		h.dies()
		h.relaunched()
		if got := h.claim().SessionRun.Started; got != epoch {
			t.Fatalf("the start recorded for %s after it registered again is %s, want the first registration's %s", session, got, epoch)
		}
		if got := h.store.load(h.token).SessionRun.Started; got != epoch {
			t.Fatalf("the store holds the start %s after the second registration, want %s", got, epoch)
		}
	})
}
