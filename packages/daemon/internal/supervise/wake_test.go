package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

const (
	wakeRate     = 8
	wakeInterval = time.Minute / wakeRate
	wakePart     = wakeInterval / 2
)

const (
	secondToken claim.Token = "legion-LEGION-209-tester"
	thirdToken  claim.Token = "legion-LEGION-209-reviewer"
)

func pacedDeps(rate int) func(*Deps) {
	return func(d *Deps) {
		d.WakePace = WakePace{Rate: rate, Burst: 1}
		if rate > 0 {
			limiter := wakepace.New(rate, 1, func(time.Duration) time.Duration { return wakePart })
			d.WakePace.Pacer, d.WakePace.Interval = NewPacer(limiter, d.Clock), limiter.Interval()
		}
	}
}

func pacedHarness(t *testing.T, rate int, tune ...func(*Deps)) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.pace = pacedDeps(rate)
	h.pace(&h.deps)
	for _, set := range tune {
		set(&h.deps)
	}
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h
}

func wakeClaim(token claim.Token, state ClaimState) Claim {
	c := queuedClaim()
	c.Token, c.State = token, state
	if state != StateQueued {
		c.Generation = 1
		c.Session, c.SessionFile = "ses_"+string(token), "/state/sessions/"+string(token)+".jsonl"
	}
	if state == StateSuspended {
		c.SuspendedBy = SuspendedByDaemon
	}
	return c
}

func (h *harness) machineFor(c Claim) *Machine {
	h.t.Helper()
	return h.machineUnder(h.ctx, c)
}

func (h *harness) machineUnder(ctx context.Context, c Claim) *Machine {
	h.t.Helper()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		h.t.Fatal(err)
	}
	m, err := NewMachine(ctx, h.deps, c)
	if err != nil {
		h.t.Fatalf("new machine for %s: %v", c.Token, err)
	}
	return m
}

func (h *harness) postTo(m *Machine, ev Event) error {
	h.t.Helper()
	err := m.Handle(h.ctx, ev)
	h.settle(m)
	return err
}

func (h *harness) mustPostTo(m *Machine, ev Event) {
	h.t.Helper()
	if err := h.postTo(m, ev); err != nil {
		h.t.Fatalf("handle %T on %s: %v", ev, m.Claim().Token, err)
	}
}

func (h *harness) starts(token claim.Token) int {
	h.t.Helper()
	started := 0
	for _, method := range []string{"Spawn", "Resume"} {
		for _, call := range h.rt.CallsOf(method) {
			if call.Spec.Claim == token {
				started++
			}
		}
	}
	return started
}

func (h *harness) wantStarts(token claim.Token, want int) {
	h.t.Helper()
	if got := h.starts(token); got != want {
		h.t.Fatalf("the runtime was asked to start %s %d times, want %d", token, got, want)
	}
}

func (h *harness) wantWakeLine(token claim.Token, fields ...string) string {
	h.t.Helper()
	lines := h.logs.lines(append([]string{"supervise: wake ran", "claim=" + string(token)}, fields...)...)
	if len(lines) != 1 {
		h.t.Fatalf("wake lines of %s matching %v = %d (%s), want 1", token, fields, len(lines),
			strings.Join(h.logs.lines("supervise: wake ran"), " | "))
	}
	return lines[0]
}

func (h *harness) wantWaitingWake(kind WakeKind) WakeWaiting {
	h.t.Helper()
	held := h.m.View().WakeWaiting
	if held == nil || held.Kind != kind {
		h.t.Fatalf("the claim names wake %+v, want a %s wake waiting its turn", held, kind)
	}
	return *held
}

func (h *harness) wantWakeDueAt(want WakeWaiting) {
	h.t.Helper()
	if held := h.m.View().WakeWaiting; held == nil || *held != want {
		h.t.Fatalf("the claim names wake %+v, want the one it held, %+v: nothing it met took a second token", held, want)
	}
}

func TestALoneWakeLaunchesAtOnce(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)

	h.must(RequestSpawn{Claim: h.token})

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 1)
}

func TestTheLineAWakeWritesNamesTheWaitAndThePace(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})
	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)

	if line := h.wantWakeLine(h.token, "kind=launch", "waited=false", "paced=true", "rate=8", "burst=1"); strings.Contains(line, "waitedFor=") {
		t.Errorf("the wake that did not wait named a waitedFor: %s", line)
	}
	h.wantWakeLine(secondToken, "kind=launch", "waited=true",
		"waitedFor="+(wakeInterval+wakePart).String(), "paced=true", "rate=8", "burst=1")
}

func TestASecondClaimsWakeWaitsOneIntervalAndAPart(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})

	h.wantStarts(secondToken, 0)
	if state := second.Claim().State; state != StateLaunching {
		t.Fatalf("the waiting claim is %s, want %s", state, StateLaunching)
	}
	h.clock.Advance(wakeInterval + wakePart - time.Nanosecond)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	h.wantStarts(secondToken, 0)

	h.clock.Advance(time.Nanosecond)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)

	h.wantStarts(secondToken, 1)
	h.wantWakeLine(secondToken, "waited=true")
}

func TestASpawnWhosePlaceWasLetOutLongAgoIsPacedAgain(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	third := h.machineFor(wakeClaim(thirdToken, StateQueued))
	pacer, start := h.deps.WakePace.Pacer, h.clock.Now()
	old := pacer.Join(wakepace.Second)
	h.clock.Advance(2 * wakeInterval)
	recent := pacer.Join(wakepace.Second)
	h.clock.Advance(wakeInterval / 2)
	waiting := pacer.Join(wakepace.Second)
	if _, out := old.Let(); !out {
		t.Fatal("the first place the pacer was asked for waits, want it let out at its join")
	}
	if _, out := recent.Let(); !out {
		t.Fatal("the place joined two intervals on waits, want it let out at its join: the bucket refilled")
	}
	turn := start.Add(3*wakeInterval + wakePart)
	if due := waiting.Estimate(); !due.Equal(turn) {
		t.Fatalf("the place joined behind the second let-out is due at %s, want %s", due, turn)
	}

	h.must(RequestSpawn{Claim: h.token, Place: recent})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken, Place: old})
	h.mustPostTo(third, RequestSpawn{Claim: thirdToken, Place: waiting})

	h.wantStarts(h.token, 1)
	h.wantWakeLine(h.token, "paced=true", "queue=other", "turnsWaited=0")
	h.wantStarts(secondToken, 0)
	if held := second.View().WakeWaiting; held == nil || !held.At.Equal(turn.Add(wakeInterval+wakePart)) {
		t.Fatalf("the spawn whose place was let out two and a half intervals ago holds wake %+v, want one joined afresh, due one turn of the pace (an interval and its part) after the place that waits", held)
	}
	if late := h.logs.lines("reached the wake gate an interval or more after the pacing let out the place its caller took"); len(late) != 1 ||
		!strings.Contains(late[0], "claim="+string(secondToken)) {
		t.Fatalf("the lines that say a late place was joined afresh are %v, want one, the second claim's", late)
	}
	if held := third.View().WakeWaiting; held == nil || !held.At.Equal(turn) {
		t.Fatalf("the spawn whose place still waits holds wake %+v, want its own place, due at %s", held, turn)
	}
}

func TestAWakeRunsAtItsTurnWhenTheClockMovesBeforeItsTimerIsArmed(t *testing.T) {
	t.Parallel()
	const moved = time.Second
	var h *harness
	h = pacedHarness(t, wakeRate, func(d *Deps) {
		limiter, clock := wakepace.New(wakeRate, 1, func(time.Duration) time.Duration { return wakePart }), d.Clock
		d.WakePace.Pacer = wakepace.NewPacer(limiter, clock.Now, func(at time.Time, f func()) {
			if at.After(clock.Now()) && pacerMethod() == "(*Pacer).join" {
				h.clock.Advance(moved)
			}
			clock.At(at, f)
		})
	})
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	start := h.clock.Now()

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})

	held := second.View().WakeWaiting
	if want := start.Add(wakeInterval + wakePart); held == nil || !held.At.Equal(want) {
		t.Fatalf("the waiting claim names wake %+v, want its turn at %s, one interval and a part after the first", held, want)
	}
	if now := h.clock.Now(); !now.Equal(start.Add(moved)) {
		t.Fatalf("the clock reads %s after the park, want %s: the pacer's arm moved it %s", now, start.Add(moved), moved)
	}
	h.clock.Advance(held.At.Sub(h.clock.Now()) - time.Nanosecond)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	h.wantStarts(secondToken, 0)

	h.clock.Advance(time.Nanosecond)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)

	h.wantStarts(secondToken, 1)
	h.wantWakeLine(secondToken, "waited=true", "waitedFor="+(wakeInterval+wakePart).String())
}

func TestASecondStartOfAWaitingClaimTakesNoSecondToken(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	third := h.machineFor(wakeClaim(thirdToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})
	if err := h.postTo(second, RequestSpawn{Claim: secondToken}); err == nil {
		t.Fatal("a second spawn of a claim already launching was taken, want a refusal")
	}
	h.mustPostTo(third, RequestSpawn{Claim: thirdToken})

	h.clock.Advance(2*wakeInterval + 2*wakePart)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	testwait.Returns(t, "the third machine's decisions in flight to end", third.Wait)

	h.wantStarts(secondToken, 1)
	h.wantStarts(thirdToken, 1)
	h.wantWakeLine(secondToken, "waitedFor="+(wakeInterval+wakePart).String())
	h.wantWakeLine(thirdToken, "waitedFor="+(2*wakeInterval+2*wakePart).String())
}

func TestAWakeDroppedBeforeItsTurnLaunchesNothingAndTheNextTakesItsTurn(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	third := h.machineFor(wakeClaim(thirdToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})
	h.mustPostTo(third, RequestSpawn{Claim: thirdToken})
	h.mustPostTo(second, RequestStop{Claim: secondToken, By: SuspendedByOperator})

	h.clock.Advance(2*wakeInterval + 2*wakePart)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	testwait.Returns(t, "the third machine's decisions in flight to end", third.Wait)

	if state := second.Claim().State; state != StateRetired {
		t.Fatalf("the stopped claim is %s, want %s", state, StateRetired)
	}
	h.wantStarts(secondToken, 0)
	h.wantStarts(thirdToken, 1)
	h.wantWakeLine(thirdToken, "waitedFor="+(wakeInterval+wakePart).String())
}

