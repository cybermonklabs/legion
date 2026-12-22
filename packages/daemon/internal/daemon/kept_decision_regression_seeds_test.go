package daemon

import (
	"fmt"
	"testing"
)

// The 300-step seeds found faults in the kept-decision model. Seeds 427 and 713 run separately
// in TestEachKeptFaultSeedReachesTheStateOfItsFault, which also checks their markers.
var keptLongRegressionSeeds = []int64{11, 41, 48, 69, 73, 96, 125, 262, 311, 363, 365, 366, 367, 388, 414, 432, 459, 475, 479}

// keptShortRegressionSeeds are the seeds whose runs at the default length found faults earlier in
// this work — a decision told twice, one told to an architect owed nothing, one left kept at
// quiesce. They run at the default bounds, which is where each was found.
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
	// Each seed's run has a database, runtime and state directory of its own (newKeptRun), so the
	// seeds run in parallel, with each other and with the other kept-decision seed tests.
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

// keptFaultSeed pairs a regression seed with its fault state, seek and marker.
type keptFaultSeed struct {
	seed   int64
	fault  string
	seek   func(*keptRun)
	marker func(*keptRun) int64
}

var keptFaultSeeds = []keptFaultSeed{
	{seed: 41, fault: keptFaultToldAgainAfterAFailedWrite,
		seek:   func(r *keptRun) { r.seekToldAgainAfterAFailedWrite = true },
		marker: func(r *keptRun) int64 { return r.faults.toldAgainAfterAFailedWrite.Load() }},
	{seed: 427, fault: keptFaultDropBesideADeliveringTelling,
		seek:   func(r *keptRun) { r.seekDropBesideADeliveringTelling = true },
		marker: func(r *keptRun) int64 { return r.faults.dropBesideADeliveringTelling.Load() }},
	{seed: 713, fault: keptFaultSpentRehold,
		seek:   func(r *keptRun) { r.seekSpentRehold = true },
		marker: func(r *keptRun) int64 { return r.faults.spentRehold.Load() }},
}

// keptFaultSeek is the seek the regression seed runs under, nil for a seed kept for no fault
// state of keptFaultSeeds: each seek is set for its own seed alone, in both tests that run it.
func keptFaultSeek(seed int64) func(*keptRun) {
	for _, fault := range keptFaultSeeds {
		if fault.seed == seed {
			return fault.seek
		}
	}
	return nil
}

// Each seed is kept for a named fault; it runs at 300 steps and must reach that state.
func TestEachKeptFaultSeedReachesTheStateOfItsFault(t *testing.T) {
	t.Parallel()
	for _, tc := range keptFaultSeeds {
		t.Run(fmt.Sprintf("seed-%d", tc.seed), func(t *testing.T) {
			t.Parallel()
			run := newKeptRun(t, tc.seed, 300)
			tc.seek(run)
			if run.seekDropBesideADeliveringTelling || run.seekSpentRehold {
				run.prepareKeptFaultCatchUp()
			}
			run.drive()
			run.quiesce()
			run.held()
			run.report()
			reached := tc.marker(run)
			t.Logf("seed %d: %s reached %d times", tc.seed, tc.fault, reached)
			if reached == 0 {
				run.fatalf("seed %d: %s reached 0 times; the seed does not reach the state of its fault", tc.seed, tc.fault)
			}
		})
	}
}
