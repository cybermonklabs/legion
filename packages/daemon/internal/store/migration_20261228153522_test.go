package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// The migration that keeps a closed-child check notice with its published key: a nullable payload on
// the key's own processed_events row. Its way back refuses while the release before would lose owed
// work, and its lock on processed_events is bounded as the tree fence's is.
const (
	publishedNoticePayloadVersion    = 20261228153522
	publishedNoticePayloadRelease    = "the release that keeps a closed-child check notice with its published key"
	publishedNoticePayloadLockBudget = 15 * time.Second
	publishedNoticePayloadColumn     = "column processed_events.payload "
)

// publishedNoticeProof is the key of a closed-child check notice published 71 hours ago, kept with
// the notice and its proof: a stored notice may still name it.
const publishedNoticeProof = `insert into processed_events (source, event_id, processed_at, payload) values
	('outbox-notice-published', 'legion-outbox:7:1798416000000000', now() - interval '71 hours',
	 '{"issue": "LEGION-2", "notice": {"kind": "closed-check-failed", "role": "architect", "reason": "Dispatch recorded failure.",
	   "closed_child": {"parent": "LEGION-1", "parent_task": "build-child", "tree": "LEGION-1", "generation": 1, "close_event": 21,
	   "close_seq": 2, "result_event": 22, "result_seq": 3, "result_id": "3b241101-e2bb-4255-8caf-4136c566a962"}}}')`

// publishedNoticeRow is a closed-child check notice row; resendOf, when not empty, makes it the
// first copy of that row, which the release before refuses to read.
func publishedNoticeRow(resendOf string) string {
	copied := ""
	if resendOf != "" {
		copied = `"resends": 1, "resend_of": ` + resendOf + `, `
	}
	return `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('notice', 'LEGION-2',
		'{"kind": "closed-check-failed", "role": "architect", "reason": "Dispatch recorded failure.", ` + copied + `
		  "closed_child": {"parent": "LEGION-1", "parent_task": "build-child", "tree": "LEGION-1", "generation": 1, "close_event": 21,
		  "close_seq": 2, "result_event": 22, "result_seq": 3, "result_id": "3b241101-e2bb-4255-8caf-4136c566a962"}}', 0, now(), '')`
}

// publishedNoticeCopyMark is the mark of the first copy of row 7 (daemon's reholdMark, source
// envoy-exception), written in the transaction that queued the copy: the copy's 72 hours run from it.
const publishedNoticeCopyMark = `insert into processed_events (source, event_id) values ('envoy-exception', 'legion-outbox:7#0')`

// The SQLSTATEs the way back refuses with: a proof kept within 72 hours, and a copy queued within
// its 72 hours.
const (
	wayBackUnexpiredProof = "LGW01"
	wayBackQueuedCopy     = "LGW02"
)

// refusedWith answers the SQLSTATE of the PostgreSQL error err carries, "" for none.
func refusedWith(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}

// publishedNoticePayloadStore is an empty store migrated through the payload's migration.
func publishedNoticePayloadStore(t *testing.T) *Store {
	t.Helper()
	st := emptyStore(t)
	migrateThrough(t, st, publishedNoticePayloadVersion)
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, publishedNoticePayloadVersion); len(got) != 1 {
		t.Fatalf("the store holds no version %d after its migration (%v): no migration of that version is embedded", publishedNoticePayloadVersion, got)
	}
	return st
}

// TestThePublishedNoticePayloadGoesUpBackAndUpAgain: the migration adds the payload column and its
// check and changes nothing else; on a store with nothing owed, its way back restores the store
// before it, and the migration then applies again.
func TestThePublishedNoticePayloadGoesUpBackAndUpAgain(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, publishedNoticePayloadVersion-1)
	execAll(t, st, `insert into processed_events (source, event_id) values
		('outbox-notice-published', 'legion-outbox:1:1798416000000000'), ('dispatch', 'dispatch-1')`)
	before := schemaShape(t, st)
	backExtra, backMissing, againExtra, againMissing := roundTrip(t, st, publishedNoticePayloadVersion,
		wayBackOf(t, publishedNoticePayloadVersion, publishedNoticePayloadRelease))
	added, removed := shapeDiff(schemaShape(t, st), before)
	if len(added) != 3 || len(removed) != 0 || !slices.Contains(added, "version 20261228153522") ||
		!slices.ContainsFunc(added, func(line string) bool { return strings.HasPrefix(line, publishedNoticePayloadColumn+"jsonb YES") }) ||
		!slices.ContainsFunc(added, func(line string) bool {
			return strings.HasPrefix(line, "constraint processed_events.processed_events_payload_of_published_key CHECK") && strings.HasSuffix(line, "NOT VALID")
		}) {
		t.Fatalf("the migration added %q and removed %q; want the nullable payload column, its check not validated, and the version alone", added, removed)
	}
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
}

