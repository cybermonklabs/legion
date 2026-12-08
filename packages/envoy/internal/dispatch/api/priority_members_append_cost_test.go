//go:build !race

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The appends TestTheStoredPairTriggerAppendCost makes. Every run is
// appendCostWriters clients at once, each to issues no other client appends to.
const (
	// appendCostEnv is what a person sets to 1 to run the test, which takes minutes of wall clock.
	appendCostEnv = "DISPATCH_APPEND_COST"
	// The serial arms: one client, appendCostRounds rounds of appendCostEach appends.
	appendCostRounds = 8
	appendCostEach   = 50
	// The concurrent arms: appendCostRate appends a second in all, ten times production's busiest
	// minute (294 issue events, about 5 a second), for appendCostSpan each, and the concurrent5
	// arms: appendCostBusiestRate appends a second in all, production's busiest minute, for
	// appendCostBusiestSpan each. Each kind runs appendCostConcurrentRuns runs of its two arms in
	// alternate order.
	appendCostWriters        = 10
	appendCostRate           = 50
	appendCostConcurrentRuns = 5
	appendCostSpan           = 10 * time.Second
	appendCostBusiestRate    = 5
	appendCostBusiestSpan    = 60 * time.Second
	// appendCostSlow is the time above which an append is counted as slow in each kind's pooled arms.
	appendCostSlow = 100 * time.Millisecond
)

// TestTheStoredPairTriggerAppendCost measures the append cost of issues_priority_members_pair,
// which writes each append's newest-event pair onto its issue's priority_members rows.
//
// Each append is the one a production client makes, PATCH /api/v1/issues/{key} with a new title,
// which appends the issue's issue.updated event through the broker (events/broker.go,
// QueueAppendWithLogins), on the corpus of production's counts (seedPrioritiesReadCorpus), to the
// 40 open issues with the most rows in priority_members (a closed issue refuses a patch). Each arm
// runs with the trigger disabled on the test's own clone (`alter table issues disable trigger
// issues_priority_members_pair`) or enabled, on the same server, the same rows and the same load.
// It prints one line for each arm,
//
//	append-cost: arm=<arm> appends=<n> p50=<ms> p90=<ms> p99=<ms> max=<ms>
//
// and, for each pair of arms, how much the p90 with the trigger exceeds the p90 without it. The
// arms, printed and held to no bound (the architect accepted the cost as measured,
// dispatch://INFRA-1098/comment/7205c172-4629-482d-adf5-b3b54db7bd72):
//   - serial-without and serial-with: one client, appendCostRounds interleaved rounds of
//     appendCostEach appends.
//   - concurrent-without and concurrent-with: appendCostRate appends a second in all, for
//     appendCostSpan, in appendCostConcurrentRuns runs of the two arms, the first run without the
//     trigger first, the next with it first, and so on: each run's pair, the two arms over every
//     run with how many of their appends took more than appendCostSlow, and the runs' differences
//     sorted with their median.
//   - concurrent5-without and concurrent5-with: the same at appendCostBusiestRate appends a second
//     in all, for appendCostBusiestSpan each.
//
// After the appends, the census must read no pair that differs from the walk and no row whose
// stored values differ from its issue's.
//
// It runs when DISPATCH_APPEND_COST is 1 and skips otherwise: it takes minutes of wall clock,
// which no ordinary run of this package should pay.
func TestTheStoredPairTriggerAppendCost(t *testing.T) {
	// Not parallel: it times appends against each other in wall-clock time, which the parallel
	// tests' load on the same server would stretch unevenly.
	if os.Getenv(appendCostEnv) != "1" {
		t.Skipf("set %s=1 to run the append-cost measurement, minutes of wall clock", appendCostEnv)
	}
	corpus := seedPrioritiesReadCorpus(t)
	corpus.census.hold(t)
	ctx := context.Background()
	database := corpus.database
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, identity: headerIdentity(database)})
	rows, err := database.Pool.Query(ctx, `
		select m.issue_key from priority_members m join issues i on i.key = m.issue_key
		where i.closed_at is null
		group by m.issue_key order by count(*) desc, m.issue_key limit 40`)
	if err != nil {
		t.Fatalf("read the issues with the most rows: %v", err)
	}
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("read an issue key: %v", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil || len(keys) == 0 {
		t.Fatalf("read the issues with the most rows: %d keys, %v", len(keys), err)
	}
	appends := &appendCostClients{handler: handler, keys: keys}

	serial := map[bool][]time.Duration{}
	for round := range appendCostRounds {
		with := round%2 == 1
		setPairTrigger(t, database, with)
		for range appendCostEach {
			serial[with] = append(serial[with], appends.one(t, keys[len(serial[with])%len(keys)]))
		}
	}
	fmt.Printf("append-cost: serial p90 difference %.2f ms\n", readMilliseconds(printAppendCostPair("serial", "", serial)))

	// The trigger holds priority_members_lock shared through commit, so appends can commit
	// together. Concurrent clients measure the cost that one client does not show.
	concurrentArms(t, database, appends, "concurrent", appendCostRate, appendCostSpan)
	concurrentArms(t, database, appends, "concurrent5", appendCostBusiestRate, appendCostBusiestSpan)

	census := readCorpusCensusOf(t, database)
	if census.storedDiffering != 0 || census.fieldsDiffering != 0 {
		t.Errorf("after the appends, %d pairs differ from the walk and %d rows store values that differ from their issue's; want 0 and 0",
			census.storedDiffering, census.fieldsDiffering)
	}
}

// appendCostClients appends to keys through handler, each append with a title no append before
// it gave, so each one changes the issue and appends its event.
type appendCostClients struct {
	handler http.Handler
	keys    []string
	titles  atomic.Int64
}

