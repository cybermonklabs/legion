package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	versioncensus "github.com/sjawhar/envoy/internal/dispatch/census"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// censusLogStart is where the fake clocks of this file's tests begin, 10:00 UTC, so a walk that
// completes that day is next due at censusLogNextDay, the next UTC midnight.
var (
	censusLogStart   = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	censusLogNextDay = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
)

// censusLogState is the runner's capture_census_log_state row as a test reads it by SQL, its
// totals decoded.
type censusLogState struct {
	Cycle     int64
	Day       string
	After     string
	Totals    versioncensus.Totals
	Completed bool
	Version   int64
	Claimed   bool
}

func readCensusLogState(t *testing.T, ctx context.Context, db *store.Store) censusLogState {
	t.Helper()
	var state censusLogState
	var day, after *string
	var totals []byte
	if err := db.Pool.QueryRow(ctx, `
		select cycle, cycle_day::text, after_artifact_id::text, totals, completed_at is not null, version,
			claim_token is not null
		from capture_census_log_state`).Scan(&state.Cycle, &day, &after, &totals, &state.Completed, &state.Version,
		&state.Claimed); err != nil {
		t.Fatalf("read the census log state: %v", err)
	}
	if day != nil {
		state.Day = *day
	}
	if after != nil {
		state.After = *after
	}
	if totals != nil {
		decoded, err := versioncensus.DecodeTotals(totals)
		if err != nil {
			t.Fatalf("decode the census log state's totals: %v", err)
		}
		state.Totals = decoded
	}
	return state
}

func requireCensusLogState(t *testing.T, ctx context.Context, db *store.Store, when string, want censusLogState) {
	t.Helper()
	if got := readCensusLogState(t, ctx, db); got != want {
		t.Fatalf("the census log state %s is %+v, want %+v", when, got, want)
	}
}

// seedCensusLogDocuments writes n documents of project key, each with a written version and a
// version with neither a source nor a classification, and answers their ids in the census's walk
// order.
func seedCensusLogDocuments(t *testing.T, ctx context.Context, db *store.Store, key string, n int) []string {
	t.Helper()
	seedCensusProject(t, ctx, db, key)
	var ids []string
	for i := range n {
		id := seedCensusDocument(t, ctx, db, key, fmt.Sprintf("doc-%d", i), "doc",
			censusVersion{Markdown: "# Written " + censusSentinel}, censusVersion{Markdown: "# Owed " + censusSentinel})
		seedCensusSource(t, ctx, db, id, 1, store.SourceWritten)
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// censusLogTotals is the totals of a walk that read documents of seedCensusLogDocuments' and could
// not read unknown more.
func censusLogTotals(documents, unknown int64) versioncensus.Totals {
	totals := versioncensus.Totals{Documents: documents, Unknown: unknown}
	totals.Groups[versioncensus.SourceWritten] = documents
	totals.Groups[versioncensus.Unrecorded] = documents
	return totals
}

func newCensusLogs(db *store.Store, c clock.Clock, logs *logtest.Buffer, pageSize int) versionCensusLogs {
	return versionCensusLogs{db: db, clock: c, logger: slog.New(slog.NewJSONHandler(logs, nil)), pageSize: pageSize}
}

// censusLogLines is each structured line logs holds whose census attribute is kind.
func censusLogLines(t *testing.T, logs *logtest.Buffer, kind string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["census"] == kind {
			lines = append(lines, line)
		}
	}
	return lines
}

// censusLogStore is a store of one connection on database's database, whose statements tracer
// sees where it is not nil. A pass on it that asked for a second connection while it held one
// would be refused (store.ErrNestedAcquire) or wait for ever, so a pass that ends on it held at
// most one connection at a time.
func censusLogStore(t *testing.T, database *store.Store, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		if tracer != nil {
			config.ConnConfig.Tracer = tracer
		}
	})
}