// TestThePublishedNoticePayloadWayBackRefusesAnUnexpiredProof: a closed-child check notice published
// within 72 hours keeps its proof for a re-hold the release before cannot make, so the way back
// refuses before it drops anything, and the proof and the migration stay.
func TestThePublishedNoticePayloadWayBackRefusesAnUnexpiredProof(t *testing.T) {
	t.Parallel()
	st := publishedNoticePayloadStore(t)
	execAll(t, st, publishedNoticeProof)
	back := wayBackOf(t, publishedNoticePayloadVersion, publishedNoticePayloadRelease)
	if err := runWayBack(t, st, back); refusedWith(err) != wayBackUnexpiredProof {
		t.Fatalf("the way back beside an unexpired proof returned %v; want it refused", err)
	}
	if got := rowsAsText(t, st, `select payload->>'issue' from processed_events where source = 'outbox-notice-published'`); !slices.Equal(got, []string{"LEGION-2"}) {
		t.Fatalf("after the refused way back the published keys hold the notices of %v; want the proof of LEGION-2 kept", got)
	}
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, publishedNoticePayloadVersion); len(got) != 1 {
		t.Fatalf("the refused way back deleted the migration's version (%v)", got)
	}
}

// TestThePublishedNoticePayloadWayBackRefusesAQueuedCopy: a copy of a closed-child check notice
// queued within 72 hours names the row it copies, which the release before refuses to read, so the
// way back refuses while one waits and keeps it.
func TestThePublishedNoticePayloadWayBackRefusesAQueuedCopy(t *testing.T) {
	t.Parallel()
	st := publishedNoticePayloadStore(t)
	execAll(t, st, publishedNoticeRow("7"), publishedNoticeCopyMark)
	back := wayBackOf(t, publishedNoticePayloadVersion, publishedNoticePayloadRelease)
	if err := runWayBack(t, st, back); refusedWith(err) != wayBackQueuedCopy {
		t.Fatalf("the way back beside a queued copy returned %v; want it refused", err)
	}
	if got := rowsAsText(t, st, `select payload->>'resend_of' from outbox where kind = 'notice'`); !slices.Equal(got, []string{"7"}) {
		t.Fatalf("after the refused way back the outbox holds copies of %v; want the copy of row 7 kept", got)
	}
}

