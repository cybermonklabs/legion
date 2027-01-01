package daemon

import (
	"fmt"
	"testing"
	"time"
)

var keptLongRegressionSeeds = []int64{11, 41, 48, 69, 73, 96, 125, 262, 311, 363, 365, 366, 367, 388, 414, 427, 432, 459, 475, 479}

var keptShortRegressionSeeds = []int64{1, 4, 7, 8, 14, 19, 21, 22, 25, 27, 29, 30, 56, 66, 69, 110, 199, 260}

func TestKeptDecisionsRegressionSeeds(t *testing.T) {
	t.Parallel()
	for _, seed := range keptLongRegressionSeeds {
		t.Run(fmt.Sprintf("seed-%d-at-300-steps", seed), func(t *testing.T) {
			t.Parallel()
			probeKeptRegressionSeed(t, seed, 300, keptFaultSeek(seed))
		})
	}
	for _, seed := range keptShortRegressionSeeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			probeKeptRegressionSeed(t, seed, keptPropertySteps, nil)
		})
	}
}

func probeKeptRegressionSeed(t *testing.T, seed int64, steps int, seek func(*keptRun)) {
	start := time.Now()
	var finished time.Time
	t.Cleanup(func() {
		if !finished.IsZero() {
			t.Logf("kept-teardown case=%s ns=%d", t.Name(), time.Since(finished).Nanoseconds())
		}
	})
	run := newKeptRun(t, seed, steps)
	if seek != nil {
		seek(run)
	}
	setup := time.Since(start)
	start = time.Now()
	run.drive()
	drive := time.Since(start)
	start = time.Now()
	run.quiesce()
	quiesce := time.Since(start)
	start = time.Now()
	run.held()
	oracle := time.Since(start)
	run.report()
	clock := run.probe
	t.Logf("kept-phases case=%s steps=%d rounds=%d setup=%d clone=%d drive=%d lapse=%d snapshot=%d before=%d menu=%d action=%d moves=%d observe=%d prune=%d lease=%d quiesce=%d oracle=%d",
		t.Name(), steps, clock.rounds, setup.Nanoseconds(), clock.clone.Nanoseconds(), drive.Nanoseconds(), clock.lapse.Nanoseconds(),
		clock.rows.Nanoseconds(), clock.before.Nanoseconds(), clock.menu.Nanoseconds(), clock.action.Nanoseconds(), clock.moves.Nanoseconds(),
		clock.observe.Nanoseconds(), clock.prune.Nanoseconds(), clock.lease.Nanoseconds(), quiesce.Nanoseconds(), oracle.Nanoseconds())
	finished = time.Now()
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
