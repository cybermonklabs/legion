package daemon

import (
	"fmt"
	"testing"
)

// keptCarrySeeds is the seeds of TestADecisionHeldInTheOldArchitectsTaskAtACarryReachesTheChild,
// which TestTheKeptModelRunsOnlyRowsALaneWouldClaim drives under its audit too.
var keptCarrySeeds = []int64{13, 20, 24}

// A member's decision that an old root's start task already named, and that the task still holds
// unsent when a person's labelled todo carries the member into a tree of its own (admission's
// orphan carry), belongs to the member's new tree: the carry must give it to the member's
// architect, not leave it in the old architect's task, which is sent to the old tree's next run
// after the member has left. These seeds of the kept-decision property model, at 300 steps, are to
// reach a carry between a held task's queue and the confirmation that tells what it holds
// (keptCounts.movedBeforeConfirm). Left to the generator's pick among the enabled steps, a run
// under load can take a schedule that never reaches it (the daemon's machinery runs on real time),
// so the run takes that step the first time it is enabled while the held task names kept
// decisions (seekHeldMove), and until then no other step carries a member out or closes the tree.
// Every other step is the seed's own.
func TestADecisionHeldInTheOldArchitectsTaskAtACarryReachesTheChild(t *testing.T) {
	t.Parallel()
	// Each seed's run has a database, runtime and state directory of its own (newKeptRun), so the
	// seeds run in parallel, with each other and with the other kept-decision seed tests.
	for _, seed := range keptCarrySeeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			run := newKeptRun(t, seed, 300)
			run.seekHeldMove = true
			run.drive()
			run.quiesce()
			run.held()
			run.report()
			// The test names one state: a carry between a held task's queue and the
			// confirmation that tells what it holds. A seed that never reaches it checks nothing
			// this test is for, and passes with every guard of that window broken.
			if run.counts.movedBeforeConfirm == 0 {
				t.Fatalf("seed %d: 0 carries between a held task and its confirmation; the seed does not reach "+
					"the state this test guards", seed)
			}
		})
	}
}
