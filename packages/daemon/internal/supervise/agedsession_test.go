package supervise

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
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
	h.upAgainOn(id)
}

func (h *harness) upAgainOn(id string) {
	h.t.Helper()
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

	t.Run("a controller session id that is no UUIDv7, recorded before its start was, is named once across two relaunches", func(t *testing.T) {
		h := controllerUp(t)
		h.m.claim.SessionRun.Began = time.Time{}
		h.withSessionAge(72 * time.Hour)
		resumes, spawns := h.startsSoFar()
		h.dies()
		h.wantResumedSince(resumes, spawns, session)
		h.relaunched()
		h.must(StreamTurnStart{Claim: h.token})
		h.must(StreamTurnEnd{Claim: h.token})
		resumes, spawns = h.startsSoFar()
		h.dies()
		h.wantResumedSince(resumes, spawns, session)
		h.relaunched()

		if lines := h.records.of(sessionUnagedLine); len(lines) != 1 {
			t.Fatalf("the lines for an id the rule reads no age off are %d over two relaunches, want one", len(lines))
		}
	})
}

// TestTheAgeOfASessionWhoseIDTellsNoTimeCountsFromItsFirstRegistration: Claude Code gives a session a random ID.
func TestTheAgeOfASessionWhoseIDTellsNoTimeCountsFromItsFirstRegistration(t *testing.T) {
	t.Parallel()
	const maxAge = 72 * time.Hour
	for _, tc := range []struct {
		name  string
		age   time.Duration
		fresh bool
	}{
		{"a second before the limit", maxAge - time.Second, false},
		{"at the limit", maxAge, false},
		{"a second after the limit", maxAge + time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, controllerClaim())
			h.withSessionAge(maxAge)
			id := uuid.NewString()
			h.upOn(id)
			began := h.clock.Now()

			for range 2 {
				h.clock.setNow(h.clock.Now().Add(time.Hour))
				h.must(StreamClosed{Claim: h.token})
				h.connect()
				h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: id, SessionFile: sessionFile,
					CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})
				if kept := h.claim().SessionRun.Began; !kept.Equal(began) {
					t.Fatalf("after a new connection of the same process the session began at %s, want %s", kept, began)
				}
				h.dies()
				h.upAgainOn(id)
				h.restart()
				h.withSessionAge(maxAge)
				if kept := h.claim().SessionRun.Began; !kept.Equal(began) {
					t.Fatalf("after another start of the session and a restart of the daemon it began at %s, want %s", kept, began)
				}
			}

			h.clock.setNow(began.Add(tc.age))
			resumes, spawns := h.startsSoFar()
			h.dies()
			if !tc.fresh {
				h.wantResumedSince(resumes, spawns, id)
				return
			}
			if gotResumes, gotSpawns := h.startsSoFar(); gotResumes != resumes || gotSpawns != spawns+1 {
				t.Fatalf("the relaunch made %d resumes and %d spawns, want one spawn", gotResumes-resumes, gotSpawns-spawns)
			}
			if c := h.claim(); c.Session != "" || c.Abandoned.Session != id || !c.SessionRun.Began.IsZero() {
				t.Fatalf("the claim records session %q that began at %s and left %q behind, want none and %q", c.Session, c.SessionRun.Began, c.Abandoned.Session, id)
			}
		})
	}
}

func TestOnlyAControllersSessionWithoutATimeInItsIDKeepsItsStart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.upOn(uuid.NewString())
	if began := h.claim().SessionRun.Began; !began.IsZero() {
		t.Errorf("a worker's session began at %s, want no time kept", began)
	}

	h = newHarnessOf(t, controllerClaim())
	h.upOn(uuid.NewString())
	if h.claim().SessionRun.Began.IsZero() {
		t.Fatal("the controller's session with a random ID keeps no start")
	}
	h.withSessionAge(time.Hour)
	h.clock.setNow(h.clock.Now().Add(2 * time.Hour))
	h.dies()
	h.upAgainOn(agedSession(h.clock.Now(), time.Minute))
	if began := h.claim().SessionRun.Began; !began.IsZero() {
		t.Errorf("the controller's next session tells its own start, and the claim still keeps %s", began)
	}
}
