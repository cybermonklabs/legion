package supervise

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// rootRestartLimit is the launch failure limit of these tests: two starts after the first failure spend it.
const rootRestartLimit = 2

// A root architect that the workflow starts again after a failure no failure budget counts, here a system prompt
// too large to launch at every launch, carries its launch failures into each such start and adds one. Once the
// starts spent the launch budget, the next such failure ends the claim as a launch refused past the limit does, so
// a failure that stays cannot start the architect again forever. The workflow's start of a child's architect that
// owns its acceptance after a failure there counts the same way. A retry with no outbox row, which a person or the
// controller asks now, and any other start of a child architect, such as the start of its child's next phase, count
// nothing.
func TestARootArchitectsStartsAfterAFailureNoBudgetCountsSpendItsLaunchBudget(t *testing.T) {
	t.Parallel()
	child := rootClaim()
	child.Token, child.Issue = "legion-legion-legion-209-architect", "LEGION-209"
	for _, tc := range []struct {
		name         string
		claim        Claim
		row          func(start int) int64
		afterFailure bool
		counts       bool
	}{
		{name: "the workflow's starts of a root architect", claim: rootClaim(), row: func(start int) int64 { return int64(start) }, counts: true},
		{name: "the workflow's starts of a child architect that owns its acceptance", claim: child, row: func(start int) int64 { return int64(start) },
			afterFailure: true, counts: true},
		{name: "control: retries of a root architect with no outbox row", claim: rootClaim(), row: func(int) int64 { return 0 }},
		{name: "control: the workflow's other starts of a child architect", claim: child, row: func(start int) int64 { return int64(start) }},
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
			for range rootRestartLimit + 1 {
				h.rt.ScriptSpawn(fake.SpawnResult{Err: architectFrameRefusal()})
			}
			_ = h.handle(RequestSpawn{Claim: tc.claim.Token})
			h.wantState(StateFailed)
			h.wantBudgets(Budgets{})
			for start := 1; start <= rootRestartLimit; start++ {
				_ = h.handle(RequestRetry{Claim: tc.claim.Token, Row: tc.row(start), AfterFailure: tc.afterFailure})
				h.wantState(StateFailed)
				h.wantCalls("Spawn", start+1)
				got := h.claim()
				ranOut := strings.HasPrefix(got.Failure, "launch failures ran out: ")
				switch {
				case !strings.Contains(got.Failure, "charged no launch failure"):
					t.Fatalf("after start %d the claim fails with %q, want the system prompt too large to launch", start, got.Failure)
				case tc.counts && start < rootRestartLimit && (ranOut || got.Budgets != (Budgets{LaunchFailures: start})):
					t.Fatalf("after start %d the claim fails with %q and budgets %+v, want the refusal alone and %d launch failures: "+
						"the start counts toward the launch budget of %d, which is not spent yet", start, got.Failure, got.Budgets, start, rootRestartLimit)
				case tc.counts && start == rootRestartLimit && (!ranOut || got.Budgets != (Budgets{LaunchFailures: start})):
					t.Fatalf("after start %d the claim fails with %q and budgets %+v, want %q and then the refusal, with %d launch failures: "+
						"the starts spent the launch budget of %d", start, got.Failure, got.Budgets, "launch failures ran out: ", start, rootRestartLimit)
				case !tc.counts && (ranOut || got.Budgets != (Budgets{})):
					t.Fatalf("after start %d the claim fails with %q and budgets %+v, want the refusal alone and nothing charged: this start counts nothing",
						start, got.Failure, got.Budgets)
				}
			}
		})
	}
}