// one appends to the issue key, and answers what the request took.
func (c *appendCostClients) one(t *testing.T, key string) time.Duration {
	title := c.titles.Add(1)
	request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]string{"title": fmt.Sprintf("Appended %d", title)}, "alice")
	response := httptest.NewRecorder()
	began := time.Now()
	c.handler.ServeHTTP(response, request)
	took := time.Since(began)
	if response.Code != http.StatusOK {
		t.Errorf("append to %s: status=%d body=%.300s", key, response.Code, response.Body.String())
	}
	return took
}

// atRate appends from appendCostWriters clients at once, each to its own issues of keys, at rate
// appends a second in all, while more answers true for the time since the first, and answers what
// each append took.
func (c *appendCostClients) atRate(t *testing.T, rate int, more func(time.Duration) bool) []time.Duration {
	t.Helper()
	var (
		mu   sync.Mutex
		took []time.Duration
		stop bool
	)
	began := time.Now()
	keepGoing := func() bool {
		mu.Lock()
		defer mu.Unlock()
		if !stop && !more(time.Since(began)) {
			stop = true
		}
		return !stop
	}
	period := time.Second * appendCostWriters / time.Duration(rate)
	var writers sync.WaitGroup
	for writer := range appendCostWriters {
		writers.Add(1)
		go func() {
			defer writers.Done()
			ticker := time.NewTicker(period)
			defer ticker.Stop()
			for n := 0; keepGoing(); n++ {
				d := c.one(t, c.keys[(writer+n*appendCostWriters)%len(c.keys)])
				mu.Lock()
				took = append(took, d)
				mu.Unlock()
				<-ticker.C
			}
		}()
	}
	writers.Wait()
	if len(took) == 0 {
		t.Fatal("no append was made")
	}
	return took
}

// concurrentArms runs appendCostConcurrentRuns runs of kind's two arms at rate appends a second in
// all, for span each, without the trigger first in the first run and with it first in the next,
// and so on. It prints each run's pair and the difference of its p90s, the two arms over every run
// with how many of their appends took more than appendCostSlow, and the runs' differences sorted
// with their median.
func concurrentArms(t *testing.T, database *store.Store, appends *appendCostClients, kind string, rate int, span time.Duration) {
	t.Helper()
	pooled := map[bool][]time.Duration{}
	var grew []time.Duration
	for run := range appendCostConcurrentRuns {
		arms := map[bool][]time.Duration{}
		for _, with := range alternateArms(run) {
			setPairTrigger(t, database, with)
			arms[with] = appends.atRate(t, rate, func(elapsed time.Duration) bool { return elapsed < span })
			pooled[with] = append(pooled[with], arms[with]...)
		}
		difference := printAppendCostPair(kind, fmt.Sprintf(" run=%d", run+1), arms)
		fmt.Printf("append-cost: %s run=%d first=%s p90 difference %.2f ms\n",
			kind, run+1, appendArm(kind, alternateArms(run)[0]), readMilliseconds(difference))
		grew = append(grew, difference)
	}
	printAppendCostPair(kind, " all", pooled)
	for _, with := range []bool{false, true} {
		slow := 0
		for _, took := range pooled[with] {
			if took > appendCostSlow {
				slow++
			}
		}
		fmt.Printf("append-cost: arm=%s all %d of %d appends took more than %s\n", appendArm(kind, with), slow, len(pooled[with]), appendCostSlow)
	}
	slices.Sort(grew)
	differences := make([]string, len(grew))
	for at, d := range grew {
		differences[at] = fmt.Sprintf("%.2f", readMilliseconds(d))
	}
	fmt.Printf("append-cost: %s p90 differences, sorted, [%s] ms; median %.2f ms\n",
		kind, strings.Join(differences, " "), readMilliseconds(grew[len(grew)/2]))
}

// setPairTrigger enables or disables the pair's trigger on database's issues.
func setPairTrigger(t *testing.T, database *store.Store, on bool) {
	t.Helper()
	toggle := "disable"
	if on {
		toggle = "enable"
	}
	if _, err := database.Pool.Exec(context.Background(), `alter table issues `+toggle+` trigger issues_priority_members_pair`); err != nil {
		t.Fatalf("%s the pair's trigger: %v", toggle, err)
	}
}

// printAppendCostPair prints the line of kind's arm without the trigger and then with it, each
// arm's name followed by suffix, and answers how much the p90 with it exceeds the p90 without it.
func printAppendCostPair(kind, suffix string, arms map[bool][]time.Duration) time.Duration {
	without := printAppendCost(appendArm(kind, false)+suffix, arms[false])
	with := printAppendCost(appendArm(kind, true)+suffix, arms[true])
	return with - without
}

// printAppendCost prints arm's line and answers its p90.
func printAppendCost(arm string, took []time.Duration) time.Duration {
	sorted := slices.Clone(took)
	slices.Sort(sorted)
	p90 := nearestRank(sorted, 0.9)
	fmt.Printf("append-cost: arm=%s appends=%d p50=%.2f p90=%.2f p99=%.2f max=%.2f\n", arm, len(sorted),
		readMilliseconds(nearestRank(sorted, 0.5)), readMilliseconds(p90), readMilliseconds(nearestRank(sorted, 0.99)),
		readMilliseconds(sorted[len(sorted)-1]))
	return p90
}

// alternateArms is the order of the two arms in run: without the trigger first in an even run,
// with it first in an odd one.
func alternateArms(run int) []bool {
	if run%2 == 1 {
		return []bool{true, false}
	}
	return []bool{false, true}
}

// appendArm is the name of kind's arm with the trigger or without it.
func appendArm(kind string, with bool) string {
	if with {
		return kind + "-with"
	}
	return kind + "-without"
}
