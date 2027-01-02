package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAResumeOfAMissingSessionStartsFreshUnchargedAndReportsTheLoss(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	var reported []Claim
	var details []string
	h.deps.SessionLost = func(c Claim, _ SessionLoss, detail string) {
		reported = append(reported, c)
		details = append(details, detail)
	}
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateIdle)
	h.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: no OMP session anywhere", testToken, runtime.ErrSessionFileMissing)})

	h.observe(runtime.Gone)

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	spawn := h.wantCalls("Spawn", 2)[1]
	if spawn.Spec.ResumeSessionFile != "" {
		t.Errorf("the fresh start is %+v, want it to resume nothing", spawn.Spec)
	}
	if c := h.claim(); c.Session != "" || c.SessionFile != "" {
		t.Errorf("claim %+v after the lost session, want it recording none", c)
	}
	built := h.specs.last(t)
	if built.SessionLost != SessionLossGone {
		t.Error("the fresh agent's spec was built for a claim that does not know its session was lost")
	}
	if len(reported) != 1 {
		t.Fatalf("the loss was reported %d times, want once", len(reported))
	}
	if !strings.Contains(details[0], session) || !strings.Contains(details[0], "no session store") {
		t.Errorf("the loss was reported as %q, want it to name the session and why", details[0])
	}
}

func TestAMissingSessionThatNeverHadATurnIsNotReportedLost(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		diesIn []ClaimState
		want   []int
	}{
		"each process ends before its first turn":            {diesIn: []ClaimState{StateReady, StateReady}, want: []int{0, 0}},
		"the second session had a turn":                      {diesIn: []ClaimState{StateReady, StateIdle}, want: []int{0, 1}},
		"only the session before the missing one had a turn": {diesIn: []ClaimState{StateIdle, StateReady}, want: []int{1, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			reported := 0
			h.deps.SessionLost = func(Claim, SessionLoss, string) { reported++ }
			h.store.PutClaim(h.ctx, queuedClaim())
			h.start(queuedClaim())
			for i, state := range tc.diesIn {
				h.reach(state)
				h.clock.Advance(time.Second)
				h.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w", testToken, runtime.ErrSessionFileMissing)})
				h.observe(runtime.Gone)
				h.wantCalls("Resume", i+1)
				h.wantCalls("Spawn", i+2)
				h.wantState(StateLaunching)
				if reported != tc.want[i] {
					t.Fatalf("after process %d, which ended in the state %s, %d lost sessions were reported, want %d", i+1, state, reported, tc.want[i])
				}
				h.clock.Advance(time.Second)
			}
		})
	}
}

func TestASessionHadATurnWhenOneBeganOrEndedInIt(t *testing.T) {
	t.Parallel()
	before, left, after := epoch, epoch.Add(time.Minute), epoch.Add(time.Hour)
	for name, tc := range map[string]struct {
		start, end, left time.Time
		want             bool
	}{
		"no turn yet":                            {},
		"no turn since the session before":       {start: before, end: before, left: left},
		"its first turn is open":                 {start: after, end: before, left: left, want: true},
		"its turn kept the start of an open one": {start: before, end: after, left: left, want: true},
		"the claim's first session":              {start: before, end: before, want: true},
	} {
		c := Claim{LastTurnStart: tc.start, LastTurnEnd: tc.end, Abandoned: AbandonedSession{At: tc.left}}
		if got := c.sessionHadTurn(); got != tc.want {
			t.Errorf("%s: had a turn %t, want %t", name, got, tc.want)
		}
	}
}

func TestAStartTheSessionStoreCannotAnswerWaitsAndIsReportedHourly(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	var faults []string
	h.deps.SessionStoreFault = func(_ Claim, detail string) { faults = append(faults, detail) }
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateIdle)
	storeDown := fmt.Errorf("resume %s: %w: dial tcp: connection refused", testToken, runtime.ErrSessionStore)
	h.rt.OnResume = func(context.Context) error { return storeDown }

	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); !errors.Is(err, runtime.ErrSessionStore) {
		t.Fatalf("the death's relaunch answered %v, want the store's refusal", err)
	}

	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	c := h.claim()
	if c.Session != session || c.SessionFile != sessionFile {
		t.Fatalf("claim %+v after the store fault, want its session kept", c)
	}
	if !strings.Contains(c.LastStartFailure, "connection refused") {
		t.Errorf("the claim records the failed start as %q, want the store's own refusal", c.LastStartFailure)
	}
	if len(faults) != 1 {
		t.Fatalf("the store fault was reported %d times, want once at the first start that met it", len(faults))
	}

	h.advance(sessionStoreRetry)
	h.wantCalls("Resume", 2)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	if len(faults) != 1 {
		t.Fatalf("the store fault was reported %d times within the hour, want once", len(faults))
	}
	if resumed := h.calls("Resume")[1]; resumed.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("the retry is %+v, want the same session %s", resumed.Spec, sessionFile)
	}

	h.advance(sessionStoreReport)
	if len(faults) != 2 {
		t.Fatalf("the store fault was reported %d times after an hour of retries, want twice", len(faults))
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
}

func TestASuspendOfAStartingWorkerStopsTheStartAndChargesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	started, cut := make(chan struct{}), make(chan error, 1)
	h.rt.OnResume = func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		cut <- ctx.Err()
		return ctx.Err()
	}

	dying := make(chan error, 1)
	go func() {
		dying <- h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
	}()
	testwait.Receive(t, "the relaunch at the runtime", started)

	suspended := make(chan error, 1)
	go func() {
		suspended <- h.handle(RequestEnd{Claim: testToken, Reason: "the daemon suspended it"})
	}()
	if err := testwait.Receive(t, "the start's cut", cut); err == nil {
		t.Fatal("the start ran to completion, want it cut short by the suspension")
	}
	testwait.Receive(t, "the relaunch decision", dying)
	if err := testwait.Receive(t, "the suspension decision", suspended); err != nil {
		t.Fatalf("the suspend answered %v, want the claim suspended", err)
	}
	h.rt.OnResume = nil

	h.wantState(StateQueued)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	if c := h.claim(); c.Session != session {
		t.Fatalf("claim %+v, want it suspended by the daemon with its session kept", c)
	}
}
