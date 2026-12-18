//go:build hotreadsprocess

package main

import (
	"crypto/sha256"
	"fmt"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMembershipObserverJudgesTheActualRunner runs the actual runner, store.MigrateAll,
// with a size-one pool on an empty database through the membership observer, and judges
// what the observer recorded as the size-one row does. It loads no corpus and starts no
// broker or migrate process, so it is not M4 evidence: it shows that the observer classes
// the runner's real statements. A second run on the now ready database also has a
// size-one pool but skips the phase's work, and the judgment must refuse it for its
// missing version records, seed batches and reconciliation pages.
func TestMembershipObserverJudgesTheActualRunner(t *testing.T) {
	t.Parallel()
	dsn := storetest.DatabaseURL(t)
	migrate := func() ([]membershipStatement, uint32) {
		proxy := membershipDatabaseProxy(t, dsn)
		u, err := url.Parse(proxy.url(t, dsn))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("pool_max_conns", "1")
		u.RawQuery = q.Encode()
		st, err := store.Open(testwait.Context(t), u.String())
		if err != nil {
			t.Fatalf("open the store through the observer: %v", err)
		}
		report, err := st.MigrateAll(testwait.Context(t))
		st.Close()
		if err != nil || !report.Ready {
			t.Fatalf("MigrateAll = ready %t, %v", report.Ready, err)
		}
		statements := proxy.snapshot()
		lock := slices.IndexFunc(statements, func(s membershipStatement) bool { return s.Class == "runner_lock" })
		if lock < 0 {
			t.Fatal("the observer recorded no runner lock")
		}
		return statements, statements[lock].PID
	}

	statements, runner := migrate()
	if problems := membershipRunnerProblems(statements, runner); len(problems) != 0 {
		t.Fatalf("the size-one judgment refused the actual runner's run on backend %d: %+v", runner, problems)
	}
	classes := map[string]int{}
	for _, stmt := range statements {
		if stmt.PID == runner {
			classes[stmt.Class]++
		}
	}
	t.Logf("first run: runner backend %d, statements by class %v", runner, classes)

	ready, again := migrate()
	problems := membershipRunnerProblems(ready, again)
	for _, class := range []string{"migration_record", "seed_select", "reconcile_entries"} {
		if !slices.ContainsFunc(problems, func(p membershipRunnerProblem) bool { return p.Reason == "missing" && p.Class == class }) {
			t.Fatalf("the size-one judgment of a run on a ready database = %+v, want reason missing for class %s", problems, class)
		}
	}
	t.Logf("second run on the ready database: refused with %+v", problems)
}

// TestMembershipObserverLabelsTransactions sends its own transactions through the
// membership observer to a real PostgreSQL server, so it holds whatever transaction
// options store.MigrateAll chooses. A bare BEGIN is labelled default, and an explicit
// BEGIN with the isolation level and access mode it names. The BEGIN, each statement
// inside its transaction and the COMMIT or ROLLBACK that ends it carry that label; a
// statement after the end carries none.
func TestMembershipObserverLabelsTransactions(t *testing.T) {
	t.Parallel()
	dsn := storetest.DatabaseURL(t)
	proxy := membershipDatabaseProxy(t, dsn)
	db := membershipConnect(t, proxy.url(t, dsn))
	steps := []struct {
		sql, isolation string
		readOnly       bool
	}{
		{"begin", "default", false},
		{"select 1", "default", false},
		{"commit", "default", false},
		{"select 2", "", false},
		{"begin isolation level repeatable read read only", "repeatable read", true},
		{"select 3", "repeatable read", true},
		{"rollback", "repeatable read", true},
		{"select 4", "", false},
	}
	for _, step := range steps {
		if _, err := db.Exec(testwait.Context(t), step.sql); err != nil {
			t.Fatalf("%s: %v", step.sql, err)
		}
	}
	backend := db.PgConn().PID()
	var observed []membershipStatement
	for _, stmt := range proxy.snapshot() {
		if stmt.PID == backend {
			observed = append(observed, stmt)
		}
	}
	if len(observed) != len(steps) {
		t.Fatalf("the observer recorded %d statements on the probe's backend, want %d", len(observed), len(steps))
	}
	for i, step := range steps {
		got := observed[i]
		if got.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(step.sql))) {
			t.Fatalf("statement %d on the probe's backend is not %q", i, step.sql)
		}
		if got.Isolation != step.isolation || got.ReadOnly != step.readOnly {
			t.Errorf("%q is labelled %q read_only=%t, want %q read_only=%t", step.sql, got.Isolation, got.ReadOnly, step.isolation, step.readOnly)
		}
	}
}
