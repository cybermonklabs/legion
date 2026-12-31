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
// starts spent the launch budget, each further such start is a launch failure of the hour, and once the hour holds
// as many as the limit, the architect is held as one at the launch limit is, so a failure that stays cannot start
// the architect again at once forever. A retry with no outbox row, which a person or the controller asks now, and
// the start of a child architect count nothing.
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
			// The starts spend the budget, and as many again fill the hour; the last of them is held.
			last := 2 * rootRestartLimit
			for range last + 1 {
				h.rt.ScriptSpawn(fake.SpawnResult{Err: architectFrameRefusal()})
			}
			_ = h.handle(RequestSpawn{Claim: tc.claim.Token})
			h.wantState(StateFailed)
			h.wantBudgets(Budgets{})
			for start := 1; start <= last; start++ {
				_ = h.handle(RequestRetry{Claim: tc.claim.Token, Row: tc.row(start)})
				got := h.claim()
				if tc.counts && start == last {
					held := h.m.View().WakeWaiting
					if got.State != StateLaunching || held == nil || held.Kind != WakeLaunchHeld || len(h.calls("Spawn")) != start ||
						got.Budgets != (Budgets{LaunchFailures: start}) {
						t.Fatalf("after start %d the claim is %s with budgets %+v, wake %+v and %d launches, want it launching, held by a %s wake, "+
							"with %d launch failures and no launch past the %d before: the starts spent the launch budget of %d and filled the hour",
							start, got.State, got.Budgets, held, len(h.calls("Spawn")), WakeLaunchHeld, start, start, rootRestartLimit)
					}
					continue
				}
				h.wantState(StateFailed)
				h.wantCalls("Spawn", start+1)
				switch {
				case strings.HasPrefix(got.Failure, LaunchFailuresRanOut) || !strings.Contains(got.Failure, "charged no launch failure"):
					t.Fatalf("after start %d the claim fails with %q, want the system prompt too large to launch alone", start, got.Failure)
				case tc.counts && got.Budgets != (Budgets{LaunchFailures: start}):
					t.Fatalf("after start %d the claim has budgets %+v, want %d launch failures: the start counts toward the launch budget of %d",
						start, got.Budgets, start, rootRestartLimit)
				case !tc.counts && got.Budgets != (Budgets{}):
					t.Fatalf("after start %d the claim has budgets %+v, want nothing charged: this start counts nothing", start, got.Budgets)
				}
			}
		})
	}
}