func TestASuspendOfAWaitingProcesslessClaimIsDecidedWhereItArrives(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateSuspended))
	third := h.machineFor(wakeClaim(thirdToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestRuleResume{Claim: secondToken, Reason: "it owns its issue's phase"})
	h.mustPostTo(third, RequestSpawn{Claim: thirdToken})

	err := h.postTo(second, RequestSuspend{Claim: secondToken, Reason: "the operator drains the daemon", By: SuspendedByOperator})

	if suspensionHeld(err) || err != nil {
		t.Fatalf("the suspension of a waiting claim answered %v, want nil: the claim decides it while its wake waits", err)
	}
	if got := second.Claim(); got.State != StateSuspended || got.SuspendedBy != SuspendedByOperator {
		t.Fatalf("the claim is %s suspended by %q, want %s by %q while its wake still waits",
			got.State, got.SuspendedBy, StateSuspended, SuspendedByOperator)
	}
	if stored := h.store.load(secondToken); stored.State != StateSuspended || stored.SuspendedBy != SuspendedByOperator {
		t.Fatalf("the stored claim is %s suspended by %q, want %s by %q: a restart must not relaunch a drained claim",
			stored.State, stored.SuspendedBy, StateSuspended, SuspendedByOperator)
	}

	h.clock.Advance(2*wakeInterval + 2*wakePart)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	testwait.Returns(t, "the third machine's decisions in flight to end", third.Wait)

	h.wantStarts(secondToken, 0)
	h.wantStarts(thirdToken, 1)
	h.wantWakeLine(thirdToken, "waitedFor="+(wakeInterval+wakePart).String())
}

func TestAnExemptResumeOfAWaitingClaimLaunchesAtOnce(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateSuspended))
	third := h.machineFor(wakeClaim(thirdToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestRuleResume{Claim: secondToken, Reason: "it owns its issue's phase"})
	h.wantStarts(secondToken, 0)

	h.mustPostTo(second, RequestResume{Claim: secondToken, By: SuspendedByOperator})

	h.wantStarts(secondToken, 1)
	if state := second.Claim().State; state != StateLaunching {
		t.Fatalf("the resumed claim is %s, want %s", state, StateLaunching)
	}
	h.wantWakeLine(secondToken, "waited=false", "paced=false")
	h.mustPostTo(third, RequestSpawn{Claim: thirdToken})
	h.clock.Advance(2*wakeInterval + 2*wakePart)
	testwait.Returns(t, "the third machine's decisions in flight to end", third.Wait)
	h.wantWakeLine(thirdToken, "waitedFor="+(wakeInterval+wakePart).String())
}

func TestAMessageWakeLetOutLongAfterItsMarkSaysItCameLate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		marked time.Duration
		late   bool
	}{
		{name: "marked 45 minutes before it joined", marked: 45 * time.Minute, late: true},
		{name: "marked 44 minutes before it joined", marked: 44 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			second := h.machineFor(wakeClaim(secondToken, StateSuspended))

			h.must(RequestSpawn{Claim: h.token})
			h.markMessage(second, h.clock.Now().Add(-row.marked))
			h.mustPostTo(second, RequestRuleResume{Claim: secondToken, Reason: "it owns its issue's phase"})
			h.wantStarts(secondToken, 0)
			h.clock.Advance(wakeInterval + wakePart)
			testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
			h.wantStarts(secondToken, 1)

			line := h.wantWakeLine(secondToken, "queue=message", "turnsWaited=1", "waitedFor="+(wakeInterval+wakePart).String())
			if late := strings.Contains(line, "lateForMessage=true"); late != row.late {
				t.Fatalf("the wake's line says it came late for its message: %t, want %t: %s", late, row.late, line)
			}
			if warned := strings.Contains(line, "level=WARN"); warned != row.late {
				t.Fatalf("the wake's line is a warning: %t, want %t: %s", warned, row.late, line)
			}
		})
	}
}

func TestAMessageMarkMadeBeforeAClaimRetiredNeverMarksIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fresh bool
		queue string
	}{
		{name: "the event of a mark made before the retirement", queue: "other"},
		{name: "a mark made after the retry", fresh: true, queue: "message"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			second := h.machineFor(wakeClaim(secondToken, StateSuspended))

			h.must(RequestSpawn{Claim: h.token})
			late := MessageMarked{Claim: secondToken, At: h.store.markMessage(secondToken, h.clock.Now().Add(-50*time.Minute))}
			if late.At.IsZero() {
				t.Fatal("fixture: the store took no mark of the suspended claim")
			}
			h.mustPostTo(second, RequestStop{Claim: secondToken, By: SuspendedByController})
			if state := second.Claim().State; state != StateRetired {
				t.Fatalf("the stopped claim is %s, want %s", state, StateRetired)
			}
			h.mustPostTo(second, late)
			if c := second.Claim(); !c.MessageMarkAt.IsZero() {
				t.Fatalf("the retired claim holds message mark %s; want none: a retired claim takes no mark", c.MessageMarkAt)
			}

			h.mustPostTo(second, RequestRetry{Claim: secondToken})
			h.wantStarts(secondToken, 0)
			if row.fresh {
				made := h.clock.Now()
				h.markMessage(second, made)
				if c := second.Claim(); !c.MessageMarkAt.Equal(made) || !c.MessageMarked() {
					t.Fatalf("the brought-back claim holds message mark %s, standing %t; want the mark the store took after the retry, %s, standing",
						c.MessageMarkAt, c.MessageMarked(), made)
				}
			} else {
				h.mustPostTo(second, late)
				if c := second.Claim(); !c.MessageMarkAt.IsZero() {
					t.Fatalf("the brought-back claim holds message mark %s, which its retirement ended; want none", c.MessageMarkAt)
				}
			}

			h.clock.Advance(wakeInterval + wakePart)
			testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
			h.wantStarts(secondToken, 1)
			if line := h.wantWakeLine(secondToken, "queue="+row.queue); !row.fresh {
				wantNoReason(t, line)
			}
		})
	}
}

func TestAClaimWhoseRetirementIsOwedTakesNoMessageMark(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateSuspended))
	mark := MessageMarked{Claim: secondToken, At: h.store.markMessage(secondToken, h.clock.Now().Add(-time.Minute))}
	if mark.At.IsZero() {
		t.Fatal("fixture: the store took no mark of the suspended claim")
	}

	owed := brokenConnection()
	h.store.fail("PutClaim", owed)
	if err := h.postTo(second, RequestStop{Claim: secondToken, By: SuspendedByController}); !errors.Is(err, owed) {
		t.Fatalf("the stop answered %v, want the store's failure", err)
	}
	if state := second.Claim().State; state != StateRetired {
		t.Fatalf("the stopped claim is %s in memory, want %s", state, StateRetired)
	}
	second.mu.Lock()
	owing := second.owedWrite != nil
	second.mu.Unlock()
	if !owing {
		t.Fatal("control: the retirement's write is not owed")
	}
	if row := h.store.load(secondToken); row.State != StateSuspended || !row.MessageMarkAt.Equal(mark.At) {
		t.Fatalf("control: the row reads %s holding mark %s, want it suspended holding %s", row.State, row.MessageMarkAt, mark.At)
	}

	h.mustPostTo(second, mark)
	if c := second.Claim(); !c.MessageMarkAt.IsZero() || c.MessageMarked() {
		t.Fatalf("the claim whose retirement is owed holds message mark %s, standing %t; want none", c.MessageMarkAt, c.MessageMarked())
	}
}

func TestAMessageMarkWhoseReadFailsTakesTheEventsMark(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateSuspended))
	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestRuleResume{Claim: secondToken, Reason: "it owns its issue's phase"})
	if place := waitingPlace(t, second); place.Queue() != wakepace.Second {
		t.Fatalf("fixture: the unmarked launch waits in %s, want the second queue", place.Queue())
	}
	mark := MessageMarked{Claim: secondToken, At: h.store.markMessage(secondToken, h.clock.Now())}
	if mark.At.IsZero() {
		t.Fatal("fixture: the store took no mark of the suspended claim")
	}

	h.store.fail("ReadClaim", brokenConnection())
	if err := h.postTo(second, mark); err != nil {
		t.Fatalf("the mark whose read failed answered %v, want the decision to go on", err)
	}
	if c := second.Claim(); !c.MessageMarkAt.Equal(mark.At) || !c.MessageMarked() {
		t.Fatalf("the claim holds message mark %s, standing %t; want the event's mark %s, standing", c.MessageMarkAt, c.MessageMarked(), mark.At)
	}
	if place := waitingPlace(t, second); place.Queue() != wakepace.First {
		t.Fatalf("the marked launch waits in %s, want the first queue", place.Queue())
	}
}

func TestAnOperatorsForgetSessionOfAWaitingClaimIsDecidedAndTheWakeKeepsItsTurn(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateSuspended))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestRuleResume{Claim: secondToken, Reason: "it owns its issue's phase"})
	h.mustPostTo(second, RequestForgetSession{Claim: secondToken, Session: second.Claim().Session, By: SuspendedByOperator})

	if got := second.Claim(); got.Session != "" || got.SessionFile != "" {
		t.Fatalf("the claim records session %q at %q, want neither", got.Session, got.SessionFile)
	}
	if got := second.Claim(); got.State != StateLaunching || got.Locator != nil {
		t.Fatalf("the claim is %s recording %+v, want %s recording no process: its wake still waits",
			got.State, got.Locator, StateLaunching)
	}
	if stored := h.store.load(secondToken); stored.State != StateLaunching || stored.Session != "" {
		t.Fatalf("the stored claim is %s recording session %q, want %s recording none", stored.State, stored.Session, StateLaunching)
	}

	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)

	h.wantStarts(secondToken, 1)
	for _, resumed := range h.rt.CallsOf("Resume") {
		if resumed.Spec.Claim == secondToken {
			t.Fatalf("the claim resumed %+v, want a fresh spawn: the operator dropped its session", resumed.Spec)
		}
	}
}

func TestAnOperatorsRetryOfAClaimWaitingFromQueuedLaunchesAtOnce(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	third := h.machineFor(wakeClaim(thirdToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})
	h.wantStarts(secondToken, 0)

	h.mustPostTo(second, RequestAskedRetry{Claim: secondToken, By: SuspendedByOperator})

	h.wantStarts(secondToken, 1)
	if got := second.Claim(); got.State != StateLaunching || got.Locator == nil {
		t.Fatalf("the retried claim is %s recording %+v, want %s recording the process the retry started", got.State, got.Locator, StateLaunching)
	}
	if held := second.View().WakeWaiting; held != nil {
		t.Fatalf("the retried claim still names wake %+v, want none: its launch ran", held)
	}
	h.wantWakeLine(secondToken, "kind=launch", "paced=false")
	h.mustPostTo(third, RequestSpawn{Claim: thirdToken})
	h.clock.Advance(2*wakeInterval + 2*wakePart)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	testwait.Returns(t, "the third machine's decisions in flight to end", third.Wait)
	h.wantStarts(secondToken, 1)
	h.wantWakeLine(thirdToken, "waitedFor="+(wakeInterval+wakePart).String())
}

