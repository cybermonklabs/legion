package supervise

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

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
	if err := h.store.PutClaim(h.ctx, c); err != nil {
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
				h.must(RequestSuspend{Claim: h.token, Reason: "the boot contains it", By: SuspendedByDaemon})
				h.wantState(StateSuspended)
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
				h.must(RequestSuspend{Claim: h.token, Reason: "the issue left the workflow", By: SuspendedByDaemon})
				h.wantState(StateSuspended)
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

// notHeldReason is the reason of the boot's suspension as these rows send it. Its NUL is U+FFFD under
// the store's rule, so Handle's storetext.Strings copies the request before any row reads it,
// and the unexported RequestSuspend.sessionNotHeld must come through that copy as it was sent.
const notHeldReason = "session name not its own: session " + session + "\x00"

// wantNoHoldAskedNorStop is a row whose suspension SuspendSessionNotHeld built, once it has run:
// asks, the HoldSessions calls since the restart that the row does not count apart, is none, no
// clean stop was sent, and the claim is stored suspended by the operator.
func wantNoHoldAskedNorStop(t *testing.T, h *harness, asks int, stopped []string) {
	t.Helper()
	if asks != 0 {
		t.Errorf("the suspension asked the store a hold %d times since the restart, want none: its sender read that the claim holds no name it records", asks)
	}
	wantStops(t, stopped, nil)
	if c := h.store.load(h.token); c.State != StateSuspended || c.SuspendedBy != SuspendedByOperator {
		t.Fatalf("the stored claim is %s by %q, want it suspended by the operator", c.State, c.SuspendedBy)
	}
}

// wantHoldAskedAndStop is a row whose suspension no sender built with SuspendSessionNotHeld, once
// it has run: the store was asked the hold once since the restart, and the claim's session was
// stopped once, as every clean stop is.
func wantHoldAskedAndStop(t *testing.T, asks int, stopped []string) {
	t.Helper()
	if asks != 1 {
		t.Errorf("the suspension asked the store a hold %d times since the restart, want once: a restarted machine has admitted none of the claim's names", asks)
	}
	wantStops(t, stopped, []string{session})
}

// The boot suspends a claim that records a session
// name it does not hold (internal/daemon's suspendSessionConflicts) with a request that says so
// (SuspendSessionNotHeld, RequestSuspend.sessionNotHeld), and a suspension with it asks the store
// no hold and sends no clean stop, on every path a suspension stops a process by: where it
// arrives (suspendNow), held for a turn and run at its end or at its deadline (holdSuspension,
// suspendHeld), ended by a replacement while held (endHeld, letProcessGoFor), held for a launch
// until its ready (holdSuspendUntilReady), and as the request that takes a held daemon suspension
// over (holdSuspension's takeover). The row over a process a read found gone is in
// deadprocess_test.go, and the pause's rows, which send no such request, in pause_test.go.
//
// Each row brings the claim to its starting state and restarts the machine before it sends any
// suspension (restartCountingHolds), so a clean stop the row sends asks the store first, and a
// row that sees no HoldSessions call proves the request's word. The launch's registration on the
// restarted machine asks the store once for itself, which its row counts apart.
//
// The control: the field set but read nowhere has each row ask the store once and send one clean
// stop, and the launch's row, whose registration asked first, send the stop.
func TestBootBudgetASuspensionSentWithSessionNotHeldAsksNoHoldAndSendsNoStop(t *testing.T) {
	t.Parallel()
	held := func(t *testing.T, h *harness, request RequestSuspend) {
		t.Helper()
		if err := h.handle(request); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the suspension by %q = %v, want it held", request.By, err)
		}
	}
	notHeld := func(h *harness) RequestSuspend { return SuspendSessionNotHeld(h.token, notHeldReason) }
	for _, row := range []struct {
		name string
		// start brings the claim to the state the row restarts it in.
		start func(t *testing.T, h *harness)
		// suspend sends the row's suspension to the restarted machine and runs it to its end. It
		// answers how many of the HoldSessions calls since the restart (asks) the row counts apart.
		suspend func(t *testing.T, h *harness, asks func() int) int
	}{
		{
			name:  "an idle claim, suspended where the request arrives",
			start: func(t *testing.T, h *harness) { h.reach(StateIdle) },
			suspend: func(t *testing.T, h *harness, _ func() int) int {
				h.must(notHeld(h))
				return 0
			},
		},
		{
			name:  "a working claim, its suspension held and run at its turn's end",
			start: func(t *testing.T, h *harness) { h.reach(StateWorking) },
			suspend: func(t *testing.T, h *harness, _ func() int) int {
				held(t, h, notHeld(h))
				h.must(StreamTurnEnd{Claim: h.token})
				return 0
			},
		},
		{
			name:  "a working claim, its suspension held and run at its deadline",
			start: func(t *testing.T, h *harness) { h.reach(StateWorking) },
			suspend: func(t *testing.T, h *harness, _ func() int) int {
				held(t, h, notHeld(h))
				h.advance(testStop)
				return 0
			},
		},
		{
			name:  "a working claim, its held suspension ended by the stall backstop's replacement",
			start: func(t *testing.T, h *harness) { h.workingOnATask("implement the plan") },
			suspend: func(t *testing.T, h *harness, _ func() int) int {
				held(t, h, notHeld(h))
				last := h.clock.Now().Add(-backstopBound - time.Minute)
				stalled := StepRecord{At: last, TurnStartedAt: last, Tool: "bash", CallID: "toolu_turn1_0", StartedAt: last}
				h.m.steppedAt, h.m.claim.Step = last, stalled
				h.must(h.backstopOf(last, stalled))
				return 0
			},
		},
		{
			name: "a launching claim, its suspension held until its ready",
			start: func(t *testing.T, h *harness) {
				h.reach(StateSuspended)
				h.must(RequestResume{Claim: h.token, By: SuspendedByOperator})
				h.wantState(StateLaunching)
				if c := h.claim(); c.Session != session || c.Locator == nil {
					t.Fatalf("the resumed claim records session %q and process %+v, want its session and the process the resume started", c.Session, c.Locator)
				}
			},
			suspend: func(t *testing.T, h *harness, asks func() int) int {
				held(t, h, notHeld(h))
				h.connect()
				h.register()
				registered := asks()
				if registered != 1 {
					t.Fatalf("the registration on the restarted machine asked the store a hold %d times, want once", registered)
				}
				h.ready()
				return registered
			},
		},
		{
			name:  "a working claim's held daemon suspension, taken over by the boot's",
			start: func(t *testing.T, h *harness) { h.reach(StateWorking) },
			suspend: func(t *testing.T, h *harness, _ func() int) int {
				held(t, h, RequestSuspend{Claim: h.token, Reason: "the tree left the workflow", By: SuspendedByDaemon})
				held(t, h, notHeld(h))
				if by := h.claim().SuspensionHeldBy; by != SuspendedByOperator {
					t.Fatalf("the held suspension is %q's, want the boot's operator suspension to have taken it over", by)
				}
				h.must(StreamTurnEnd{Claim: h.token})
				return 0
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, stopped := sessionStops(t)
			row.start(t, h)
			asks := restartCountingHolds(h, stopped)
			apart := row.suspend(t, h, asks)
			h.wantState(StateSuspended)
			wantNoHoldAskedNorStop(t, h, asks()-apart, *stopped)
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

// A suspension that ends the claim's process sends the clean stop of its Envoy session, so the
// listener reads the session gone at once rather than live for the rest of its window, and a
// message to a released role finds it gone and raises the wake that brings it back. The stop is
// sent once for each process end: where the runtime's stop has returned (suspendNow,
// letProcessGoFor, the root's exit), and over a process a report found gone, once the suspension's
// record is written, whatever the runtime answered (suspendOverADeadProcess). A death under a held
// suspension is one end, stopped once by the death and not again by the suspension it ends (died,
// endHeld). A suspension that ends no process sends nothing, and neither does a stop the runtime
// refused over a process that may still run: deleting a running agent's registration would leave
// it unreachable until its next heartbeat. A suspension over a process found gone whose record the
// store refuses sends nothing either (TestADaemonDecisionWhoseRecordIsRefusedActsOnNothing).
//
// The negative controls are the stop taken out of suspendNow, where the first five rows and the
// release before the repeated suspension record no stop; letProcessGoFor ignoring the argument
// that says the decision sends the clean stop itself (stops, stopSent), where the suspension over
// a process the read found gone and the death under a held release each record two; and the
// suspension over a process the read found gone telling letProcessGoFor the clean stop is owed
// (stopOwed) instead of sending its own, where the row whose stop the runtime refuses records none.
func TestASuspensionThatEndsAProcessStopsItsSessionOnce(t *testing.T) {
	t.Parallel()
	refused := errors.New("the pod would not stop")
	held := func(t *testing.T, h *harness, by SuspendSource) {
		t.Helper()
		if err := h.handle(RequestSuspend{Claim: h.token, Reason: "the test suspends it", By: by}); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the suspension of a claim in a turn = %v, want it held for the turn", err)
		}
	}
	overAProcessTheReadFoundGone := func(t *testing.T, h *harness) {
		t.Helper()
		h.reach(StateWorking)
		h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		if got := h.m.ReadProcess(h.ctx); got != ProcessGone {
			t.Fatalf("the read of the claim's process answered %q, want %q", got, ProcessGone)
		}
	}
	stalledUnderAHold := func(t *testing.T, h *harness) StallBackstop {
		t.Helper()
		h.workingOnATask("implement the plan")
		held(t, h, SuspendedByOperator)
		last := h.clock.Now().Add(-backstopBound - time.Minute)
		stalled := StepRecord{At: last, TurnStartedAt: last, Tool: "bash", CallID: "toolu_turn1_0", StartedAt: last}
		h.m.steppedAt, h.m.claim.Step = last, stalled
		return h.backstopOf(last, stalled)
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
			name: "an idle release of an idle claim",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				loc := h.locator()
				// The stop is dated when the machine tells it, so the runtime must have been asked
				// to stop the process by then: that is what puts the process's last heartbeat
				// before the moment the listener deletes under.
				record, toldFirst := h.m.deps.SessionGone, false
				h.m.deps.SessionGone = func(s string) {
					if !slices.ContainsFunc(h.calls("Suspend"), func(c fake.Call) bool { return c.Locator == loc }) {
						toldFirst = true
					}
					record(s)
				}
				h.must(RequestSuspend{Claim: h.token, Reason: "the idle pod was released", By: SuspendedByReleased})
				h.wantState(StateSuspended)
				if by := h.claim().SuspendedBy; by != SuspendedByReleased {
					t.Fatalf("the claim is suspended by %q, want %q", by, SuspendedByReleased)
				}
				if suspend := h.wantCalls("Suspend", 1)[0]; suspend.Locator != loc {
					t.Fatalf("the runtime was asked to stop %+v, want the claim's process %+v", suspend.Locator, loc)
				}
				if toldFirst {
					t.Fatalf("the clean stop was told before the runtime was asked to stop %+v, so its moment would come before the process's last heartbeat", loc)
				}
			},
			want: []string{session},
		},
		{
			name: "an operator's suspension of an idle claim",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				h.must(RequestSuspend{Claim: h.token, Reason: "the operator suspends it", By: SuspendedByOperator})
				h.wantState(StateSuspended)
			},
			want: []string{session},
		},
		{
			name: "a daemon's suspension of a ready claim",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateReady)
				h.must(RequestSuspend{Claim: h.token, Reason: "the issue left the workflow", By: SuspendedByDaemon})
				h.wantState(StateSuspended)
			},
			want: []string{session},
		},
		{
			name: "an idle release of a working claim, at its turn's end",
			end: func(t *testing.T, h *harness, stopped *[]string) {
				h.reach(StateWorking)
				held(t, h, SuspendedByReleased)
				if len(*stopped) != 0 {
					t.Fatalf("the clean stop was recorded (%v) while the suspension waits for the turn, want none yet: the process still runs", *stopped)
				}
				h.must(StreamTurnEnd{Claim: h.token})
				h.wantState(StateSuspended)
			},
			want: []string{session},
		},
		{
			name: "an operator's suspension of a working claim, at its deadline",
			end: func(t *testing.T, h *harness, stopped *[]string) {
				h.reach(StateWorking)
				held(t, h, SuspendedByOperator)
				if len(*stopped) != 0 {
					t.Fatalf("the clean stop was recorded (%v) while the suspension waits for the turn, want none yet: the process still runs", *stopped)
				}
				h.advance(testStop)
				h.wantState(StateSuspended)
			},
			want: []string{session},
		},
		{
			name: "a suspension over a process the read found gone",
			end: func(t *testing.T, h *harness, _ *[]string) {
				overAProcessTheReadFoundGone(t, h)
				h.must(RequestSuspend{Claim: h.token, Reason: "a fresh session was asked for", By: SuspendedByOperator, NeverHold: true})
				h.wantState(StateSuspended)
			},
			want: []string{session},
		},
		{
			name: "a suspension over a process the read found gone, whose stop the runtime refuses",
			end: func(t *testing.T, h *harness, _ *[]string) {
				overAProcessTheReadFoundGone(t, h)
				h.rt.FailSuspend(refused)
				h.must(RequestSuspend{Claim: h.token, Reason: "a fresh session was asked for", By: SuspendedByOperator, NeverHold: true})
				h.wantState(StateSuspended)
			},
			want: []string{session},
		},
		{
			name: "a death while an idle release is held",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateWorking)
				held(t, h, SuspendedByReleased)
				h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				h.must(StreamClosed{Claim: h.token})
				h.wantState(StateSuspended)
			},
			want: []string{session},
		},
		{
			name: "a suspension of a claim already suspended",
			end: func(t *testing.T, h *harness, stopped *[]string) {
				h.reach(StateIdle)
				h.must(RequestSuspend{Claim: h.token, Reason: "the idle pod was released", By: SuspendedByReleased})
				h.wantState(StateSuspended)
				if !slices.Equal(*stopped, []string{session}) {
					t.Fatalf("the release recorded clean stops %v, want %v", *stopped, []string{session})
				}
				// The release's own stop is the row before; this row is the suspension after it.
				*stopped = nil
				h.must(RequestSuspend{Claim: h.token, Reason: "the operator suspends it", By: SuspendedByOperator})
				if by := h.claim().SuspendedBy; by != SuspendedByOperator {
					t.Fatalf("the claim is suspended by %q, want the operator's suspension to have taken it over", by)
				}
			},
		},
		{
			name: "an idle release of an idle claim whose stop the runtime refuses",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				loc := h.locator()
				h.rt.FailSuspend(refused)
				if err := h.handle(RequestSuspend{Claim: h.token, Reason: "the idle pod was released", By: SuspendedByReleased}); !errors.Is(err, refused) {
					t.Fatalf("the release whose stop the runtime refused = %v, want that refusal", err)
				}
				h.wantState(StateIdle)
				if c := h.claim(); c.Locator == nil || *c.Locator != loc {
					t.Fatalf("the claim records %+v, want the process the runtime would not stop, %+v", c.Locator, loc)
				}
			},
		},
		{
			name: "a held suspension the stall backstop's replacement ends",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.must(stalledUnderAHold(t, h))
				h.wantState(StateSuspended)
			},
			want: []string{session},
		},
		{
			name: "a held suspension the stall backstop's replacement ends, whose stop the runtime refuses",
			end: func(t *testing.T, h *harness, _ *[]string) {
				backstop := stalledUnderAHold(t, h)
				h.rt.FailSuspend(refused)
				h.must(backstop)
				h.wantState(StateSuspended)
			},
		},
		{
			name: "a held suspension a stale address's relaunch ends",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.workingOnATask("implement the plan")
				held(t, h, SuspendedByOperator)
				h.observe(runtime.StaleAddress)
				h.wantState(StateSuspended)
			},
			want: []string{session},
		},
		{
			// The Sandbox runtime refuses the stop of a role whose launcher dials a stream this
			// daemon has moved from, since its process may still run.
			name: "a held suspension a stale address's relaunch ends, whose stop the runtime refuses",
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.workingOnATask("implement the plan")
				held(t, h, SuspendedByOperator)
				h.rt.FailSuspend(refused)
				h.observe(runtime.StaleAddress)
				h.wantState(StateSuspended)
			},
		},
		{
			name: "the tree root's own exit",
			root: true,
			end: func(t *testing.T, h *harness, _ *[]string) {
				h.reach(StateIdle)
				h.exit()
				h.wantState(StateSuspended)
				if by := h.claim().SuspendedBy; by != SuspendedByExit {
					t.Fatalf("the root is suspended by %q, want %q", by, SuspendedByExit)
				}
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
