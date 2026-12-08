package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// issueSessionsTableVersion is migration 1 of the issue_sessions derived table
// (20261204124950_issue_sessions.up.sql), right before the trigger migration (20261204124951).
// Seeding events at this version leaves issue_sessions empty so migrating to head seeds
// issue_sessions_fill and exercises the boot fill against pre-trigger history.
const issueSessionsTableVersion = 20261204124950

// issueSessionsBootFixture is published by issueSessionsBootTemplate.Build. Callers read it only
// after OpenBuilt has passed that template's sync.Once.
var issueSessionsBootFixture legiontest.Fixture

var issueSessionsBootTemplate = storetest.Built{
	Key:       "issue sessions boot: seeded before 20261204124951 and migrated to head",
	FromEmpty: true,
	Build:     buildPreTriggerIssueSessionsDB,
}

const (
	// issueSessionsBootWindow is the window during which the helper holds ACCESS EXCLUSIVE on
	// issue_sessions after FillIssueSessions logs its first lock wait, and also the bound within
	// which the no-helper case must populate issue_facts after the fill completes.
	issueSessionsBootWindow = 3 * time.Second

	// issueSessionsBootPoll is how often the held-lock window inspects pg_locks, the process
	// output, and issue_facts.
	issueSessionsBootPoll = 100 * time.Millisecond

	// issueSessionsBootFactsWait is how long the held-lock case waits after the helper commits
	// for the Legion facts consumer's first pass to write issue_facts rows. The consumer runs its
	// first pass immediately on start (legionfacts.Run), and a whole read of one seeded tree
	// finishes in under a second (consumer.go documents ~280 ms for 8 trees / 252 issues), so
	// 30 s is many times one pass while still failing promptly rather than hanging.
	issueSessionsBootFactsWait = 30 * time.Second

	issueSessionsWaitLine   = `msg="dispatch: the issue_sessions fill waits for the table lock"`
	issueSessionsFilledLine = `msg="dispatch: filled issue_sessions"`
)

type issueSessionPair struct {
	issue   string
	session string
}

type issueSessionsLockWaiter struct {
	pid             int32
	mode            string
	applicationName string
	query           string
}

func (w issueSessionsLockWaiter) String() string {
	return fmt.Sprintf("pid=%d mode=%s app=%q query=%q", w.pid, w.mode, w.applicationName, w.query)
}

