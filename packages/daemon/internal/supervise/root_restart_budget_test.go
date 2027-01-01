package supervise

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// rootRestartLimit is the launch failure limit of these tests: two failed launches of the hour fill it.
const rootRestartLimit = 2

// A root architect that the workflow starts again after a failure no failure budget counts, here a system prompt
// too large to launch at every launch, takes each such start as a failed launch of the hour once the start passes
// the launch hold. Once the hour holds as many as the limit, the next start is held until the oldest is an hour old,
// as INFRA-3570 holds an architect at the launch limit, so a failure that stays cannot start the architect again at
// once forever. The starts leave the claim's launch failures alone, which INFRA-3570 tells the issue about. The workflow's
// start of a child's architect that owns its acceptance after a failure there counts the same way. A retry with no
// outbox row, which a person or the controller asks now, and any other start of a child architect, such as the start
// of its child's next phase, count nothing.
func TestARootArchitectsStartsAfterAFailureNoBudgetCountsSpendItsLaunchBudget(t *testing.T) {
	t.Parallel()
	child := rootClaim()
	child.Token, child.Issue = "legion-legion-legion-209-architect", "LEGION-209"
	// after is what each of the three starts leaves: the failed launches of the hour, the launches in all (the first
	// launch is one), and whether the start waits in the launch hold.
	type after struct {
		hour, spawns int
		held         bool
	}
	for _, tc := range []struct {
		name         string
		claim        Claim
		row          func(start int) int64
		afterFailure bool
		want         []after
	}{
		{name: "the workflow's starts of a root architect", claim: rootClaim(), row: func(start int) int64 { return int64(start) },
			want: []after{{hour: 1, spawns: 2}, {hour: 2, spawns: 3}, {hour: 2, spawns: 3, held: true}}},
		{name: "the workflow's starts of a child architect that owns its acceptance", claim: child, row: func(start int) int64 { return int64(start) },
			afterFailure: true, want: []after{{hour: 1, spawns: 2}, {hour: 2, spawns: 3}, {hour: 2, spawns: 3, held: true}}},
		{name: "control: retries of a root architect with no outbox row", claim: rootClaim(), row: func(int) int64 { return 0 },
			want: []after{{hour: 0, spawns: 2}, {hour: 0, spawns: 3}, {hour: 0, spawns: 4}}},
		{name: "control: the workflow's other starts of a child architect", claim: child, row: func(start int) int64 { return int64(start) },
			want: []after{{hour: 0, spawns: 2}, {hour: 0, spawns: 3}, {hour: 0, spawns: 4}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			h.deps.Limits.LaunchFailures = rootRestartLimit
			h.token = tc.claim.Token
			if _, err := h.store.PutClaim(h.ctx, tc.claim); err != nil {
				t.Fatal(err)
			}
			h.start(tc.claim)
			for range len(tc.want) + 1 {
				h.rt.ScriptSpawn(fake.SpawnResult{Err: architectFrameRefusal()})
			}
			_ = h.handle(RequestSpawn{Claim: tc.claim.Token})
			h.wantState(StateFailed)
			h.wantBudgets(Budgets{})
			for i, want := range tc.want {
				start := i + 1
				_ = h.handle(RequestRetry{Claim: tc.claim.Token, Row: tc.row(start), AfterFailure: tc.afterFailure})
				got := h.claim()
				wake := h.m.View().WakeWaiting
				held := got.State == StateLaunching && wake != nil && wake.Kind == WakeLaunchHeld
				if res := (after{hour: len(got.LaunchFailureTimes), spawns: len(h.calls("Spawn")), held: held}); res != want || got.Budgets != (Budgets{}) {
					t.Fatalf("after start %d the claim is %s with %+v and budgets %+v, want %+v and nothing charged: a start counts as a failed "+
						"launch of the hour once it launches, and with %d of them in the hour the next start is held",
						start, got.State, res, got.Budgets, want, rootRestartLimit)
				}
				if want.held {
					continue
				}
				h.wantState(StateFailed)
				if strings.HasPrefix(got.Failure, LaunchFailuresRanOut) || !strings.Contains(got.Failure, "charged no launch failure") {
					t.Fatalf("after start %d the claim fails with %q, want the system prompt too large to launch alone", start, got.Failure)
				}
			}
		})
	}
}

