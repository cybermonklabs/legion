package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (h *harness) observeFrozenPodEnd() {
	h.t.Helper()
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(),
		Displaced: true, PodEnd: runtime.FrozenPodEnd, Detail: "the daemon replaced the pod because its launcher no longer answered"}})
}

func TestAStartThatWaitsForTheEndOfAFrozenPodIsNotCharged(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	holds := &runtime.FrozenPodHolds{Namespace: "legion", Sandbox: "legion-legion-208", PodUID: "pod-1", Node: "node-1", Mark: "legion.dev/frozen-pod"}
	h.rt.OnResume = func(context.Context) error { return fmt.Errorf("launch %s: %w", h.token, holds) }

	h.observeFrozenPodEnd()
	for tried := 1; tried <= testLimits().LaunchFailures+2; tried++ {
		h.wantCalls("Resume", tried)
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		h.advance(testProbe)
	}

	h.rt.OnResume = nil
	h.advance(testProbe)
	h.wantBudgets(Budgets{})
	if c := h.claim(); c.Locator == nil || c.Session != session || c.SessionFile != sessionFile {
		t.Fatalf("claim %+v once the end of the old pod is proved, want it running its own session again", c)
	}
}

func TestARelaunchRecordsThatItsPodWasFrozen(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	replaced, at := h.generation(), h.clock.Now()

	h.observeFrozenPodEnd()

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})
	h.wantCalls("Resume", 1)
	h.wantEnded(EndedWork{At: at, Cause: endFrozen, Displaced: true, Generation: replaced, Turn: true, TaskTurn: true})
	h.wantEndedLine(endFrozen)
	if c := h.claim(); !strings.Contains(c.LastDeathCause, "its launcher no longer answered") || !c.LastDeathAt.Equal(at) {
		t.Errorf("the claim's record says %q at %s, want why the pod was replaced", c.LastDeathCause, c.LastDeathAt)
	}
}

func TestAStopOfTheDaemonHoldsAClaimOnlyWhenItSaysWhy(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{"", "its pod froze twice"} {
		t.Run(fmt.Sprintf("hold=%q", hold), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			ended := h.generation()

			h.must(RequestStop{Claim: h.token, By: AskedByDaemon, Hold: hold})

			h.wantState(StateQueued)
			wantEndCause(t, h, EndCause{Kind: EndRequested, Request: "stop", By: "daemon", Reason: hold, Generation: ended, At: h.claim().EndCause.At})
			if got := h.claim().StopHolds(); got != (hold != "") {
				t.Fatalf("after a stop of the daemon with the reason %q the stop holds the claim: %t", hold, got)
			}
			if got := h.claim().LastDeathCause; got != hold {
				t.Fatalf("the claim's record says %q, want %q", got, hold)
			}
			if hold == "" {
				return
			}
			later := h.claim().LastStartRow + 1000
			start := func(row int64) error {
				if err := h.m.StartedBy(h.ctx, row, nil); err != nil {
					t.Fatal(err)
				}
				return h.handle(RequestRetry{Claim: h.token, Row: row})
			}
			if err := start(later); !errors.Is(err, ErrStopHolds) {
				t.Fatalf("a start the workflow wrote after the stop answered %v, want ErrStopHolds", err)
			}
			if err := h.m.LiftStopBefore(h.ctx, later+1); !errors.Is(err, ErrStopHolds) {
				t.Fatalf("a task given after the stop answered %v, want ErrStopHolds", err)
			}
			for _, by := range []Asker{AskedByController, AskedByDaemon} {
				if err := h.m.LiftHold(h.ctx, by); !errors.As(err, new(*RefusedError)) {
					t.Fatalf("the hold answered the %s with %v, want it refused", by, err)
				}
			}
			h.must(RequestStop{Claim: h.token, By: AskedByController})
			h.wantState(StateQueued)
			if !h.claim().HeldForAPerson() {
				t.Fatal("a stop of the controller took the hold off")
			}
			if err := h.m.LiftHold(h.ctx, AskedByOperator); err != nil {
				t.Fatal(err)
			}
			if c := h.claim(); c.HeldForAPerson() || !c.StopHolds() {
				t.Fatalf("a person's request left the stop at row %d, want an ordinary stop", c.StoppedStartRow)
			}
			if err := start(later + 2); err != nil {
				t.Fatalf("the start a person asked for: %v", err)
			}
			h.wantState(StateLaunching)
			if h.claim().StopHolds() {
				t.Fatal("the start a person asked for left the stop in place")
			}
		})
	}
}