// TestDispatchBootFillsIssueSessionsBeforeItStartsAReader is R5 of dispatch://INFRA-7766: a
// booting Dispatch server finishes store.FillIssueSessions before it starts any caller of the two
// statements that read issue_sessions — the Legion facts consumer (legionfacts.Run) and the HTTP
// listener (net.Listen), which serves the Legion board's PhaseWorkOf.
func TestDispatchBootFillsIssueSessionsBeforeItStartsAReader(t *testing.T) {
	t.Parallel()

	t.Run("waits for the fill before starting a reader", func(t *testing.T) {
		ctx := t.Context()
		database, fixture, wantPairs := seedPreTriggerIssueSessionsDB(t)
		databaseURL := databaseURLOf(t, database)

		// Hold ACCESS EXCLUSIVE on issue_sessions before the server starts so FillIssueSessions
		// hits 55P03 on its nowait lock and retries while any reader taking ACCESS SHARE would
		// queue in pg_locks.
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin helper transaction: %v", err)
		}
		committed := false
		t.Cleanup(func() {
			if !committed {
				_ = holder.Rollback(context.Background())
			}
		})
		if _, err := holder.Exec(ctx, `lock table issue_sessions in access exclusive mode`); err != nil {
			t.Fatalf("lock issue_sessions in access exclusive mode: %v", err)
		}

		process := startDispatchProcess(t, databaseURL)

		// Wait until FillIssueSessions itself has started and logged its first lock wait: this
		// guarantees migrations and earlier boot fills are done before the 3 s window begins.
		process.awaitLog(t, issueSessionsWaitLine)

		windowStart := time.Now()
		windowEnd := windowStart.Add(issueSessionsBootWindow)

		// First quiet look before running the positive control.
		requireBootQuiet(t, ctx, database, process, 0)
		quietLooks := 1

		// Positive control inside the window: run `select 1 from issue_sessions` on a test
		// connection in a goroutine, confirm the very next look sees it waiting for
		// AccessShareLock on issue_sessions, and then cancel that query before continuing the
		// quiet looks for the rest of the 3 s window.
		sawControl := verifyLockWaitPositiveControl(t, ctx, database, databaseURL, process, windowEnd)
		if !sawControl {
			t.Fatalf("positive control did not observe its own AccessShareLock waiter on issue_sessions within the %s window", issueSessionsBootWindow)
		}

		for time.Now().Before(windowEnd) {
			time.Sleep(issueSessionsBootPoll)
			requireBootQuiet(t, ctx, database, process, 0)
			quietLooks++
		}
		windowElapsed := time.Since(windowStart)

		// Release the table lock by committing the helper transaction; the boot must finish the
		// fill, become healthy, log the fill before the listening line, empty issue_sessions_fill,
		// match main's group-by over events, and populate issue_facts.
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("commit helper transaction: %v", err)
		}
		committed = true

		process.waitHealthy(t)

		output := process.Output.String()
		filledIdx := strings.Index(output, issueSessionsFilledLine)
		listeningIdx := strings.Index(output, process.listeningLine())
		if filledIdx < 0 || listeningIdx < 0 || filledIdx > listeningIdx {
			t.Fatalf("boot output has %s at %d and %s at %d; want filled before listening:\n%s",
				issueSessionsFilledLine, filledIdx, process.listeningLine(), listeningIdx, output)
		}

		if fillRows := countRows(t, ctx, database.Pool, `select count(*) from issue_sessions_fill`); fillRows != 0 {
			t.Fatalf("issue_sessions_fill holds %d rows after boot, want 0", fillRows)
		}

		gotPairs := readIssueSessions(t, ctx, database.Pool)
		requireSameIssueSessions(t, gotPairs, wantPairs)

		factRows, factsElapsed := waitForIssueFacts(t, ctx, database, process, fixture.Project, time.Now().Add(issueSessionsBootFactsWait))
		t.Logf("held-lock boot: %d quiet looks over %s (positive control seen), filled %d issue_sessions pairs before listening, wrote %d issue_facts rows in %s",
			quietLooks, windowElapsed.Round(time.Millisecond), len(gotPairs), factRows, factsElapsed.Round(time.Millisecond))
	})

	t.Run("writes issue_facts within 3s when no lock holds the fill", func(t *testing.T) {
		ctx := t.Context()
		database, fixture, wantPairs := seedPreTriggerIssueSessionsDB(t)
		databaseURL := databaseURLOf(t, database)

		process := startDispatchProcess(t, databaseURL)
		process.awaitLog(t, issueSessionsFilledLine)
		fillDone := process.loggedAt(t, issueSessionsFilledLine)

		factRows, _ := waitForIssueFacts(t, ctx, database, process, fixture.Project, fillDone.Add(issueSessionsBootWindow))
		factsAfterFill := time.Since(fillDone)
		if factsAfterFill > issueSessionsBootWindow {
			t.Fatalf("no-helper boot wrote %d issue_facts rows %s after fill end, want within %s",
				factRows, factsAfterFill.Round(time.Millisecond), issueSessionsBootWindow)
		}

		process.waitHealthy(t)
		output := process.Output.String()
		filledIdx := strings.Index(output, issueSessionsFilledLine)
		listeningIdx := strings.Index(output, process.listeningLine())
		if filledIdx < 0 || listeningIdx < 0 || filledIdx > listeningIdx {
			t.Fatalf("no-helper boot output has %s at %d and %s at %d; want filled before listening:\n%s",
				issueSessionsFilledLine, filledIdx, process.listeningLine(), listeningIdx, output)
		}
		if fillRows := countRows(t, ctx, database.Pool, `select count(*) from issue_sessions_fill`); fillRows != 0 {
			t.Fatalf("no-helper boot left %d rows in issue_sessions_fill, want 0", fillRows)
		}
		gotPairs := readIssueSessions(t, ctx, database.Pool)
		requireSameIssueSessions(t, gotPairs, wantPairs)

		t.Logf("no-helper boot: filled %d issue_sessions pairs and wrote %d issue_facts rows %s after fill end (within %s)",
			len(gotPairs), factRows, factsAfterFill.Round(time.Millisecond), issueSessionsBootWindow)
	})
}

