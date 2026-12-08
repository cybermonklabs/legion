package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

// auditMarkRow is the disposable proof a mark committed, read independently of the closure API.
type auditMarkRow struct {
	At         time.Time
	XID        string
	Generation uuid.UUID
}

func readAuditMarks(t *testing.T, s *Store) []auditMarkRow {
	t.Helper()
	rows, err := s.Pool.Query(context.Background(), `select marked_at, marker_xid::text, source_generation
		from audit_marks order by marked_at, marker_xid, source_generation`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var marks []auditMarkRow
	for rows.Next() {
		var mark auditMarkRow
		if err := rows.Scan(&mark.At, &mark.XID, &mark.Generation); err != nil {
			t.Fatal(err)
		}
		marks = append(marks, mark)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return marks
}

func auditMarkDatabaseTime(t *testing.T, s *Store) time.Time {
	t.Helper()
	var at time.Time
	if err := s.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func auditMarkTimeAfter(t *testing.T, s *Store, at time.Time) time.Time {
	t.Helper()
	return testwait.Until(t, "the database clock beyond "+at.String(), func() (time.Time, bool) {
		now := auditMarkDatabaseTime(t, s)
		return now, now.After(at)
	})
}

func requireAuditPeriodClosed(t *testing.T, s *Store, until time.Time, want bool) {
	t.Helper()
	closed, err := AuditPeriodClosed(testwait.Context(t), s, until)
	if err != nil || closed != want {
		t.Fatalf("period ending at %s: closed %t, %v; want %t", until, closed, err, want)
	}
}

// The snapshot horizon belongs to the whole PostgreSQL cluster. A foreign transaction may keep
// a valid committed mark ineligible after this test's writers have all ended.
func waitForAuditPeriodClosure(t *testing.T, s *Store, until time.Time) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the committed mark reaching the cluster snapshot horizon", func() (bool, bool) {
		closed, err := AuditPeriodClosed(ctx, s, until)
		if err != nil {
			t.Fatal(err)
		}
		return closed, closed
	})
}