func TestAControllersRetryOfAnAgentWhoseLaunchWaitsItsTurnKeepsTheTurn(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})
	held := second.View().WakeWaiting
	if held == nil {
		t.Fatal("the second claim's launch is not waiting its turn")
	}

	err := h.postTo(second, RequestAskedRetry{Claim: secondToken, By: SuspendedByController})

	var refused *RefusedError
	if !errors.As(err, &refused) || refused.State != StateLaunching {
		t.Fatalf("the controller's retry answered %v, want a refusal naming %s", err, StateLaunching)
	}
	h.wantStarts(secondToken, 0)
	if again := second.View().WakeWaiting; again == nil || *again != *held {
		t.Fatalf("the claim holds wake %+v, want the one it held, %+v", again, held)
	}
	h.clock.Advance(wakeInterval + wakePart - time.Nanosecond)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	h.wantStarts(secondToken, 0)

	h.clock.Advance(time.Nanosecond)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	h.wantStarts(secondToken, 1)
	h.wantWakeLine(secondToken, "waited=true", "waitedFor="+(wakeInterval+wakePart).String())
}

func TestAnOperatorsRetryOfAClaimWaitingFromSuspendedResumesItAtOnce(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateSuspended))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestRuleResume{Claim: secondToken, Reason: "it owns its issue's phase"})
	h.clock.Advance(wakeInterval / 4)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	h.wantStarts(secondToken, 0)

	h.mustPostTo(second, RequestAskedRetry{Claim: secondToken, By: SuspendedByOperator})

	resumed := 0
	for _, call := range h.rt.CallsOf("Resume") {
		if call.Spec.Claim == secondToken {
			resumed++
		}
	}
	if resumed != 1 {
		t.Fatalf("the retry resumed %s %d times, want once, the launch its wake held", secondToken, resumed)
	}
	h.wantWakeLine(secondToken, "waited=true", "waitedFor="+(wakeInterval/4).String(), "paced=false")
	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	h.wantStarts(secondToken, 1)
}

func TestAnOperatorsRetryOfAWaitingClaimAPauseHoldsLaunchesNothing(t *testing.T) {
	t.Parallel()
	flag := &pauseFlag{}
	h := pacedHarness(t, wakeRate, func(d *Deps) { d.Paused = flag.Paused })
	second := h.machineFor(wakeClaim(secondToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})
	held := second.View().WakeWaiting
	if held == nil {
		t.Fatal("the second claim's launch is not waiting its turn")
	}
	flag.set(7)

	err := h.postTo(second, RequestAskedRetry{Claim: secondToken, By: SuspendedByOperator})

	var refused *RefusedError
	if !errors.As(err, &refused) || refused.State != StateQueued {
		t.Fatalf("the operator's retry under the pause answered %v, want a refusal naming %s", err, StateQueued)
	}
	h.wantStarts(secondToken, 0)
	if again := second.View().WakeWaiting; again == nil || *again != *held {
		t.Fatalf("the claim holds wake %+v, want the one it held, %+v", again, held)
	}
}

func TestAnOperatorsRetryOfALaunchThePausesGateHeldRunsItOnceThePauseHasEnded(t *testing.T) {
	t.Parallel()
	flag := &pauseFlag{}
	h := pacedHarness(t, wakeRate, func(d *Deps) { d.Paused = flag.Paused })
	flag.set(7)
	h.must(RequestSpawn{Claim: h.token})
	h.wantStarts(h.token, 0)
	if !h.armed(TimerPause) {
		t.Fatal("the pause's gate holds the launch with no stop armed")
	}

	err := h.postTo(h.m, RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})

	var refused *RefusedError
	if !errors.As(err, &refused) || refused.State != StateQueued {
		t.Fatalf("the operator's retry under the pause answered %v, want a refusal naming %s", err, StateQueued)
	}
	h.wantStarts(h.token, 0)

	flag.set(0)
	h.must(RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})

	h.wantStarts(h.token, 1)
	if h.armed(TimerPause) {
		t.Fatal("the gate's stop is still armed over a launch the retry let out")
	}
	h.wantWakeLine(h.token, "kind=launch", "paced=false")
}

func TestAnOperatorsRetryLetsOutATryThePauseMetAfterItsWrite(t *testing.T) {
	t.Parallel()
	flag := &pauseFlag{}
	h := pacedHarness(t, wakeRate, func(d *Deps) { d.Paused = flag.Paused })
	ahead := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.mustPostTo(ahead, RequestSpawn{Claim: secondToken})
	h.must(RequestSpawn{Claim: h.token})
	h.wantStarts(h.token, 0)
	var paused sync.Once
	h.store.onPut = func(c Claim) {
		if c.Token == h.token && c.State == StateLaunching && c.Launched() {
			paused.Do(func() { flag.set(7) })
		}
	}

	h.must(RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})

	h.wantStarts(h.token, 0)
	if !h.armed(TimerPause) {
		t.Fatal("the try the pause met after its write is held with no stop of the pause's gate armed")
	}
	err := h.postTo(h.m, RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})
	var refused *RefusedError
	if !errors.As(err, &refused) || refused.State != StateLaunching {
		t.Fatalf("the operator's retry under the pause answered %v, want a refusal naming %s", err, StateLaunching)
	}
	h.wantStarts(h.token, 0)

	flag.set(0)
	h.must(RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})

	h.wantStarts(h.token, 1)
	if h.armed(TimerPause) {
		t.Fatal("the gate's stop is still armed over a try the retry let out")
	}
	h.wantWakeLine(h.token, "kind=launch", "paced=false")
}

func TestAnOperatorsResumeRefusedByTheParkedClaimLeavesItsWakeItsTurn(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})
	h.clock.Advance(wakeInterval / 4)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)

	err := h.postTo(second, RequestResume{Claim: secondToken, By: SuspendedByOperator})

	var refused *RefusedError
	if !errors.As(err, &refused) || refused.State != StateQueued {
		t.Fatalf("the operator's resume answered %v, want a refusal naming %s", err, StateQueued)
	}
	h.clock.Advance(wakeInterval + wakePart - wakeInterval/4 - time.Nanosecond)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
	h.wantStarts(secondToken, 0)

	h.clock.Advance(time.Nanosecond)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)

	h.wantStarts(secondToken, 1)
	h.wantWakeLine(secondToken, "waited=true", "waitedFor="+(wakeInterval+wakePart).String())
}

func TestOnlyTheOperatorsResumeAndRetryAreLetPastThePacing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		state       ClaimState
		suspendedBy SuspendSource
		ask         Event
		paced       bool
	}{
		{"the operator's resume", StateSuspended, SuspendedByDaemon, RequestResume{Claim: secondToken, By: SuspendedByOperator}, false},
		{"the controller's resume", StateSuspended, SuspendedByDaemon, RequestResume{Claim: secondToken, By: SuspendedByController}, true},
		{"the operator's retry", StateFailed, "", RequestAskedRetry{Claim: secondToken, By: SuspendedByOperator}, false},
		{"the controller's retry", StateFailed, "", RequestAskedRetry{Claim: secondToken, By: SuspendedByController}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			c := wakeClaim(secondToken, tc.state)
			c.SuspendedBy = tc.suspendedBy
			if tc.state == StateFailed {
				c.Failure = "launch failures ran out"
			}
			second := h.machineFor(c)
			h.must(RequestSpawn{Claim: h.token})

			h.mustPostTo(second, tc.ask)

			if !tc.paced {
				h.wantStarts(secondToken, 1)
				h.wantWakeLine(secondToken, "waited=false", "paced=false")
				return
			}
			h.wantStarts(secondToken, 0)
			if got := second.View(); got.State != StateLaunching || got.WakeWaiting == nil || got.WakeWaiting.Kind != WakeLaunch {
				t.Fatalf("the claim is %s waiting on %+v, want it launching under a launch wake the pacing holds", got.State, got.WakeWaiting)
			}
			h.clock.Advance(wakeInterval + wakePart - time.Nanosecond)
			testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
			h.wantStarts(secondToken, 0)

			h.clock.Advance(time.Nanosecond)
			testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)
			h.wantStarts(secondToken, 1)
			h.wantWakeLine(secondToken, "waited=true", "waitedFor="+(wakeInterval+wakePart).String(), "paced=true")
		})
	}
}

func TestAWakeOverARunningProcessLeavesTheClaimAlone(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	running := h.locator()

	h.observe(runtime.StaleAddress)

	h.wantState(StateReady)
	if got := h.claim().Locator; got == nil || *got != running {
		t.Fatalf("the claim records %+v, want the process it still runs, %+v", got, running)
	}
	if stored := h.store.load(h.token); stored.State != StateReady || stored.Locator == nil {
		t.Fatalf("the stored claim is %s recording %+v, want %s recording its process", stored.State, stored.Locator, StateReady)
	}

	h.advance(wakeInterval + wakePart)

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
}

func TestAProcesslessWakeParksTheClaimLaunchingAndWritesIt(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})

	stored := h.store.load(secondToken)
	if stored.State != StateLaunching || stored.Locator != nil {
		t.Fatalf("the stored claim is %s recording %+v, want %s recording no process", stored.State, stored.Locator, StateLaunching)
	}
	if err := h.postTo(second, RequestDeliver{Claim: secondToken, Task: "implement the plan"}); err != nil {
		t.Fatalf("a task delivered to a parked claim: %v", err)
	}
	if second.Claim().Pending == nil {
		t.Fatal("the task delivered to a parked claim was not queued")
	}
}

func TestRateZeroLaunchesEveryClaimAtOnce(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, 0)
	second := h.machineFor(wakeClaim(secondToken, StateQueued))
	third := h.machineFor(wakeClaim(thirdToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestSpawn{Claim: secondToken})
	h.mustPostTo(third, RequestSpawn{Claim: thirdToken})

	for _, token := range []claim.Token{h.token, secondToken, thirdToken} {
		h.wantStarts(token, 1)
		h.wantWakeLine(token, "waited=false", "paced=false", "rate=0")
	}
	h.clock.Advance(time.Minute)
	for _, token := range []claim.Token{h.token, secondToken, thirdToken} {
		h.wantStarts(token, 1)
	}
}

func TestTheControllersClaimLaunchesAtOnce(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	token := claim.ControllerToken("legion")
	controller := h.machineFor(Claim{Token: token, Project: "legion", Role: claim.RoleController, State: StateQueued})

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(controller, RequestSpawn{Claim: token})

	h.wantStarts(token, 1)
	h.wantWakeLine(token, "kind=launch", "waited=false", "paced=false")
}

func waveToken(n int) claim.Token {
	return claim.Token(fmt.Sprintf("legion-LEGION-209-worker-%02d", n))
}

func stalePluginClaim(c Claim, contract int) Claim {
	c.State = StateReady
	c.Generation = 1
	c.Session, c.SessionFile = "ses_"+string(c.Token), "/state/sessions/"+string(c.Token)+".jsonl"
	c.PluginContract = contract
	c.Locator = &runtime.Locator{
		Runtime:     runtime.RuntimeTmux,
		Claim:       c.Token,
		Incarnation: "4242:77",
		Tmux:        &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
	}
	return c
}

