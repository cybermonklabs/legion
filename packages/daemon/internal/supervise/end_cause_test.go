package supervise

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

// wantEndCause checks the cause of the claim's last end both on the machine's claim and on the claim the
// store last saved.
func wantEndCause(t *testing.T, h *harness, want EndCause) {
	t.Helper()
	for _, read := range []struct {
		where string
		c     Claim
	}{{"the machine's claim", h.claim()}, {"the stored claim", h.store.load(h.token)}} {
		got := read.c.EndCause
		if got.Kind != want.Kind || got.Request != want.Request || got.By != want.By ||
			!strings.Contains(got.Reason, want.Reason) || got.Generation != want.Generation || got.At.IsZero() {
			t.Errorf("%s records the end cause %+v, want kind %q, request %q, by %q, a reason holding %q, generation %d and a time",
				read.where, got, want.Kind, want.Request, want.By, want.Reason, want.Generation)
		}
	}
}

func wantNoWorkCut(t *testing.T, h *harness) {
	t.Helper()
	if ended := h.claim().EndedWork; ended.Cause != "" {
		t.Fatalf("the end cut work off (%+v); this case needs an end that cut none", ended)
	}
}

func TestARequestedEndThatCutsNoWorkRecordsItsRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		paused bool
		end    Event
		want   EndCause
	}{
		{"the daemon's end", false, RequestEnd{Claim: testToken, Reason: "its issue moved to backlog"},
			EndCause{Kind: EndRequested, Request: "end", By: "daemon", Reason: "its issue moved to backlog"}},
		{"a pause's end", true, RequestEnd{Claim: testToken, Reason: "the project is paused", Pause: 7},
			EndCause{Kind: EndRequested, Request: "pause", By: "daemon", Reason: "the project is paused"}},
		{"an operator's stop", false, RequestStop{Claim: testToken, By: AskedByOperator},
			EndCause{Kind: EndRequested, Request: "stop", By: "operator"}},
		{"the controller's stop", false, RequestStop{Claim: testToken, By: AskedByController},
			EndCause{Kind: EndRequested, Request: "stop", By: "controller"}},
		{"an issue close", false, RequestIssueClose{Claim: testToken},
			EndCause{Kind: EndRequested, Request: "close", By: "daemon"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			var paused atomic.Bool
			h.deps.Paused = func() (int64, bool) { return 7, paused.Load() }
			c := queuedClaim()
			h.token = c.Token
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			h.reach(StateReady)
			paused.Store(tc.paused)
			tc.want.Generation = h.generation()

			h.must(tc.end)

			h.wantState(StateQueued)
			wantNoWorkCut(t, h)
			wantEndCause(t, h, tc.want)
		})
	}
}

func TestAVoluntaryExitThatCutsNoWorkRecordsTheExit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	generation := h.generation()

	h.must(RequestExit{Claim: testToken, Generation: generation, Session: session, Reason: "phase complete"})

	h.wantState(StateQueued)
	wantNoWorkCut(t, h)
	wantEndCause(t, h, EndCause{Kind: EndVoluntaryExit, Reason: "phase complete", Generation: generation})
}

func TestAProcessLostAfterReadyRecordsAProcessLoss(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	generation := h.generation()

	h.observe(runtime.Gone)

	wantEndCause(t, h, EndCause{Kind: EndProcessLoss, Generation: generation})
	if reason := h.claim().EndCause.Reason; reason == "" || reason != h.claim().LastDeathCause {
		t.Errorf("the loss records the reason %q, want the death the claim records, %q", reason, h.claim().LastDeathCause)
	}
}

func TestAStartThatFailsRecordsAFailedStart(t *testing.T) {
	t.Parallel()
	t.Run("a launch the runtime refuses", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.rt.ScriptSpawn(fake.SpawnResult{Err: errBoom})

		h.must(RequestSpawn{Claim: testToken})

		h.wantState(StateLaunching)
		wantEndCause(t, h, EndCause{Kind: EndFailedStart, Reason: errBoom.Error(), Generation: 1})
	})
	t.Run("a process that dies before its agent is ready", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.reach(StateRegistered)
		generation := h.generation()

		h.observe(runtime.Gone)

		wantEndCause(t, h, EndCause{Kind: EndFailedStart, Generation: generation})
	})
}

func TestTheEndCauseSurvivesARestart(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.must(RequestEnd{Claim: testToken, Reason: "its issue left the workflow"})
	before := h.claim().EndCause

	h.restart()

	if got := h.claim().EndCause; got != before || got.Kind != EndRequested {
		t.Fatalf("after the restart the claim records the end cause %+v, want the requested end %+v it stored", got, before)
	}
}

func TestALaterEndReplacesTheEarlierCause(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.exit()
	wantEndCause(t, h, EndCause{Kind: EndVoluntaryExit, Reason: "done", Generation: 1})

	h.must(RequestSpawn{Claim: testToken, Exempt: true})
	h.relaunched()
	h.must(RequestStop{Claim: testToken, By: AskedByOperator})

	wantEndCause(t, h, EndCause{Kind: EndRequested, Request: "stop", By: "operator", Generation: h.generation()})
	if h.generation() == 1 {
		t.Fatal("the relaunch kept generation 1; this case needs the stop to end a later process")
	}
}
