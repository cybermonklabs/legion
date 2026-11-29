//go:build leanclassify

package classify

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// benchRecords are the records the step benchmarks start from, built with the Go implementation.
func benchRecords(b *testing.B) (settledAtH2, runAtBound record.PullRequest) {
	b.Helper()
	settledAtH2 = record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"check-0"}, CheckRuns: tenChecks(2), Generation: 1}
	settledAtH2 = goApplyPush(settledAtH2, record.ClassifiedPush{SHA: "h3", Before: "h2"})
	runAtBound = record.PullRequest{HeadSHA: sha(0), CheckedHead: sha(0), Failing: []string{"check-0"}, CheckRuns: tenChecks(0)}
	for i := 1; runAtBound.Run == nil || len(runAtBound.Run.Steps) < maxRunSteps; i++ {
		runAtBound = goAdvancePullRequestHead(runAtBound, Arrival{}, sha(i))
		runAtBound, _ = goApplyCheckSettlement(runAtBound, SettlementCandidate{Head: sha(i), CheckRuns: tenChecks(i),
			Generation: int64(i + 1), Snapshot: fmt.Sprintf("s%d", i), Failing: []string{"check-0"}})
	}
	return settledAtH2, runAtBound
}

// BenchmarkStep times one call of a step function on the Go implementation and on the Lean one
// (through cgo and the JSON boundary): a head arriving by its recorded push, a newer settlement of
// ten checks, a push that replays a head run at its bound of 32 steps, and Settled, whose cost is
// the boundary's alone.
func BenchmarkStep(b *testing.B) {
	settledAtH2, runAtBound := benchRecords(b)
	newer := SettlementCandidate{Head: "h2", CheckRuns: tenChecks(3), Generation: 2, Snapshot: "s2", Failing: []string{"check-1"}}
	push := record.ClassifiedPush{SHA: sha(1), Before: sha(0)}
	cases := []struct {
		name     string
		goStep   func()
		leanStep func()
	}{
		{"advance", func() { goAdvancePullRequestHead(settledAtH2, Arrival{}, "h3") }, func() { AdvancePullRequestHead(settledAtH2, Arrival{}, "h3") }},
		{"settle", func() { goApplyCheckSettlement(settledAtH2, newer) }, func() { ApplyCheckSettlement(settledAtH2, newer) }},
		{"push-replays-32-steps", func() { goApplyPush(runAtBound, push) }, func() { ApplyPush(runAtBound, push) }},
		{"settled", func() { goSettled(settledAtH2) }, func() { Settled(settledAtH2) }},
	}
	for _, c := range cases {
		b.Run(c.name+"/go", func(b *testing.B) {
			for b.Loop() {
				c.goStep()
			}
		})
		b.Run(c.name+"/lean", func(b *testing.B) {
			for b.Loop() {
				c.leanStep()
			}
		})
	}
}
