package daemon

import (
	"fmt"
	"testing"
)

var keptLongRegressionSeeds = []int64{11, 41, 48, 69, 73, 96, 125, 262, 311, 363, 365, 366, 367, 388, 414, 427, 432, 459, 475, 479}

var keptShortRegressionSeeds = []int64{1, 4, 7, 8, 14, 19, 21, 22, 25, 27, 29, 30, 56, 66, 69, 110, 199, 260}

//nolint:paralleltest // Running the groups together would make them compete for the same parallel slots.
func TestKeptDecisionsRegressionSeeds(t *testing.T) {
	runKeptRegressionSeeds(t, 0)
}

//nolint:paralleltest // Each group finishes before another top-level test takes the parallel slots.
func TestKeptDecisionsRegressionSeedsSecondHalf(t *testing.T) {
	runKeptRegressionSeeds(t, 1)
}

func runKeptRegressionSeeds(t *testing.T, half int) {
	t.Helper()
	type regressionSeed struct {
		seed  int64
		steps int
		name  string
		seek  func(*keptRun)
	}
	var groups [2][]regressionSeed
	for i, seed := range keptLongRegressionSeeds {
		groups[i%2] = append(groups[i%2], regressionSeed{
			seed: seed, steps: 300, name: fmt.Sprintf("seed-%d-at-300-steps", seed), seek: keptFaultSeek(seed),
		})
	}
	for i, seed := range keptShortRegressionSeeds {
		groups[i%2] = append(groups[i%2], regressionSeed{
			seed: seed, steps: keptPropertySteps, name: fmt.Sprintf("seed-%d", seed),
		})
	}
	want := len(keptLongRegressionSeeds) + len(keptShortRegressionSeeds)
	if got := len(groups[0]) + len(groups[1]); got != want {
		t.Fatalf("regression seed groups cover %d seeds, want %d", got, want)
	}
	t.Logf("running %d of %d regression seeds", len(groups[half]), want)
	for _, seed := range groups[half] {
		t.Run(seed.name, func(t *testing.T) {
			t.Parallel()
			run := newKeptRun(t, seed.seed, seed.steps)
			if seed.seek != nil {
				seed.seek(run)
			}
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
}

func keptFaultSeek(seed int64) func(*keptRun) {
	for _, fault := range keptFaultSeeds {
		if fault.seed == seed {
			return fault.seek
		}
	}
	return nil
}
