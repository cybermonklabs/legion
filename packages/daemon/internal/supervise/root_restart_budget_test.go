package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// rootRestartLimit is the launch failure limit of these tests: two failed launches of the hour fill it.
const rootRestartLimit = 2

// A root architect that the workflow starts again after a failure no failure budget counts, here a system prompt
// too large to launch at every launch, takes each such start as a failed launch of the hour. Once the hour holds as
// many as the limit, the start is held until the oldest is an hour old, as INFRA-3570 holds an architect at the
// launch limit, so a failure that stays cannot start the architect again at once forever. The starts leave the
// claim's launch failures alone, which INFRA-3570 tells the issue about. A retry with no outbox row, which a person
// or the controller asks now, and the start of a child architect count nothing.
func TestARootArchitectsStartsAfterAFailureNoBudgetCountsSpendItsLaunchBudget(t *testing.T) {
	t.Parallel()
	child := rootClaim()
	child.Token, child.Issue = "legion-legion-legion-209-architect", "LEGION-209"
	for _, tc := range []struct {
		name   string
		claim  Claim
		row    func(start int) int64
		counts bool
	}{
		{name: "the workflow's starts of a root architect", claim: rootClaim(), row: func(start int) int64 { return int64(start) }, counts: true},
		{name: "control: retries of a root architect with no outbox row", claim: rootClaim(), row: func(int) int64 { return 0 }},
		{name: "control: the workflow's starts of a child architect", claim: child, row: func(start int) int64 { return int64(start) }},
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
				_ = h.handle(RequestRetry{Claim: tc.claim.Token, Row: tc.row(start)})
				got := h.claim()
				hour := 0
				if tc.counts {
					hour = start
				}
				if len(got.LaunchFailureTimes) != hour || got.Budgets != (Budgets{}) {
					t.Fatalf("after start %d the claim holds %d failed launches of the hour and budgets %+v, want %d and nothing charged",
						start, len(got.LaunchFailureTimes), got.Budgets, hour)
				}
				if tc.counts && start == rootRestartLimit {
					held := h.m.View().WakeWaiting
					if got.State != StateLaunching || held == nil || held.Kind != WakeLaunchHeld || len(h.calls("Spawn")) != start {
						t.Fatalf("after start %d the claim is %s with wake %+v and %d launches, want it launching, held by a %s wake, "+
							"with no launch past the %d before: the starts filled the hour's launch failure limit of %d",
							start, got.State, held, len(h.calls("Spawn")), WakeLaunchHeld, start, rootRestartLimit)
					}
					continue
				}
				h.wantState(StateFailed)
				h.wantCalls("Spawn", start+1)
				if strings.HasPrefix(got.Failure, LaunchFailuresRanOut) || !strings.Contains(got.Failure, "charged no launch failure") {
					t.Fatalf("after start %d the claim fails with %q, want the system prompt too large to launch alone", start, got.Failure)
				}
			}
		})
	}
}

// A start that brings a root architect to ready clears its failed launches of the hour, so failures that clear
// between starts do not hold its later starts. Here each of three provider errors that cannot clear fails the
// architect while it works, and each start after one is the only failed launch of its hour: with a limit of two,
// none of them is held.
func TestARootArchitectsStartsAfterFailuresCountAgainOnceItIsReady(t *testing.T) {
	t.Parallel()
	h := workingClaimOf(t, rootClaim(), func(d *Deps) { d.Limits.LaunchFailures = rootRestartLimit })
	for failure := 1; failure <= 3; failure++ {
		h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
		if got := h.claim(); got.State != StateFailed || !strings.Contains(got.Failure, "a provider error that cannot clear") {
			t.Fatalf("failure %d leaves the claim %s with failure %q, want it failed for the provider error", failure, got.State, got.Failure)
		}
		_ = h.handle(RequestRetry{Claim: h.token, Row: int64(failure)})
		if got := h.claim(); got.State != StateLaunching || len(got.LaunchFailureTimes) != 1 || got.Budgets != (Budgets{}) {
			t.Fatalf("the start after failure %d leaves the claim %s with %d failed launches of the hour and budgets %+v, "+
				"want it launching with one failed launch, its own, and nothing charged", failure, got.State, len(got.LaunchFailureTimes), got.Budgets)
		}
		// The start resumes the architect's session, so a launch is a Spawn or a Resume.
		if launches := len(h.calls("Spawn")) + len(h.calls("Resume")); launches != failure+1 {
			t.Fatalf("after the start after failure %d the architect was launched %d times, want %d: the start was held", failure, launches, failure+1)
		}
		h.relaunched()
		// The architect's task stays owed through the failure, so the relaunched architect is prompted with it again.
		h.wantPrompts(failure + 1)
		h.must(StreamTurnStart{Claim: h.token})
	}
}
