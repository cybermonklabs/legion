//go:build !race

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What an append may cost more once priority_members stores each member issue's newest-event
// pair (20261205102000): the trigger issues_priority_members_pair (20261205102001) runs at the
// commit of every append and takes priority_members_lock, so the append's 90th percentile may
// grow by this much at most, from one client and from appendCostWriters clients at once.
const (
	appendCostBound  = time.Millisecond
	appendCostRounds = 8
	appendCostEach   = 50
	// The concurrent arms: appendCostWriters clients at once, appendCostRate appends a second in
	// all, ten times production's busiest minute (294 issue events, about 5 a second), for
	// appendCostSpan each, in appendCostConcurrentRuns runs of the two arms in alternate order.
	appendCostWriters        = 10
	appendCostRate           = 50
	appendCostConcurrentRuns = 5
	appendCostSpan           = 10 * time.Second
	// appendCostFills is how many fills of the fields each arm appends during, in alternate order.
	appendCostFills = 5
)

// TestAnAppendCostsAtMostAMillisecondMoreWithThePairStored times the event append a production
// client makes, PATCH /api/v1/issues/{key} with a new title, which appends the issue's
// issue.updated event through the broker (events/broker.go, QueueAppendWithLogins), on the corpus
// of production's counts (seedPrioritiesReadCorpus), to the 40 open issues with the most rows in
// priority_members (a closed issue refuses a patch), each of which the trigger writes the pair of.
// Each arm is run with the trigger disabled on the test's own clone (`alter table issues disable
// trigger issues_priority_members_pair`) and with it enabled, on the same server, the same rows
// and the same load. It prints one line for each arm,
//
//	append-cost: arm=<arm> appends=<n> p50=<ms> p90=<ms> p99=<ms> max=<ms>
//
// The arms:
//   - serial-without and serial-with: one client, appendCostRounds rounds of appendCostEach
//     appends, interleaved. The test fails where the p90 with the trigger is more than
//     appendCostBound above the p90 without it.
//   - concurrent-without and concurrent-with: appendCostWriters clients at once, each to issues
//     no other client appends to, appendCostRate appends a second in all, for appendCostSpan, in
//     appendCostConcurrentRuns runs of the two arms, the first run without the trigger first, the
//     next with it first, and so on. It prints each run's two arms and the difference of their
//     p90s, and the two arms over every run, and fails where the median of the runs' differences
//     is more than appendCostBound: one run's difference moves by about a millisecond from run to
//     run on the same machine.
//   - during-fill-without and during-fill-with: the same clients at the same rate while the fill of
//     the fields (store.FillPriorityMembersFields), set back to its start, runs its batches back to
//     back, each of which holds priority_members_lock for store.PriorityMembersBatch issues,
//     appendCostFills fills for each arm in alternate order, the last with the trigger. The test
//     reads each batch's time as the time between two moves of the fill's cursor, and an append's
//     wait for a batch as the longest append of during-fill-with less the longest of
//     during-fill-without, which ran beside the same fills without waiting for them. It fails
//     where that wait is longer than the longest batch: an append waits for at most the one batch
//     that holds the lock when its commit asks for it.
//
// Last, the census of the corpus reads no pair held otherwise than the walk and no row whose
// stored values are not its issue's.
func TestAnAppendCostsAtMostAMillisecondMoreWithThePairStored(t *testing.T) {
	// Not parallel: it holds appendCostBound, a wall-clock bound on two arms of appends, which the
	// parallel tests' load on the same server could stretch unevenly.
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
	holdAppendCost(t, "serial", serial)

	// The trigger holds priority_members_lock from its run to the end of its commit, so appends
	// that commit at once take it one after another, which a client alone does not show.
	concurrent := map[bool][]time.Duration{}
	var grew []time.Duration
	for run := range appendCostConcurrentRuns {
		arms := map[bool][]time.Duration{}
		for _, with := range alternateArms(run) {
			setPairTrigger(t, database, with)
			arms[with] = appends.atRate(t, func(elapsed time.Duration) bool { return elapsed < appendCostSpan })
			concurrent[with] = append(concurrent[with], arms[with]...)
		}
		without := printAppendCost(fmt.Sprintf("concurrent-without run=%d", run+1), arms[false])
		with := printAppendCost(fmt.Sprintf("concurrent-with run=%d", run+1), arms[true])
		fmt.Printf("append-cost: concurrent run=%d first=%s p90 difference %.2f ms\n",
			run+1, appendArm("concurrent", alternateArms(run)[0]), readMilliseconds(with-without))
		grew = append(grew, with-without)
	}
	printAppendCost("concurrent-without all", concurrent[false])
	printAppendCost("concurrent-with all", concurrent[true])
	slices.Sort(grew)
	median := grew[len(grew)/2]
	differences := make([]string, len(grew))
	for at, d := range grew {
		differences[at] = fmt.Sprintf("%.2f", readMilliseconds(d))
	}
	fmt.Printf("append-cost: concurrent p90 differences, sorted, [%s] ms; median %.2f ms\n",
		strings.Join(differences, " "), readMilliseconds(median))
	if median > appendCostBound {
		t.Errorf("concurrent, the median of %d runs' p90 differences is %.2f ms with the pair's trigger over without it, want at most %s",
			len(grew), readMilliseconds(median), appendCostBound)
	}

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
	printAppendCost("during-fill-without", during[false])
	printAppendCost("during-fill-with", during[true])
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

// atRate appends from appendCostWriters clients at once, each to its own issues of keys, at
// appendCostRate appends a second in all, while more answers true for the time since the first,
// and answers what each append took.
func (c *appendCostClients) atRate(t *testing.T, more func(time.Duration) bool) []time.Duration {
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
	period := time.Second * appendCostWriters / appendCostRate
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

// appendDuringFieldsFill sets the fill of the fields back to its start, runs it, and appends at
// appendCostRate from its start to its end. It answers what each append took and each batch's
// time, read as the time between two moves of the fill's cursor (the first from the fill's start,
// the last to its end), polled every millisecond.
func appendDuringFieldsFill(t *testing.T, database *store.Store, appends *appendCostClients) (took, batches []time.Duration) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		update priority_members_fields_fill set cursor = '', done = false, completed_at = null, migration_xid = '0'::xid8`); err != nil {
		t.Fatalf("set the fill of the fields back to its start: %v", err)
	}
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
	took = appends.atRate(t, func(time.Duration) bool {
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

// holdAppendCost prints the two arms of kind and fails t where the p90 with the trigger is more
// than appendCostBound above the p90 without it.
func holdAppendCost(t *testing.T, kind string, arms map[bool][]time.Duration) {
	t.Helper()
	without := printAppendCost(appendArm(kind, false), arms[false])
	with := printAppendCost(appendArm(kind, true), arms[true])
	if grew := with - without; grew > appendCostBound {
		t.Errorf("%s, an append's p90 is %.2f ms with the pair's trigger and %.2f ms without it, %.2f ms more, want at most %s more",
			kind, readMilliseconds(with), readMilliseconds(without), readMilliseconds(grew), appendCostBound)
	}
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
