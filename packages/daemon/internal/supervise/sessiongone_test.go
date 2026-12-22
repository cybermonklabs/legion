package supervise

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// sessionStops is a harness whose Envoy clean stops are recorded rather than sent, over a claim
// walked to ready: its registration is the session the stop must name.
func sessionStops(t *testing.T) (*harness, *[]string) {
	t.Helper()
	return sessionStopsOf(t, queuedClaim())
}

// sessionStopsOf is sessionStops over the queued claim c; the walks drive c's token.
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

// wantStops is the clean stops a row recorded against the ones it wants, failing with what went
// wrong in words: no stop where one is owed, a stop where none is, or more than one.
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

// A closed stream says nothing about the process that opened it: a daemon restart closes every
// one of them while the agents run on, and stopping those sessions would unseat live roles. So the
// clean stop of a claim's Envoy session follows the probe's verdict, never the close, and it
// carries the session the claim registered.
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

// The other runtime reaches the same judgement without a stream at all: under Kubernetes the
// launcher reports its child's exit (shimwire.LauncherState.LastExit), which the sandbox runtime
// observes as gone, so that claim's session is stopped too.
func TestALauncherReportedExitStopsTheSession(t *testing.T) {
	t.Parallel()
	h, stopped := sessionStops(t)
	h.reach(StateReady)

	h.observe(runtime.Gone)

	if !slices.Equal(*stopped, []string{session}) {
		t.Fatalf("stopped sessions %v, want the claim's own session once", *stopped)
	}
}

// A claim whose agent never registered holds no session, so its death stops nothing: there is no
// registration in the listener to end.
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

