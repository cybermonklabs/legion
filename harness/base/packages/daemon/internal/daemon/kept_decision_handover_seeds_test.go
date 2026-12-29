package daemon

import (
	"fmt"
	"testing"
)

var keptHandOverSeeds = []int64{13, 20, 24}

func TestADecisionHeldInTheOldArchitectsTaskAtAHandOverReachesTheChild(t *testing.T) {
	t.Parallel()
	for _, seed := range keptHandOverSeeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			run := newKeptRun(t, seed, 300)
			run.seekHeldHandOver = true
			run.drive()
			run.quiesce()
			run.held()
			run.report()
			if run.counts.handedBeforeConfirm == 0 {
				t.Fatalf("seed %d: 0 hand-overs between a held task and its confirmation; the seed does not reach "+
					"the state this test guards", seed)
			}
		})
	}
}
