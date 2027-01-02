package supervise

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

func sessionStops(t *testing.T) (*harness, *[]string) {
	t.Helper()
	return sessionStopsOf(t, queuedClaim())
}

func sessionStopsOf(t *testing.T, c Claim) (*harness, *[]string) {
	t.Helper()
	h := newBareHarness(t)
	h.token = c.Token
	stopped := &[]string{}
	h.deps.SessionGone = func(session string) { *stopped = append(*stopped, session) }
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h, stopped
}

func wantStops(t *testing.T, got, want []string) {
	t.Helper()
	switch {
	case slices.Equal(got, want):
	case len(got) == 0:
		t.Fatalf("no clean stop of the session was recorded, want %v", want)
	case len(want) == 0:
		t.Fatalf("the clean stop was recorded %d times (%v), want none", len(got), got)
	default:
		t.Fatalf("the clean stop was recorded %d times (%v), want %v", len(got), got, want)
	}
}

func TestTheSessionStopFollowsTheProbeNotTheClosedStream(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		probe runtime.ObservationKind
		want  []string
	}{
		{"the probe finds the process gone", runtime.Gone, []string{session}},
		{"the probe finds the process alive", runtime.Alive, nil},
		{"the probe cannot tell", runtime.Uncertain, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, stopped := sessionStops(t)
			h.reach(StateReady)
			h.rt.ScriptProbe(fake.ProbeResult{Kind: tc.probe})

			h.must(StreamClosed{Claim: testToken})

			if !slices.Equal(*stopped, tc.want) {
				t.Fatalf("stopped sessions %v, want %v", *stopped, tc.want)
			}
		})
	}
}

func TestALauncherReportedExitStopsTheSession(t *testing.T) {
	t.Parallel()
	h, stopped := sessionStops(t)
	h.reach(StateReady)

	h.observe(runtime.Gone)

	if !slices.Equal(*stopped, []string{session}) {
		t.Fatalf("stopped sessions %v, want the claim's own session once", *stopped)
	}
}

func TestADeathBeforeAnyRegistrationStopsNoSession(t *testing.T) {
	t.Parallel()
	h, stopped := sessionStops(t)
	h.launch()
	h.connect()
	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})

	h.must(StreamClosed{Claim: testToken})

	if len(*stopped) != 0 {
		t.Fatalf("stopped sessions %v, want none for a claim that registered none", *stopped)
	}
}

func TestAClaimThatDoesNotHoldItsSessionSendsNoStopOfIt(t *testing.T) {
	t.Parallel()
	const other = claim.Token("legion-legion-LEGION-209-tester")
	dies := func(refused func(error) bool) func(h *harness) {
		return func(h *harness) {
			h.t.Helper()
			err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
			if !refused(err) {
				h.t.Fatalf("the death's relaunch = %v, want the hold's refusal of the session it resumes", err)
			}
		}
	}
	const unheld = "no clean stop of the Envoy session of a claim that does not hold it"
	const unanswered = "no clean stop of the Envoy session: the store did not answer whether the claim holds it"
	for _, row := range []struct {
		name   string
		before func(h *harness)
		end    func(h *harness)
		want   []string
		line   string
	}{
		{
			name:   "a death of a claim whose session another claim recorded first",
			before: func(h *harness) { h.store.setHold(sessionID(session), other) },
			end: dies(func(err error) bool {
				var refusal claim.Refusal
				return errors.As(err, &refusal) && refusal == claim.SessionHeldRefusal(session)
			}),
			line: unheld,
		},
		{
			name:   "the daemon's suspension of a claim whose session another claim recorded first",
			before: func(h *harness) { h.store.setHold(sessionID(session), other) },
			end: func(h *harness) {
				h.must(RequestEnd{Claim: h.token, Reason: "the boot contains it"})
				h.wantState(StateQueued)
			},
			line: unheld,
		},
		{
			name:   "a death of a claim whose hold the store does not answer",
			before: func(h *harness) { h.store.fail("HoldSessions", errors.New("the store is down")) },
			end:    dies(func(err error) bool { return errors.Is(err, errHoldUnanswered) }),
			line:   unanswered,
		},
		{
			name:   "the daemon's suspension of a claim holding its own session",
			before: func(*harness) {},
			end: func(h *harness) {
				h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"})
				h.wantState(StateQueued)
			},
			want: []string{session},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, stopped := sessionStops(t)
			h.reach(StateReady)
			row.before(h)
			h.restart()
			row.end(h)
			wantStops(t, *stopped, row.want)
			for _, line := range []string{unheld, unanswered} {
				n := len(h.logs.lines(line))
				if want := map[bool]int{true: 1}[line == row.line]; n != want {
					t.Fatalf("the line %q was written %d times, want %d", line, n, want)
				}
			}
			if row.line == unanswered && len(h.logs.lines(unanswered, "level=WARN")) != 1 {
				t.Fatalf("the line %q is not at Warn: %v", unanswered, h.logs.lines(unanswered))
			}
		})
	}
}

type holdAsks struct {
	*memStore
	asks atomic.Int32
}

func (s *holdAsks) HoldSessions(ctx context.Context, project string, token claim.Token, holds []Hold) ([]claim.Token, error) {
	s.asks.Add(1)
	return s.memStore.HoldSessions(ctx, project, token, holds)
}

func restartCountingHolds(h *harness, stopped *[]string) func() int {
	h.t.Helper()
	counted := &holdAsks{memStore: h.store}
	h.deps.Store = counted
	h.restart()
	*stopped = nil
	return func() int { return int(counted.asks.Load()) }
}

const conflictReason = "session name not its own: session " + session

