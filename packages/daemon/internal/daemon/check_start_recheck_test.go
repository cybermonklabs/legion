package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A successful list that still omits the triggering run leaves one successor at the ordinary
// read backoff, not an immediate loop. Each new row must apply its own answer when GitHub catches up.
func TestAnAppRecheckRetainsUnseenRunWorkAtTheReadBackoff(t *testing.T) {
	t.Parallel()
	github := &checkStartGitHub{
		rulesets: `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"lint","integration_id":15368}]}}]`,
		runs:     []string{`{"total_count":1,"check_runs":[{"id":77,"name":"lint","app":{"id":999}}]}`},
		statuses: `[]`,
	}
	due := time.Now().UTC().Truncate(time.Millisecond)
	runner, pool := checkStartRunner(t, github, due)
	runAt(t, runner, due)
	progress := intake.PullRequestChecksProgress{Repo: "acme/widgets", Number: 86, HeadSHA: "sha-1", Snapshot: "run-78",
		Checks: []intake.ProgressCheck{{Name: "lint", ID: 78, Status: "in_progress", ObservedAt: due.Add(time.Minute)}}}
	applyFact(t, pool, "github", "run-78", progress, runner.handlers...)
	var prior int64
	if err := pool.QueryRow(context.Background(), `select id from outbox where kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&prior); err != nil {
		t.Fatal(err)
	}
	clock := due.Add(2 * time.Minute)
	for range 3 {
		runAt(t, runner, clock)
		if missing := stallDetails(t, runner, pool, record.StallChecksMissing); len(missing) != 1 || missing[0] != "lint" {
			t.Fatalf("lagging App-less observation resolved missing debt: %v", missing)
		}
		var count int
		var nextID int64
		var next time.Time
		var basis string
		if err := pool.QueryRow(t.Context(), `select count(*), coalesce(min(id),0), coalesce(min(next_at),'epoch'), coalesce(min(payload->>'basis'),'')
			from outbox where kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&count, &nextID, &next, &basis); err != nil {
			t.Fatal(err)
		}
		if count != 1 || nextID == prior || basis != "lint:78" || !next.Equal(clock.Add(time.Minute)) {
			t.Fatalf("unresolved recheck left count=%d row=%d (prior %d) basis=%q due=%s, want one new lint:78 row due %s", count, nextID, prior, basis, next, clock.Add(time.Minute))
		}
		before := len(github.took())
		runAt(t, runner, next.Add(-time.Millisecond))
		if took := github.took()[before:]; len(took) != 0 {
			t.Fatalf("GitHub read before the ordinary retry backoff: %v", took)
		}
		prior, clock = nextID, next
	}
	github.mu.Lock()
	github.runs = []string{`{"total_count":2,"check_runs":[{"id":77,"name":"lint","app":{"id":999}},{"id":78,"name":"lint","app":{"id":15368}}]}`}
	github.mu.Unlock()
	runAt(t, runner, clock)
	if missing := stallDetails(t, runner, pool, record.StallChecksMissing); len(missing) != 0 {
		t.Fatalf("authoritative required-App run did not resolve missing debt: %v", missing)
	}
	var left int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("resolved App run still owes %d rechecks", left)
	}
}
