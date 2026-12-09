package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// generationState is what a rotation changes: the registry row, every generation and every
// export progress row.
type generationState struct {
	Active      uuid.UUID
	Rotation    int64
	Generations string
	Cursors     string
}

// readGenerations reads s's generationState.
func readGenerations(t *testing.T, s *Store) generationState {
	t.Helper()
	var state generationState
	if err := s.Pool.QueryRow(context.Background(), `select r.active, r.rotation,
			(select string_agg(g.id::text || ':' || coalesce(g.predecessor::text, '-') || ':' || g.state, ',' order by g.created_at, g.id) from audit_generations g),
			(select string_agg(c.source_generation::text || ':' || c.phase || ':' || c.last_id::text, ',' order by c.source_generation) from audit_export_cursor c)
		from audit_generation_registry r`).Scan(&state.Active, &state.Rotation, &state.Generations, &state.Cursors); err != nil {
		t.Fatalf("read the generations: %v", err)
	}
	return state
}

// observer is a connection of the test's own to s's database, outside s's pool, closed when t
// ends, from which the test reads what the pool's backends wait on.
func observer(t *testing.T, s *Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// waitingBehind waits until a backend of conn's database whose statement is like like waits on a
// lock behind holder's backend (pg_locks, lockwaittest.Waiting, and pg_blocking_pids), and answers
// its pid.
func waitingBehind(t *testing.T, conn *pgx.Conn, holder uint32, like string) uint32 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("a statement like %q waiting behind backend %d", like, holder), func() (uint32, bool) {
		var pid uint32
		if err := conn.QueryRow(context.Background(), `select coalesce((select a.pid from pg_stat_activity a
				where a.datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(a.pid)) and a.query like $2 limit 1), 0)`,
			int32(holder), like).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
}

// loginEvent is an audit event that names no enrollment and no request, so AppendAudit reads no
// other table for its facts.
func loginEvent(credential string) audit.TokenLogin {
	return audit.TokenLogin{Actor: "launcher:" + credential, CredentialID: credential, Service: "s", Subject: "sub", KeyThumbprint: "tp",
		Expires: time.Now().Add(time.Hour), TokenExpires: time.Now().Add(time.Hour)}
}

// rowGeneration is the source generation of the audit row the token login of credential wrote.
func rowGeneration(t *testing.T, s *Store, credential string) uuid.UUID {
	t.Helper()
	var generation uuid.UUID
	if err := s.Pool.QueryRow(context.Background(), `select source_generation from audit where detail->>'credential_id' = $1`, credential).Scan(&generation); err != nil {
		t.Fatalf("read the generation of %s's row: %v", credential, err)
	}
	return generation
}

// TestRotationWaitsForAuditWriters: a rotation waits behind a READ COMMITTED writer that holds an
// uncommitted append, a writer that comes after the rotation waits behind the rotation, and once
// the first writer commits the rotation commits and the second appends. The first writer's row
// belongs to the sealed generation and the second's to the fresh one, which the registry names,
// with the sealed one as its predecessor and a progress row of its own.
func TestRotationWaitsForAuditWriters(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	watch := observer(t, s)
	before := readGenerations(t, s)

	early, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer early.Rollback(ctx)
	if err := AppendAudit(ctx, early, nil, loginEvent("early")); err != nil {
		t.Fatal(err)
	}
	fresh := uuid.New()
	type answer struct {
		rotation AuditGenerationRotation
		err      error
	}
	rotated := make(chan answer, 1)
	go func() {
		rotation, err := RotateAuditGeneration(ctx, s, fresh)
		rotated <- answer{rotation, err}
	}()
	rotator := waitingBehind(t, watch, early.Conn().PgConn().PID(), "%lock table audit%")

	late, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer late.Rollback(ctx)
	appended := make(chan error, 1)
	go func() { appended <- AppendAudit(ctx, late, nil, loginEvent("late")) }()
	// The waiting statement is AppendAudit's own text, which matches itself as a LIKE pattern.
	waitingBehind(t, watch, rotator, appendAudit)
	select {
	case got := <-rotated:
		t.Fatalf("the rotation returned %+v, %v while a writer held its append", got.rotation, got.err)
	default:
	}

	if err := early.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the rotation", rotated)
	if got.err != nil || got.rotation != (AuditGenerationRotation{Result: Rotated, Generation: fresh, Predecessor: before.Active}) {
		t.Fatalf("the rotation answered %+v, %v; want %s rotated after %s", got.rotation, got.err, fresh, before.Active)
	}
	if err := testwait.Receive(t, "the late append", appended); err != nil {
		t.Fatalf("the append queued behind the rotation: %v", err)
	}
	if err := late.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if g := rowGeneration(t, s, "early"); g != before.Active {
		t.Errorf("the writer the rotation waited for appended into %s; want the sealed %s", g, before.Active)
	}
	if g := rowGeneration(t, s, "late"); g != fresh {
		t.Errorf("the writer queued behind the rotation appended into %s; want the fresh %s", g, fresh)
	}
	after := readGenerations(t, s)
	want := generationState{
		Active: fresh, Rotation: 1,
		Generations: fmt.Sprintf("%s:-:sealed,%s:%s:active", before.Active, fresh, before.Active),
	}
	if after.Active != want.Active || after.Rotation != want.Rotation || after.Generations != want.Generations {
		t.Errorf("after the rotation the registry and generations read %+v; want %+v", after, want)
	}
	var cursors int
	if err := s.Pool.QueryRow(ctx, `select count(*) from audit_export_cursor where source_generation in ($1, $2) and phase = 'legacy' and last_id = 0`,
		before.Active, fresh).Scan(&cursors); err != nil || cursors != 2 {
		t.Errorf("%d progress rows of the two generations stand at their start, %v; want 2", cursors, err)
	}
}

// TestARotationTimeoutChangesNoGeneration: a rotation behind a writer that does not finish gives up
// when its five-second lock_timeout runs out (SQLSTATE 55P03), answering ErrAuditFenceTimeout, and
// leaves the registry, the generations and the progress rows as they were; the writer then commits
// into the generation it began in.
func TestARotationTimeoutChangesNoGeneration(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	before := readGenerations(t, s)
	holder, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := AppendAudit(ctx, holder, nil, loginEvent("holder")); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	rotation, err := RotateAuditGeneration(ctx, s, uuid.New())
	var pgErr *pgconn.PgError
	if !errors.Is(err, ErrAuditFenceTimeout) || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("a rotation behind an unfinished writer answered %+v, %v; want ErrAuditFenceTimeout over SQLSTATE 55P03", rotation, err)
	}
	if waited := time.Since(started); waited < 5*time.Second {
		t.Errorf("the rotation gave up after %s; want its five-second lock_timeout", waited)
	}
	if after := readGenerations(t, s); after != before {
		t.Errorf("a timed-out rotation changed the generations from %+v to %+v", before, after)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if g := rowGeneration(t, s, "holder"); g != before.Active {
		t.Errorf("the writer appended into %s; want %s", g, before.Active)
	}
}

// TestARotationDuringAnIndexBuildChangesNoGeneration: a concurrent index build on audit holds the
// table in SHARE UPDATE EXCLUSIVE mode for as long as it runs, which no writer's ROW EXCLUSIVE
// conflicts with but the rotation's SHARE ROW EXCLUSIVE does. Here the build is held, as
// migrate_maintenance_test.go holds one, behind a transaction it must wait out: a REPEATABLE READ
// transaction whose snapshot predates the build's, which takes no lock on audit. A rotation then
// waits behind the build, gives up when its five-second lock_timeout runs out (SQLSTATE 55P03),
// answers ErrAuditFenceTimeout and leaves the registry, the generations and the progress rows as
// they were. Once the holder ends, the build finishes with a valid index.
//
// Control, in the test: with the build finished, the same rotation commits.
func TestARotationDuringAnIndexBuildChangesNoGeneration(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	watch := observer(t, s)
	before := readGenerations(t, s)
	holder, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	mustExec(t, holder, `select 1`)

	builder, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { builder.Close(context.Background()) })
	built := make(chan error, 1)
	go func() {
		_, err := builder.Exec(ctx, `create index concurrently if not exists audit_rotation_fixture on audit (kind)`)
		built <- err
	}()
	build := waitingBehind(t, watch, holder.Conn().PgConn().PID(), "%create index concurrently%audit_rotation_fixture%")

	fresh := uuid.New()
	type answer struct {
		rotation AuditGenerationRotation
		err      error
	}
	rotated := make(chan answer, 1)
	started := time.Now()
	go func() {
		rotation, err := RotateAuditGeneration(ctx, s, fresh)
		rotated <- answer{rotation, err}
	}()
	waitingBehind(t, watch, build, "%lock table audit%")
	got := testwait.Receive(t, "the rotation behind the index build", rotated)
	var pgErr *pgconn.PgError
	if !errors.Is(got.err, ErrAuditFenceTimeout) || !errors.As(got.err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("a rotation behind an index build answered %+v, %v; want ErrAuditFenceTimeout over SQLSTATE 55P03", got.rotation, got.err)
	}
	if waited := time.Since(started); waited < 5*time.Second {
		t.Errorf("the rotation gave up after %s; want its five-second lock_timeout", waited)
	}
	if after := readGenerations(t, s); after != before {
		t.Errorf("a rotation that timed out behind an index build changed the generations from %+v to %+v", before, after)
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the index build", built); err != nil {
		t.Fatalf("the index build: %v", err)
	}
	var valid bool
	if err := s.Pool.QueryRow(ctx, `select indisvalid from pg_index where indexrelid = 'audit_rotation_fixture'::regclass`).Scan(&valid); err != nil || !valid {
		t.Fatalf("the finished build left a valid index %t, %v", valid, err)
	}
	if rotation, err := RotateAuditGeneration(ctx, s, fresh); err != nil || rotation != (AuditGenerationRotation{Result: Rotated, Generation: fresh, Predecessor: before.Active}) {
		t.Errorf("control: with the build finished the rotation answered %+v, %v; want %s rotated after %s", rotation, err, fresh, before.Active)
	}
}