// heldRead is a statement tracer that holds the first statement naming artifact among its
// arguments, the census's read of that document, until the statement's context ends or the test
// closes release, and closes holding once it holds it.
type heldRead struct {
	artifact string
	once     atomic.Bool
	holding  chan struct{}
	release  chan struct{}
}

func newHeldRead(artifact string) *heldRead {
	return &heldRead{artifact: artifact, holding: make(chan struct{}), release: make(chan struct{})}
}

func (h *heldRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !slices.Contains(data.Args, any(h.artifact)) || !h.once.CompareAndSwap(false, true) {
		return ctx
	}
	close(h.holding)
	select {
	case <-ctx.Done():
	case <-h.release:
	}
	return ctx
}

func (*heldRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// startCensusPass runs one pass of logs on a goroutine of its own and answers the channel its
// due time arrives on.
func startCensusPass(ctx context.Context, logs versionCensusLogs) <-chan time.Time {
	due := make(chan time.Time, 1)
	go func() { due <- logs.pass(ctx) }()
	return due
}

// The log runner walks the census in pages of its page size, one a second apart, across a
// restart and across processes, records the walk's totals in its one state row, logs each page
// and, at the walk's end, the walk's totals, with no document text, and is next due at the next
// UTC midnight, when it starts the next day's walk. A process that boots on a day whose walk is
// done writes nothing and is due at that midnight too.
//
// Failing controls: a pass that reads the walk from its start rather than its cursor counts the
// first two documents twice after the restart; a completion due a minute on rather than at the
// next midnight leaves no timer armed for censusLogNextDay.
func TestCaptureCensusLogsCompletionAndDaily(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	docs := seedCensusLogDocuments(t, ctx, database, "CLD", 5)
	fake := clocktest.New(censusLogStart)
	var logs logtest.Buffer

	run := func(db *store.Store) (stop func()) {
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			runVersionCensusLogs(runCtx, newCensusLogs(db, fake, &logs, 2))
		}()
		stopped := false
		stop = func() {
			if !stopped {
				stopped = true
				cancel()
				testwait.Receive(t, "the census log runner to stop", done)
			}
		}
		t.Cleanup(stop)
		return stop
	}

	stopFirst := run(database)
	fake.AwaitArmedAt(t, "the first process's next page", censusLogStart.Add(time.Second))
	requireCensusLogState(t, ctx, database, "after the boot pass", censusLogState{
		Cycle: 1, Day: "2026-12-14", After: docs[1], Totals: censusLogTotals(2, 0), Version: 1,
	})
	stopFirst()

	stopSecond := run(storetest.SecondProcess(t, database))
	fake.AwaitArmedAt(t, "the second process's next page", censusLogStart.Add(time.Second))
	requireCensusLogState(t, ctx, database, "after the second process's boot pass", censusLogState{
		Cycle: 1, Day: "2026-12-14", After: docs[3], Totals: censusLogTotals(4, 0), Version: 2,
	})
	fake.Advance(time.Second)
	fake.AwaitArmedAt(t, "the next day's walk", censusLogNextDay)
	complete := censusLogState{Cycle: 1, Day: "2026-12-14", After: docs[4], Totals: censusLogTotals(5, 0), Completed: true, Version: 3}
	requireCensusLogState(t, ctx, database, "once the walk is complete", complete)

	stopThird := run(storetest.SecondProcess(t, database))
	fake.AwaitArmedCountAt(t, "the next day's walk in both running processes", censusLogNextDay, 2)
	requireCensusLogState(t, ctx, database, "after a boot on the day the walk completed", complete)
	stopThird()

	var pages []string
	for _, line := range censusLogLines(t, &logs, "page") {
		pages = append(pages, fmt.Sprintf("documents=%v complete=%v", line["documents"], line["complete"]))
	}
	if want := []string{"documents=2 complete=false", "documents=2 complete=false", "documents=1 complete=true"}; !slices.Equal(pages, want) {
		t.Errorf("the runner logged the pages %v, want %v", pages, want)
	}
	completed := censusLogLines(t, &logs, "completed")
	if len(completed) != 1 {
		t.Fatalf("the runner logged %d walk totals, want 1:\n%s", len(completed), logs.String())
	}
	got := fmt.Sprintf("cycle=%v day=%v documents=%v unknown=%v outcome=%v written=%v unrecorded=%v",
		completed[0]["cycle"], completed[0]["day"], completed[0]["documents"], completed[0]["unknown"], completed[0]["outcome"],
		completed[0][versioncensus.SourceWritten.String()], completed[0][versioncensus.Unrecorded.String()])
	if want := "cycle=1 day=2026-12-14 documents=5 unknown=0 outcome=complete written=5 unrecorded=5"; got != want {
		t.Errorf("the runner logged the walk's totals %s, want %s", got, want)
	}

	fake.Set(censusLogNextDay)
	fake.AwaitArmedAt(t, "the next day's second page", censusLogNextDay.Add(time.Second))
	requireCensusLogState(t, ctx, database, "after the next day's first page", censusLogState{
		Cycle: 2, Day: "2026-12-15", After: docs[1], Totals: censusLogTotals(2, 0), Version: 4,
	})
	stopSecond()

	if strings.Contains(logs.String(), censusSentinel) {
		t.Errorf("the runner logged document text:\n%s", logs.String())
	}
}

