package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// The registry times each advisory lock the server's Go code takes, by the lock's row name. Two
// creates in one project queue behind a rank lock the test holds: the first takes the project's
// owner lock and waits at the rank lock, and the second waits behind the first at the owner lock.
// The built server's own /metrics then counts each of those waits, and the first create's hold of
// the owner lock, above one second, a bound of the histograms' buckets, under the label lock alone.
func TestMetricsGiveALockWaitAndHoldByName(t *testing.T) {
	// Not parallel: it holds a lock for a wall-clock span its assertions read.
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	process.createProject(t, "ACME", "Acme")
	ctx := context.Background()

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext('issue-rank:' || 'ACME'))`); err != nil {
		t.Fatalf("hold ACME's rank lock: %v", err)
	}

	created := make(chan httpAnswer, 2)
	create := func(title string) {
		body := fmt.Sprintf(`{"project":"ACME","title":%q,"spec":%q,"force":true}`, title, "The spec of "+title+".")
		answer, err := process.trySend(http.MethodPost, "/api/v1/issues", body, asUser(dispatchTestLogin))
		if err != nil {
			answer = httpAnswer{body: []byte(err.Error())}
		}
		created <- answer
	}
	go create("First create")
	waitingOn(t, database.Pool, "the first create to wait at the rank lock", `%hashtext('issue-rank:'%`)
	go create("Second create")
	waitingOn(t, database.Pool, "the second create to wait at the project's owner lock", `%public.owner_lock(%`)
	// Seen waiting, the second create has waited at least this long once the holder commits, and
	// the first create longer at the rank lock, holding the owner lock all the while.
	testwait.Span(t, 1200*time.Millisecond, "the waits and the hold this test reads are spans the server's lock timers measure on the wall clock: no state shows that one has passed a bucket's bound, synctest.Wait does not reach the server's process or Postgres, and the one later action, the holder's commit, ends both waits, so the holder keeps the rank lock past one second before it lets go")
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the rank lock: %v", err)
	}
	for range 2 {
		if answer := <-created; answer.status != http.StatusCreated {
			t.Fatalf("a create answered %s, want %d", answer, http.StatusCreated)
		}
	}

	answer := process.send(t, http.MethodGet, "/metrics", "", nil)
	if answer.status != http.StatusOK {
		t.Fatalf("GET /metrics: %s", answer)
	}
	series := lockSeries(t, string(answer.body))
	for _, want := range []struct {
		metric, lock string
	}{
		{"envoy_dispatch_advisory_lock_wait_seconds", "owner-lock/project"},
		{"envoy_dispatch_advisory_lock_wait_seconds", "issue-rank"},
		{"envoy_dispatch_advisory_lock_hold_seconds", "owner-lock/project"},
	} {
		if got := series.aboveOneSecond(want.metric, want.lock); got != 1 {
			t.Errorf("%s{lock=%q} counts %d observations above 1 s, want 1:\n%s", want.metric, want.lock, got, series.lines(want.metric, want.lock))
		}
	}
}

// waitingOn waits for a backend of the test's database, running a statement like pattern, to wait
// on a lock.
func waitingOn(t *testing.T, pool *store.Pool, what, pattern string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		var waiting int
		if err := pool.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and query like $1 and `+lockwaittest.Waiting, pattern).Scan(&waiting); err != nil {
			t.Fatalf("count the backends waiting on %s: %v", pattern, err)
		}
		return fmt.Sprintf("%d backends running %s wait on a lock", waiting, pattern), waiting > 0
	})
}

// lockTimers is the bucket counts of the two lock histograms of one scrape, by metric, lock and
// bound.
type lockTimers struct {
	buckets map[string]map[string]map[string]int64
	text    []string
}

var lockSeriesLine = regexp.MustCompile(`^(envoy_dispatch_advisory_lock_(?:wait|hold)_seconds)(_bucket|_sum|_count)\{([^}]*)\} (\S+)$`)