func TestAWaveOfStalePluginsRelaunchesAtThePacedSpacing(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.deps.PluginContract = PodUpdateContract + 1
	const wave = 40
	machines := make([]*Machine, wave)
	for i := range machines {
		machines[i] = h.machineFor(stalePluginClaim(wakeClaim(waveToken(i), StateReady), PodUpdateContract))
	}

	for i, m := range machines {
		h.mustPostTo(m, StalePlugin{Claim: waveToken(i), Trigger: "sweep"})
	}

	for i, m := range machines {
		if i > 0 {
			h.wantStarts(waveToken(i), 0)
			h.clock.Advance(wakeInterval + wakePart)
			testwait.Returns(t, "the decisions in flight of "+string(waveToken(i))+"'s machine to end", m.Wait)
		}
		h.wantStarts(waveToken(i), 1)
	}
	for i := range machines {
		h.wantWakeLine(waveToken(i), "kind=plugin-refresh")
		if got := machines[i].Claim().UpdateRound; got != "" {
			t.Fatalf("claim %d holds round %q, want none: the lane asks its worker nothing", i, got)
		}
	}
}

func TestAMinuteOfStalePluginRePostsOverAWaitingWakeTakesNoSecondToken(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.deps.PluginContract = PodUpdateContract + 1
	stale := h.machineFor(stalePluginClaim(wakeClaim(secondToken, StateReady), PodUpdateContract))
	behind := h.machineFor(wakeClaim(thirdToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(stale, StalePlugin{Claim: secondToken, Trigger: "boot"})
	for range 60 {
		h.mustPostTo(stale, StalePlugin{Claim: secondToken, Trigger: "sweep"})
	}
	h.mustPostTo(behind, RequestSpawn{Claim: thirdToken})

	if stored := h.store.load(secondToken); stored.State != StateReady || stored.Locator == nil || stored.UpdateRound != "" {
		t.Fatalf("the stored claim is %s recording %+v in round %q, want %s recording its process in none: the gate left it as it stands",
			stored.State, stored.Locator, stored.UpdateRound, StateReady)
	}
	h.wantStarts(secondToken, 0)
	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the stale machine's decisions in flight to end", stale.Wait)

	h.wantStarts(secondToken, 1)
	h.wantWakeLine(secondToken, "kind=plugin-refresh", "waited=true", "waitedFor="+(wakeInterval+wakePart).String())

	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the behind machine's decisions in flight to end", behind.Wait)

	h.wantStarts(thirdToken, 1)
	h.wantWakeLine(thirdToken, "kind=launch", "waitedFor="+(2*(wakeInterval+wakePart)).String())
}

func TestAStalePluginRelaunchTakesItsOneTokenAtTheLaunchGate(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.deps.PluginContract = PodUpdateContract + 1
	stale := h.machineFor(stalePluginClaim(wakeClaim(secondToken, StateReady), PodUpdateContract-1))
	behind := h.machineFor(wakeClaim(thirdToken, StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(stale, StalePlugin{Claim: secondToken, Trigger: "sweep"})
	h.mustPostTo(behind, RequestSpawn{Claim: thirdToken})

	h.wantStarts(secondToken, 0)
	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the stale machine's decisions in flight to end", stale.Wait)

	h.wantStarts(secondToken, 1)
	if got := stale.Claim().UpdateRound; got != "" {
		t.Fatalf("the relaunched claim holds round %q, want none: a worker that cannot answer is relaunched instead", got)
	}
	h.wantWakeLine(secondToken, "kind=plugin-refresh", "waited=true", "waitedFor="+(wakeInterval+wakePart).String())

	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the behind machine's decisions in flight to end", behind.Wait)

	h.wantStarts(thirdToken, 1)
	h.wantWakeLine(thirdToken, "kind=launch", "waitedFor="+(2*(wakeInterval+wakePart)).String())
}

func TestTheControllersStalePluginIsRelaunchedWhereItIsFound(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateReady, StateWorking} {
		t.Run(string(state), func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.deps.PluginContract = PodUpdateContract + 1
			c := stalePluginClaim(controllerClaim(), PodUpdateContract)
			c.State = state
			if state == StateWorking {
				c.Pending = &Delivery{ID: "delivery-1", Task: "Legion controller start", QueuedAt: epoch, DeliveredAt: epoch, ConfirmedAt: epoch}
			}
			controller := h.machineFor(c)

			h.must(RequestSpawn{Claim: h.token})
			h.mustPostTo(controller, StalePlugin{Claim: c.Token, Trigger: "sweep"})

			h.wantStarts(c.Token, 1)
			if got := controller.Claim().UpdateRound; got != "" {
				t.Fatalf("the controller holds round %q, want none: no controller turn can answer one", got)
			}
			h.wantWakeLine(c.Token, "kind=plugin-refresh", "waited=false", "paced=false")
		})
	}
}

func TestTheViewNamesTheWakeTheMachineHoldsUntilItHasRun(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.deps.PluginContract = PodUpdateContract + 1
	launching := h.machineFor(wakeClaim(secondToken, StateQueued))
	stale := h.machineFor(stalePluginClaim(wakeClaim(thirdToken, StateReady), PodUpdateContract))
	reserved := h.clock.Now()

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(launching, RequestSpawn{Claim: secondToken})
	h.mustPostTo(stale, StalePlugin{Claim: thirdToken, Trigger: "sweep"})

	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim the burst let out names wake %+v, want none: it launched as it was raised", held)
	}
	for _, waiting := range []struct {
		m     *Machine
		kind  WakeKind
		turns int
	}{
		{launching, WakeLaunch, 1},
		{stale, WakePluginRefresh, 2},
	} {
		held := waiting.m.View().WakeWaiting
		at := reserved.Add(wakePart + wakeInterval + time.Duration(waiting.turns-1)*(wakeInterval+wakePart))
		if held == nil || held.Kind != waiting.kind || !held.At.Equal(at) {
			t.Fatalf("%s names wake %+v, want a %s wake due at %s", waiting.m.View().Token, held, waiting.kind, at)
		}
	}

	h.advance(2 * (wakeInterval + wakePart))
	testwait.Returns(t, "the launching machine's decisions in flight to end", launching.Wait)
	testwait.Returns(t, "the stale machine's decisions in flight to end", stale.Wait)

	for _, m := range []*Machine{launching, stale} {
		if held := m.View().WakeWaiting; held != nil {
			t.Fatalf("%s still names wake %+v once its turn has run it, want none", m.View().Token, held)
		}
	}
	h.wantStarts(secondToken, 1)
	h.wantStarts(thirdToken, 1)
}

func TestATaskDeliveredWhileALaunchWaitsItsTurnWaitsForTheProcessThatLaunchStarts(t *testing.T) {
	t.Parallel()
	const next = "review the pull request"
	h := pacedHarness(t, wakeRate)
	h.reach(StateIdle)
	sent := len(h.prompts())
	h.m.deps.PluginContract = PodUpdateContract + 1

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	replaced := h.locator()
	h.wantWaitingWake(WakePluginRefresh)
	if got := h.claim(); got.State != StateIdle || got.Locator == nil || *got.Locator != replaced {
		t.Fatalf("the claim whose relaunch waits is %s recording %+v, want %s recording the process it still runs",
			got.State, got.Locator, StateIdle)
	}

	h.must(RequestDeliver{Claim: h.token, Task: next, ID: "outbox:42", Row: 42, Generation: 7})

	h.wantPrompts(sent)
	if p := h.pending(); p.Task != next || !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the task delivered while the launch waits is %+v, want %q queued unread: the process it would reach is the one this launch replaces",
			p, next)
	}

	h.advance(wakeInterval + wakePart)

	h.wantState(StateLaunching)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != replaced {
		t.Fatalf("the launch at its turn replaced %+v, want the process the gate left running, %+v", resume.Previous, replaced)
	}
	if p := h.pending(); p.Task != next || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the task after the launch's turn is %+v, want %q still waiting: no turn of it ever ran", p, next)
	}

	h.relaunched()

	ended := h.claim().EndedWork
	if ended.Cause != endStalePlugin || !ended.Tells() {
		t.Fatalf("the launch's turn recorded %+v, want an untold end of the stale plugin's process", ended)
	}
	if got, want := h.wantPrompts(sent + 1)[sent], relaunchSentence(ended, true)+"\n\n"+next; got.Message != want {
		t.Fatalf("the prompt after the relaunch is %+v, want the task %q, to the process the launch started", got, want)
	}
}

// launch can still take the card of a task published to it before the park — the park disarms
// the bound for that take with the rest of the process's timers (waitOnMachine), but the card
// stands on the role's subject — and a task confirmed by that take is one settle retires as served
// the moment the launch writes the claim launching, though the turn was cut off by the launch
// itself (retirePending). So the launch's turn takes such a turn back before it lets the process
// go, exactly as replaceProcess does before the relaunch it makes (interrupted): the task goes
// back unconfirmed under its id, marked interrupted, and the resumed agent is told to carry on
// from where the turn stopped.
func TestATurnTheReplacedProcessConfirmedIsTakenBackAtTheLaunchsTurn(t *testing.T) {
	t.Parallel()
	const task = "implement the plan"
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: task})
	h.wantPrompts(1)
	sent := h.pending().ID

	h.observe(runtime.StaleAddress)
	h.must(StreamTurnStart{Claim: h.token})
	h.take()

	if got := h.claim(); got.State != StateWorking {
		t.Fatalf("the claim whose process took the task is %s, want %s while its launch waits", got.State, StateWorking)
	}
	if p := h.pending(); p.ConfirmedAt.IsZero() {
		t.Fatalf("the task is %+v, want it confirmed by the replaced process's take of its card", p)
	}

	h.advance(wakeInterval + wakePart)

	h.wantState(StateLaunching)
	p := h.pending()
	if !p.ConfirmedAt.IsZero() || !p.Interrupted || p.ID != sent {
		t.Fatalf("the task at the launch's turn is %+v, want %s taken back unconfirmed under its id and marked interrupted: the launch cut its turn off",
			p, sent)
	}
	if p.Task != task || p.DeliveredAt.IsZero() {
		t.Fatalf("the task taken back is %+v, want %q with the read mark it kept: its turn ran", p, task)
	}
	if stored, ok := h.store.delivery(h.token); !ok || stored.ID != p.ID || !stored.ConfirmedAt.IsZero() {
		t.Fatalf("the stored delivery is %+v (%v), want the task taken back: a restart must not read it as served", stored, ok)
	}
}

