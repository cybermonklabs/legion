package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func smR4AppRecheckRead(t *testing.T, attempts int) {
	t.Helper()
	if attempts < 2 {
		t.Fatal("UNKNOWN: model did not revisit an unresolved same-basis App recheck")
	}
	gh := &checkStartGitHub{
		rulesets: `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"unit","integration_id":15368}]}}]`,
		runs:     []string{`{"total_count":1,"check_runs":[{"id":6,"name":"unit","app":{"id":999}}]}`}, statuses: `[]`,
	}
	runner, pool, due := smR4CheckStartSource(t, gh, "startup")
	runAt(t, runner, due)
	if got := stallDetails(t, runner, pool, record.StallChecksMissing); len(got) != 1 || got[0] != "unit" {
		t.Fatalf("wrong App unexpectedly satisfied the required unit check: %v", got)
	}
	applyFact(t, pool, "r4", "unit-7", intake.PullRequestChecksProgress{Repo: "acme/widgets", Number: 86, HeadSHA: "sha-1", Snapshot: "unit-7",
		Checks: []intake.ProgressCheck{{Name: "unit", ID: 7, Status: "in_progress", ObservedAt: due.Add(time.Minute)}}}, runner.handlers...)
	var prior int64
	if err := pool.QueryRow(t.Context(), `select id from outbox where issue='LEGION-208' and kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&prior); err != nil {
		t.Fatal(err)
	}
	clock := due.Add(2 * time.Minute)
	for i := range attempts {
		runAt(t, runner, clock)
		var count int
		var nextID int64
		var next time.Time
		var basis string
		if err := pool.QueryRow(t.Context(), `select count(*),coalesce(min(id),0),coalesce(min(next_at),'epoch'),coalesce(min(payload->>'basis'),'')
			from outbox where issue='LEGION-208' and kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&count, &nextID, &next, &basis); err != nil {
			t.Fatal(err)
		}
		if count != 1 || nextID == prior || basis != "unit:7" || !next.Equal(clock.Add(time.Minute)) {
			t.Fatalf("model App read %d owes one distinct unit:7 row at its retry: count=%d row=%d prior=%d basis=%q next=%s", i+1, count, nextID, prior, basis, next)
		}
		if got := stallDetails(t, runner, pool, record.StallChecksMissing); len(got) != 1 || got[0] != "unit" {
			t.Fatalf("unresolved App read cancelled its cause: %v", got)
		}
		before := len(gh.took())
		runAt(t, runner, next.Add(-time.Millisecond))
		if got := gh.took()[before:]; len(got) != 0 {
			t.Fatalf("model's owed successor ran before its backoff: %v", got)
		}
		prior, clock = nextID, next
	}
	gh.mu.Lock()
	gh.runs = []string{`{"total_count":2,"check_runs":[{"id":6,"name":"unit","app":{"id":999}},{"id":7,"name":"unit","app":{"id":15368}}]}`}
	gh.mu.Unlock()
	runAt(t, runner, clock)
	if got := stallDetails(t, runner, pool, record.StallChecksMissing); len(got) != 0 {
		t.Fatalf("model's authoritative matching App ended the cause, code %v", got)
	}
	var left int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue='LEGION-208' and kind='stall_read' and payload->>'what'='check_recheck'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("matching App still owes %d model rechecks", left)
	}
}