// lockCancelledLine is a series of the count of batched takes whose context cancelled them
// (envoy_dispatch_advisory_lock_cancelled_total), labelled by the lock alone as the histograms are.
var lockCancelledLine = regexp.MustCompile(`^envoy_dispatch_advisory_lock_cancelled_total\{([^}]*)\} (\S+)$`)

// lockSeries reads every series of the two lock histograms in scrape, and fails the test on one
// whose labels are not the lock alone (and le, for a bucket), or whose lock names no row of the
// registry: a label that held an issue key, a project key or a session would show here. It holds
// each series of the count of cancelled takes to the lock alone, naming a row, too.
func lockSeries(t *testing.T, scrape string) lockTimers {
	t.Helper()
	rows := map[string]bool{}
	for _, row := range advisorystore.Rows {
		rows[row.Name] = true
	}
	timers := lockTimers{buckets: map[string]map[string]map[string]int64{}}
	for _, line := range strings.Split(scrape, "\n") {
		if !strings.HasPrefix(line, "envoy_dispatch_advisory_lock_") {
			continue
		}
		timers.text = append(timers.text, line)
		if match := lockCancelledLine.FindStringSubmatch(line); match != nil {
			labels := lockLabels(t, match[1], line)
			lock := labels["lock"]
			if len(labels) != 1 || lock == "" {
				t.Errorf("a lock series carries labels other than lock: %s", line)
			}
			if !rows[lock] {
				t.Errorf("a lock series is labelled %q, which names no row of the registry: %s", lock, line)
			}
			if _, err := strconv.ParseInt(match[2], 10, 64); err != nil {
				t.Errorf("a cancelled count reads as no integer: %s", line)
			}
			continue
		}
		match := lockSeriesLine.FindStringSubmatch(line)
		if match == nil {
			t.Errorf("a lock series reads as no histogram line: %s", line)
			continue
		}
		metric, suffix, value := match[1], match[2], match[4]
		labels := lockLabels(t, match[3], line)
		lock, le := labels["lock"], labels["le"]
		if want := map[bool]int{true: 2, false: 1}[suffix == "_bucket"]; len(labels) != want || lock == "" || (suffix == "_bucket" && le == "") {
			t.Errorf("a lock series carries labels other than lock (and le for a bucket): %s", line)
		}
		if !rows[lock] {
			t.Errorf("a lock series is labelled %q, which names no row of the registry: %s", lock, line)
		}
		if suffix != "_bucket" {
			continue
		}
		count, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			t.Errorf("a bucket's count reads as no integer: %s", line)
			continue
		}
		if timers.buckets[metric] == nil {
			timers.buckets[metric] = map[string]map[string]int64{}
		}
		if timers.buckets[metric][lock] == nil {
			timers.buckets[metric][lock] = map[string]int64{}
		}
		timers.buckets[metric][lock][le] = count
	}
	return timers
}

// lockLabels reads the labels of a lock series, set, the text between its braces, and fails the
// test on a label that reads as no name and quoted value.
func lockLabels(t *testing.T, set, line string) map[string]string {
	t.Helper()
	labels := map[string]string{}
	for _, pair := range strings.Split(set, ",") {
		name, quoted, ok := strings.Cut(pair, "=")
		unquoted, err := strconv.Unquote(quoted)
		if !ok || err != nil {
			t.Errorf("a lock series has a label that reads as no name and value (%q): %s", pair, line)
			continue
		}
		labels[name] = unquoted
	}
	return labels
}

// aboveOneSecond is how many observations of metric for lock are above 1 s: the +Inf bucket's
// count less the 1 s bucket's.
func (l lockTimers) aboveOneSecond(metric, lock string) int64 {
	bounds := l.buckets[metric][lock]
	return bounds["+Inf"] - bounds["1"]
}

// lines is the scrape's lines of metric for lock, for a failure's message.
func (l lockTimers) lines(metric, lock string) string {
	var lines []string
	for _, line := range l.text {
		if strings.HasPrefix(line, metric) && strings.Contains(line, `lock="`+lock+`"`) {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}
