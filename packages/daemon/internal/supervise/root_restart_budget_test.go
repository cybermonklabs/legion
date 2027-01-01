package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// rootRestartLimit is the launch failure limit of these tests: two starts after the first failure spend it.
const rootRestartLimit = 2

// A root architect that the workflow starts again after a failure no failure budget counts, here a system prompt
// too large to launch at every launch, carries its launch failures into each such start and adds one. Once the
// starts spent the launch budget, the next such failure ends the claim as a launch refused past the limit does, so
// a failure that stays cannot start the architect again forever. A retry with no outbox row, which a person or the
// controller asks now, and the start of a child architect count nothing.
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
				h.wantState(StateFailed)
				h.wantCalls("Spawn", start+1)
				got := h.claim()
				ranOut := strings.HasPrefix(got.Failure, LaunchFailuresRanOut+": ")
				switch {
				case !strings.Contains(got.Failure, "charged no launch failure"):
					t.Fatalf("after start %d the claim fails with %q, want the system prompt too large to launch", start, got.Failure)
				case tc.counts && start < rootRestartLimit && (ranOut || got.Budgets != (Budgets{LaunchFailures: start})):
					t.Fatalf("after start %d the claim fails with %q and budgets %+v, want the refusal alone and %d launch failures: "+
						"the start counts toward the launch budget of %d, which is not spent yet", start, got.Failure, got.Budgets, start, rootRestartLimit)
				case tc.counts && start == rootRestartLimit && (!ranOut || got.Budgets != (Budgets{LaunchFailures: start})):
					t.Fatalf("after start %d the claim fails with %q and budgets %+v, want %q and then the refusal, with %d launch failures: "+
						"the starts spent the launch budget of %d", start, got.Failure, got.Budgets, LaunchFailuresRanOut+": ", start, rootRestartLimit)
				case !tc.counts && (ranOut || got.Budgets != (Budgets{})):
					t.Fatalf("after start %d the claim fails with %q and budgets %+v, want the refusal alone and nothing charged: this start counts nothing",
						start, got.Failure, got.Budgets)
				}
			}
		})
	}
}

// A root architect's count of the starts after its failures starts over once a start brings it to ready, so
// failures that clear between starts cannot spend its launch budget across the claim's life. Here each of three
// provider errors that cannot clear fails the architect while it works, and each start after one carries only its
// own count: with a launch budget of one, the third failure still ends for its cause alone, which the workflow
// starts again.
func TestARootArchitectsStartsAfterFailuresCountAgainOnceItIsReady(t *testing.T) {
	t.Parallel()
	h := workingClaimOf(t, rootClaim(), func(d *Deps) { d.Limits.LaunchFailures = 1 })
	for failure := 1; failure <= 3; failure++ {
		h.errorTurn(StreamPromptResult{Error: "invalid_request_error", HTTPStatus: 400})
		if got := h.claim(); got.State != StateFailed || BudgetRanOut(got.Failure) || !strings.Contains(got.Failure, "a provider error that cannot clear") {
			t.Fatalf("failure %d leaves the claim %s with failure %q and budgets %+v, want it failed for the provider error alone: "+
				"the start before it reached ready", failure, got.State, got.Failure, got.Budgets)
		}
		_ = h.handle(RequestRetry{Claim: h.token, Row: int64(failure)})
		if got := h.claim(); got.Budgets != (Budgets{LaunchFailures: 1}) {
			t.Fatalf("the start after failure %d carries budgets %+v, want one launch failure, its own", failure, got.Budgets)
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