func wantNoHoldAskedNorStop(t *testing.T, h *harness, asks int, stopped []string) {
	t.Helper()
	if asks != 0 {
		t.Errorf("the failure asked the store a hold %d times since the restart, want none: a failure sends no clean stop", asks)
	}
	wantStops(t, stopped, nil)
	if c := h.store.load(h.token); c.State != StateFailed {
		t.Fatalf("the stored claim is %s, want it failed", c.State)
	}
}

func TestBootBudgetASessionConflictAsksNoHoldAndSendsNoStop(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateLaunching, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			h, stopped := sessionStops(t)
			h.reach(state)
			asks := restartCountingHolds(h, stopped)
			h.must(SessionConflict{Claim: h.token, Reason: conflictReason})
			h.wantState(StateFailed)
			wantNoHoldAskedNorStop(t, h, asks(), *stopped)
		})
	}
}

func TestARestartedHoldersStopIsNotCutShortByTheEndOfItsDecision(t *testing.T) {
	t.Parallel()
	h, stopped := sessionStops(t)
	h.reach(StateReady)
	h.restart()
	ended, cancel := context.WithCancel(h.ctx)
	cancel()
	h.m.mu.Lock()
	h.m.sessionGone(ended)
	h.m.mu.Unlock()
	wantStops(t, *stopped, []string{session})
}

func TestAnEndThatEndsAProcessStopsItsSessionOnce(t *testing.T) {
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
		name string
		root bool
		end  func(t *testing.T, h *harness, stopped *[]string)
		want []string
	}{
		{
			name: "the workflow's end of an idle claim",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				loc := h.locator()
				record, toldFirst := h.m.deps.SessionGone, false
				h.m.deps.SessionGone = func(s string) {
					if !slices.ContainsFunc(h.calls("Stop"), func(c fake.Call) bool { return c.Locator == loc }) {
						toldFirst = true
					}
					record(s)
				}
				h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"})
				h.wantState(StateQueued)
				if suspend := h.wantCalls("Stop", 1)[0]; suspend.Locator != loc {
					t.Fatalf("the runtime was asked to stop %+v, want the claim's process %+v", suspend.Locator, loc)
				}
				if toldFirst {
					t.Fatalf("the clean stop was told before the runtime was asked to stop %+v, so its moment would come before the process's last heartbeat", loc)
				}
			},
			want: []string{session},
		},
		{
			name: "the daemon's end of an idle claim",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				h.must(RequestEnd{Claim: h.token, Reason: "the daemon ends it"})
				h.wantState(StateQueued)
			},
			want: []string{session},
		},
		{
			name: "the daemon's end of a ready claim",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateReady)
				h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"})
				h.wantState(StateQueued)
			},
			want: []string{session},
		},
		{
			name: "the daemon's end of a working claim, asked again after its turn",
			end: func(t *testing.T, h *harness, stopped *[]string) {
				h.reach(StateWorking)
				if err := h.handle(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"}); !errors.Is(err, ErrInTurn) {
					t.Fatalf("the end of a claim in a turn = %v, want ErrInTurn", err)
				}
				if len(*stopped) != 0 {
					t.Fatalf("the clean stop was recorded (%v) while the claim is in its turn, want none: the process still runs", *stopped)
				}
				h.must(StreamTurnEnd{Claim: h.token})
				h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"})
				h.wantState(StateQueued)
			},
			want: []string{session},
		},
		{
			name: "an end over a process the read found gone",
			end: func(t *testing.T, h *harness, _ *[]string) {
				overAProcessTheReadFoundGone(t, h)
				h.must(RequestEnd{Claim: h.token, Reason: "a fresh session was asked for"})
				h.wantState(StateQueued)
			},
			want: []string{session},
		},
		{
			name: "an end over a process the read found gone, whose stop the runtime refuses",
			end: func(t *testing.T, h *harness, _ *[]string) {
				overAProcessTheReadFoundGone(t, h)
				h.rt.FailStop(refused)
				h.must(RequestEnd{Claim: h.token, Reason: "a fresh session was asked for"})
				h.wantState(StateQueued)
			},
			want: []string{session},
		},
		{
			name: "an end of a claim already ended",
			end: func(t *testing.T, h *harness, stopped *[]string) {
				h.reach(StateIdle)
				h.must(RequestEnd{Claim: h.token, Reason: "the issue left the workflow"})
				h.wantState(StateQueued)
				if !slices.Equal(*stopped, []string{session}) {
					t.Fatalf("the first end recorded clean stops %v, want %v", *stopped, []string{session})
				}
				*stopped = nil
				h.must(RequestEnd{Claim: h.token, Reason: "the daemon ends it"})
				h.wantState(StateQueued)
			},
		},
		{
			name: "the daemon's end of an idle claim whose stop the runtime refuses",
			end: func(t *testing.T, h *harness, _ *[]string) {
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
		},
		{
			name: "the tree root's own exit",
			root: true,
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				h.exit()
				h.wantState(StateQueued)
			},
			want: []string{session},
		},
		{
			name: "a worker's own exit",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				h.exit()
				h.wantState(StateQueued)
			},
			want: []string{session},
		},
		{
			name: "the operator's stop of a worker",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				h.must(RequestStop{Claim: h.token, By: AskedByOperator})
				h.wantState(StateQueued)
			},
			want: []string{session},
		},
		{
			name: "the close of an issue",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				h.must(RequestIssueClose{Claim: h.token})
				h.wantState(StateQueued)
			},
			want: []string{session},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := queuedClaim()
			if row.root {
				c = rootClaim()
			}
			h, stopped := sessionStopsOf(t, c)
			row.end(t, h, stopped)
			wantStops(t, *stopped, row.want)
		})
	}
}