// TestThePublishedNoticePayloadWayBackRunsOnceTheProofAndTheCopyHaveSettled: the way back refuses
// while an unexpired proof or a copy within its 72 hours is owed, and runs once both have settled
// with time alone, whether or not a daemon ever delivers the copy: the proof past its 72 hours, and
// the copy past the 72 hours from its mark, which this release drops unpublished. It deletes the
// lapsed copy and one with no mark, and keeps the original row, which the release before reads, and
// the key.
func TestThePublishedNoticePayloadWayBackRunsOnceTheProofAndTheCopyHaveSettled(t *testing.T) {
	t.Parallel()
	st := publishedNoticePayloadStore(t)
	execAll(t, st, publishedNoticeProof, publishedNoticeRow("7"), publishedNoticeCopyMark, publishedNoticeRow("8"), publishedNoticeRow(""))
	back := wayBackOf(t, publishedNoticePayloadVersion, publishedNoticePayloadRelease)
	if err := runWayBack(t, st, back); refusedWith(err) != wayBackUnexpiredProof {
		t.Fatalf("the way back beside an unexpired proof and a queued copy returned %v; want it refused for the proof", err)
	}
	execAll(t, st, `update processed_events set processed_at = now() - interval '73 hours' where source = 'outbox-notice-published'`)
	if err := runWayBack(t, st, back); refusedWith(err) != wayBackQueuedCopy {
		t.Fatalf("the way back once the proof expired, beside the copy queued within 72 hours, returned %v; want it refused for the copy", err)
	}
	execAll(t, st, `update processed_events set processed_at = now() - interval '73 hours' where source = 'envoy-exception'`)
	if err := runWayBack(t, st, back); err != nil {
		t.Fatalf("the way back once the proof expired and the copy lapsed: %v", err)
	}
	if got := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'processed_events' and column_name = 'payload'`); len(got) != 0 {
		t.Fatalf("after the way back processed_events still has the column %v", got)
	}
	if got := rowsAsText(t, st, `select event_id from processed_events where source = 'outbox-notice-published'`); len(got) != 1 {
		t.Fatalf("after the way back the published keys are %v; want the one key kept", got)
	}
	if got := rowsAsText(t, st, `select coalesce(payload->>'resend_of', 'original') from outbox where kind = 'notice'`); !slices.Equal(got, []string{"original"}) {
		t.Fatalf("after the way back the outbox holds the closed-child rows %v; want the original row alone", got)
	}
}

// TestThePublishedNoticePayloadWayBackRunsOnAnEmptyStore is the sibling of the refusals: with
// nothing owed the way back runs, drops the column and the version, and runs again with no error.
func TestThePublishedNoticePayloadWayBackRunsOnAnEmptyStore(t *testing.T) {
	t.Parallel()
	st := publishedNoticePayloadStore(t)
	back := wayBackOf(t, publishedNoticePayloadVersion, publishedNoticePayloadRelease)
	for run := range 2 {
		if err := runWayBack(t, st, back); err != nil {
			t.Fatalf("run %d of the way back on an empty store: %v", run+1, err)
		}
	}
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, publishedNoticePayloadVersion); len(got) != 0 {
		t.Fatalf("after the way back the store still holds the version %v", got)
	}
	if shape := schemaShape(t, st); slices.ContainsFunc(shape, func(line string) bool { return strings.HasPrefix(line, publishedNoticePayloadColumn) }) {
		t.Fatal("after the way back processed_events still has its payload column")
	}
}

// payloadMigrationStores is a store migrated to the release before the payload's migration, with
// that migration, and a second store on the same database for the writers beside it.
func payloadMigrationStores(t *testing.T) (*Store, migrations.Migration, *Store) {
	t.Helper()
	ctx := context.Background()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	st.Pool().UseProject(testProject)
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == publishedNoticePayloadVersion })
	if at < 0 {
		t.Fatalf("no embedded migration is version %d", publishedNoticePayloadVersion)
	}
	if _, err := st.migrate(ctx, all[:at]); err != nil {
		t.Fatalf("migrate to the release before the payload: %v", err)
	}
	other, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the writers' store: %v", err)
	}
	other.Pool().UseProject(testProject)
	t.Cleanup(other.Close)
	return st, all[at], other
}

// holdProcessedEvents begins a writer that inserts a processed_events row and holds its lock until
// the test ends or commits it, as a fact transaction in flight does.
func holdProcessedEvents(t *testing.T, other *Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	writer, err := other.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(ctx, `insert into processed_events (source, event_id) values ('dispatch', 'dispatch-held')`); err != nil {
		t.Fatalf("the writer's insert: %v", err)
	}
	return writer
}

// payloadColumn reports whether processed_events has its payload column.
func payloadColumn(t *testing.T, st *Store) bool {
	t.Helper()
	return len(rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'processed_events' and column_name = 'payload'`)) == 1
}

// publishedNoticePayloadWriterBound is the longest a write of processed_events may wait beside the
// migration: one try's 500 ms lock wait, with 1.5 s more for a loaded test host.
const publishedNoticePayloadWriterBound = 2 * time.Second

// churnProcessedEvents keeps writing processed_events rows, one short transaction each, as the intake
// does, until the returned stop is called, which answers the longest any one write took.
func churnProcessedEvents(t *testing.T, other *Store) (stop func() time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var longest time.Duration
	var failed error
	wg.Add(1)
	go func() {
		defer wg.Done()
		for n := 0; ctx.Err() == nil; n++ {
			start := time.Now()
			_, err := other.Pool().Exec(ctx, `insert into processed_events (source, event_id) values ('dispatch', $1)`, "dispatch-churn-"+strconv.Itoa(n))
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				failed = err
				return
			}
			longest = max(longest, time.Since(start))
			time.Sleep(5 * time.Millisecond)
		}
	}()
	return func() time.Duration {
		t.Helper()
		cancel()
		wg.Wait()
		if failed != nil {
			t.Fatalf("a write of processed_events beside the migration failed: %v", failed)
		}
		return longest
	}
}

