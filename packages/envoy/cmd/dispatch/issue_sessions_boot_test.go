package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legiontest"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// issueSessionsBootProject is the project the boot template's Legion history is written under,
// and the one each subtest waits for issue_facts of.
const issueSessionsBootProject = "BOOT"

var issueSessionsBootTemplate = storetest.Filled{
	Key: "Dispatch boot with pending issue_sessions fill",
	Fill: func(ctx context.Context, database *store.Store) error {
		fixture, err := legiontest.Write(ctx, database.Pool, legiontest.Spec{Project: issueSessionsBootProject, Trees: 1})
		if err != nil {
			return fmt.Errorf("write the boot template's Legion history: %w", err)
		}
		if len(fixture.PhaseWork) == 0 {
			return fmt.Errorf("legiontest.Write with Trees: 1 wrote no issue with Legion phase work")
		}
		if _, err := database.Pool.Exec(ctx, `delete from issue_sessions`); err != nil {
			return fmt.Errorf("clear the boot template's issue_sessions: %w", err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into issue_sessions_fill (singleton) select true where exists (select from public.events)`); err != nil {
			return fmt.Errorf("write the boot template's pending issue_sessions_fill row: %w", err)
		}
		return nil
	},
}

const (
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
//
// The held-fill leaf holds ACCESS EXCLUSIVE on issue_sessions before the server starts, so the
// fill waits for the lock, and looks in pg_locks for a reader queued behind it
// (requireBootBlocked), with a reader of its own as the looks' positive control. It sees an early
// reader only while those looks run: a reader that issues its first statement after them and
// before the fill ends passes them. So, after the first Legion facts pass, the leaf compares the
// issue_facts rows that pass wrote with the rows the facts computation
// (legionfacts.ComputeProject) gives from the filled issue_sessions of the same database, at the
// moment and under the build that pass recorded (requireFactsAsComputed). A reader that read
// issue_sessions before the fill's last batch with rows committed saw missing pairs and wrote
// other rows, and no timer rewrites a row (legionfacts.Run), so the comparison fails whenever
// such a read happens, whatever its timing. A read after that batch, before the empty last batch
// removes the progress row, sees every pair and writes the same rows: it changes no fact, and the
// comparison does not claim to see it. The comparison's negative control is the facts computed
// from the clone before the fill, with no pairs, which it must fail.
func TestDispatchBootFillsIssueSessionsBeforeItStartsAReader(t *testing.T) {
	t.Parallel()

	t.Run("waits for the fill before starting a reader", func(t *testing.T) {
		t.Parallel()

		ctx := testwait.Context(t)
		database, wantPairs := openOwedFillDB(t)
		databaseURL := databaseURLOf(t, database)

		// The control's facts, computed while issue_sessions holds no pair and the fill is owed
		// (openOwedFillDB). The fixture's history ends before this clock and before the pass's
		// (legiontest.Spec.Now defaults to the moment the template was written), so this
		// computation and the one after the pass read the same events and differ only in the pairs.
		before, _, err := legionfacts.ComputeProject(ctx, database.Pool, issueSessionsBootProject, time.Now().UTC())
		if err != nil {
			t.Fatalf("compute the facts of %s before the fill: %v", issueSessionsBootProject, err)
		}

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

		// The fill's own lock-wait line proves that migrations and earlier boot fills have
		// finished, and that this boot cannot pass FillIssueSessions while we hold the lock.
		process.awaitLog(t, issueSessionsWaitLine)
		requireBootBlocked(t, ctx, database, process, 0)

		// Observe a real reader queued behind our lock, then cancel and reap it: a reader seen
		// waiting in pg_locks shows that requireBootBlocked's look can detect one while boot is blocked.
		verifyLockWaitPositiveControl(t, ctx, database, databaseURL, process)
		requireBootBlocked(t, ctx, database, process, 0)

		// Release the table lock by committing the helper transaction; the boot must finish the
		// fill, become healthy, log the fill before the listening line, empty issue_sessions_fill,
		// match main's group-by over events, and populate issue_facts.
		if err := holder.Commit(ctx); err != nil {
			t.Fatalf("commit helper transaction: %v", err)
		}
		committed = true

		process.awaitLog(t, issueSessionsFilledLine)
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

		factRows := waitForIssueFacts(t, ctx, database, process, issueSessionsBootProject)
		passAt, build := factsPassOf(t, ctx, database.Pool, issueSessionsBootProject)
		after, _, err := legionfacts.ComputeProject(ctx, database.Pool, issueSessionsBootProject, passAt)
		if err != nil {
			t.Fatalf("compute the facts of %s from the filled issue_sessions at %s: %v", issueSessionsBootProject, passAt, err)
		}
		if len(after) == 0 {
			t.Fatalf("the facts computation answers no row of %s from the filled issue_sessions at %s, so the comparison holds nothing",
				issueSessionsBootProject, passAt)
		}
		if moved := requireFactsAsComputed(t, ctx, database, issueSessionsBootProject, build, after); len(moved) == 0 {
			t.Logf("the %d issue_facts rows the first facts pass wrote at %s are the rows the facts computation gives from the filled issue_sessions",
				len(after), passAt.Format(time.RFC3339Nano))
		}
		explaintest.RequireControlFails(t, "facts computed from the clone before the fill, with no pairs", "the control",
			"facts a pass computed before the fill from facts it computed after it", nil, func(tb testing.TB) {
				requireFactsAsComputed(tb, ctx, database, issueSessionsBootProject, build, before)
			})
		t.Logf("held-lock boot: positive-control waiter observed and reaped, filled %d issue_sessions pairs before listening, wrote %d issue_facts rows",
			len(gotPairs), factRows)
	})

	t.Run("writes issue_facts when no lock holds the fill", func(t *testing.T) {
		t.Parallel()

		ctx := testwait.Context(t)
		database, wantPairs := openOwedFillDB(t)
		databaseURL := databaseURLOf(t, database)

		process := startDispatchProcess(t, databaseURL)
		process.awaitLog(t, issueSessionsFilledLine)
		factRows := waitForIssueFacts(t, ctx, database, process, issueSessionsBootProject)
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

		t.Logf("no-helper boot: filled %d issue_sessions pairs before listening and wrote %d issue_facts rows",
			len(gotPairs), factRows)
	})
}

// The real pre-trigger migration path stays in legion/metrics' TestAnEmptyLogOwesNoFill case (ii)
// and TestEachFactsReadAnswersMainsRows.
func openOwedFillDB(t *testing.T) (*store.Store, map[issueSessionPair]time.Time) {
	t.Helper()
	ctx := testwait.Context(t)
	database := storetest.OpenFilled(t, issueSessionsBootTemplate)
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
	return database, wantPairs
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

// requireBootBlocked reads the state after the fill's own lock wait: the server is still running,
// has not logged its listening line, has written no issue_facts row, and no backend (other than
// the optional allowedPID owned by the positive control) waits on issue_sessions in pg_locks.
func requireBootBlocked(t *testing.T, ctx context.Context, database *store.Store, process *dispatchProcess, allowedPID int32) []issueSessionsLockWaiter {
	t.Helper()
	select {
	case <-process.Exited:
		t.Fatalf("Dispatch exited while the fill was blocked on the table lock (%s):\n%s", process.Cmd.ProcessState, process.Output.String())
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

// verifyLockWaitPositiveControl runs a reader on a separate connection, waits for its
// AccessShareLock waiter while boot is blocked, then cancels and reaps it and waits for its
// backend to leave pg_locks. Each look (requireBootBlocked) also fails on any other backend that
// waits on issue_sessions, such as a Dispatch reader.
func verifyLockWaitPositiveControl(t *testing.T, ctx context.Context, database *store.Store, databaseURL string, process *dispatchProcess) {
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
	defer cancelProbe()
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
			testwait.Receive(t, "the cancelled positive-control reader to return during cleanup", probeDone)
		}
	}()

	testwait.Until(t, "the positive-control reader to wait for AccessShareLock on issue_sessions", func() (withOutput[[]issueSessionsLockWaiter], bool) {
		waiters := requireBootBlocked(t, ctx, database, process, probePID)
		for _, w := range waiters {
			if w.pid == probePID && w.mode == "AccessShareLock" {
				return readWith(waiters, process.Output), true
			}
		}
		select {
		case err := <-probeDone:
			probeReaped = true
			t.Fatalf("positive-control reader returned before its AccessShareLock waiter was observed: %v", err)
		default:
		}
		return readWith(waiters, process.Output), false
	})
	cancelProbe()
	_, _ = database.Pool.Exec(ctx, `select pg_cancel_backend($1)`, probePID)
	testwait.Receive(t, "the cancelled positive-control reader to return", probeDone)
	probeReaped = true
	_ = probeConn.Close(context.Background())

	// The control ends once the call is reaped and its lock entry is gone, so the next look
	// (requireBootBlocked with no allowed pid) cannot take the probe for a Dispatch reader.
	testwait.Until(t, "Postgres to clear the cancelled probe's lock entry", func() (withOutput[[]issueSessionsLockWaiter], bool) {
		waiters := requireBootBlocked(t, ctx, database, process, probePID)
		for _, w := range waiters {
			if w.pid == probePID {
				return readWith(waiters, process.Output), false
			}
		}
		return readWith(waiters, process.Output), true
	})
}

// waitForIssueFacts waits, through testwait.Until, for the real facts consumer to write a row for
// project, and fails at once if the process exits first.
func waitForIssueFacts(t *testing.T, ctx context.Context, database *store.Store, process *dispatchProcess, project string) int {
	t.Helper()
	return testwait.Until(t, "Dispatch to write issue_facts for "+project, func() (withOutput[int], bool) {
		rows := countRows(t, ctx, database.Pool, `select count(*) from issue_facts where project_key = $1`, project)
		select {
		case <-process.Exited:
			t.Fatalf("Dispatch exited before writing issue_facts for %s (%s):\n%s",
				project, process.Cmd.ProcessState, process.Output.String())
		default:
		}
		return readWith(rows, process.Output), rows > 0
	}).read
}

// factsPassOf reads the moment and the build the first facts pass of project recorded on the
// rows it wrote: their updated_at, which every row of one pass carries, and their written_build,
// the pass's Deps.Build (processBuild, never empty, in a column that holds no null). It fails t
// unless the rows hold exactly one build.
func factsPassOf(t *testing.T, ctx context.Context, pool *store.Pool, project string) (time.Time, string) {
	t.Helper()
	var builds int
	var build string
	var at time.Time
	if err := pool.QueryRow(ctx, `
		select count(distinct written_build), min(written_build), max(updated_at)
		  from issue_facts
		 where project_key = $1
	`, project).Scan(&builds, &build, &at); err != nil {
		t.Fatalf("read the facts pass of %s: %v", project, err)
	}
	if builds != 1 {
		t.Fatalf("issue_facts of %s holds %d builds, want the one build of the first facts pass", project, builds)
	}
	return at, build
}

// requireFactsAsComputed holds the stored issue_facts rows of project to rows: it makes the
// facts' own whole write of rows under build (legionfacts.WriteProject, Whole) in a transaction it
// rolls back whatever happens, and fails tb through Errorf, naming the keys, where that write
// moved any key: a row its upsert inserted or changed, or a stored row it deleted because rows
// holds none of that issue. The write compares every column but updated_at, so this copies none
// of its columns. It answers the keys that moved.
func requireFactsAsComputed(tb testing.TB, ctx context.Context, database *store.Store, project, build string, rows []legionfacts.Row) []string {
	tb.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		tb.Fatalf("begin the facts comparison's transaction: %v", err)
	}
	moved, err := legionfacts.WriteProject(ctx, tx, legionfacts.ProjectWrite{Project: project, Rows: rows, Whole: true, Build: build})
	if rollbackErr := tx.Rollback(context.Background()); rollbackErr != nil {
		err = errors.Join(err, fmt.Errorf("roll back: %w", rollbackErr))
	}
	if err != nil {
		tb.Fatalf("write the computed facts of %s in a transaction rolled back: %v", project, err)
	}
	if len(moved) > 0 {
		tb.Errorf("issue_facts of %s is not what the facts computation gives: a whole write of its %d rows under build %q moves %d stored rows: %s",
			project, len(rows), build, len(moved), strings.Join(moved, ", "))
	}
	return moved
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