// buildPreTriggerIssueSessionsDB seeds one Legion tree before the issue_sessions triggers exist,
// then migrates to head, leaving the boot fill's null cursor ready for each clone.
func buildPreTriggerIssueSessionsDB(ctx context.Context, databaseURL string) error {
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open the issue_sessions boot template: %w", err)
	}
	defer database.Pool.Close()
	if err := database.MigrateThrough(ctx, issueSessionsTableVersion); err != nil {
		return fmt.Errorf("migrate the issue_sessions boot template through %d: %w", issueSessionsTableVersion, err)
	}
	fixture, err := legiontest.Write(ctx, database.Pool, legiontest.Spec{Trees: 1})
	if err != nil {
		return fmt.Errorf("seed the Legion history: %w", err)
	}
	if len(fixture.PhaseWork) == 0 {
		return fmt.Errorf("legiontest.Write with Trees: 1 wrote no issue with Legion phase work")
	}
	var n int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_sessions`).Scan(&n); err != nil {
		return fmt.Errorf("count issue_sessions before the trigger migration: %w", err)
	}
	if n != 0 {
		return fmt.Errorf("issue_sessions holds %d rows before the trigger migration, want 0", n)
	}
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate seeded database to head: %w", err)
	}
	issueSessionsBootFixture = fixture
	return nil
}

// seedPreTriggerIssueSessionsDB clones the seeded, migrated template and verifies the pre-boot
// invariants on the clone.
func seedPreTriggerIssueSessionsDB(t *testing.T) (*store.Store, legiontest.Fixture, map[issueSessionPair]time.Time) {
	t.Helper()
	ctx := t.Context()
	database := storetest.OpenBuilt(t, issueSessionsBootTemplate)
	fixture := issueSessionsBootFixture
	t.Log(fixture.Summary())
	if len(fixture.PhaseWork) == 0 {
		t.Fatal("legiontest.Seed with Trees: 1 wrote no issue with Legion phase work")
	}

	if n := countRows(t, ctx, database.Pool, `select count(*) from issue_sessions`); n != 0 {
		t.Fatalf("issue_sessions holds %d rows after migrating to head and before boot fill, want 0", n)
	}
	var fillCount int
	var notStarted bool
	if err := database.Pool.QueryRow(ctx, `
		select count(*), coalesce(bool_and(issue_key is null and seq is null), false)
		  from issue_sessions_fill
	`).Scan(&fillCount, &notStarted); err != nil {
		t.Fatalf("check issue_sessions_fill before boot: %v", err)
	}
	if fillCount != 1 || !notStarted {
		t.Fatalf("issue_sessions_fill before boot: rows=%d notStarted=%v, want 1 row with null cursor", fillCount, notStarted)
	}
	if n := countRows(t, ctx, database.Pool, `select count(*) from issue_facts`); n != 0 {
		t.Fatalf("issue_facts holds %d rows before boot, want 0", n)
	}

	wantPairs := readMainIssueSessions(t, ctx, database.Pool)
	if len(wantPairs) == 0 {
		t.Fatal("seeded events hold 0 (issue_key, session_id) pairs; need > 0 to exercise the fill")
	}
	return database, fixture, wantPairs
}

// issueSessionsLockWaiters returns every backend in the current database that is waiting
// (`not granted`) for a lock on public.issue_sessions. Scoping by current_database() is required
// because databases cloned with strategy file_copy share relation OIDs across parallel tests.
func issueSessionsLockWaiters(t *testing.T, ctx context.Context, pool *store.Pool) []issueSessionsLockWaiter {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select l.pid, l.mode, coalesce(a.application_name, ''), coalesce(a.query, '')
		  from pg_locks l
		  left join pg_stat_activity a on a.pid = l.pid
		 where l.database = (select oid from pg_database where datname = current_database())
		   and l.relation = 'public.issue_sessions'::regclass
		   and not l.granted
	`)
	if err != nil {
		t.Fatalf("query pg_locks for issue_sessions waiters: %v", err)
	}
	defer rows.Close()
	var waiters []issueSessionsLockWaiter
	for rows.Next() {
		var w issueSessionsLockWaiter
		if err := rows.Scan(&w.pid, &w.mode, &w.applicationName, &w.query); err != nil {
			t.Fatalf("scan pg_locks waiter: %v", err)
		}
		waiters = append(waiters, w)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate pg_locks waiters: %v", err)
	}
	return waiters
}

