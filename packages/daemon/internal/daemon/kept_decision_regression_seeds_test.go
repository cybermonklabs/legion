package daemon

import (
	"fmt"
	"testing"
)

var keptLongRegressionSeeds = []int64{11, 41, 48, 69, 73, 96, 125, 262, 311, 363, 365, 366, 367, 388, 414, 427, 432, 459, 475, 479, 713}

var keptShortRegressionSeeds = []int64{1, 4, 7, 8, 14, 19, 21, 22, 25, 27, 29, 30, 56, 66, 69, 110, 199, 260}

// Every seed of the property model that has ever failed is run again here, each at the length that
// found it, so a regression in the kept-decision machinery is caught by a named test rather than
// by whichever sweep happens to draw that seed again. The invariant and the oracle are the
// property test's own (TestKeptDecisionsReachTheCurrentArchitectOnce): a person's decision reaches
// the architect of the tree its issue stands in exactly once, at most one telling more goes to the
// tree it left, carried by a row composed before the hand-over, and nothing is left kept.
//
// The default property test keeps the bounds it has, so it stays a minute's work; these seeds are
// the ones worth paying for every time.
func TestKeptDecisionsRegressionSeeds(t *testing.T) {
	t.Parallel()
	for _, seed := range keptLongRegressionSeeds {
		t.Run(fmt.Sprintf("seed-%d-at-300-steps", seed), func(t *testing.T) {
			t.Parallel()
			run := newKeptRun(t, seed, 300)
			if seek := keptFaultSeek(seed); seek != nil {
				seek(run)
			}
			run.drive()
			run.quiesce()
			run.held()
			run.report()
		})
	}
	for _, seed := range keptShortRegressionSeeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			run := newKeptRun(t, seed, keptPropertySteps)
			run.drive()
			run.quiesce()
			run.held()
			run.report()
		})
	}
}

type keptFaultSeed struct {
	seed int64
	seek func(*keptRun)
}

var keptFaultSeeds = []keptFaultSeed{
	{seed: 41, seek: func(r *keptRun) { r.seekToldAgainAfterAFailedWrite = true }},
	{seed: 427, seek: func(r *keptRun) { r.seekDropBesideADeliveringTelling = true }},
	{seed: 713, seek: func(r *keptRun) { r.seekSpentRehold = true }},
}

func keptFaultSeek(seed int64) func(*keptRun) {
	for _, fault := range keptFaultSeeds {
		if fault.seed == seed {
			return fault.seek
		}
	}
	return nil
}