// A root architect keeps its failed launches of the hour through ready, so a failure soon after each ready counts
// toward the hold of its starts. Here each of three provider errors that cannot clear fails the architect while it
// works, soon after its ready: with a limit of two, the starts after the first two failures launch at once and fill
// the hour, and the start after the third is held.
func TestARootArchitectsStartsAfterFailuresSoonAfterReadyFillTheHour(t *testing.T) {
	t.Parallel()
	h := workingClaimOf(t, rootClaim(), func(d *Deps) { d.Limits.LaunchFailures = rootRestartLimit })
	// after is what the start after each failure leaves: the failed launches of the hour, the launches in all (the
	// first launch is one; a start resumes the architect's session, so a launch is a Spawn or a Resume), and whether
	// the start waits in the launch hold.
	type after struct {
		hour, launches int
		held           bool
	}
	for i, want := range []after{{hour: 1, launches: 2}, {hour: 2, launches: 3}, {hour: 2, launches: 3, held: true}} {
		failure := i + 1
		h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
		if got := h.claim(); got.State != StateFailed || !strings.Contains(got.Failure, "a provider error that cannot clear") {
			t.Fatalf("failure %d leaves the claim %s with failure %q, want it failed for the provider error", failure, got.State, got.Failure)
		}
		_ = h.handle(RequestRetry{Claim: h.token, Row: int64(failure)})
		got := h.claim()
		wake := h.m.View().WakeWaiting
		res := after{hour: len(got.LaunchFailureTimes), launches: len(h.calls("Spawn")) + len(h.calls("Resume")),
			held: got.State == StateLaunching && wake != nil && wake.Kind == WakeLaunchHeld}
		if res != want || got.Budgets != (Budgets{}) {
			t.Fatalf("the start after failure %d leaves the claim %s with %+v and budgets %+v, want %+v and nothing charged",
				failure, got.State, res, got.Budgets, want)
		}
		if want.held {
			return
		}
		h.relaunched()
		// The architect's task stays owed through the failure, so the relaunched architect is prompted with it again.
		h.wantPrompts(failure + 1)
		h.must(StreamTurnStart{Claim: h.token})
	}
}

// A root architect held at its launch failure limit, outside its acceptance, is launched again once the hour passes.
// With a limit of one, a provider error that cannot clear fails the architect while it works, and the workflow's
// start after it launches at once and is the hour's failed launch. The same error fails the next run soon after its
// ready; the start after it is held until that failed launch is an hour old, and then launches.
func TestARootArchitectHeldAtItsLimitIsLaunchedAgainOnceTheHourPasses(t *testing.T) {
	t.Parallel()
	h := workingClaimOf(t, rootClaim(), func(d *Deps) { d.Limits.LaunchFailures = 1 })
	// A start resumes the architect's session, so a launch is a Spawn or a Resume.
	launches := func() int { return len(h.calls("Spawn")) + len(h.calls("Resume")) }
	h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
	_ = h.handle(RequestRetry{Claim: h.token, Row: 1})
	if got := launches(); got != 2 {
		t.Fatalf("premise: after the start after the first failure the architect was launched %d times in all, want 2: it launches at once", got)
	}
	h.relaunched()
	h.wantPrompts(2)
	h.must(StreamTurnStart{Claim: h.token})
	h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
	_ = h.handle(RequestRetry{Claim: h.token, Row: 2})
	if got, wake := launches(), h.m.View().WakeWaiting; got != 2 || wake == nil || wake.Kind != WakeLaunchHeld {
		t.Fatalf("the start after the second failure left %d launches in all and wake %+v, want 2 and a %s wake: the hour holds the "+
			"limit of one failed launch", got, wake, WakeLaunchHeld)
	}
	// The rig moves its clock by literal durations, not by launchFailureWindow, so a window other than the hour fails here.
	h.advance(59 * time.Minute)
	if got := launches(); got != 2 {
		t.Fatalf("59m after the held start the architect was launched %d times in all, want 2: the hour's failed launch is not an "+
			"hour old yet", got)
	}
	h.advance(time.Minute)
	if got := launches(); got != 3 {
		t.Fatalf("an hour after the held start the architect was launched %d times in all, want 3: the hold ends when the hour's "+
			"failed launch is an hour old", got)
	}
}

// A root architect's failed launch of the hour holds the start after its next failure only while it is under an hour
// old, and a run that stayed up for launchFailureWindow after its start's launch leaves none: this is B's row of the
// window's end (60 minutes) on the join, where the hour's failed launches hold the start and no failure budget ends
// an architect. With a limit of one, a provider error that cannot clear fails the architect while it works, and the
// workflow's start after it launches at once and is the hour's failed launch. The same error fails the second run up
// after its ready: at 59 minutes that failed launch is not an hour old and holds the start after it; at 60 minutes,
// the window's end, it is an hour old, so the start launches at once, as at 61.
func TestARootArchitectsFailedLaunchHoldsItsNextStartOnlyUntilItIsAnHourOld(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		up   time.Duration
		held bool
	}{
		{name: "the second run failed past the window's end: its start launches at once", up: 61 * time.Minute},
		{name: "the second run failed exactly at the window's end: the failed launch is an hour old, so its start launches at once", up: 60 * time.Minute},
		{name: "the second run failed inside the window: the failed launch holds its start", up: 59 * time.Minute, held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := workingClaimOf(t, rootClaim(), func(d *Deps) { d.Limits.LaunchFailures = 1 })
			// A start resumes the architect's session, so a launch is a Spawn or a Resume.
			launches := func() int { return len(h.calls("Spawn")) + len(h.calls("Resume")) }
			h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
			_ = h.handle(RequestRetry{Claim: h.token, Row: 1})
			if got := launches(); got != 2 {
				t.Fatalf("premise: after the start after the first failure the architect was launched %d times in all, want 2: it launches at once", got)
			}
			h.relaunched()
			h.wantPrompts(2)
			h.must(StreamTurnStart{Claim: h.token})
			// The rig moves its clock by literal durations, not by launchFailureWindow, so a window other than the hour fails here.
			h.clock.setNow(h.clock.Now().Add(tc.up))
			h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
			if got := h.claim(); got.State != StateFailed || !strings.HasPrefix(got.Failure, "a provider error that cannot clear") {
				t.Fatalf("the second failure, %v after ready, leaves the claim %s with failure %q, want it failed for the provider error alone: "+
					"no failure budget ends an architect", tc.up, got.State, got.Failure)
			}
			_ = h.handle(RequestRetry{Claim: h.token, Row: 2})
			got, wake := h.claim(), h.m.View().WakeWaiting
			held := got.State == StateLaunching && wake != nil && wake.Kind == WakeLaunchHeld
			want := 3
			if tc.held {
				want = 2
			}
			if n := launches(); n != want || held != tc.held || got.Budgets != (Budgets{}) {
				t.Fatalf("the start after the second failure, %v after ready, left %d launches in all, held %t and budgets %+v, want %d, "+
					"held %t and nothing charged", tc.up, n, held, got.Budgets, want, tc.held)
			}
		})
	}
}

