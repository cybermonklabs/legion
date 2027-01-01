package main

import (
	"context"
	"encoding/json"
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

//nolint:paralleltest // it holds a lock for a wall-clock span its assertions read.
func TestMetricsGiveALockWaitAndHoldByName(t *testing.T) {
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
	if _, err := advisorystore.OwnerLocks(advisorystore.Exclusive, []string{store.ProjectOwner("ACME").LockKey()}).Exec(ctx, holder); err != nil {
		t.Fatalf("hold ACME's owner lock: %v", err)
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
	waitingOn(t, database.Pool, "the first create to wait at the project's owner lock, holding the rank lock", store.OwnerLockStatement)
	go create("Second create")
	waitingOn(t, database.Pool, "the second create to wait at the rank lock", `%hashtext('issue-rank:'%`)
	testwait.Span(t, 1200*time.Millisecond, "the waits and the hold this test reads are spans the server's lock timers measure on the wall clock; the holder's commit ends both waits, so it keeps the project's owner lock past one second before letting go")
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}
	var first struct{ Key string }
	for range 2 {
		answer := <-created
		if answer.status != http.StatusCreated {
			t.Fatalf("a create answered %s, want %d", answer, http.StatusCreated)
		}
		if first.Key == "" {
			if err := json.Unmarshal(answer.body, &first); err != nil || first.Key == "" {
				t.Fatalf("read the created issue's key from %s: %v", answer, err)
			}
		}
	}

	issueHolder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = issueHolder.Rollback(ctx) }()
	if _, err := advisorystore.OwnerLocks(advisorystore.Exclusive, []string{store.IssueOwner(first.Key).LockKey()}).Exec(ctx, issueHolder); err != nil {
		t.Fatalf("hold %s's owner lock: %v", first.Key, err)
	}
	patched := make(chan httpAnswer, 1)
	go func() {
		answer, err := process.trySend(http.MethodPatch, "/api/v1/issues/"+first.Key, `{"title":"Patched in its turn"}`, asUser(dispatchTestLogin))
		if err != nil {
			answer = httpAnswer{body: []byte(err.Error())}
		}
		patched <- answer
	}()
	waitingOn(t, database.Pool, "the PATCH to wait in its turn at the issue's owner lock", store.OwnerLockStatement)
	testwait.Span(t, 1200*time.Millisecond, "the PATCH's wait in its turn is a span the server's lock timers measure on the wall clock, which the holder's commit ends")
	if err := issueHolder.Commit(ctx); err != nil {
		t.Fatalf("release the issue's owner lock: %v", err)
	}
	if answer := <-patched; answer.status != http.StatusOK {
		t.Fatalf("the PATCH answered %s, want %d", answer, http.StatusOK)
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
		{"envoy_dispatch_advisory_lock_wait_seconds", "owner-lock/issue"},
		{"envoy_dispatch_advisory_lock_wait_seconds", "issue-rank"},
		{"envoy_dispatch_advisory_lock_hold_seconds", "issue-rank"},
	} {
		if got := series.aboveOneSecond(want.metric, want.lock); got != 1 {
			t.Errorf("%s{lock=%q} counts %d observations above 1 s, want 1:\n%s", want.metric, want.lock, got, series.lines(want.metric, want.lock))
		}
	}
}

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

type lockTimers struct {
	buckets map[string]map[string]map[string]int64
	text    []string
}

var lockSeriesLine = regexp.MustCompile(`^(envoy_dispatch_advisory_lock_(?:wait|hold)_seconds)(_bucket|_sum|_count)\{([^}]*)\} (\S+)$`)
var lockCancelledLine = regexp.MustCompile(`^envoy_dispatch_advisory_lock_cancelled_total\{([^}]*)\} (\S+)$`)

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
				t.Errorf("a lock series is labelled %q, which names no registry row: %s", lock, line)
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
			t.Errorf("a lock series is labelled %q, which names no registry row: %s", lock, line)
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

func (l lockTimers) aboveOneSecond(metric, lock string) int64 {
	bounds := l.buckets[metric][lock]
	return bounds["+Inf"] - bounds["1"]
}

func (l lockTimers) lines(metric, lock string) string {
	var lines []string
	for _, line := range l.text {
		if strings.HasPrefix(line, metric) && strings.Contains(line, `lock="`+lock+`"`) {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}
