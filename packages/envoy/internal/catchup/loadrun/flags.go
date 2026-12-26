//go:build catchupload

package loadrun

import (
	"flag"
	"fmt"
	"math"
	"time"
)

var (
	rateFlag         = flag.Float64("catchupload.rate", 1200, "total offered requests per second; preserves caller-kind proportions")
	secondsFlag      = flag.Int("catchupload.seconds", 150, "measured seconds, not including warm-up")
	replicasFlag     = flag.Int("catchupload.replicas", 12, "catch-up replicas")
	contextsFlag     = flag.Int("catchupload.contexts", 21450, "independent session contexts; follows baseline uses 10000 unless explicitly set")
	rolloutStepsFlag = flag.Int("catchupload.rollout-steps", 0, "replicas replaced; zero replaces every original replica")
)

func explicitlySet(name string) bool {
	set := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

func FromFlags(run Run) Run {
	run.Offers = append([]Offer(nil), run.Offers...)
	if explicitlySet("catchupload.rate") {
		total := 0.0
		for _, offer := range run.Offers {
			total += offer.PerSecond
		}
		if total > 0 {
			for i := range run.Offers {
				run.Offers[i].PerSecond *= *rateFlag / total
			}
		}
	}
	if explicitlySet("catchupload.seconds") || run.Duration == 0 {
		run.Duration = time.Duration(*secondsFlag) * time.Second
	}
	if explicitlySet("catchupload.replicas") || run.Replicas == 0 {
		run.Replicas = *replicasFlag
	}
	if explicitlySet("catchupload.contexts") {
		for i := range run.Offers {
			if run.Offers[i].Kind == "session" {
				run.Offers[i].Contexts = *contextsFlag
			}
		}
	}
	if explicitlySet("catchupload.rollout-steps") {
		run.RolloutSteps = *rolloutStepsFlag
	}
	if run.WarmUp == 0 {
		run.WarmUp = 5 * time.Second
	}
	return run
}

func validateRun(run Run) error {
	if run.Name == "" || run.Replicas < 1 || run.Duration <= 0 || run.Duration%time.Second != 0 || run.WarmUp < 0 || run.RolloutSteps < 0 || run.RolloutSteps > run.Replicas {
		return fmt.Errorf("invalid load run parameters: %+v", run)
	}
	seen := make(map[string]bool)
	for _, offer := range run.Offers {
		if (offer.Kind != "session" && offer.Kind != "daemon" && offer.Kind != "register") || seen[offer.Kind] || offer.Contexts < 1 || offer.PerSecond <= 0 || math.IsNaN(offer.PerSecond) || math.IsInf(offer.PerSecond, 0) {
			return fmt.Errorf("invalid or duplicate load offer: %+v", offer)
		}
		seen[offer.Kind] = true
	}
	if run.Producers < 0 || math.IsNaN(run.Producers) || math.IsInf(run.Producers, 0) || (run.Producers > 0 && !seen["session"]) {
		return fmt.Errorf("invalid producer rate %v", run.Producers)
	}
	return nil
}
