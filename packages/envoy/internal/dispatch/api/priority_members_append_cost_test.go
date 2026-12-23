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

const (
	appendCostEnv            = "DISPATCH_APPEND_COST"
	appendCostRounds         = 8
	appendCostEach           = 50
	appendCostWriters        = 10
	appendCostRate           = 50
	appendCostConcurrentRuns = 5
	appendCostSpan           = 10 * time.Second
	appendCostBusiestRate    = 5
	appendCostBusiestSpan    = 60 * time.Second
	appendCostSlow           = 100 * time.Millisecond
	appendCostFills          = 5
)

// TestAnAppendWaitsAtMostOneFillBatchWithThePairStored holds what the trigger
// issues_priority_members_pair (20261206010101), which writes each append's newest-event pair onto
// its issue's rows of priority_members under priority_members_lock at the append's commit, does to
// an append, and prints what it costs.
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
// It holds two things:
//   - An append waits for at most one batch of the fill of the fields. The arms
//     during-fill-without and during-fill-with append at appendCostRate while the fill
//     (store.FillPriorityMembersFields), set back to its start, runs its batches back to back,
//     each of which holds priority_members_lock for store.PriorityMembersBatch issues,
//     appendCostFills fills for each arm in alternate order. The test reads each batch's time as
//     the time between two moves of the fill's cursor, and an append's wait for a batch as the
//     longest append of during-fill-with less the longest of during-fill-without, which ran
//     beside the same fills without waiting for them, and fails where that wait is longer than the
//     longest batch.
//   - After the appends and the fills, the census of the corpus reads no pair held otherwise than
//     the walk and no row whose stored values are not its issue's.
//
// It runs when DISPATCH_APPEND_COST is 1 and skips otherwise: it takes minutes of wall clock,
// which no ordinary run of this package should pay.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it times appends against each other in wall-clock time, which the parallel tests' load on the same server would stretch unevenly.
func TestAnAppendWaitsAtMostOneFillBatchWithThePairStored(t *testing.T) {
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

	concurrentArms(t, database, appends, "concurrent", appendCostRate, appendCostSpan)
	concurrentArms(t, database, appends, "concurrent5", appendCostBusiestRate, appendCostBusiestSpan)

	during := map[bool][]time.Duration{}
	var batches []time.Duration
	for fill := range appendCostFills {
		for _, with := range alternateArms(fill) {
			setPairTrigger(t, database, with)
			took, fillBatches := appendDuringFieldsFill(t, database, appends)
			during[with] = append(during[with], took...)
			if with {
				batches = append(batches, fillBatches...)
			}
		}
	}
	printAppendCostPair("during-fill", "", during)
	var total time.Duration
	for _, batch := range batches {
		total += batch
	}
	longest := slices.Max(batches)
	waited := slices.Max(during[true]) - slices.Max(during[false])
	fmt.Printf("append-cost: the %d fills of the fields with the trigger ran %d batches of at most %d issues, mean %.2f ms, longest %.2f ms; "+
		"an append's longest wait for a batch (longest during-fill-with %.2f ms less longest during-fill-without %.2f ms) %.2f ms\n",
		appendCostFills, len(batches), store.PriorityMembersBatch, readMilliseconds(total/time.Duration(len(batches))), readMilliseconds(longest),
		readMilliseconds(slices.Max(during[true])), readMilliseconds(slices.Max(during[false])), readMilliseconds(waited))
	if waited > longest {
		t.Errorf("an append waited %.2f ms for the fill of the fields, longer than its longest batch, %.2f ms: it waited for more than one batch",
			readMilliseconds(waited), readMilliseconds(longest))
	}

	census := readCorpusCensusOf(t, database)
	if census.storedDiffering != 0 || census.fieldsDiffering != 0 || !census.fieldsFilled {
		t.Errorf("after the appends and the fills, %d pairs are held otherwise than the walk and %d rows store values that are not their issue's, and the fill of the fields reads done %t; want 0, 0 and true",
			census.storedDiffering, census.fieldsDiffering, census.fieldsFilled)
	}
}

type appendCostClients struct {
	handler http.Handler
	keys    []string
	titles  atomic.Int64
}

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

func appendDuringFieldsFill(t *testing.T, database *store.Store, appends *appendCostClients) (took, batches []time.Duration) {
	t.Helper()
	ctx := context.Background()
	resetFieldsFill(t, database)
	var fillErr error
	filled := make(chan struct{})
	began := time.Now()
	go func() {
		_, fillErr = database.FillPriorityMembersFields(ctx)
		close(filled)
	}()
	moves := make(chan []time.Time, 1)
	go func() {
		at := []time.Time{began}
		last := ""
		for {
			select {
			case <-filled:
				moves <- at
				return
			default:
			}
			var cursor string
			if err := database.Pool.QueryRow(ctx, `select cursor from priority_members_fields_fill`).Scan(&cursor); err == nil && cursor != last {
				last = cursor
				at = append(at, time.Now())
			}
			time.Sleep(time.Millisecond)
		}
	}()
	took = appends.atRate(t, appendCostRate, func(time.Duration) bool {
		select {
		case <-filled:
			return false
		default:
			return true
		}
	})
	<-filled
	ended := time.Now()
	if fillErr != nil {
		t.Fatalf("the fill of the fields while appends went on: %v", fillErr)
	}
	at := append(<-moves, ended)
	for i := 1; i < len(at); i++ {
		batches = append(batches, at[i].Sub(at[i-1]))
	}
	return took, batches
}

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

func printAppendCostPair(kind, suffix string, arms map[bool][]time.Duration) time.Duration {
	without := printAppendCost(appendArm(kind, false)+suffix, arms[false])
	with := printAppendCost(appendArm(kind, true)+suffix, arms[true])
	return with - without
}

func printAppendCost(arm string, took []time.Duration) time.Duration {
	sorted := slices.Clone(took)
	slices.Sort(sorted)
	p90 := nearestRank(sorted, 0.9)
	fmt.Printf("append-cost: arm=%s appends=%d p50=%.2f p90=%.2f p99=%.2f max=%.2f\n", arm, len(sorted),
		readMilliseconds(nearestRank(sorted, 0.5)), readMilliseconds(p90), readMilliseconds(nearestRank(sorted, 0.99)),
		readMilliseconds(sorted[len(sorted)-1]))
	return p90
}

func alternateArms(run int) []bool {
	if run%2 == 1 {
		return []bool{true, false}
	}
	return []bool{false, true}
}

func appendArm(kind string, with bool) string {
	if with {
		return kind + "-with"
	}
	return kind + "-without"
}
