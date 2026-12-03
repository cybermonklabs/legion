// legion: tool - times the owed route's answer to a planner at the bottom of a chain of 1024 issues (its slowest, median and fastest of 21 asks) against a bound of 1 s, for the person who changes the route; run with a Postgres in LEGION_TEST_PG_DSN: go test -count=1 -run '^$' -bench '^BenchmarkClaimOwedTimingOnAChainOf1024Issues$' -benchtime 1x ./internal/api/

package api

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// owedTimedAsks is how many asks the timed reading counts after its warm-up: an odd count, so the
// median is one ask's time.
const owedTimedAsks = 21

// owedSlowestBound is the slowest ask the reading passes: a third of the 3 s the worker's reminder
// waits for the answer (OWED_READ_BOUND_MS, packages/pi-shared/src/phase-reminder.ts) before it
// nudges with "could not read the record".
const owedSlowestBound = time.Second

// BenchmarkClaimOwedTimingOnAChainOf1024Issues reads the time the owed route takes to answer on a
// chain of 1024 issues (owedChain). It is a tool, not a test: a wall-clock bound in the package's
// suite fails on the load of the pod it runs on, so the suite holds the route's statement count
// instead (TestClaimOwedSendsAsManyStatementsOnATreeOf1024IssuesAsOn16), and no job passes -bench.
// One warm-up ask is not counted; of the owedTimedAsks after it, the slowest, the median and the
// fastest answer are logged on one line and reported as the benchmark's slowest-ms, median-ms and
// fastest-ms, in place of its ns/op, which would time the chain's seed. It fails when the slowest
// takes over owedSlowestBound, and where its body skipped (no Postgres): a reading that skipped
// measured nothing, so its run must not read as a pass. Run it once, with -benchtime 1x: each run
// of its body is the whole reading.
func BenchmarkClaimOwedTimingOnAChainOf1024Issues(b *testing.B) {
	// Why RunTests: the harness, the chain's seed and the ask take a *testing.T (newHarness,
	// seedOwedChain, owedChain.ask), which a benchmark's *testing.B is not. So the body runs as one
	// test of its own through testing.RunTests, given a matcher that takes it whatever -test.run
	// says (the tool line's `^$`), as BenchmarkRealSessionsTellAndAnswerANewVersion runs its own
	// (internal/daemon). The body keeps no Test name, so go test and the test-reach search see only
	// this benchmark, and a body that failed fails it here.
	var times []time.Duration
	every := func(string, string) (bool, error) { return true, nil }
	body := func(t *testing.T) {
		t.Cleanup(func() {
			if t.Skipped() {
				t.Error("the timed reading skipped, so it measured nothing; give it what the skip above names")
			}
		})
		times = owedTimesOnALargeChain(t)
	}
	if !testing.RunTests(every, []testing.InternalTest{{Name: "ClaimOwedTimingOnAChainOf1024Issues", F: body}}) {
		b.Fatal("the timed reading failed; its line and its failure are above")
	}
	b.ReportMetric(0, "ns/op")
	b.ReportMetric(milliseconds(times[len(times)-1]), "slowest-ms")
	b.ReportMetric(milliseconds(times[len(times)/2]), "median-ms")
	b.ReportMetric(milliseconds(times[0]), "fastest-ms")
}

// owedTimesOnALargeChain seeds a chain of largeTree issues, asks once to warm the route, and
// answers the times of the owedTimedAsks asks after it, fastest first. It logs the slowest, the
// median and the fastest on one line, and fails where the slowest is over owedSlowestBound.
func owedTimesOnALargeChain(t *testing.T) []time.Duration {
	h := newHarness(t)
	serveOwedOver(h, h.store.Pool(), record.NewStore())
	chain := seedOwedChain(t, h, 1000, largeTree)

	chain.ask(t)
	times := make([]time.Duration, owedTimedAsks)
	for i := range times {
		times[i] = chain.ask(t)
	}
	slices.Sort(times)
	slowest, median, fastest := times[len(times)-1], times[len(times)/2], times[0]
	t.Logf("owed on a chain of %d issues, %d asks: slowest %.1f ms, median %.1f ms, fastest %.1f ms",
		chain.size, len(times), milliseconds(slowest), milliseconds(median), milliseconds(fastest))
	if slowest > owedSlowestBound {
		t.Fatalf("the slowest of %d asks took %.1f ms, over %v: a third of the 3 s the worker's reminder waits for the "+
			"answer (OWED_READ_BOUND_MS, packages/pi-shared/src/phase-reminder.ts) before it nudges with \"could not read "+
			"the record\", so on a pod under load a tree this size would nudge at every turn's end",
			len(times), milliseconds(slowest), owedSlowestBound)
	}
	return times
}