// A root architect's failure after ready counts toward its launch failure limit, as do the starts before it, unless
// the run it failed in stayed up for launchFailureWindow: then the count starts over. With a limit of one, a provider
// error that cannot clear fails the architect while it works, the workflow starts it again, and the start reaches
// ready. The same error then fails the second run. If that run stayed up past the window, the failure ends for its
// cause alone and the workflow starts the architect again. If it failed inside the window, the failure ends the claim
// as its launch failures ran out, so the workflow does not start it again.
func TestARootArchitectsFailureAfterReadyCountsUnlessItsRunStayedUpForTheWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		up     time.Duration
		ranOut bool
	}{
		{name: "the second run stayed up past the window: the count starts over", up: 61 * time.Minute},
		{name: "the second run failed exactly at the window's end: it stayed up, so the count starts over", up: 60 * time.Minute, ranOut: false},
		{name: "the second run failed inside the window: the failure counts", up: 59 * time.Minute, ranOut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := workingClaimOf(t, rootClaim(), func(d *Deps) { d.Limits.LaunchFailures = 1 })
			h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
			if got := h.claim(); got.State != StateFailed || !strings.HasPrefix(got.Failure, "a provider error that cannot clear ended ") {
				t.Fatalf("premise: the first failure leaves the claim %s with failure %q and budgets %+v, want it failed for the provider error alone",
					got.State, got.Failure, got.Budgets)
			}
			_ = h.handle(RequestRetry{Claim: h.token, Row: 1})
			// The start resumes the architect's session, so a launch is a Spawn or a Resume.
			if launches := len(h.calls("Spawn")) + len(h.calls("Resume")); launches != 2 {
				t.Fatalf("premise: after the start after the first failure the architect was launched %d times, want 2", launches)
			}
			h.relaunched()
			h.wantPrompts(2)
			h.must(StreamTurnStart{Claim: h.token})
			if got := h.claim(); got.Budgets != (Budgets{LaunchFailures: 1}) {
				t.Fatalf("the second run reached ready with budgets %+v, want the start's launch failure kept", got.Budgets)
			}
			h.clock.setNow(h.clock.Now().Add(tc.up))
			h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
			got := h.claim()
			if got.State != StateFailed || !strings.Contains(got.Failure, "a provider error that cannot clear") {
				t.Fatalf("the second failure, %v after ready, leaves the claim %s with failure %q, want it failed for the provider error",
					tc.up, got.State, got.Failure)
			}
			if ranOut := strings.HasPrefix(got.Failure, "launch failures ran out: "); ranOut != tc.ranOut {
				t.Fatalf("the second failure, %v after ready with a window of %v, leaves the claim failed with %q and budgets %+v, want its "+
					"launch failures ran out %v", tc.up, time.Hour, got.Failure, got.Budgets, tc.ranOut)
			}
			if tc.ranOut {
				return
			}
			_ = h.handle(RequestRetry{Claim: h.token, Row: 2})
			if got := h.claim(); got.Budgets != (Budgets{LaunchFailures: 1}) {
				t.Fatalf("the start after the second failure carries budgets %+v, want one launch failure, its own", got.Budgets)
			}
			if launches := len(h.calls("Spawn")) + len(h.calls("Resume")); launches != 3 {
				t.Fatalf("after the start after the second failure the architect was launched %d times, want 3: the start was held", launches)
			}
		})
	}
}

// A claim's death after ready counts toward its launch failure limit, since ready keeps the count, unless the run
// it died in stayed up for launchFailureWindow. With a limit of three, a worker that dies a minute after each ready is
// relaunched twice, and its third death ends the claim as its launch failures ran out. A run that stayed up starts the
// count over at its death, before that death's relaunch is weighed against the limit, and only once: each process that
// then dies before it reaches ready counts, so a run that stayed up cannot pay for relaunches without end.
func TestAClaimsDeathsAfterReadyCountTowardItsLaunchLimitUnlessItsRunStayedUp(t *testing.T) {
	t.Parallel()
	type death struct {
		ready bool
		up    time.Duration
	}
	quick, long, early := death{ready: true, up: time.Minute}, death{ready: true, up: 61 * time.Minute}, death{}
	for _, tc := range []struct {
		name   string
		claim  Claim
		deaths []death
		endsAt int
	}{
		{name: "a worker that dies a minute after each ready", claim: queuedClaim(), deaths: []death{quick, quick, quick, quick, quick, quick}, endsAt: 3},
		{name: "control: a worker whose each run stays up past the window", claim: queuedClaim(), deaths: []death{long, long, long, long, long, long}},
		{name: "a run that stayed up starts the count over before its relaunch is weighed", claim: queuedClaim(),
			deaths: []death{quick, quick, long, quick, quick, quick}, endsAt: 5},
		{name: "a worker's deaths before ready after a run that stayed up count", claim: queuedClaim(), deaths: []death{long, early, early, early, early, early},
			endsAt: 3},
		{name: "a root architect's deaths before ready after a run that stayed up count", claim: rootClaim(),
			deaths: []death{long, early, early, early, early, early}, endsAt: 3},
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
			endedAt := 0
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
				if h.claim().State == StateFailed {
					endedAt = i + 1
					break
				}
			}
			got := h.claim()
			if endedAt != tc.endsAt {
				t.Fatalf("the claim ended at death %d of %d (0: it did not end), want %d; it is %s with failure %q and budgets %+v",
					endedAt, len(tc.deaths), tc.endsAt, got.State, got.Failure, got.Budgets)
			}
			if tc.endsAt > 0 && !strings.HasPrefix(got.Failure, "launch failures ran out") {
				t.Fatalf("the claim ended with failure %q, want its launch failures ran out", got.Failure)
			}
		})
	}
}