// included. The claim here is in the turn that took its task, as above, and the launch's turn
// takes that task back (interrupted); the store refuses the write, so the task stays confirmed
// under the id the store holds, and the process the turn did not replace keeps working it.
// Memory takes a take-back only once the store has (takeBackInterrupted): one taken in memory
// alone would leave the claim holding the task unconfirmed while the store holds it confirmed.
// The negative control is that ordering reverted (takeBackInterrupted's `*p = next` moved above
// its write): the task is then unconfirmed in memory after the refusal, which this test reads
// where it asks the claim for it.
func TestATakeBackTheStoreRefusesAtTheTurnRetiresNoTask(t *testing.T) {
	t.Parallel()
	const task = "implement the plan"
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: task, ID: "outbox:7", Row: 7, Generation: 7})
	sent := h.pending().ID

	// The launch parks over the process the agent is on, and that process takes the card of the
	// task it was already published: the turn starts inside the wait and still runs at the
	// launch's turn.
	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	h.must(StreamTurnStart{Claim: h.token})
	h.take()

	h.wantState(StateWorking)
	if p := h.pending(); p.ID != sent || p.ConfirmedAt.IsZero() {
		t.Fatalf("the task in the turn is %+v, want %s confirmed by its take", p, sent)
	}

	h.store.fail("PutDelivery", errBoom)
	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 1)
	p := h.claim().Pending
	if p == nil {
		t.Fatal("the claim holds no task after the take-back its store refused, want the one its worker is on")
	}
	if p.ID != sent || p.Task != task || p.ConfirmedAt.IsZero() {
		t.Fatalf("the task after the refused take-back is %+v, want %s confirmed as the store holds it", p, sent)
	}
	if run := h.claim().ServingRun(); run != 7 {
		t.Fatalf("the claim serves run %d, want the task's 7", run)
	}
}

func TestASecondReportOfTheOneDeathOverAWaitingRelaunchChargesNothing(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	behind := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.reach(StateWorking)
	dead := h.locator()

	h.observe(runtime.Gone)
	h.observe(runtime.Gone)
	h.mustPostTo(behind, RequestSpawn{Claim: secondToken})

	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	if got := h.claim(); got.Locator == nil || *got.Locator != dead {
		t.Fatalf("the claim whose relaunch waits records %+v, want the process it found dead, %+v", got.Locator, dead)
	}
	h.wantStarts(h.token, 1)

	h.advance(wakeInterval + wakePart)

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	h.wantWakeLine(h.token, "kind=launch", "waited=true", "waitedFor="+(wakeInterval+wakePart).String())

	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the behind machine's decisions in flight to end", behind.Wait)

	h.wantStarts(secondToken, 1)
	h.wantWakeLine(secondToken, "waitedFor="+(2*(wakeInterval+wakePart)).String())
}

func TestAClosedConnectionAfterTheSweepsDeathChargesNothingMore(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	behind := h.machineFor(wakeClaim(secondToken, StateQueued))
	h.reach(StateWorking)
	dead := h.locator()

	h.observe(runtime.Gone)
	waiting := h.wantWaitingWake(WakeLaunch)
	h.mustPostTo(behind, RequestSpawn{Claim: secondToken})

	h.must(StreamClosed{Claim: h.token})

	h.wantCalls("Probe", 0)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	h.wantWakeDueAt(waiting)
	if got := h.claim(); got.Locator == nil || *got.Locator != dead {
		t.Fatalf("the claim whose relaunch waits records %+v, want the process it found dead, %+v", got.Locator, dead)
	}
	h.wantStarts(h.token, 1)

	h.advance(wakeInterval + wakePart)

	h.wantStarts(h.token, 2)
	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the behind machine's decisions in flight to end", behind.Wait)
	h.wantStarts(secondToken, 1)
	h.wantWakeLine(secondToken, "waitedFor="+(2*(wakeInterval+wakePart)).String())
}

func TestTheBootIntervalOfADeadProcessIsNotFiredWhileItsRelaunchWaits(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateShimConnected)

	h.advance(testBoot - wakeInterval)
	queueAhead(h, 1)
	h.observe(runtime.Gone)

	h.wantBudgets(Budgets{LaunchFailures: 1})
	waiting := h.wantWaitingWake(WakeLaunch)
	h.wantCalls("Probe", 0)
	if _, armed := h.m.timers[TimerBoot]; armed {
		t.Fatal("the boot interval of the dead process is armed, want the park to have disarmed it with the process's other timers")
	}

	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	h.advance(wakeInterval + wakePart/2)

	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Probe", 0)
	h.wantWakeDueAt(waiting)
	if _, armed := h.m.timers[TimerBoot]; armed {
		t.Fatal("the boot interval is armed inside the wait, want nothing of the dead process watching it until the turn")
	}

	h.advance(wakePart)

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
}

func TestTheRegistrationDeadlineOfADeadProcessIsNotFiredWhileItsRelaunchWaits(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateRegistered)

	h.advance(deadline - wakeInterval)
	queueAhead(h, 1)
	h.observe(runtime.Gone)

	waiting := h.wantWaitingWake(WakeLaunch)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Probe", 0)
	if _, armed := h.m.timers[TimerRegistration]; armed {
		t.Fatal("the registration deadline of the dead process is armed, want the park to have disarmed it with the process's other timers")
	}

	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	h.advance(wakeInterval + wakePart/2)

	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantCalls("Probe", 0)
	h.wantWakeDueAt(waiting)
	if _, armed := h.m.timers[TimerRegistration]; armed {
		t.Fatal("the registration deadline is armed inside the wait, want nothing of the dead process watching it until the turn")
	}
	if got := h.claim(); got.State == StateRetired {
		t.Fatal("the claim was retired by a deadline inside the wait, want the launch's turn to decide it")
	}

	h.advance(wakePart)

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
}

func TestARecordedDeathWhoseReportCameFirstTakesNoSecondWake(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	queueAhead(h, 1)
	h.observe(runtime.Gone)
	waiting := h.wantWaitingWake(WakeLaunch)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	if !h.claim().DeathCharged {
		t.Fatal("the claim records no charge for the death the sweep decided, want DeathCharged: the boot's replay reads it")
	}

	h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})

	h.wantWakeDueAt(waiting)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantStarts(h.token, 1)
}

func TestARestartChargesADeathWhoseRelaunchWaitedNoSecondLaunchFailure(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		again func(h *harness, dead runtime.Locator)
	}{
		{"the boot's replay of the recorded death", func(h *harness, _ runtime.Locator) {
			h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})
		}},
		{"the sweep's next report of the death", func(h *harness, dead runtime.Locator) {
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateReady)
			queueAhead(h, 1)
			dead := h.locator()
			h.observe(runtime.Gone)
			h.wantWaitingWake(WakeLaunch)
			charged := h.claim().Budgets
			h.must(RequestDeliver{Claim: h.token, Task: "the phase's task", ID: "outbox:7", Row: 7})
			if stored := h.store.load(h.token).Budgets; stored != charged {
				t.Fatalf("the claim is stored with budgets %+v while its relaunch waits, want %+v: the task's write stores the claim as the machine holds it",
					stored, charged)
			}

			h.restart()
			queueAhead(h, 1)
			row.again(h, dead)

			h.wantWaitingWake(WakeLaunch)
			h.wantBudgets(charged)
		})
	}
}

func TestTheBootsReplayRelaunchesARecordedDeathInEveryStateItCanBeStoredIn(t *testing.T) {
	t.Parallel()
	for _, state := range []ClaimState{StateShimConnected, StateRegistered, StateReady, StateWorking} {
		t.Run(string(state), func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(state)
			queueAhead(h, 1)
			h.observe(runtime.Gone)
			h.wantWaitingWake(WakeLaunch)
			h.restart()
			queueAhead(h, 1)
			if restored := h.claim(); restored.State != state || !restored.DeathCharged || restored.Locator == nil {
				t.Fatalf("the restored claim is %s, DeathCharged %v, recording %+v; want %s over its dead process with the death charged",
					restored.State, restored.DeathCharged, restored.Locator, state)
			}

			h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})

			h.wantWaitingWake(WakeLaunch)
		})
	}
}

func TestTheBootsReplayOfADeathTheRuntimeSinceFoundRunningRelaunchesNothing(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	queueAhead(h, 1)
	h.observe(runtime.Gone)
	h.restart()
	h.observe(runtime.Alive)
	charged := h.claim().Budgets

	h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation})

	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim waits on wake %+v, want none: the runtime found its process running", *held)
	}
	h.wantStarts(h.token, 1)
	h.wantBudgets(charged)
	h.wantState(StateReady)
}

func TestTheBootsReplayLeavesARecordedDeathWithAHeldSuspensionToItsReport(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "the task"})
	h.must(StreamTurnStart{Claim: testToken})
	dead := h.locator()
	h.m.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	gone := RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}}
	if err := h.handle(gone); err == nil {
		t.Fatal("the relaunch the death raised was taken, want the lifecycle recheck's refusal of it")
	}
	h.restart()
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); err != nil && !errors.Is(err, ErrSuspendHeld) {
		t.Fatal(err)
	}
	if !h.claim().SuspensionHeld {
		t.Fatalf("the operator's suspension of the restored working claim is not held, state %s", h.state())
	}

	h.must(RecordedDeath{Claim: testToken, Generation: h.claim().Generation})

	h.wantStarts(testToken, 1)
	if !h.claim().SuspensionHeld {
		t.Fatal("the replay dropped the held suspension, want it kept for the death's report to end")
	}
	h.must(gone)
	h.wantState(StateSuspended)
	h.wantStarts(testToken, 1)
}

func TestTheBootsReplayOfAnEarlierGenerationRelaunchesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateReady)
	refusing := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	first := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
	h.m.deps.Store = refusing
	if err := h.handle(first); err == nil {
		t.Fatal("the relaunch the first death raised was taken, want the lifecycle recheck's refusal of it")
	}
	h.restart()
	read := h.claim().Generation
	h.must(first)
	h.wantStarts(h.token, 2)
	h.m.deps.Store = refusing
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); err == nil {
		t.Fatal("the relaunch the second death raised was taken, want the lifecycle recheck's refusal of it")
	}
	h.m.deps.Store = h.store
	if c := h.claim(); c.Generation == read || !c.DeathCharged {
		t.Fatalf("the claim is at generation %d with DeathCharged %v, want past %d with the later death charged", c.Generation, c.DeathCharged, read)
	}

	h.must(RecordedDeath{Claim: h.token, Generation: read})

	h.wantStarts(h.token, 2)
}

func firstAhead(pacer *wakepace.Pacer, n int) {
	for range n {
		pacer.Join(wakepace.First)
	}
}

func TestTheBootsReplayMovesARelaunchItsReportParkedLaterToTheReplaysPlace(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	queueAhead(h, 1)
	dead := h.locator()
	h.observe(runtime.Gone)
	h.restart()
	pacer := h.deps.WakePace.Pacer
	queueAhead(h, 1)
	boot := pacer.Join(wakepace.First)
	firstAhead(pacer, 3)
	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}})
	late := h.wantWaitingWake(WakeLaunch)
	turn := boot.Estimate()
	if !turn.Before(late.At) {
		t.Fatalf("the report's relaunch waits for %s, want a turn after %s: the queue ahead of it is too short", late.At, turn)
	}

	h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation, Place: boot})

	h.wantWakeDueAt(WakeWaiting{Kind: WakeLaunch, At: turn})
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.advance(turn.Sub(h.clock.Now()))
	h.wantStarts(h.token, 2)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim still waits on wake %+v after its turn, want none: the report's later place is given up, not run", *held)
	}
}