func auditMarkTestStore(t *testing.T, s *Store, trace pgx.QueryTracer) *Store {
	t.Helper()
	traced, err := Open(testwait.Context(t), s.Pool.Config().ConnString(), func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	return traced
}

type auditMarkAnswer struct {
	written bool
	err     error
}

type auditMarkTransaction struct {
	pid       uint32
	xid       *string
	isolation string
	started   time.Time
	err       error
}

// auditMarkTransactionAtCommit probes the live transaction, without allocating an xid for it.
// traceProbe keeps the probe out of fillTrace and its hooks.
func auditMarkTransactionAtCommit(ctx context.Context, conn *pgx.Conn) auditMarkTransaction {
	transaction := auditMarkTransaction{pid: conn.PgConn().PID()}
	transaction.err = conn.QueryRow(context.WithValue(ctx, traceProbe{}, true),
		`select pg_current_xact_id_if_assigned()::text, current_setting('transaction_isolation'), transaction_timestamp()`).Scan(
		&transaction.xid, &transaction.isolation, &transaction.started)
	return transaction
}

// auditMarkClockTrace adds a completion hook to the existing statement tracer. SQL identifies
// where to hold the real operation; the assertions read transaction state and committed rows.
type auditMarkClockTrace struct {
	fillTrace
	onClockEnd func(*pgx.Conn)
}

func (trace *auditMarkClockTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	trace.fillTrace.TraceQueryEnd(ctx, conn, data)
	index, ok := ctx.Value(traceIndex{}).(int)
	if ctx.Value(traceProbe{}) != nil || !ok || data.Err != nil {
		return
	}
	trace.mu.Lock()
	sql := trace.statements[index].sql
	trace.mu.Unlock()
	if strings.Contains(strings.ToLower(sql), "clock_timestamp(") && trace.onClockEnd != nil {
		trace.onClockEnd(conn)
	}
}

// The held writer has an in-period row. A second writer allocates its xid only after the
// marker's clock read has completed, while that read's completion hook holds the marker.
// The mark must store its own, still later xid in a fresh READ COMMITTED transaction, not an
// xid allocated before the clock or a snapshot bound. Neither held writer lets closure pass.
// Foreign xid allocation means this is not an isolated counterexample for every xmax mutant.
func TestAMarkerAllocatedAfterTheClockWaitsForAnOpenWriter(t *testing.T) {
	ctx := testwait.Context(t)
	s := expandedStore(t)
	generation := readGenerations(t, s).Active
	writer, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	if err := AppendAudit(ctx, writer, loginEvent("before-mark-clock")); err != nil {
		t.Fatal(err)
	}
	var writerAt time.Time
	var writerXID string
	if err := writer.QueryRow(ctx, `select at, xact_id::text from audit
		where detail->>'credential_id' = 'before-mark-clock'`).Scan(&writerAt, &writerXID); err != nil {
		t.Fatal(err)
	}
	until := writerAt.Add(time.Microsecond)
	beforeClock := auditMarkTimeAfter(t, s, until)
	requireAuditPeriodClosed(t, s, until, false)

	clockRead := make(chan struct{}, 1)
	clockRelease := make(chan struct{})
	var releaseOnce, clockOnce sync.Once
	releaseClock := func() { releaseOnce.Do(func() { close(clockRelease) }) }
	defer releaseClock()
	trace := &auditMarkClockTrace{onClockEnd: func(_ *pgx.Conn) {
		clockOnce.Do(func() {
			clockRead <- struct{}{}
			<-clockRelease
		})
	}}
	var transaction auditMarkTransaction
	trace.setStart(func(ctx context.Context, conn *pgx.Conn, sql string) {
		if strings.EqualFold(strings.TrimSpace(sql), "commit") {
			observed := auditMarkTransactionAtCommit(ctx, conn)
			if observed.err != nil || observed.xid != nil {
				transaction = observed
			}
		}
	})
	marker := auditMarkTestStore(t, s, trace)
	marked := make(chan auditMarkAnswer, 1)
	go func() {
		written, err := WriteAuditMark(ctx, marker)
		marked <- auditMarkAnswer{written, err}
	}()
	testwait.Receive(t, "the marker's completed clock read", clockRead)
	afterClock := auditMarkDatabaseTime(t, s)
	auditMarkTimeAfter(t, s, afterClock)
	later, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer later.Rollback(context.Background())
	if err := AppendAudit(ctx, later, loginEvent("after-mark-clock")); err != nil {
		t.Fatal(err)
	}
	var laterAt time.Time
	var laterXID string
	if err := later.QueryRow(ctx, `select at, xact_id::text from audit
		where detail->>'credential_id' = 'after-mark-clock'`).Scan(&laterAt, &laterXID); err != nil {
		t.Fatal(err)
	}
	releaseClock()
	if got := testwait.Receive(t, "the allocated marker committing", marked); got.err != nil || !got.written {
		t.Fatalf("write the elected mark: %t, %v; want a committed mark", got.written, got.err)
	}
	marks := readAuditMarks(t, s)
	if len(marks) != 1 {
		t.Fatalf("the elected tick committed %d marks; want one", len(marks))
	}
	mark := marks[0]
	if mark.Generation != generation || !mark.At.After(until) || mark.At.Before(beforeClock) || mark.At.After(afterClock) || !mark.At.Before(laterAt) {
		t.Fatalf("mark %+v; want generation %s, time in [%s, %s], beyond %s and before the later writer at %s",
			mark, generation, beforeClock, afterClock, until, laterAt)
	}
	if transaction.err != nil || transaction.xid == nil || mark.XID != *transaction.xid || transaction.isolation != "read committed" {
		t.Fatalf("mark xid %s, live committing transaction %+v; want its own allocated xid and READ COMMITTED", mark.XID, transaction)
	}
	if transaction.started.Before(afterClock) {
		t.Fatalf("the marker transaction began at %s before the completed clock read's later bound %s; want a fresh transaction", transaction.started, afterClock)
	}
	var afterBoth bool
	if err := s.Pool.QueryRow(ctx, `select $1::text::xid8 > $2::text::xid8 and $1::text::xid8 > $3::text::xid8`,
		mark.XID, writerXID, laterXID).Scan(&afterBoth); err != nil || !afterBoth {
		t.Fatalf("marker xid %s follows held writer xids %s and %s: %t, %v", mark.XID, writerXID, laterXID, afterBoth, err)
	}
	requireAuditPeriodClosed(t, s, until, false)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireAuditPeriodClosed(t, s, until, false)
	if err := later.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForAuditPeriodClosure(t, s, until)
	// Check the strict time predicate after xid eligibility can no longer hide a wrong answer.
	requireAuditPeriodClosed(t, s, mark.At, false)
	requireAuditPeriodClosed(t, s, mark.At.Add(time.Microsecond), false)
}

func TestCopiedMarksCannotCloseTheDestination(t *testing.T) {
	ctx := testwait.Context(t)
	s := expandedStore(t)
	source := readGenerations(t, s).Active
	copiedAt := auditMarkDatabaseTime(t, s)
	until := copiedAt.Add(-time.Microsecond)
	// Pin a real cluster-wide xmin to exercise equality in the reader's <= predicate. This
	// disposable fixture tests the predicate; WriteAuditMark's own xid is checked separately.
	horizon, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer horizon.Rollback(context.Background())
	mustExec(t, horizon, `set local idle_in_transaction_session_timeout = 0`)
	var horizonXID string
	if err := horizon.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&horizonXID); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the held xid becoming the cluster snapshot xmin", func() (string, bool) {
		var xmin string
		if err := s.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
		return xmin, xmin == horizonXID
	})
	mustExec(t, s.Pool, `insert into audit_marks (marked_at, marker_xid, source_generation)
		values ($1, $2::text::xid8, $3)`, copiedAt, horizonXID, source)
	requireAuditPeriodClosed(t, s, until, true)
	if err := horizon.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	mustExec(t, s.Pool, `delete from audit_marks`)
	mustExec(t, s.Pool, `insert into audit_marks (marked_at, marker_xid, source_generation)
		values ($1, '1'::xid8, $2)`, copiedAt, source)
	// The low copied xid qualifies in its source; rotating, not the time or xid, invalidates it.
	requireAuditPeriodClosed(t, s, until, true)
	fresh := uuid.New()
	if rotation, err := RotateAuditGeneration(ctx, s, fresh); err != nil || rotation.Result != Rotated {
		t.Fatalf("rotate the copied history: %+v, %v", rotation, err)
	}
	requireAuditPeriodClosed(t, s, until, false)

	// A predecessor may also bring a counter and clock far ahead of this destination. That mark
	// must neither prove closure nor hide the fresh destination mark once it becomes eligible.
	mustExec(t, s.Pool, `insert into audit_marks (marked_at, marker_xid, source_generation)
		values (clock_timestamp() + interval '1 hour', '18446744073709551615'::xid8, $1)`, source)
	requireAuditPeriodClosed(t, s, until, false)
	mustExec(t, s.Pool, `delete from audit_marks where source_generation = $1 and marker_xid = '1'::xid8`, source)
	requireAuditPeriodClosed(t, s, until, false)
	mustExec(t, s.Pool, `insert into audit_marks (marked_at, marker_xid, source_generation)
		values ($1, '1'::xid8, $2)`, copiedAt, source)
	requireAuditPeriodClosed(t, s, until, false)
	if written, err := WriteAuditMark(ctx, s); err != nil || !written {
		t.Fatalf("write a fresh destination mark: %t, %v", written, err)
	}
	var destinationMarks int
	for _, mark := range readAuditMarks(t, s) {
		if mark.Generation == fresh {
			destinationMarks++
			if !mark.At.After(until) {
				t.Fatalf("the fresh destination mark is at %s, not beyond %s", mark.At, until)
			}
		}
	}
	if destinationMarks != 1 {
		t.Fatalf("the destination has %d fresh marks; want one", destinationMarks)
	}
	waitForAuditPeriodClosure(t, s, until)
}