// TestAnOldSnapshotCannotAppendIntoASealedGeneration: a REPEATABLE READ and a SERIALIZABLE
// transaction whose snapshot predates a rotation each fail their append with SQLSTATE 40001, as
// audit_source_generation reads the registry row FOR SHARE, and no row of theirs lands in the
// sealed generation.
//
// Control, in the test: a READ COMMITTED transaction that also began, and read, before the
// rotation appends into the fresh generation.
func TestAnOldSnapshotCannotAppendIntoASealedGeneration(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	before := readGenerations(t, s)
	begin := func(level pgx.TxIsoLevel) pgx.Tx {
		t.Helper()
		tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: level})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tx.Rollback(context.Background()) })
		// The first statement takes a REPEATABLE READ or SERIALIZABLE transaction's snapshot.
		mustExec(t, tx, `select count(*) from audit_generations`)
		return tx
	}
	repeatable, serializable, committed := begin(pgx.RepeatableRead), begin(pgx.Serializable), begin(pgx.ReadCommitted)
	fresh := uuid.New()
	if rotation, err := RotateAuditGeneration(ctx, s, fresh); err != nil || rotation.Result != Rotated {
		t.Fatalf("rotate: %+v, %v", rotation, err)
	}
	for name, tx := range map[string]pgx.Tx{"repeatable": repeatable, "serializable": serializable} {
		err := AppendAudit(ctx, tx, nil, loginEvent(name))
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "40001" {
			t.Errorf("a %s read transaction from before the rotation appended with %v; want SQLSTATE 40001", name, err)
		}
		// Commit what the transaction holds, so the count below sees any row it wrote; after the
		// refused append the commit only rolls back.
		_ = tx.Commit(ctx)
	}
	if err := AppendAudit(ctx, committed, nil, loginEvent("committed")); err != nil {
		t.Fatal(err)
	}
	if err := committed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var sealedRows int
	if err := s.Pool.QueryRow(ctx, `select count(*) from audit where source_generation = $1`, before.Active).Scan(&sealedRows); err != nil || sealedRows != 0 {
		t.Errorf("the sealed generation holds %d rows, %v; want none", sealedRows, err)
	}
	if g := rowGeneration(t, s, "committed"); g != fresh {
		t.Errorf("control: a READ COMMITTED transaction from before the rotation appended into %s; want the fresh %s", g, fresh)
	}
}