func TestTheBootsReplayMovesNoRelaunchOutsideItsRule(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		paused bool
		early  bool
	}{
		{name: "a place behind the report's"},
		{name: "a place let out an interval or more ago", early: true},
		{name: "a launch the pause's gate holds", paused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := pacedHarness(t, wakeRate)
			h.reach(StateReady)
			queueAhead(h, 1)
			dead := h.locator()
			h.observe(runtime.Gone)
			flag := &pauseFlag{}
			stops := &stopTransaction{store: h.store}
			h.deps.Paused, h.deps.PauseStopped = flag.Paused, stops.PauseStopped
			h.restart()
			pacer := h.deps.WakePace.Pacer
			var carried *wakepace.Place
			if row.early {
				carried = pacer.Join(wakepace.First)
				h.advance(wakeInterval)
			}
			queueAhead(h, 1)
			firstAhead(pacer, 3)
			if row.paused {
				flag.set(7)
			}
			h.must(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}})
			waiting := h.m.View().WakeWaiting
			if row.paused != (waiting == nil) {
				t.Fatalf("the report's relaunch publishes wake %+v with the project paused %v, want one only where no pause holds it", waiting, row.paused)
			}
			if carried == nil {
				carried = pacer.Join(wakepace.First)
			}

			h.must(RecordedDeath{Claim: h.token, Generation: h.claim().Generation, Place: carried})

			if got := h.m.View().WakeWaiting; (got == nil) != (waiting == nil) || got != nil && *got != *waiting {
				t.Fatalf("the claim names wake %+v after the replay, want the report's %+v: the replay moves nothing outside its rule", got, waiting)
			}
			if _, out := carried.Let(); !out && !carried.Estimate().IsZero() {
				t.Fatalf("the carried place still waits, due %s, want it given up by the replay that did not take it", carried.Estimate())
			}
			h.advance(2 * wakeInterval)
			h.wantStarts(h.token, 1)
		})
	}
}

func TestTheProcessAWaitingLaunchReplacesIsNotProbedInsideTheWait(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateWorking)
	firstAhead(h.deps.WakePace.Pacer, 4)
	h.observe(runtime.Gone)
	h.wantWaitingWake(WakeLaunch)
	place := h.m.wake.place

	h.rt.ScriptProbe(fake.ProbeResult{Err: errors.New("the node the pod ran on is unreachable")})
	h.must(StreamClosed{Claim: h.token})

	h.wantCalls("Probe", 0)
	if _, armed := h.m.timers[TimerProbe]; armed {
		t.Fatal("the closed connection armed the probe interval inside the wait, want nothing of the process the launch replaces")
	}

	h.advance(testProbe)

	h.wantCalls("Probe", 0)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	if h.m.wake == nil || h.m.wake.place != place {
		t.Fatalf("the claim holds wake %+v, want the wake it held, at the same place: nothing it met took a second place", h.m.wake)
	}
	h.wantStarts(h.token, 1)

	h.advanceToTurn(h.m)

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
}

func queueAhead(h *harness, n int) {
	h.t.Helper()
	for i := range n {
		h.mustPostTo(h.machineFor(wakeClaim(waveToken(i), StateQueued)), RequestSpawn{Claim: waveToken(i)})
	}
}

func (h *harness) advanceToTurn(m *Machine) {
	h.t.Helper()
	m.mu.Lock()
	waiting := m.wake
	m.mu.Unlock()
	if waiting == nil || waiting.place == nil {
		h.t.Fatalf("%s holds no wake waiting in the pacing", m.View().Token)
	}
	for range 100 {
		m.mu.Lock()
		held, due := m.wake == waiting, waiting.due()
		m.mu.Unlock()
		if !held {
			return
		}
		h.clock.Advance(max(0, due.Sub(h.clock.Now())))
		testwait.Returns(h.t, "the decisions in flight of "+string(m.Published().Token)+"'s machine to end", m.Wait)
	}
	h.t.Fatalf("%s's wake did not run within a hundred turns of the pacing", m.View().Token)
}

func TestAWakeWhoseTreeCleanupWasReservedWhileItWaitedLaunchesNothing(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	second := h.machineFor(wakeClaim(secondToken, StateSuspended))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(second, RequestRuleResume{Claim: secondToken, Reason: "it owns its issue's phase"})
	if got := second.Claim(); got.State != StateLaunching || got.Locator != nil {
		t.Fatalf("the claim whose wake waits is %s recording %+v, want %s recording no process", got.State, got.Locator, StateLaunching)
	}
	second.deps.Store = &refusableCheckLaunchStore{memStore: h.store, refuse: true}

	h.clock.Advance(wakeInterval + wakePart)
	testwait.Returns(t, "the second machine's decisions in flight to end", second.Wait)

	h.wantStarts(secondToken, 0)
	if got := second.Claim(); got.State != StateSuspended || got.SuspendedBy != SuspendedByDaemon {
		t.Fatalf("the claim whose tree cleanup was reserved while its wake waited is %s suspended by %q, want %s by %q: the close retires it",
			got.State, got.SuspendedBy, StateSuspended, SuspendedByDaemon)
	}
	if got := second.Claim(); got.Session == "" {
		t.Fatal("the suspended claim records no session, want the one the tree's close reaps")
	}
}

type unansweredCheckLaunchStore struct {
	*memStore
	failing bool
}

func (s *unansweredCheckLaunchStore) CheckLaunch(ctx context.Context, c Claim) error {
	if s.failing {
		return fmt.Errorf("check the launch of %s: the store did not answer", c.Token)
	}
	return s.memStore.CheckLaunch(ctx, c)
}

func TestALaunchRefusedAtItsTurnLeavesItsBootingProcessWatched(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateShimConnected)
	booting := h.locator()
	store := &unansweredCheckLaunchStore{memStore: h.store}
	h.m.deps.Store = store

	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	for _, kind := range []TimerKind{TimerBoot, TimerRegistration} {
		if _, armed := h.m.timers[kind]; armed {
			t.Fatalf("the park left the %s timer of the process the launch replaces armed, want it disarmed", kind)
		}
	}

	store.failing = true
	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateShimConnected)
	h.wantStarts(h.token, 1)
	h.wantBudgets(Budgets{})
	if got := h.claim(); got.Locator == nil || *got.Locator != booting {
		t.Fatalf("the claim records %+v, want the booting process the refused launch kept, %+v", got.Locator, booting)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim names wake %+v, want none: the turn ran and its launch was refused", held)
	}
	for _, kind := range []TimerKind{TimerBoot, TimerRegistration} {
		if _, armed := h.m.timers[kind]; !armed {
			t.Fatalf("the %s timer of the kept process is not armed, want the refusal watching it again", kind)
		}
	}

	store.failing = false
	h.advance(deadline)

	h.wantCalls("Suspend", 1)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantStarts(h.token, 2)
}

// The third timer the same refusal hands back: the bound a published task waits for its take on
// (taskPublished). The park takes it with the rest of the process's timers (waitOnMachine)
// because the launch would replace the process that holds the card anyway, and a refusal at that
// turn keeps both the process and the publication — so without the bound armed again
// (watchAgain) an agent that never takes the card would leave that task pending for ever, where
// an unpaced daemon's refusal leaves it charged and published again (noTake).
// publication, so nothing is charged past the wait, which this test reads at the budgets.
func TestALaunchRefusedAtItsTurnBindsTheTakeItsPublishedTaskAwaits(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	store := &unansweredCheckLaunchStore{memStore: h.store}
	h.m.deps.Store = store

	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan", Row: 7})
	published := h.wantPrompts(1)[0].DeliveryID
	if _, awaiting := h.m.timers[TimerTurn]; !awaiting {
		t.Fatal("the published task waits for its take on nothing, want the bound armed")
	}
	h.m.deps.PluginContract = 25
	h.m.deps.PluginRelaunchable = true

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	waiting := h.wantWaitingWake(WakePluginRefresh)
	if _, awaiting := h.m.timers[TimerTurn]; awaiting {
		t.Fatal("the park left the turn bound of the process the launch replaces armed, want it disarmed")
	}

	store.failing = true
	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateReady)
	h.wantStarts(h.token, 1)
	if _, awaiting := h.m.timers[TimerTurn]; !awaiting {
		t.Fatal("the publication the refusal kept waits for its take on nothing, want the bound armed again")
	}

	// No card of it is taken within the bound, so it is charged as a missed turn.
	h.advance(testRPC)

	h.wantBudgets(Budgets{PromptFailures: 1})
	if p := h.pending(); p.ID != published || p.DeliveredAt.IsZero() {
		t.Fatalf("the task is %+v, want %s kept under its id with its read mark, past the bound of its take", p, published)
	}
}

func workingOverTheProcessItsRefusedRelaunchKept(t *testing.T) (*harness, runtime.Locator) {
	t.Helper()
	h := pacedHarness(t, wakeRate)
	h.reach(StateWorking)
	dead := h.locator()
	store := &unansweredCheckLaunchStore{memStore: h.store}
	h.m.deps.Store = store

	h.observe(runtime.Gone)
	waiting := h.wantWaitingWake(WakeLaunch)
	store.failing = true
	h.advance(waiting.At.Sub(h.clock.Now()))
	store.failing = false

	h.wantState(StateWorking)
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim names wake %+v, want none: the turn ran and its launch was refused", held)
	}
	if got := h.claim(); got.Locator == nil || *got.Locator != dead || !got.ProcessGone {
		t.Fatalf("the refused claim records %+v with ProcessGone %v, want the dead process it kept, %+v, reported gone",
			got.Locator, got.ProcessGone, dead)
	}
	return h, dead
}

func TestARelaunchRefusedAtItsTurnLeavesTheClaimRecordingWhatBecameOfItsProcess(t *testing.T) {
	t.Parallel()
	h, dead := workingOverTheProcessItsRefusedRelaunchKept(t)

	view := h.m.View()
	if !view.ProcessGone {
		t.Fatal("the refused claim reports nothing of its process, want the gone verdict that raised the relaunch")
	}
	if view.Compacting || view.SuspensionHeld || view.WakeWaiting != nil || view.State != StateWorking {
		t.Fatalf("the claim is %s reporting Compacting %v, a suspension held %v and wake %+v; want the four a claim in a turn reads",
			view.State, view.Compacting, view.SuspensionHeld, view.WakeWaiting)
	}
	if got := view.Locator; got == nil || *got != dead {
		t.Fatalf("the claim records %+v, want the dead process the refusal kept, %+v", got, dead)
	}
}