func TestMarkPruningKeepsTheNewest(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		s := expandedStore(t)
		if deleted, err := PruneAuditMarks(testwait.Context(t), s); err != nil || deleted != 0 {
			t.Fatalf("prune an empty mark table: %d, %v; want zero", deleted, err)
		}
		if marks := readAuditMarks(t, s); len(marks) != 0 {
			t.Fatalf("pruning an empty table left marks %+v", marks)
		}
	})
	t.Run("keeps the last 24 hours in both generations", func(t *testing.T) {
		ctx := testwait.Context(t)
		s := expandedStore(t)
		old := readGenerations(t, s).Active
		fresh := uuid.New()
		if rotation, err := RotateAuditGeneration(ctx, s, fresh); err != nil || rotation.Result != Rotated {
			t.Fatalf("rotate before pruning: %+v, %v", rotation, err)
		}
		// Bracket the database's age judgment. If a slow call crosses the recent fixture's
		// expiry, restage it farther inside the window rather than assuming how long SQL took.
		span := time.Second
		testwait.Until(t, "a pruning call wholly inside the recent mark's 24-hour lifetime", func() (time.Duration, bool) {
			mustExec(t, s.Pool, `delete from audit_marks`)
			base := auditMarkDatabaseTime(t, s)
			mustExec(t, s.Pool, `insert into audit_marks (marked_at, marker_xid, source_generation) values
				($1::timestamptz - interval '48 hours', '1'::xid8, $3),
				($1::timestamptz - interval '24 hours' - $2::bigint * interval '1 microsecond', '2'::xid8, $4),
				($1::timestamptz - interval '24 hours' + $2::bigint * interval '1 microsecond', '3'::xid8, $3),
				($1::timestamptz, '4'::xid8, $4)`, base, span.Microseconds(), old, fresh)
			before := readAuditMarks(t, s)
			beforeCall := auditMarkDatabaseTime(t, s)
			deleted, err := PruneAuditMarks(ctx, s)
			afterCall := auditMarkDatabaseTime(t, s)
			if err != nil {
				t.Fatal(err)
			}
			after := readAuditMarks(t, s)
			keptRecent := slices.Equal(after, before[2:])
			expiredRecent := slices.Equal(after, before[3:])
			if (!keptRecent && !expiredRecent) || deleted != int64(len(before)-len(after)) {
				t.Fatalf("pruning deleted %d and kept %+v from %+v; want only expired marks removed and the newest kept", deleted, after, before)
			}
			expires := before[2].At.Add(24 * time.Hour)
			inside := afterCall.Before(expires)
			if inside && !keptRecent {
				t.Fatalf("pruning at [%s, %s] removed the recent mark, whose 24 hours end at %s", beforeCall, afterCall, expires)
			}
			if !beforeCall.Before(expires) && !expiredRecent {
				t.Fatalf("pruning at [%s, %s] kept a disposable mark whose 24 hours ended at %s", beforeCall, afterCall, expires)
			}
			tried := span
			if !inside && span < time.Minute {
				span = min(2*span, time.Minute)
			}
			return tried, inside
		})
	})
	t.Run("keeps the newest even when every mark expired", func(t *testing.T) {
		ctx := testwait.Context(t)
		s := expandedStore(t)
		old := readGenerations(t, s).Active
		fresh := uuid.New()
		if rotation, err := RotateAuditGeneration(ctx, s, fresh); err != nil || rotation.Result != Rotated {
			t.Fatalf("rotate before pruning: %+v, %v", rotation, err)
		}
		// The newest time belongs to the predecessor and has the lowest xid: neither the
		// generation nor xid order may decide which expired mark survives.
		mustExec(t, s.Pool, `insert into audit_marks (marked_at, marker_xid, source_generation) values
			(clock_timestamp() - interval '72 hours', '18446744073709551615'::xid8, $1),
			(clock_timestamp() - interval '49 hours', '2'::xid8, $1),
			(clock_timestamp() - interval '25 hours', '1'::xid8, $2)`, fresh, old)
		before := readAuditMarks(t, s)
		if deleted, err := PruneAuditMarks(ctx, s); err != nil || deleted != 2 {
			t.Fatalf("prune marks %+v: deleted %d, %v; want two expired marks", before, deleted, err)
		}
		if after := readAuditMarks(t, s); !slices.Equal(after, before[2:]) {
			t.Fatalf("pruning kept %+v; want %+v", after, before[2:])
		}
		if deleted, err := PruneAuditMarks(ctx, s); err != nil || deleted != 0 {
			t.Fatalf("prune the retained marks again: deleted %d, %v; want zero", deleted, err)
		}
	})
}