// The clean stop deletes the registration the Envoy listener holds for the session id, whichever
// process wrote it last, so a claim that records a session another claim recorded first sends no
// stop when its process ends (sessionGone, plan E's t-e-54): that claim's live process can be the
// last writer, as after a rollback, and the stop would delete its registration. The boot suspends
// such a claim, and a death ends one as well; neither sends a stop, and each says so in the line
// of a claim that does not hold its session. A store that does not answer whose claim the name is
// held for sends none either, and says so in a line of its own at Warn, since that claim may well
// hold its session. Across the same restart, a claim holding its own session is stopped as
// before, once, with neither line (R9).
//
// The controls (the pull request records the runs): sessionGone sending the stop without asking
// the hold, as cybermonklabs/legion#4088 wrote it, records a stop of ses_implementer in the first
// three rows; one line for both answers, as 24f9841a08 wrote it, fails the store row's line.
func TestAClaimThatDoesNotHoldItsSessionSendsNoStopOfIt(t *testing.T) {
	t.Parallel()
	const other = claim.Token("legion-legion-LEGION-209-tester")
	// dies is the probe's verdict of a death, whose relaunch resumes the recorded session and so
	// is refused by the same hold, with refused the error that relaunch must answer.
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
		name string
		// before is what changes in the store between the claim's registration and the restart.
		before func(h *harness)
		end    func(h *harness)
		want   []string
		// line is the log line the row's withheld stop writes, "" for none.
		line string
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

// holdAsks is the harness's store with each HoldSessions call counted: the ask of the hold that a
// clean stop makes on a machine that has admitted none of its claim's names (sessionGone,
// holdRecorded), and a registration's.
type holdAsks struct {
	*memStore
	asks atomic.Int32
}

// HoldSessions is the store's, counted.
func (s *holdAsks) HoldSessions(ctx context.Context, project string, token claim.Token, holds []Hold) ([]claim.Token, error) {
	s.asks.Add(1)
	return s.memStore.HoldSessions(ctx, project, token, holds)
}

// restartCountingHolds is a daemon's boot over the claim as the walk left it (harness.restart),
// with the restarted machine's store counting HoldSessions calls and the clean stops recorded so
// far cleared, so a row counts both from the restart on. The walk registered the claim's session,
// and a registration caches the names the claim holds, so the machine before the restart asks
// the store nothing for a clean stop. The restarted machine has admitted no name, as after a
// boot, so a clean stop it sends asks the store first. It answers the asks made since the
// restart.
func restartCountingHolds(h *harness, stopped *[]string) func() int {
	h.t.Helper()
	counted := &holdAsks{memStore: h.store}
	h.deps.Store = counted
	h.restart()
	*stopped = nil
	return func() int { return int(counted.asks.Load()) }
}

// conflictReason is the reason of the boot's failure of a claim recording a session name it does
// not hold, as these rows send it (internal/daemon's failSessionConflicts).
const conflictReason = "session name not its own: session " + session

// wantNoHoldAskedNorStop is a row whose claim the boot failed for a session name it does not hold
// (SessionConflict), once the failure has run: asks, the HoldSessions calls since the restart, is
// none, no clean stop was sent, and the claim is stored failed.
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

// The boot fails a claim that records a session name it does not hold (internal/daemon's
// failSessionConflicts, SessionConflict), and the failure stops the claim's process with no clean
// stop of its Envoy session (fail), so it asks the store no hold for one: the hold check of that
// stop (sessionGone) asks the store on Machine.write's own bounds, which neither the boot call's
// bound nor a stop of the daemon ends. It holds in every state the failure reaches: a launching
// claim, one whose shim connected, a registered one, a ready one, a working one, whose task the
// failure takes back first, and an idle one. The row over a process a read found gone is in
// deadprocess_test.go.
//
// Each row brings the claim to its starting state and restarts the machine before it sends the
// failure (restartCountingHolds), so a clean stop the row sent would ask the store first, and a
// row that sees no HoldSessions call proves that none was sent.
//
// The control: a failure whose process stop carries the claim's session sends one clean stop and
// asks the store once in every row whose claim has registered its session (registered on); a
// launching claim and one whose shim connected record no session yet, so no stop could name one.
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

// The hold check a clean stop asks first runs on a context the decision's end does not cancel
// (sessionGone): a holder that has not admitted its names since a restart asks the store, and the
// daemon's stop must not cut that ask short, since sessionStop.send was written so the daemon's
// stop does not cut a clean stop short. So a restarted holder whose decision's context has ended
// is still stopped, once.
//
// The control (the pull request records the run): the check on the decision's context, as
// 3bce483568 wrote it, records no stop.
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

// An end of a claim's session that ends its process sends the clean stop of its Envoy session, so
// the listener reads the session gone at once rather than live for the rest of its window, and a
// message to a released role finds it gone and raises the wake that brings it back. The stop is
// sent once for each process end: where the runtime's stop or release has returned (endNow, and a
// stop, a close and an exit, a worker's as the tree root's, through ended), and over a process a
// report found gone, once the end's record is written, whatever the
// runtime answered (endOverADeadProcess). An end that ends no process sends nothing, and neither
// does a stop the runtime refused over a process that may still run: deleting a running agent's
// registration would leave it unreachable until its next heartbeat. An end over a process found
// gone whose record the store refuses sends nothing either
// (TestADaemonDecisionWhoseRecordIsRefusedActsOnNothing).
//
// The negative controls are the stop taken out of endNow, where the first four rows and the end
// before the repeated one record no stop; ended ignoring the argument that says the decision sends
// the clean stop itself (endStops, stopSent), where the end over a process the read found gone
// records two; and the end over a process the read found gone telling ended the clean stop is owed
// (stopOwed) instead of sending its own, where the row whose stop the runtime refuses records none.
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
		// end drives a claim from queued to the end the row is about, asserting what the row
		// says of the claim on the way.
		end  func(t *testing.T, h *harness, stopped *[]string)
		want []string
	}{
		{
			name: "the workflow's end of an idle claim",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				loc := h.locator()
				// The stop is dated when the machine tells it, so the runtime must have been asked
				// to stop the process by then: that is what puts the process's last heartbeat
				// before the moment the listener deletes under.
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
				// The first end's own stop is the row before; this row is the end after it.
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