func TestWhatTheRuntimeLastReportedOfTheKeptProcessGoesWithEveryPathThatChangesIt(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name string
		run  func(t *testing.T, h *harness, dead runtime.Locator)
		want bool
	}{
		{"the relaunch the next report of the process raises", func(t *testing.T, h *harness, _ runtime.Locator) {
			h.observe(runtime.Gone)
			waiting := h.wantWaitingWake(WakeLaunch)
			h.advance(waiting.At.Sub(h.clock.Now()))
			h.relaunched()
		}, false},
		{"a report that finds the process alive after all", func(t *testing.T, h *harness, _ runtime.Locator) {
			h.observe(runtime.Alive)
		}, false},
		{"a report that finds it at a stale address", func(t *testing.T, h *harness, dead runtime.Locator) {
			h.observe(runtime.StaleAddress)
			h.wantWaitingWake(WakeLaunch)
			if got := h.claim().Locator; got == nil || *got != dead {
				t.Fatalf("the claim records %+v, want the process the repoint's launch replaces at its turn, %+v", got, dead)
			}
		}, false},
		{"a runtime that could not answer", func(t *testing.T, h *harness, _ runtime.Locator) {
			h.observe(runtime.Uncertain)
		}, true},
	} {
		t.Run(path.name, func(t *testing.T) {
			h, dead := workingOverTheProcessItsRefusedRelaunchKept(t)

			path.run(t, h, dead)

			if got := h.claim().ProcessGone; got != path.want {
				t.Fatalf("the claim reports ProcessGone %v, want %v", got, path.want)
			}
		})
	}
}

func TestADeathReportedWhileALaunchWaitsItsTurnIsRecordedForTheClaimItMayLeave(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateWorking)
	dead := h.locator()
	store := &unansweredCheckLaunchStore{memStore: h.store}
	h.m.deps.Store = store

	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	if h.claim().ProcessGone {
		t.Fatal("the claim reports its process gone after a verdict that found it alive at a stale address")
	}

	h.observe(runtime.Gone)

	if !h.claim().ProcessGone {
		t.Fatal("the claim reports nothing of the process that died under the park, want the gone verdict recorded")
	}
	if got := h.m.View().WakeWaiting; got == nil || got.Kind != WakeLaunch {
		t.Fatalf("the claim's waiting wake is %+v, want the parked relaunch the death did not touch", got)
	}

	store.failing = true
	h.advance(waiting.At.Sub(h.clock.Now()))
	store.failing = false

	h.wantState(StateWorking)
	if got := h.claim(); got.Locator == nil || *got.Locator != dead || !got.ProcessGone {
		t.Fatalf("the refused claim records %+v with ProcessGone %v, want the dead process it kept, %+v, reported gone",
			got.Locator, got.ProcessGone, dead)
	}
	if got := h.m.View().WakeWaiting; got != nil {
		t.Fatalf("the claim names wake %+v, want none: the turn ran and its launch was refused", got)
	}
}

func TestARefusalOutsideAWakeArmsNoTimerTheFenceHasFired(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateShimConnected)
	store := &unansweredCheckLaunchStore{memStore: h.store, failing: true}
	h.m.deps.Store = store

	h.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone}, fake.ProbeResult{Kind: runtime.Gone})
	h.advance(testBoot)

	h.wantCalls("Probe", 1)
	h.wantStarts(h.token, 1)
	h.wantBudgets(Budgets{})
	if _, armed := h.m.timers[TimerBoot]; armed {
		t.Error("the boot interval that fired into the refusal is armed again, want it left where the fence dropped it")
	}
	if _, armed := h.m.timers[TimerRegistration]; !armed {
		t.Fatal("the registration deadline is not armed, want the watch the refusal never took from the claim")
	}

	h.advance(testBoot)

	h.wantCalls("Probe", 1)
	h.wantBudgets(Budgets{})
	if _, armed := h.m.timers[TimerBoot]; armed {
		t.Fatal("the boot interval is armed a boot interval later, want nothing of the dead process probing it while the refusal lasts")
	}
}

func TestAStalePluginRelaunchRefusedAtItsTurnLeavesNoMarkBehind(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.m.deps.PluginContract = 25
	h.m.deps.PluginRelaunchable = true
	store := &unansweredCheckLaunchStore{memStore: h.store}
	h.m.deps.Store = store

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	waiting := h.wantWaitingWake(WakePluginRefresh)
	if got := h.claim(); got.PluginRelaunchFor != 0 {
		t.Fatalf("the claim whose stale-plugin relaunch waits is marked for %d, want 0: its launch has not run", got.PluginRelaunchFor)
	}

	store.failing = true
	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateReady)
	h.wantStarts(h.token, 1)
	if got := h.claim(); got.PluginRelaunchFor != 0 {
		t.Fatalf("the claim is marked for %d after its relaunch was refused, want 0: that relaunch started no process", got.PluginRelaunchFor)
	}

	store.failing = false
	err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: 24})

	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(24, 25) {
		t.Fatalf("the re-registration after the refused relaunch = %v, want the stale-plugin refusal naming 24 and 25", err)
	}
	h.wantBudgets(Budgets{})

	again := h.wantWaitingWake(WakeLaunch)
	h.advance(again.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 2)
	h.wantBudgets(Budgets{})
	if got := h.claim(); got.PluginRelaunchFor != 25 {
		t.Fatalf("the claim after the relaunch that ran is marked for %d, want 25", got.PluginRelaunchFor)
	}
}

func TestARefusedRelaunchOnTheChargedPathKeepsTheMarkOfTheRelaunchThatRan(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.m.deps.PluginContract = 25
	h.m.deps.PluginRelaunchable = true
	store := &unansweredCheckLaunchStore{memStore: h.store}
	h.m.deps.Store = store

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	waiting := h.wantWaitingWake(WakePluginRefresh)
	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 2)
	h.wantBudgets(Budgets{})
	if got := h.claim(); got.PluginRelaunchFor != 25 {
		t.Fatalf("the claim after the relaunch that ran is marked for %d, want 25", got.PluginRelaunchFor)
	}

	h.connect()
	store.failing = true
	staleRegister := RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: 24}
	if err := h.handle(staleRegister); err == nil {
		t.Fatal("the registration whose charged relaunch the store could not answer = nil, want the refusal")
	}

	h.wantStarts(h.token, 2)
	h.wantBudgets(Budgets{})
	if got := h.claim(); got.PluginRelaunchFor != 25 {
		t.Errorf("the claim after the refused charged relaunch is marked for %d, want the 25 the relaunch that ran left: the refusal relaunched nothing",
			got.PluginRelaunchFor)
	}

	store.failing = false
	err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: 24})

	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(24, 25) {
		t.Fatalf("the registration after the store answered again = %v, want the stale-plugin refusal naming 24 and 25", err)
	}
	h.wantBudgets(Budgets{LaunchFailures: 1})
}

func TestARefusedRetryOfAProcesslessClaimKeepsItsPluginMark(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	failed := wakeClaim(secondToken, StateFailed)
	failed.Failure = "launch failures ran out"
	failed.PluginRelaunchFor = h.deps.PluginContract
	retried := h.machineFor(failed)
	retried.deps.Store = &unansweredCheckLaunchStore{memStore: h.store, failing: true}

	if err := h.postTo(retried, RequestRetry{Claim: secondToken}); err == nil {
		t.Fatal("the retry whose lifecycle check the store could not answer = nil, want the refusal")
	}

	h.wantStarts(secondToken, 0)
	if got := retried.Claim(); got.PluginRelaunchFor != h.deps.PluginContract {
		t.Fatalf("the failed claim after its refused retry is marked for %d, want the %d its last relaunch left: the retry relaunched nothing",
			got.PluginRelaunchFor, h.deps.PluginContract)
	}
}

func TestAnOperatorsDeliveryNeverWaitsForATurn(t *testing.T) {
	t.Parallel()
	const task = "look at the production check"
	h := pacedHarness(t, wakeRate)
	suspended := h.machineFor(wakeClaim(secondToken, StateSuspended))
	parked := h.machineFor(wakeClaim(thirdToken, StateSuspended))
	behind := h.machineFor(wakeClaim(waveToken(0), StateQueued))

	h.must(RequestSpawn{Claim: h.token})
	h.mustPostTo(parked, RequestRuleResume{Claim: thirdToken, Reason: "it owns its issue's phase"})

	h.mustPostTo(suspended, RequestDeliver{Claim: secondToken, Task: task})
	h.mustPostTo(parked, RequestDeliver{Claim: thirdToken, Task: task})

	for _, token := range []claim.Token{secondToken, thirdToken} {
		h.wantStarts(token, 1)
		h.wantWakeLine(token, "kind=launch", "waited=false", "paced=false")
	}
	for _, m := range []*Machine{suspended, parked} {
		got := m.Claim()
		if got.State != StateLaunching || got.Pending == nil || got.Pending.Task != task {
			t.Fatalf("the claim the operator's task reached is %s holding %+v, want %s holding that task: it launches where the task arrives",
				got.State, got.Pending, StateLaunching)
		}
		if held := m.View().WakeWaiting; held != nil {
			t.Fatalf("%s names wake %+v, want none: an operator's task waits for no turn", got.Token, held)
		}
	}

	h.mustPostTo(behind, RequestSpawn{Claim: waveToken(0)})
	h.clock.Advance(2 * (wakeInterval + wakePart))
	testwait.Returns(t, "the behind machine's decisions in flight to end", behind.Wait)

	h.wantStarts(waveToken(0), 1)
	h.wantWakeLine(waveToken(0), "kind=launch", "waitedFor="+(wakeInterval+wakePart).String())
}

func TestAnOperatorsDeliveryOverAParkedLaunchRunsThatLaunchNow(t *testing.T) {
	t.Parallel()
	const task = "look at the production check"
	h := pacedHarness(t, wakeRate)
	behind := h.machineFor(wakeClaim(waveToken(0), StateQueued))
	h.reach(StateReady)
	replaced := h.locator()

	h.observe(runtime.StaleAddress)
	h.wantWaitingWake(WakeLaunch)
	h.mustPostTo(behind, RequestSpawn{Claim: waveToken(0)})
	if got := h.claim(); got.State != StateReady || got.Locator == nil {
		t.Fatalf("the claim whose relaunch waits is %s recording %+v, want %s recording the process it still runs",
			got.State, got.Locator, StateReady)
	}

	h.advance(wakePart)
	h.must(RequestDeliver{Claim: h.token, Task: task})

	h.wantPrompts(0)
	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != replaced {
		t.Fatalf("the launch the operator's task ran replaced %+v, want the process the gate left running, %+v",
			resume.Previous, replaced)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim names wake %+v, want none: an operator's task waits for no turn", held)
	}
	if p := h.pending(); p.Task != task || !p.DeliveredAt.IsZero() {
		t.Fatalf("the task is %+v, want %q queued unread: it goes to the process this launch starts", p, task)
	}
	h.wantWakeLine(h.token, "kind=launch", "waited=true", "waitedFor="+wakePart.String(), "paced=false")

	h.relaunched()

	sent := h.wantPrompts(1)
	if sent[0].Message != task {
		t.Fatalf("the prompts are %+v, want the operator's task at the process the launch started", sent)
	}

	h.clock.Advance(2 * (wakeInterval + wakePart))
	testwait.Returns(t, "the behind machine's decisions in flight to end", behind.Wait)

	h.wantStarts(waveToken(0), 1)
	h.wantWakeLine(waveToken(0), "kind=launch", "waitedFor="+(wakeInterval+wakePart).String())
}

