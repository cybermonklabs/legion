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

	t.Run("a controller session id that is no UUIDv7 is named once across two relaunches", func(t *testing.T) {
		h := controllerUp(t)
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
