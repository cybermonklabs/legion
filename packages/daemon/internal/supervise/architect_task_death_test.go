package supervise

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// An architect whose process dies while it holds a task of its own (an operator's, say) takes no death relaunch of
// its machine (died): its machine leaves it to the task roster, queued with its process ended (taskProcessDied), as
// it leaves any exact task claim that holds no task of its own (INFRA-10393). The machine relaunches a worker other
// than an architect that holds a task of its own, since the roster's pass starts such a worker only for a role that an
// agent program runs; that is the control, a tester, which starts once. The test fails while died() relaunches an
// architect that holds its own task: the architect's launch gate refuses a relaunch that nobody asked for
// (launchGated), so the architect is then neither started nor queued for the roster.
func TestAnArchitectThatDiesHoldingATaskOfItsOwnTakesNoDeathRelaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		claim  func() Claim
		starts int
		state  ClaimState
	}{
		{name: "an architect is queued for the task roster", claim: rootClaim, state: StateQueued},
		{name: "control: a tester is relaunched by its machine", claim: testerClaim, starts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var exact atomic.Bool
			c := tc.claim()
			h, _ := refusingHarness(t, c, func(h *harness) {
				h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return exact.Load() && token == c.Token, nil }
				h.deps.TaskStartDue = func(Claim, func()) {}
			})
			h.reach(StateIdle)
			h.must(RequestDeliver{Claim: h.token, ID: "operator-1", Task: "Carry on with the plan.", Reason: "the operator's task"})
			if held := h.claim(); !holdsMachineTask(held.Pending) || held.Locator == nil {
				t.Fatalf("the premise: the %s is %s over %+v holding %+v; want a running process that holds a task of its own", c.Role, held.State, held.Locator, held.Pending)
			}
			exact.Store(true)
			before := launchesOf(h)

			err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}})
			h.advance(testLaunchBackoff)

			after := h.claim()
			if started := launchesOf(h) - before; started != tc.starts {
				t.Fatalf("after the death (%v) the %s made %d launch attempts and is %s; want %d", err, c.Role, started, after.State, tc.starts)
			}
			if tc.state != "" && (after.State != tc.state || after.ProcessEndedAt().IsZero()) {
				t.Fatalf("after the death (%v) the %s is %s with its process ended at %s; want it %s with its process ended: "+
					"the machine took the death relaunch of an architect that holds a task of its own, and its launch gate refused it",
					err, c.Role, after.State, after.ProcessEndedAt(), tc.state)
			}
		})
	}
}
