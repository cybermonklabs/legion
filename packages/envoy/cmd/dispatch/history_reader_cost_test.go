//go:build basebuild

// The basebuild tag, and how a test of it is run: store_census_test.go. This test is run as
//
//	DISPATCH_HISTORY_READER_COST=1 BASELINE_SHA=<the merge base> go test -tags basebuild -timeout 90m ./cmd/dispatch -run '^TestTheBacklinksReadAnswersTheHistoryReader$' -count=1 -v
//
// against a PostgreSQL started with -c jit=off.

package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testbaseline"
)

const (
	// historyReaderP95 and historyReaderP99 are Dispatch's limits for a read, on the harness's
	// clock.
	historyReaderP95 = 300 * time.Millisecond
	historyReaderP99 = time.Second
	// historyReaderIndexWait bounds the wait for each arm's block index to drain the shape's
	// 50,000 blocks, as predicateCostIndexWait bounds it for the same corpus.
	historyReaderIndexWait = 30 * time.Minute
	// historyReaderTimeout is the code the route answers 503 with at its 2 s bound
	// (referencesClosureBound in internal/dispatch/api).
	historyReaderTimeout = "REFERENCES_TIMEOUT"
	// historyReaderCostEnv is the variable that runs the test: it writes 50,000 blocks into each
	// of two databases and takes 400 timed readings, so it runs on request, as
	// TestThePredicateAndTheLensReadsGetNoSlower does.
	historyReaderCostEnv = "DISPATCH_HISTORY_READER_COST"
)

// TestTheBacklinksReadAnswersTheHistoryReader holds an issue's references read on the shape whose
// blocks most outnumber its links: GET /api/v1/issues/{key}/references read as the person
// (costLogin) on the fourth shape of read_cost_test.go (seedReadCostHistory), an issue whose seven
// documents by mallory hold 50,000 blocks with pointers, beside the person's own document and 200
// comments, a shape the read answered REFERENCES_TIMEOUT on at every reading at main 049e1bb1.
//
// It starts the two arms (startCostArms): this build and the build of the commit BASELINE_SHA
// names, each on an empty database of its own, seeds the shape through each arm's own API, waits
// for each arm's block index to drain, vacuums and analyses each database, and holds each arm's
// block-index lease while it reads, so no tick of either server runs inside the readings. It takes
// one warm-up reading on each arm that is not counted, then 200 on each, interleaved
// (costInterleaved), keeping each reading's status and time and stopping at no status. The time
// of record is the harness's clock, the server's time plus one loopback round trip.
//
// Production runs with JIT off, so the run needs a Postgres started with `-c jit=off`: it reads
// `show jit` on each arm's database and fails unless it reads off, and sets nothing itself.
//
// It prints, for each arm, the count of each status and the nearest-rank p50, p95 and p99. It fails
// unless every reading of this build's arm answers 200, none REFERENCES_TIMEOUT, with p95 at most
// 300 ms and p99 at most 1 s. The base arm is the check's negative control and is held to nothing:
// the run prints whether it fails the same rule, and a base arm that passes it means the run proves
// nothing of this build's change.
func TestTheBacklinksReadAnswersTheHistoryReader(t *testing.T) {
	if os.Getenv(historyReaderCostEnv) != "1" {
		t.Skipf("set %s=1 to run it: it builds the base commit, writes 50,000 blocks into each of two databases and takes 400 timed readings", historyReaderCostEnv)
	}
	listener := costEnvoy(t)
	listener.Accept(true)
	head, base := startCostArms(t, listener.URL)
	commits := map[*costArm]string{head: testbaseline.Git(t, ".", "rev-parse", "HEAD"), base: testbaseline.Commit(t)}
	arms := []*costArm{head, base}
	for _, arm := range arms {
		var jit string
		if err := arm.pool.QueryRow(context.Background(), `show jit`).Scan(&jit); err != nil {
			t.Fatalf("%s: show jit: %v", arm.name, err)
		}
		if jit != "off" {
			t.Fatalf("%s: show jit reads %q on its database, want off: start the Postgres with -c jit=off, as production runs", arm.name, jit)
		}
	}

	shapes := map[*costArm]*readCostShape{}
	for _, arm := range arms {
		arm.server.call(t, http.MethodPost, "/api/v1/projects",
			`{"key":"`+readCostProject+`","name":"The read-cost corpora"}`, http.StatusCreated)
		shapes[arm] = seedReadCostHistory(t, arm)
	}
	for _, arm := range arms {
		costBlockIndexDrained(t, arm, historyReaderIndexWait)
		arm.vacuumAnalyze(t)
		t.Logf("%s: the issue %s; the database holds %d document block(s), %d block reference(s) and %d comment(s)",
			arm.name, shapes[arm].issue,
			arm.count(t, `select count(*) from document_blocks`),
			arm.count(t, `select count(*) from block_refs`),
			arm.count(t, `select count(*) from comments`))
	}
	for _, arm := range arms {
		defer costHoldBlockIndex(t, arm)()
	}

	statuses := map[*costArm]map[string]int{head: {}, base: {}}
	const read = "GET /api/v1/issues/{key}/references"
	taken := costInterleaved(t, read, shapes[head].name, costReadReadings, arms, func(arm *costArm, run int) time.Duration {
		reading, answer := arm.timedAnswer(t, http.MethodGet, "/api/v1/issues/"+shapes[arm].issue+"/references", "")
		if run >= 0 {
			status := fmt.Sprint(answer.status)
			if code := answer.code(); answer.status != http.StatusOK && code != "" {
				status += " " + code
			}
			statuses[arm][status]++
		}
		return reading
	})
	costTableOf(t, []costReading{taken[head], taken[base]})

	passes := func(arm *costArm) (bool, string) {
		reading := taken[arm]
		ok := statuses[arm]["200"] == len(reading.runs) && reading.percentile(0.95) <= historyReaderP95 && reading.p99() <= historyReaderP99
		return ok, fmt.Sprintf("%s (%s): statuses %s; p50 %.1f ms, p95 %.1f ms, p99 %.1f ms over %d readings",
			arm.name, commits[arm], statusCounts(statuses[arm]), costMilliseconds(reading.p50()),
			costMilliseconds(reading.percentile(0.95)), costMilliseconds(reading.p99()), len(reading.runs))
	}
	headPasses, headLine := passes(head)
	basePasses, baseLine := passes(base)
	t.Log(headLine)
	t.Log(baseLine)
	rule := fmt.Sprintf("every reading 200 with no %s, p95 at most %s and p99 at most %s", historyReaderTimeout, historyReaderP95, historyReaderP99)
	if basePasses {
		t.Logf("the negative control does not hold: %s passes the rule (%s), so this run proves nothing of this build's change", base.name, rule)
	} else {
		t.Logf("the negative control holds: %s fails the rule (%s)", base.name, rule)
	}
	if !headPasses {
		t.Errorf("%s fails the rule (%s): %s", head.name, rule, headLine)
	}
}

// statusCounts prints each status a reading answered with its count, in the order of the status.
func statusCounts(counts map[string]int) string {
	parts := make([]string, 0, len(counts))
	for _, status := range slices.Sorted(maps.Keys(counts)) {
		parts = append(parts, fmt.Sprintf("%s x%d", status, counts[status]))
	}
	return strings.Join(parts, ", ")
}