// requireBootQuiet asserts that during the held-lock window the server is still running, has not
// logged its listening line, has written no issue_facts row, and no backend (other than an
// optional allowedPID owned by the positive control) waits on issue_sessions in pg_locks.
func requireBootQuiet(t *testing.T, ctx context.Context, database *store.Store, process *dispatchProcess, allowedPID int32) []issueSessionsLockWaiter {
	t.Helper()
	select {
	case <-process.Exited:
		t.Fatalf("Dispatch exited during the held-lock window (%s):\n%s", process.Cmd.ProcessState, process.Output.String())
	default:
	}

	waiters := issueSessionsLockWaiters(t, ctx, database.Pool)
	var unexpected []string
	for _, w := range waiters {
		if allowedPID != 0 && w.pid == allowedPID {
			continue
		}
		unexpected = append(unexpected, w.String())
	}
	if len(unexpected) > 0 {
		t.Fatalf("unexpected backend(s) waiting on issue_sessions while FillIssueSessions holds off boot: %s\nDispatch's output:\n%s",
			strings.Join(unexpected, "; "), process.Output.String())
	}

	if process.logged(process.listeningLine()) {
		t.Fatalf("Dispatch logged its listening line while FillIssueSessions was still blocked on the table lock:\n%s",
			process.Output.String())
	}

	if factRows := countRows(t, ctx, database.Pool, `select count(*) from issue_facts`); factRows != 0 {
		t.Fatalf("issue_facts holds %d rows while FillIssueSessions is still blocked on the table lock:\n%s",
			factRows, process.Output.String())
	}
	return waiters
}

// verifyLockWaitPositiveControl runs `select 1 from issue_sessions` on a separate connection in a
// goroutine inside the held-lock window, proves that the look sees it waiting for AccessShareLock
// on issue_sessions while no other backend waits, and then cancels the query and waits for its
// backend to leave pg_locks before returning.
func verifyLockWaitPositiveControl(t *testing.T, ctx context.Context, database *store.Store, databaseURL string, process *dispatchProcess, windowEnd time.Time) bool {
	t.Helper()
	probeConn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open positive-control connection: %v", err)
	}
	defer probeConn.Close(context.Background())

	var probePID int32
	if err := probeConn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&probePID); err != nil {
		t.Fatalf("read positive-control backend pid: %v", err)
	}

	probeCtx, cancelProbe := context.WithCancel(ctx)
	probeDone := make(chan error, 1)
	go func() {
		_, execErr := probeConn.Exec(probeCtx, `select 1 from issue_sessions`)
		probeDone <- execErr
	}()
	probeReaped := false
	defer func() {
		if !probeReaped {
			cancelProbe()
			_, _ = database.Pool.Exec(context.Background(), `select pg_cancel_backend($1)`, probePID)
			<-probeDone
		}
	}()

	sawControl := false
	for !sawControl && time.Now().Before(windowEnd) {
		time.Sleep(issueSessionsBootPoll)
		waiters := requireBootQuiet(t, ctx, database, process, probePID)
		for _, w := range waiters {
			if w.pid == probePID && w.mode == "AccessShareLock" {
				sawControl = true
				break
			}
		}
	}

	cancelProbe()
	_, _ = database.Pool.Exec(ctx, `select pg_cancel_backend($1)`, probePID)
	<-probeDone
	probeReaped = true
	_ = probeConn.Close(context.Background())

	// Wait for Postgres to clear the cancelled probe's lock entry so the next quiet look does not
	// mistake our own probe for a Dispatch reader.
	testwait.Eventually(t, "Postgres to clear the cancelled probe's lock entry", func() bool {
		for _, w := range issueSessionsLockWaiters(t, ctx, database.Pool) {
			if w.pid == probePID {
				return false
			}
		}
		return true
	})

	return sawControl
}