// TestAnAuditRowsTimeIsReadAfterItsTransactionID: the at default, audit_at(), takes its
// transaction's id before it reads the clock, so a transaction that holds no id holds one once the
// helper returns; and a row the previous release's writer appends, after a mark read the clock and
// then pg_snapshot_xmax in two statements, carries an xact_id at or above that xmax and an at after
// the mark's time, although its transaction began before the mark.
func TestAnAuditRowsTimeIsReadAfterItsTransactionID(t *testing.T) {
	ctx := context.Background()
	s := expandedStore(t)
	tx, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var before, after bool
	if err := tx.QueryRow(ctx, `select pg_current_xact_id_if_assigned() is not null`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select audit_at()`); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, `select pg_current_xact_id_if_assigned() is not null`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before || !after {
		t.Errorf("a transaction held an id %t before audit_at() and %t after; want none before and one after", before, after)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	writer, err := s.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	mustExec(t, writer, `select 1`)
	var mark time.Time
	var xmax string
	if err := s.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	if err := s.Pool.QueryRow(ctx, `select pg_snapshot_xmax(pg_current_snapshot())::text`).Scan(&xmax); err != nil {
		t.Fatal(err)
	}
	appendAsPreviousRelease(t, writer, previousRow{kind: "grant.revoked"})
	var at time.Time
	var atOrAbove bool
	if err := writer.QueryRow(ctx, `select at, xact_id >= $1::text::xid8 from audit where xact_id = pg_current_xact_id()`, xmax).Scan(&at, &atOrAbove); err != nil {
		t.Fatal(err)
	}
	if !atOrAbove || !at.After(mark) {
		t.Errorf("the row reads at %s and xact_id at or above the mark's xmax %s: %t; want its at after the mark's %s", at, xmax, atOrAbove, mark)
	}
}