// TestThePublishedNoticePayloadMigrationWaitsOutAWriterWithinItsBudget: beside a fact transaction
// that holds processed_events, each of the migration's lock waits ends at 500 ms and it tries again,
// so the other writers of processed_events wait at most about one try's lock wait behind it; once
// the writer commits, the migration applies.
func TestThePublishedNoticePayloadMigrationWaitsOutAWriterWithinItsBudget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, migration, other := payloadMigrationStores(t)
	writer := holdProcessedEvents(t, other)
	writerPID := int32(writer.Conn().PgConn().PID())
	type outcome struct {
		ran bool
		err error
	}
	applied := make(chan outcome, 1)
	go func() {
		ran, err := st.apply(ctx, migration)
		applied <- outcome{ran: ran, err: err}
	}()
	var firstWait time.Time
	testwait.WithinPolling(t, publishedNoticePayloadLockBudget, testwait.Poll, "the payload migration to try its lock on processed_events again", func() bool {
		select {
		case got := <-applied:
			t.Fatalf("the payload migration ended while the writer held processed_events: applied %t, %v", got.ran, got.err)
		default:
		}
		var wait time.Time
		err := st.Pool().QueryRow(ctx, `
			select waitstart from pg_locks
			where locktype = 'relation' and relation = 'processed_events'::regclass
			  and database = (select oid from pg_database where datname = current_database())
			  and not granted and waitstart is not null and $1::int = any(pg_blocking_pids(pid))`, writerPID).Scan(&wait)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatalf("observe the payload migration waiting on its writer: %v", err)
		}
		if firstWait.IsZero() {
			firstWait = wait
		}
		return !wait.Equal(firstWait)
	})
	stop := churnProcessedEvents(t, other)
	time.Sleep(3 * time.Second)
	if longest := stop(); longest > publishedNoticePayloadWriterBound {
		t.Errorf("a write of processed_events waited %s beside the migration's tries, want at most %s", longest, publishedNoticePayloadWriterBound)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("the writer's commit: %v", err)
	}
	if got := testwait.Receive(t, "the payload migration after the writer commits", applied); got.err != nil || !got.ran || !payloadColumn(t, st) {
		t.Fatalf("the payload migration after its writer ended: applied %t, %v, column %t; want it applied", got.ran, got.err, payloadColumn(t, st))
	}
}

// TestThePublishedNoticePayloadMigrationGivesUpWhenItsBudgetIsSpent: beside a writer that never
// lets processed_events go, the migration fails with lock_timeout's 55P03 after its 15 s budget and
// at most one more try, leaves processed_events as it was, and applies once the writer ends.
func TestThePublishedNoticePayloadMigrationGivesUpWhenItsBudgetIsSpent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, migration, other := payloadMigrationStores(t)
	writer := holdProcessedEvents(t, other)
	start := time.Now()
	ran, err := st.apply(ctx, migration)
	elapsed := time.Since(start)
	var pgErr *pgconn.PgError
	if ran || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("the payload migration beside a writer that never lets processed_events go: applied %v, %v after %s; want lock_timeout's 55P03", ran, err, elapsed)
	}
	if elapsed < publishedNoticePayloadLockBudget || elapsed > publishedNoticePayloadLockBudget+2*time.Second {
		t.Errorf("the payload migration gave up after %s, want its %s budget and at most one more try's lock wait", elapsed, publishedNoticePayloadLockBudget)
	}
	t.Logf("the payload migration gave up after %s: %v", elapsed, err)
	if payloadColumn(t, st) {
		t.Error("the failed payload migration left the payload column")
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("end the writer: %v", err)
	}
	if ran, err := st.apply(ctx, migration); err != nil || !ran || !payloadColumn(t, st) {
		t.Fatalf("the payload migration once the writer ended: applied %v, %v; want the column added", ran, err)
	}
}

// TestThePublishedNoticePayloadMigrationAppliesBesideWritersThatKeepWriting: beside writers that keep
// writing processed_events in short transactions, as the intake does, the migration takes its lock
// between them and applies within its budget, and no write waits longer than one try's lock wait.
func TestThePublishedNoticePayloadMigrationAppliesBesideWritersThatKeepWriting(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, migration, other := payloadMigrationStores(t)
	stop := churnProcessedEvents(t, other)
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	ran, err := st.apply(ctx, migration)
	elapsed := time.Since(start)
	time.Sleep(200 * time.Millisecond)
	longest := stop()
	if err != nil || !ran || !payloadColumn(t, st) || elapsed >= publishedNoticePayloadLockBudget {
		t.Fatalf("the payload migration beside writers that keep writing: applied %v, %v after %s; want it applied within %s",
			ran, err, elapsed, publishedNoticePayloadLockBudget)
	}
	if longest > publishedNoticePayloadWriterBound {
		t.Errorf("a write of processed_events waited %s beside the migration, want at most %s", longest, publishedNoticePayloadWriterBound)
	}
	t.Logf("the payload migration applied after %s beside writers whose longest write took %s", elapsed, longest)
}