// A marker held just before COMMIT must protect its generation through the shared helper.
// Rotation queues behind that marker, and an already-open writer queues behind rotation.
// Once a destination mark exists, that writer can append only into the destination, and an
// older REPEATABLE READ snapshot cannot append into the sealed predecessor at all.
func TestGenerationRotationCannotSealAnOpenWriter(t *testing.T) {
	ctx := testwait.Context(t)
	s := expandedStore(t)
	watch := observer(t, s)
	before := readGenerations(t, s)
	oldSnapshot, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer oldSnapshot.Rollback(context.Background())
	mustExec(t, oldSnapshot, `select count(*) from audit_generations`)
	writer, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	mustExec(t, writer, `select pg_current_xact_id()`)
	until := auditMarkDatabaseTime(t, s)
	auditMarkTimeAfter(t, s, until)

	atCommit := make(chan auditMarkTransaction, 1)
	commitRelease := make(chan struct{})
	var releaseOnce, commitOnce sync.Once
	releaseCommit := func() { releaseOnce.Do(func() { close(commitRelease) }) }
	defer releaseCommit()
	trace := &fillTrace{}
	trace.setStart(func(ctx context.Context, conn *pgx.Conn, sql string) {
		if !strings.EqualFold(strings.TrimSpace(sql), "commit") {
			return
		}
		transaction := auditMarkTransactionAtCommit(ctx, conn)
		if transaction.err != nil || transaction.xid != nil {
			commitOnce.Do(func() {
				atCommit <- transaction
				<-commitRelease
			})
		}
	})
	marker := auditMarkTestStore(t, s, trace)
	marked := make(chan auditMarkAnswer, 1)
	go func() {
		written, err := WriteAuditMark(ctx, marker)
		marked <- auditMarkAnswer{written, err}
	}()
	held := testwait.Receive(t, "the marker holding its generation before commit", atCommit)
	if held.err != nil || held.xid == nil || held.isolation != "read committed" {
		t.Fatalf("the held marker's transaction: %+v; want an allocated READ COMMITTED transaction", held)
	}
	if marks := readAuditMarks(t, s); len(marks) != 0 {
		t.Fatalf("an uncommitted tick exposed marks %+v", marks)
	}
	if written, err := WriteAuditMark(ctx, s); err != nil || written {
		t.Fatalf("a tick competing with the elected marker: %t, %v; want an unelected no-op", written, err)
	}

	fresh := uuid.New()
	type rotationAnswer struct {
		rotation AuditGenerationRotation
		err      error
	}
	rotated := make(chan rotationAnswer, 1)
	go func() {
		rotation, err := RotateAuditGeneration(ctx, s, fresh)
		rotated <- rotationAnswer{rotation, err}
	}()
	// No audit INSERT holds a relation lock yet: this wait witnesses the marker's generation
	// protection, not the existing rotation-only test's wait behind an appended audit row.
	rotator := waitingBehind(t, watch, held.pid, "%")
	if active := readGenerations(t, s).Active; active != before.Active {
		t.Fatalf("rotation changed the active generation to %s while the marker held %s", active, before.Active)
	}
	appended := make(chan error, 1)
	go func() { appended <- AppendAudit(ctx, writer, loginEvent("open-across-mark-rotation")) }()
	waitingBehind(t, watch, rotator, appendAudit)
	requireAuditPeriodClosed(t, s, until, false)

	releaseCommit()
	if got := testwait.Receive(t, "the predecessor marker committing", marked); got.err != nil || !got.written {
		t.Fatalf("commit the predecessor marker: %t, %v", got.written, got.err)
	}
	rotation := testwait.Receive(t, "the rotation behind the marker", rotated)
	if rotation.err != nil || rotation.rotation != (AuditGenerationRotation{Result: Rotated, Generation: fresh, Predecessor: before.Active}) {
		t.Fatalf("rotation behind the marker: %+v, %v", rotation.rotation, rotation.err)
	}
	if err := testwait.Receive(t, "the open writer appending after rotation", appended); err != nil {
		t.Fatal(err)
	}
	marks := readAuditMarks(t, s)
	if len(marks) != 1 || marks[0].Generation != before.Active || marks[0].XID != *held.xid {
		t.Fatalf("the marker held across rotation committed %+v; want its allocated xid in predecessor %s", marks, before.Active)
	}
	requireAuditPeriodClosed(t, s, until, false)
	if written, err := WriteAuditMark(ctx, s); err != nil || !written {
		t.Fatalf("write the destination marker while its writer is open: %t, %v", written, err)
	}
	requireAuditPeriodClosed(t, s, until, false)

	err = AppendAudit(ctx, oldSnapshot, loginEvent("old-snapshot-after-destination-mark"))
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "40001" {
		t.Fatalf("an old REPEATABLE READ writer after the destination mark: %v; want SQLSTATE 40001", err)
	}
	_ = oldSnapshot.Commit(ctx)
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if generation := rowGeneration(t, s, "open-across-mark-rotation"); generation != fresh {
		t.Fatalf("the writer open before rotation appended into %s; want destination %s", generation, fresh)
	}
	var sealedRows int
	if err := s.Pool.QueryRow(ctx, `select count(*) from audit where source_generation = $1`, before.Active).Scan(&sealedRows); err != nil || sealedRows != 0 {
		t.Fatalf("the sealed predecessor has %d audit rows, %v; want none", sealedRows, err)
	}
	marks = readAuditMarks(t, s)
	if len(marks) != 2 || marks[1].Generation != fresh || !marks[1].At.After(until) {
		t.Fatalf("the source and destination ticks committed %+v; want a fresh destination mark beyond %s", marks, until)
	}
	waitForAuditPeriodClosure(t, s, until)
}