// A claim's death after ready counts toward its launch failure limit, since ready keeps the count, unless the run
// it died in stayed up for launchFailureWindow. With a limit of three, a worker that dies a minute after each ready is
// relaunched twice, and its third death ends the claim as its launch failures ran out. A run that stayed up starts the
// count over at its death, before that death's relaunch is weighed against the limit, and only once: each process that
// then dies before it reaches ready counts, so a run that stayed up cannot pay for relaunches without end. This is the
// join's copy: a worker whose launch failures ran out ends exhausted (INFRA-3570), and a root architect at the limit
// waits in the launch hold instead of ending.
func TestAClaimsDeathsAfterReadyCountTowardItsLaunchLimitUnlessItsRunStayedUp(t *testing.T) {
	t.Parallel()
	type death struct {
		ready bool
		up    time.Duration
	}
	quick, long, early := death{ready: true, up: time.Minute}, death{ready: true, up: 61 * time.Minute}, death{}
	// endsAt is the death that ends the claim, failed or exhausted, and heldAt the death after which its relaunch
	// waits in the launch hold; 0 is none.
	for _, tc := range []struct {
		name           string
		claim          Claim
		deaths         []death
		endsAt, heldAt int
	}{
		{name: "a worker that dies a minute after each ready", claim: queuedClaim(), deaths: []death{quick, quick, quick, quick, quick, quick}, endsAt: 3},
		{name: "control: a worker whose each run stays up past the window", claim: queuedClaim(), deaths: []death{long, long, long, long, long, long}},
		{name: "a run that stayed up starts the count over before its relaunch is weighed", claim: queuedClaim(),
			deaths: []death{quick, quick, long, quick, quick, quick}, endsAt: 5},
		{name: "a worker's deaths before ready after a run that stayed up count", claim: queuedClaim(), deaths: []death{long, early, early, early, early, early},
			endsAt: 3},
		{name: "a root architect's deaths before ready after a run that stayed up count", claim: rootClaim(),
			deaths: []death{long, early, early, early, early, early}, heldAt: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			h.deps.Limits.LaunchFailures = 3
			h.token = tc.claim.Token
			if _, err := h.store.PutClaim(h.ctx, tc.claim); err != nil {
				t.Fatal(err)
			}
			h.start(tc.claim)
			h.reach(StateReady)
			endedAt, heldAt := 0, 0
			for i, d := range tc.deaths {
				if got := h.claim(); i > 0 && (got.State != StateLaunching || got.Locator == nil) {
					t.Fatalf("after death %d the claim is %s over %+v with failure %q and budgets %+v, want it relaunched or failed; a launching claim "+
						"with no process waits out the hour of its launch failures", i, got.State, got.Locator, got.Failure, got.Budgets)
				}
				if i > 0 && d.ready {
					h.relaunched()
				}
				h.clock.setNow(h.clock.Now().Add(d.up))
				h.dies()
				if state := h.claim().State; state == StateFailed || state == StateExhausted {
					endedAt = i + 1
					break
				}
				if wake := h.m.View().WakeWaiting; wake != nil && wake.Kind == WakeLaunchHeld {
					heldAt = i + 1
					break
				}
			}
			got := h.claim()
			if endedAt != tc.endsAt || heldAt != tc.heldAt {
				t.Fatalf("the claim ended at death %d and was held at death %d of %d (0: none), want %d and %d; it is %s with failure %q and budgets %+v",
					endedAt, heldAt, len(tc.deaths), tc.endsAt, tc.heldAt, got.State, got.Failure, got.Budgets)
			}
			if tc.endsAt > 0 && !strings.HasPrefix(got.Failure, "launch failures ran out") {
				t.Fatalf("the claim ended with failure %q, want its launch failures ran out", got.Failure)
			}
		})
	}
}