// waitForIssueFacts waits until issue_facts holds at least one row for project before deadline,
// failing promptly if the process exits first.
func waitForIssueFacts(t *testing.T, ctx context.Context, database *store.Store, process *dispatchProcess, project string, deadline time.Time) (int, time.Duration) {
	t.Helper()
	started := time.Now()
	for {
		rows := countRows(t, ctx, database.Pool, `select count(*) from issue_facts where project_key = $1`, project)
		if rows > 0 {
			return rows, time.Since(started)
		}
		select {
		case <-process.Exited:
			t.Fatalf("Dispatch exited before writing issue_facts for %s (%s):\n%s",
				project, process.Cmd.ProcessState, process.Output.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("issue_facts still holds 0 rows for %s after deadline (waited %s):\n%s",
				project, time.Since(started).Round(time.Millisecond), process.Output.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func countRows(t *testing.T, ctx context.Context, pool *store.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return n
}

func readIssueSessions(t *testing.T, ctx context.Context, pool *store.Pool) map[issueSessionPair]time.Time {
	t.Helper()
	rows, err := pool.Query(ctx, `select issue_key, session_id, first_at from issue_sessions`)
	if err != nil {
		t.Fatalf("read issue_sessions: %v", err)
	}
	defer rows.Close()
	got := map[issueSessionPair]time.Time{}
	for rows.Next() {
		var pair issueSessionPair
		var firstAt time.Time
		if err := rows.Scan(&pair.issue, &pair.session, &firstAt); err != nil {
			t.Fatalf("scan issue_sessions row: %v", err)
		}
		got[pair] = firstAt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate issue_sessions: %v", err)
	}
	return got
}

// readMainIssueSessions computes main's group-by answer directly from events under main's
// sessionWrote predicate.
func readMainIssueSessions(t *testing.T, ctx context.Context, pool *store.Pool) map[issueSessionPair]time.Time {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select issue_key, actor->>'id', min(created_at)
		  from events
		 where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
		 group by 1, 2
	`)
	if err != nil {
		t.Fatalf("read main issue_sessions from events: %v", err)
	}
	defer rows.Close()
	want := map[issueSessionPair]time.Time{}
	for rows.Next() {
		var pair issueSessionPair
		var firstAt time.Time
		if err := rows.Scan(&pair.issue, &pair.session, &firstAt); err != nil {
			t.Fatalf("scan main issue_sessions row: %v", err)
		}
		want[pair] = firstAt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate main issue_sessions: %v", err)
	}
	return want
}

func requireSameIssueSessions(t *testing.T, got, want map[issueSessionPair]time.Time) {
	t.Helper()
	if len(want) == 0 {
		t.Fatal("expected more than 0 issue_sessions pairs")
	}
	if len(got) != len(want) {
		t.Fatalf("issue_sessions holds %d pairs, want %d", len(got), len(want))
	}
	for pair, wantAt := range want {
		gotAt, ok := got[pair]
		if !ok {
			t.Fatalf("issue_sessions is missing pair %+v (want first_at=%s)", pair, wantAt)
		}
		if !gotAt.Equal(wantAt) {
			t.Fatalf("issue_sessions pair %+v has first_at=%s, want %s", pair, gotAt, wantAt)
		}
	}
}
