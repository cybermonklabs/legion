package supervise

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

type holdAsks struct {
	*memStore
	asks atomic.Int32
}

func (s *holdAsks) HoldSessions(ctx context.Context, project string, token claim.Token, holds []Hold) ([]claim.Token, error) {
	s.asks.Add(1)
	return s.memStore.HoldSessions(ctx, project, token, holds)
}

func restartCountingHolds(h *harness) func() int {
	h.t.Helper()
	counted := &holdAsks{memStore: h.store}
	h.deps.Store = counted
	h.restart()
	return func() int { return int(counted.asks.Load()) }
}

const conflictReason = "session name not its own: session " + session

func wantFailedWithoutAskingAHold(t *testing.T, h *harness, asks int) {
	t.Helper()
	if asks != 0 {
		t.Errorf("the failure asked the store a hold %d times since the restart, want none", asks)
	}
	if c := h.store.load(h.token); c.State != StateFailed {
		t.Fatalf("the stored claim is %s, want it failed", c.State)
	}
}

func TestBootBudgetASessionConflictAsksNoHold(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateLaunching, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h := newHarness(t)
			h.reach(state)
			asks := restartCountingHolds(h)
			h.must(SessionConflict{Claim: h.token, Reason: conflictReason})
			h.wantState(StateFailed)
			wantFailedWithoutAskingAHold(t, h, asks())
		})
	}
}

func TestAnEndEndsTheClaimsProcessOnce(t *testing.T) {
	t.Parallel()
	refused := errors.New("the pod would not stop")
	overAProcessTheReadFoundGone := func(t *testing.T, h *harness) {
		t.Helper()
		h.reach(StateWorking)
		h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
			t.Fatalf("the read of the claim's process answered %q, want %q", got, ProcessGone)
		}
	}
	for _, row := range []struct {
		name            string
		root            bool
		end             func(t *testing.T, h *harness)
		stops, releases int
	}{
		{
			name: "the workflow's end of an idle claim",
			end: func(t *testing.T, h *harness) {
				h.reach(StateIdle)
				loc := h.locator()
				h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"})
				h.wantState(StateQueued)
				if suspend := h.wantCalls("Stop", 1)[0]; suspend.Locator != loc {
					t.Fatalf("the runtime was asked to stop %+v, want the claim's process %+v", suspend.Locator, loc)
				}
			},
			stops: 1,
		},
		{
			name: "the daemon's end of an idle claim",
			end: func(t *testing.T, h *harness) {
				h.reach(StateIdle)
				h.must(RequestEnd{Claim: h.token, Reason: "the daemon ends it"})
				h.wantState(StateQueued)
			},
			stops: 1,
		},
		{
			name: "the daemon's end of a ready claim",
			end: func(t *testing.T, h *harness) {
				h.reach(StateReady)
				h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"})
				h.wantState(StateQueued)
			},
			stops: 1,
		},
		{
			name: "the daemon's end of a working claim, asked again after its turn",
			end: func(t *testing.T, h *harness) {
				h.reach(StateWorking)
				if err := h.handle(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"}); !errors.Is(err, ErrInTurn) {
					t.Fatalf("the end of a claim in a turn = %v, want ErrInTurn", err)
				}
				h.wantCalls("Stop", 0)
				h.must(StreamTurnEnd{Claim: h.token})
				h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"})
				h.wantState(StateQueued)
			},
			stops: 1,
		},
		{
			name: "an end over a process the read found gone",
			end: func(t *testing.T, h *harness) {
				overAProcessTheReadFoundGone(t, h)
				h.must(RequestEnd{Claim: h.token, Reason: "a fresh session was asked for"})
				h.wantState(StateQueued)
			},
			stops: 1,
		},
		{
			name: "an end over a process the read found gone, whose stop the runtime refuses",
			end: func(t *testing.T, h *harness) {
				overAProcessTheReadFoundGone(t, h)
				h.rt.FailStop(refused)
				h.must(RequestEnd{Claim: h.token, Reason: "a fresh session was asked for"})
				h.wantState(StateQueued)
			},
			stops: 1,
		},
		{
			name: "an end of a claim already ended",
			end: func(t *testing.T, h *harness) {
				h.reach(StateIdle)
				h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"})
				h.wantState(StateQueued)
				h.wantCalls("Stop", 1)
				h.must(RequestEnd{Claim: h.token, Reason: "the daemon ends it"})
				h.wantState(StateQueued)
			},
			stops: 1,
		},
		{
			name: "the daemon's end of an idle claim whose stop the runtime refuses",
			end: func(t *testing.T, h *harness) {
				h.reach(StateIdle)
				loc := h.locator()
				h.rt.FailStop(refused)
				if err := h.handle(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"}); !errors.Is(err, refused) {
					t.Fatalf("the end whose stop the runtime refused = %v, want that refusal", err)
				}
				h.wantState(StateIdle)
				if c := h.claim(); c.Locator == nil || *c.Locator != loc {
					t.Fatalf("the claim records %+v, want the process the runtime would not stop, %+v", c.Locator, loc)
				}
			},
			stops: 1,
		},
		{
			name: "the tree root's own exit",
			root: true,
			end: func(t *testing.T, h *harness) {
				h.reach(StateIdle)
				h.exit()
				h.wantState(StateQueued)
			},
			releases: 1,
		},
		{
			name: "a worker's own exit",
			end: func(t *testing.T, h *harness) {
				h.reach(StateIdle)
				h.exit()
				h.wantState(StateQueued)
			},
			releases: 1,
		},
		{
			name: "the operator's stop of a worker",
			end: func(t *testing.T, h *harness) {
				h.reach(StateIdle)
				h.must(RequestStop{Claim: h.token, By: AskedByOperator})
				h.wantState(StateQueued)
			},
			releases: 1,
		},
		{
			name: "the close of an issue",
			end: func(t *testing.T, h *harness) {
				h.reach(StateIdle)
				h.must(RequestIssueClose{Claim: h.token})
				h.wantState(StateQueued)
			},
			releases: 1,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := queuedClaim()
			if row.root {
				c = rootClaim()
			}
			h := newHarnessOf(t, c)
			row.end(t, h)
			h.wantCalls("Stop", row.stops)
			h.wantCalls("Release", row.releases)
		})
	}
}