func TestAnOperatorsDeliveryTheClaimRefusesRunsNoParkedRelaunch(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateWorking)
	dead := h.locator()

	h.observe(runtime.Gone)
	waiting := h.wantWaitingWake(WakeLaunch)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	took := h.pending()

	err := h.handle(RequestDeliver{Claim: h.token, Task: "look at the production check"})

	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("the operator's task over a claim already holding one = %v, want %v", err, ErrDeliveryPending)
	}
	h.wantState(StateWorking)
	h.wantStarts(h.token, 1)
	h.wantWakeDueAt(waiting)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	if got := h.claim(); got.Locator == nil || *got.Locator != dead {
		t.Fatalf("the claim records %+v, want the process it found dead, %+v: a refused task replaces nothing", got.Locator, dead)
	}
	if p := h.pending(); p.ID != took.ID || p.Task != took.Task {
		t.Fatalf("the pending task is %+v, want the one the death took back, %+v: the refused task queued nothing", p, took)
	}

	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}})

	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
	h.wantStarts(h.token, 1)
	h.wantWakeDueAt(waiting)

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	h.wantBudgets(Budgets{LaunchFailures: 1, Deaths: 1})
}

func TestAnOperatorsDeliveryReplacingTheLaddersTaskRunsTheParkedLaunchNow(t *testing.T) {
	t.Parallel()
	const task = "look at the production check"
	h := pacedHarness(t, wakeRate)
	h.reach(StateWorking)
	replaced := h.locator()

	h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
	h.reportActivity()
	owed := h.pending()
	if !h.m.replaceable(&owed) {
		t.Fatalf("the task the provider error took back is %+v, want one a newer task replaces: this test needs the ladder's wait", owed)
	}

	h.observe(runtime.StaleAddress)
	h.wantWaitingWake(WakeLaunch)

	h.advance(wakePart)
	h.must(RequestDeliver{Claim: h.token, Task: task})

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	if resume := h.wantCalls("Resume", 1)[0]; resume.Previous == nil || *resume.Previous != replaced {
		t.Fatalf("the launch the operator's task ran replaced %+v, want the process the gate left running, %+v",
			resume.Previous, replaced)
	}
	if held := h.m.View().WakeWaiting; held != nil {
		t.Fatalf("the claim names wake %+v, want none: an operator's task waits for no turn", held)
	}
	if p := h.pending(); p.Task != task || p.ID == owed.ID || p.ProviderErrorRetries != 0 {
		t.Fatalf("the task is %+v, want the operator's %q queued in place of the owed one, with a ladder of its own", p, task)
	}
	if _, armed := h.m.timers[TimerPromptRetry]; armed {
		t.Error("the ladder's wait is still armed for a task the claim no longer holds")
	}
	h.wantWakeLine(h.token, "kind=launch", "waited=true", "waitedFor="+wakePart.String(), "paced=false")

	// Only the owed task was ever published; the operator's goes at the ready of the process this
	h.wantPrompts(1)
	h.relaunched()

	sent := h.wantPrompts(2)
	if sent[1].Message != task {
		t.Fatalf("the prompts are %+v, want the operator's task at the process the launch started", sent)
	}
}

func TestAnOperatorsDeliveryOverAParkedRelaunchNeverReachesTheDeadProcess(t *testing.T) {
	t.Parallel()
	const task = "look at the production check"
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	dead := h.locator()

	h.observe(runtime.Gone)
	h.wantWaitingWake(WakeLaunch)
	h.wantBudgets(Budgets{LaunchFailures: 1})

	h.must(RequestDeliver{Claim: h.token, Task: task})

	h.wantPrompts(0)
	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	if p := h.pending(); p.Task != task || !p.DeliveredAt.IsZero() {
		t.Fatalf("the task is %+v, want %q queued unread: the process it would have reached is dead", p, task)
	}

	h.must(RuntimeObservation{Observation: runtime.Observation{Locator: dead, Kind: runtime.Gone, At: h.clock.Now()}})

	h.wantBudgets(Budgets{LaunchFailures: 1})

	h.relaunched()

	sent := h.wantPrompts(1)
	if sent[0].Message != task {
		t.Fatalf("the prompts are %+v, want the operator's task at the process the relaunch started", sent)
	}
}

func TestAnOperatorsDeliveryOverAParkedLaunchArmsTheNextProcessesTimers(t *testing.T) {
	t.Parallel()
	const task = "look at the production check"
	h := pacedHarness(t, wakeRate)
	h.reach(StateShimConnected)
	booting := h.locator()

	h.observe(runtime.StaleAddress)
	h.wantWaitingWake(WakeLaunch)
	for _, kind := range []TimerKind{TimerBoot, TimerRegistration} {
		if _, armed := h.m.timers[kind]; armed {
			t.Fatalf("the park left the %s timer of the process the launch replaces armed, want it disarmed", kind)
		}
	}

	h.must(RequestDeliver{Claim: h.token, Task: task})

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	h.wantCalls("Spawn", 2)
	if got := h.claim(); got.Locator == nil || *got.Locator == booting {
		t.Fatalf("the claim records %+v, want a process of its own rather than the booting one the launch let go, %+v",
			got.Locator, booting)
	}
	for _, kind := range []TimerKind{TimerBoot, TimerRegistration} {
		if _, armed := h.m.timers[kind]; !armed {
			t.Fatalf("the %s timer of the process the launch started is not armed, want the launch watching it", kind)
		}
	}

	h.advance(deadline)

	h.wantBudgets(Budgets{LaunchFailures: 1})
	h.wantStarts(h.token, 3)
}

func TestAnOperatorsDeliveryOverAHeldSuspensionLeavesTheLaunchParked(t *testing.T) {
	t.Parallel()
	const task = "look at the production check"
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: h.token})

	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	if err := h.handle(RequestSuspend{Claim: h.token, Reason: "its issue left the workflow", By: SuspendedByDaemon}); !suspensionHeld(err) {
		t.Fatalf("the suspend of a claim in a turn answered %v, want the hold for the turn's end", err)
	}

	h.must(RequestDeliver{Claim: h.token, Task: task})

	h.wantState(StateWorking)
	h.wantStarts(h.token, 1)
	h.wantWakeDueAt(waiting)
	if got := h.claim(); !got.SuspensionHeld {
		t.Fatal("the claim holds no suspension, want the one it was handed: an operator's task does not end it")
	}
	if p := h.pending(); p.Task != task || !p.DeliveredAt.IsZero() {
		t.Fatalf("the task is %+v, want %q queued unread: a claim holding a suspension is handed nothing", p, task)
	}
}

func TestADeliveryTheTableIgnoresRunsNoParkedLaunch(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)

	h.observe(runtime.StaleAddress)
	waiting := h.wantWaitingWake(WakeLaunch)
	h.m.claim.State = StateLaunchUncertain

	err := h.handle(RequestDeliver{Claim: h.token, Task: "look at the production check"})

	var refusal *RefusedError
	if !errors.As(err, &refusal) || refusal.State != StateLaunchUncertain {
		t.Fatalf("the delivery the table ignores = %v, want the refusal of %s", err, StateLaunchUncertain)
	}
	h.wantStarts(h.token, 1)
	h.wantWakeDueAt(waiting)
}

func TestAReRegistrationInsideAStalePluginRelaunchsWaitIsChargedNothing(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.m.deps.PluginContract = 25
	h.m.deps.PluginRelaunchable = true

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})

	waiting := h.wantWaitingWake(WakePluginRefresh)
	if got := h.claim(); got.State != StateReady || got.PluginRelaunchFor != 0 {
		t.Fatalf("the claim whose stale-plugin relaunch waits is %s marked for %d, want %s marked for 0: its launch has not run",
			got.State, got.PluginRelaunchFor, StateReady)
	}

	err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: 24})

	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(24, 25) {
		t.Fatalf("the re-registration inside the wait = %v, want the stale-plugin refusal naming 24 and 25", err)
	}
	h.wantBudgets(Budgets{})
	h.wantStarts(h.token, 1)
	h.wantWakeDueAt(waiting)

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	h.wantBudgets(Budgets{})
	if got := h.claim(); got.PluginRelaunchFor != 25 {
		t.Fatalf("the claim after the turn that replaced its process is marked for %d, want 25", got.PluginRelaunchFor)
	}
}

func TestAStalePluginRelaunchThatRunsMarksTheClaim(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.reach(StateReady)
	h.m.deps.PluginContract = 25
	h.m.deps.PluginRelaunchable = true

	h.must(StalePlugin{Claim: h.token, Trigger: "sweep"})
	waiting := h.wantWaitingWake(WakePluginRefresh)
	if got := h.claim(); got.PluginRelaunchFor != 0 {
		t.Fatalf("the claim whose stale-plugin relaunch waits is marked for %d, want 0: its launch has not run", got.PluginRelaunchFor)
	}

	h.advance(waiting.At.Sub(h.clock.Now()))

	h.wantStarts(h.token, 2)
	if got := h.claim(); got.PluginRelaunchFor != 25 {
		t.Fatalf("the claim after the relaunch that replaced its process is marked for %d, want 25", got.PluginRelaunchFor)
	}
	if stored := h.store.load(h.token); stored.PluginRelaunchFor != 25 {
		t.Fatalf("the store holds the claim marked for %d, want 25: the launch's own write carries the mark",
			stored.PluginRelaunchFor)
	}

	h.connect()
	err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session,
		SessionFile: sessionFile, CapabilityHash: []byte("capability"), PluginContract: 24})

	var refusal claim.Refusal
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(24, 25) {
		t.Fatalf("the registration of the relaunched process = %v, want the stale-plugin refusal naming 24 and 25", err)
	}
	h.wantBudgets(Budgets{LaunchFailures: 1})
}

func TestAStalePluginRelaunchAHeldSuspensionEndsMarksNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateWorking)
	h.m.deps.PluginContract = 25
	h.m.deps.PluginRelaunchable = true

	if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); !suspensionHeld(err) {
		t.Fatalf("the suspend of a claim in a turn = %v, want the hold", err)
	}
	h.rt.FailSuspend(errBoom)
	if err := h.handle(StreamTurnEnd{Claim: h.token}); err == nil {
		t.Fatal("the turn's end ran the held suspension; this test needs a stop the runtime refuses")
	}
	if h.m.held == nil {
		t.Fatal("the suspension is no longer held; this test needs one held over a live process")
	}

	h.store.fail("PutClaim", errBoom)
	if err := h.handle(StalePlugin{Claim: h.token, Trigger: "sweep"}); !errors.Is(err, errBoom) {
		t.Fatalf("the stale-plugin relaunch whose suspension could not be written = %v, want the store's refusal", err)
	}
	h.store.fail("PutClaim", nil)

	got := h.claim()
	if got.State != StateSuspended || got.Locator != nil {
		t.Fatalf("the claim is %s recording %+v, want suspended with its process let go", got.State, got.Locator)
	}
	if got.PluginRelaunchFor != 0 {
		t.Fatalf("the suspended claim is marked for %d, want 0: its relaunch replaced no process", got.PluginRelaunchFor)
	}
	h.wantCalls("Resume", 0)
}

func suspensionHeld(err error) bool { return errors.Is(err, ErrSuspendHeld) }