// Each pass of the log runner reads at most its page, within 5 s of its claim on the runner's
// own clock: its document reads end at the claim's 4.5 s and its record at 5 s. A document the read
// deadline cuts after another ends the page before it, and the next pass reads it first; a first
// document held past the read deadline is a read-failure unknown, the cursor moves past it, and
// the walk ends incomplete with that unknown rather than complete. A row another transaction
// locks, a claim another process holds, a claim, a read or a record that fails, and a page whose
// claim lapsed to another process each leave the row's walk as it stood and ask for a pass a
// minute later. Every pass runs on a store of one connection.
//
// Failing controls: reading every document after the cursor in one pass leaves the page budget's
// first pass at three documents; ending the page before a cut first document, as before a later
// one, leaves its unknown at 0; a record that names neither the claim's token, its version nor its
// cycle lets the process whose claim lapsed write its page over the other's.
func TestCaptureCensusLogPassIsBounded(t *testing.T) {
	t.Parallel()
	readDeadline, recordDeadline := censusLogStart.Add(4500*time.Millisecond), censusLogStart.Add(5*time.Second)
	retry := censusLogStart.Add(time.Minute)

	t.Run("the page budget", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		docs := seedCensusLogDocuments(t, ctx, database, "CPB", 3)
		var logs logtest.Buffer
		runner := newCensusLogs(censusLogStore(t, database, nil), clocktest.New(censusLogStart), &logs, 2)
		if due := runner.pass(ctx); !due.Equal(censusLogStart.Add(time.Second)) {
			t.Fatalf("the first pass is next due at %s, want a second on", due)
		}
		requireCensusLogState(t, ctx, database, "after the first pass", censusLogState{
			Cycle: 1, Day: "2026-12-14", After: docs[1], Totals: censusLogTotals(2, 0), Version: 1,
		})
		if due := runner.pass(ctx); !due.Equal(censusLogNextDay) {
			t.Fatalf("the pass that completes the walk is next due at %s, want %s", due, censusLogNextDay)
		}
		requireCensusLogState(t, ctx, database, "after the second pass", censusLogState{
			Cycle: 1, Day: "2026-12-14", After: docs[2], Totals: censusLogTotals(3, 0), Completed: true, Version: 2,
		})
	})

	// cut holds the read of docs[held] until the read deadline, and answers the due time of the
	// pass it held, once it has seen both deadlines armed for the claim.
	cut := func(t *testing.T, ctx context.Context, database *store.Store, docs []string, held int, logs *logtest.Buffer) (versionCensusLogs, time.Time) {
		t.Helper()
		fake := clocktest.New(censusLogStart)
		hold := newHeldRead(docs[held])
		runner := newCensusLogs(censusLogStore(t, database, hold), fake, logs, len(docs))
		due := startCensusPass(ctx, runner)
		testwait.Receive(t, "the read of the held document", hold.holding)
		fake.AwaitArmedAt(t, "the pass's read deadline", readDeadline)
		fake.AwaitArmedAt(t, "the pass's record deadline", recordDeadline)
		fake.Set(readDeadline)
		return runner, testwait.Receive(t, "the held pass", due)
	}

	t.Run("a later document cut by the read deadline", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		docs := seedCensusLogDocuments(t, ctx, database, "CLC", 3)
		var logs logtest.Buffer
		runner, due := cut(t, ctx, database, docs, 1, &logs)
		if !due.Equal(censusLogStart.Add(time.Second)) {
			t.Fatalf("the cut pass is next due at %s, want a second after its claim", due)
		}
		requireCensusLogState(t, ctx, database, "after the cut pass", censusLogState{
			Cycle: 1, Day: "2026-12-14", After: docs[0], Totals: censusLogTotals(1, 0), Version: 1,
		})
		if due := runner.pass(ctx); !due.Equal(censusLogNextDay) {
			t.Fatalf("the pass after the cut is next due at %s, want %s", due, censusLogNextDay)
		}
		requireCensusLogState(t, ctx, database, "after the pass after the cut", censusLogState{
			Cycle: 1, Day: "2026-12-14", After: docs[2], Totals: censusLogTotals(3, 0), Completed: true, Version: 2,
		})
	})

	t.Run("the first document held past the read deadline", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		docs := seedCensusLogDocuments(t, ctx, database, "CFH", 3)
		var logs logtest.Buffer
		runner, due := cut(t, ctx, database, docs, 0, &logs)
		if !due.Equal(censusLogStart.Add(time.Second)) {
			t.Fatalf("the held pass is next due at %s, want a second after its claim", due)
		}
		requireCensusLogState(t, ctx, database, "after the held pass", censusLogState{
			Cycle: 1, Day: "2026-12-14", After: docs[0], Totals: censusLogTotals(0, 1), Version: 1,
		})
		if due := runner.pass(ctx); !due.Equal(censusLogNextDay) {
			t.Fatalf("the pass after the held one is next due at %s, want %s", due, censusLogNextDay)
		}
		requireCensusLogState(t, ctx, database, "after the pass after the held one", censusLogState{
			Cycle: 1, Day: "2026-12-14", After: docs[2], Totals: censusLogTotals(2, 1), Completed: true, Version: 2,
		})
		unknown := censusLogLines(t, &logs, "unknown")
		if len(unknown) != 1 || unknown[0]["artifact"] != docs[0] || unknown[0]["reason"] != string(versioncensus.ReadCut) {
			t.Errorf("the runner logged the unknown documents %v, want %s cut by the read deadline", unknown, docs[0])
		}
		completed := censusLogLines(t, &logs, "completed")
		if len(completed) != 1 || completed[0]["outcome"] != "incomplete_with_unknowns" || completed[0]["unknown"] != float64(1) {
			t.Errorf("the runner logged the walk's totals %v, want one walk incomplete with 1 unknown", completed)
		}
	})

	t.Run("a locked row", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		seedCensusLogDocuments(t, ctx, database, "CLR", 1)
		locker, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = locker.Rollback(context.Background()) }()
		if _, err := locker.Exec(ctx, `select 1 from capture_census_log_state for update`); err != nil {
			t.Fatalf("lock the census log state: %v", err)
		}
		var logs logtest.Buffer
		runner := newCensusLogs(censusLogStore(t, database, nil), clocktest.New(censusLogStart), &logs, 1)
		if due := runner.pass(ctx); !due.Equal(retry) {
			t.Fatalf("a pass over the locked row is next due at %s, want %s", due, retry)
		}
		if err := locker.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		requireCensusLogState(t, ctx, database, "after a pass over the locked row", censusLogState{})
	})

	t.Run("a claimed row and a lapsed claim", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		docs := seedCensusLogDocuments(t, ctx, database, "CLL", 3)
		hold := newHeldRead(docs[0])
		var firstLogs, secondLogs logtest.Buffer
		first := newCensusLogs(censusLogStore(t, database, hold), clocktest.New(censusLogStart), &firstLogs, 3)
		firstDue := startCensusPass(ctx, first)
		testwait.Receive(t, "the first process's held read", hold.holding)

		secondClock := clocktest.New(censusLogStart)
		second := newCensusLogs(censusLogStore(t, database, nil), secondClock, &secondLogs, 3)
		if due := second.pass(ctx); !due.Equal(retry) {
			t.Fatalf("a pass while the first process's claim stands is next due at %s, want %s", due, retry)
		}
		requireCensusLogState(t, ctx, database, "while the first process's claim stands", censusLogState{
			Cycle: 1, Day: "2026-12-14", Claimed: true,
		})
		secondClock.Set(censusLogStart.Add(31 * time.Second))
		if due := second.pass(ctx); !due.Equal(censusLogNextDay) {
			t.Fatalf("the second process's pass past the first's claim is next due at %s, want %s", due, censusLogNextDay)
		}
		walked := censusLogState{Cycle: 1, Day: "2026-12-14", After: docs[2], Totals: censusLogTotals(3, 0), Completed: true, Version: 1}
		requireCensusLogState(t, ctx, database, "after the second process walked", walked)

		close(hold.release)
		if due := testwait.Receive(t, "the first process's pass", firstDue); !due.Equal(retry) {
			t.Fatalf("the pass whose claim lapsed is next due at %s, want %s", due, retry)
		}
		requireCensusLogState(t, ctx, database, "after the pass whose claim lapsed", walked)
		if pages := censusLogLines(t, &firstLogs, "page"); len(pages) != 0 {
			t.Errorf("the process whose claim lapsed logged the pages %v, want none", pages)
		}
	})

	t.Run("a failed claim, read and record", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := storetest.Open(t)
		docs := seedCensusLogDocuments(t, ctx, database, "CFR", 3)
		fake := clocktest.New(censusLogStart)
		var logs logtest.Buffer
		runner := newCensusLogs(censusLogStore(t, database, nil), fake, &logs, 3)
		failing := func(what, during, after string, next time.Time) {
			t.Helper()
			execCensusSeed(t, ctx, database, "fail the "+what, during)
			if due := runner.pass(ctx); !due.Equal(next) {
				t.Fatalf("a pass whose %s fails is next due at %s, want %s", what, due, next)
			}
			execCensusSeed(t, ctx, database, "stop failing the "+what, after)
		}

		failing("claim", `alter table capture_census_log_state add constraint census_test_no_claim check (claim_token is null) not valid`,
			`alter table capture_census_log_state drop constraint census_test_no_claim`, retry)
		requireCensusLogState(t, ctx, database, "after the failed claim", censusLogState{})
		failing("read", `alter table decision_keeps rename to census_test_decision_keeps`,
			`alter table census_test_decision_keeps rename to decision_keeps`, retry)
		requireCensusLogState(t, ctx, database, "after the failed read", censusLogState{Cycle: 1, Day: "2026-12-14", Claimed: true})
		fake.Set(retry)
		failing("record", `alter table capture_census_log_state add constraint census_test_no_page check (after_artifact_id is null) not valid`,
			`alter table capture_census_log_state drop constraint census_test_no_page`, retry.Add(time.Minute))
		requireCensusLogState(t, ctx, database, "after the failed record", censusLogState{Cycle: 1, Day: "2026-12-14", Claimed: true})
		fake.Set(retry.Add(time.Minute))
		if due := runner.pass(ctx); !due.Equal(censusLogNextDay) {
			t.Fatalf("the pass after the failures is next due at %s, want %s", due, censusLogNextDay)
		}
		requireCensusLogState(t, ctx, database, "after the pass after the failures", censusLogState{
			Cycle: 1, Day: "2026-12-14", After: docs[2], Totals: censusLogTotals(3, 0), Completed: true, Version: 1,
		})
	})
}
