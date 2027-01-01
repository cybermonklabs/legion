package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A start an exact task claim asked the task roster for (askTaskStart) stands only while it is still the
// machine's to make (taskStartStands): AnswerTaskStart makes no start for a claim whose start no longer stands. Each
// case below is a claim the machine can hold that one guard alone rules out, so removing any one guard fails the
// test (INFRA-10393).
func TestATaskStartStandsOnlyForADownClaimThatHoldsItsOwnTaskOrNone(t *testing.T) {
	t.Parallel()
	ended := time.Now().UTC()
	process := &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "4242:77"}
	queued := func(change func(c *Claim)) Claim {
		c := Claim{Token: testToken, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleTester,
			State: StateQueued, Session: "ses_kept", Generation: 2, LastStartRow: 9}
		if change != nil {
			change(&c)
		}
		return c
	}
	endedProcess := func(c *Claim) {
		c.Locator = process
		c.ProcessEnded = EndedProcess{At: ended, Generation: c.Generation, Incarnation: process.Incarnation}
	}
	for _, tc := range []struct {
		name  string
		claim Claim
		want  bool
	}{
		{name: "a queued claim with no process and no task", claim: queued(nil), want: true},
		{name: "a queued claim whose process ended, holding its own task", claim: queued(func(c *Claim) {
			endedProcess(c)
			c.Pending = &Delivery{ID: "outbox:9", Task: "the wake's task"}
		}), want: true},
		{name: "a failed claim (State)", claim: queued(func(c *Claim) { c.State = StateFailed })},
		{name: "an exhausted claim, whose budget ran out (State)", claim: queued(func(c *Claim) { c.State = StateExhausted })},
		{name: "a claim that is over (ClaimOver)", claim: queued(func(c *Claim) { c.Over = true })},
		{name: "a claim whose stop holds (StopHolds)", claim: queued(func(c *Claim) { c.StoppedStartRow = 9 })},
		{name: "a launch made and not finished (UnfinishedLaunch)", claim: queued(func(c *Claim) { c.State = StateLaunching })},
		{name: "a live process (Locator, ProcessEndedAt)", claim: queued(func(c *Claim) {
			c.State, c.Locator = StateIdle, process
		})},
		{name: "a task launch's delivery (Pending)", claim: queued(func(c *Claim) {
			endedProcess(c)
			c.Pending = &Delivery{ID: "task-launch-1", Task: "Test it.", TaskLaunch: &claim.TaskLaunch{}}
		})},
		{name: "a relaunch notice (Pending)", claim: queued(func(c *Claim) {
			endedProcess(c)
			c.Pending = &Delivery{ID: relaunchTaskPrefix + "2", Task: "the relaunch's record"}
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := taskStartStands(tc.claim); got != tc.want {
				t.Fatalf("taskStartStands = %t for %s %+v; want %t", got, tc.claim.State, tc.claim, tc.want)
			}
		})
	}
}
