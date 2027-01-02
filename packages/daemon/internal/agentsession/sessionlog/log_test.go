package sessionlog

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var testOwner = event.Person("test-owner@example.com")

func openLog(t *testing.T, lease time.Duration) *PG {
	t.Helper()
	l, _ := openLogAt(t, testdb.Database(t, "legion_sessionlog"), lease)
	return l
}

func openLogAt(t *testing.T, dsn string, lease time.Duration) (*PG, *testlog.Buffer) {
	t.Helper()
	ctx := testwait.Context(t)
	lines := new(testlog.Buffer)
	l, err := Open(ctx, dsn, Config{Lease: lease, Log: slog.New(slog.NewTextHandler(lines, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	embedded, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := l.Migrate(ctx); err != nil || n != len(embedded) {
		t.Fatalf("migrate an empty database: applied %d, %v; want every embedded migration, %d", n, err, len(embedded))
	}
	if n, err := l.Migrate(ctx); err != nil || n != 0 {
		t.Fatalf("migrate again: applied %d, %v; want 0, nil", n, err)
	}
	return l, lines
}

func TestRegisterExecutorMakesANewIncarnation(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	e := Executor{ID: "exec", URL: "http://127.0.0.1:1", Token: "secret"}
	first, err := l.RegisterExecutor(ctx, e)
	if err != nil || first == uuid.Nil {
		t.Fatalf("first registration: %s, %v; want a nonzero incarnation", first, err)
	}
	e.Incarnation = uuid.New()
	second, err := l.RegisterExecutor(ctx, e)
	if err != nil || second == uuid.Nil || second == first || second == e.Incarnation {
		t.Fatalf("second registration: %s, %v; want a fresh incarnation, not %s or %s", second, err, first, e.Incarnation)
	}
	ids := []string{e.ID, "unknown"}
	got, err := l.ExecutorIncarnations(ctx, ids)
	if err != nil || len(got) != 1 || got[e.ID] != second {
		t.Fatalf("incarnations: %v, %v; want only %s = %s", got, err, e.ID, second)
	}
	for range 2 {
		if err := l.RemoveExecutor(ctx, e.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := l.ExecutorIncarnations(ctx, ids); err != nil || len(got) != 0 {
		t.Fatalf("incarnations after removal: %v, %v; want none", got, err)
	}
	if _, err := l.ResolveExecutor(ctx, e.ID); !errors.Is(err, ErrNoExecutor) {
		t.Fatalf("resolving removed executor: %v; want ErrNoExecutor", err)
	}
}

func TestExpiredExecutorIsNotRoutableAndIsReaped(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	reg := Executor{ID: "expired", URL: "http://127.0.0.1:1", Token: "test"}
	old, err := l.RegisterExecutor(ctx, reg)
	if err != nil {
		t.Fatal(err)
	}
	current, err := l.RegisterExecutor(ctx, reg)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.RenewExecutor(ctx, reg.ID, old); !errors.Is(err, ErrNoExecutor) {
		t.Fatalf("superseded process renewed: %v", err)
	}
	if err := l.RenewExecutor(ctx, reg.ID, current); err != nil {
		t.Fatalf("active executor could not renew: %v", err)
	}
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`update executors set expires_at = '-infinity' where id = $1`, reg.ID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ResolveExecutor(ctx, reg.ID); !errors.Is(err, ErrNoExecutor) {
		t.Errorf("expired endpoint was routable: %v", err)
	}
	if got, err := l.ExecutorIncarnations(ctx, []string{reg.ID}); err != nil || len(got) != 0 {
		t.Errorf("expiry not visible to the driver: %v, %v", got, err)
	}
	if err := l.RenewExecutor(ctx, reg.ID, current); !errors.Is(err, ErrNoExecutor) {
		t.Errorf("expired executor revived its lease: %v", err)
	}
	if err := l.reapExecutors(ctx); err != nil {
		t.Fatal(err)
	}
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		var remains bool
		if err := tx.QueryRow(ctx, pg.Read(`select exists(select from executors where id = $1)`, reg.ID)).Scan(&remains); err != nil {
			return err
		}
		if remains {
			t.Error("expired executor registration still exists")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func newSession(t *testing.T, l *PG) uuid.UUID {
	t.Helper()
	sid, err := l.Create(testwait.Context(t), testOwner, SessionSpec{Agent: "implementer", AgentDigest: "sha256:test", Tools: []string{"bash"}})
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

func mustEvent(t *testing.T, kind event.Kind, author event.Author, body any) event.Event {
	t.Helper()
	ev, err := event.New(kind, author, body)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func input(t *testing.T, delivery string, wake bool, text string) event.Event {
	t.Helper()
	return mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{
		DeliveryID: delivery, Source: event.SourceACP, Wake: wake, Items: []event.Item{event.Text(event.RoleUser, text)},
	})
}

type appendTrace struct{ queries []string }

func (tr *appendTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	tr.queries = append(tr.queries, q.SQL)
	return ctx
}

func (*appendTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *appendTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, b pgx.TraceBatchStartData) context.Context {
	var sql []string
	for _, query := range b.Batch.QueuedQueries {
		sql = append(sql, query.SQL)
	}
	tr.queries = append(tr.queries, "batch: "+strings.Join(sql, " ; "))
	return ctx
}

func (*appendTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*appendTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func TestEachToolStepAppendUsesOneStatementInsideItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "step-executor")
	start.CallID = "c"
	epoch := acquire(t, l, sid, "driver")
	trace := new(appendTrace)
	cfg := l.pool.Config()
	cfg.ConnConfig.Tracer = trace
	raw, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	writer := &PG{pool: pg.Wrap(raw)}
	t.Cleanup(writer.Close)

	events := []event.Event{
		mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, Model: "m"}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: "c", Turn: 1, Placement: event.PlacementExecutor}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start),
		mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "c", Status: event.StatusOK}),
	}
	for i, ev := range events {
		trace.queries = trace.queries[:0]
		var seqs []int64
		if ev.Kind == event.KindToolResult {
			seqs, err = writer.AppendResult(ctx, sid, ev)
		} else {
			seqs, err = writer.Write(ctx, sid, epoch, ev)
		}
		if err != nil || !slices.Equal(seqs, []int64{int64(i + 1)}) {
			t.Fatalf("%s: got %v, %v; want [%d], nil", ev.Kind, seqs, err, i+1)
		}
		q := trace.queries
		if len(q) != 3 || q[0] != "batch: begin isolation level read committed ; select pg_current_xact_id()::text" ||
			!strings.Contains(q[1], "public.agentsession_append_event(") || q[2] != "commit" {
			t.Errorf("%s sent %d round trips, want the opening batch, one append, and COMMIT: %q", ev.Kind, len(q), q)
		}
	}
	if got := actorHead(t, l, sid); got.HeadSeq != 4 || len(got.OpenCalls) != 0 {
		t.Fatalf("head after the tool step: seq %d, open calls %v", got.HeadSeq, got.OpenCalls)
	}
}

type startBudgetTrace struct {
	appendTrace
	received *atomic.Int64
	openedAt int64
}

func (t *startBudgetTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {
	t.openedAt = t.received.Load()
}

// The start path's two log calls: the driver's read of the saved reply and plan, and the
// executor's fenced start. The driver's TestToolStartWireBudget counts their bytes through the
// real driver and executor; this test pins their exchanges, which a byte count cannot show, and the
// bytes of each. The Write's bytes start after BEGIN: the opening batch's decimal transaction ID
// has a variable width.
func TestToolStartLogCallExchanges(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.PlainDatabase(t, "legion_tool_start_wire")
	l, _ := openLogAt(t, dsn, time.Minute)
	sid, started := registeredToolWorkspace(t, l, "wire-executor")
	epoch := acquire(t, l, sid, "wire-driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))

	counted, received := testdb.Counted(t, dsn)
	trace := &startBudgetTrace{received: received}
	cfg, err := pg.PoolConfig(counted)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Tracer = trace
	cfg.MaxConns = 1
	cfg.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	raw, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	wire := &PG{pool: pg.Wrap(raw)}
	t.Cleanup(wire.Close)

	head := int64(1)
	for i, call := range []string{"warm", "test"} {
		reply := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: i + 1, RequestSeq: head, Model: "m"})
		plan := mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: call, Turn: 1, Placement: event.PlacementExecutor})
		mustWrite(t, l, sid, epoch, reply, plan)
		trace.queries = trace.queries[:0]
		before := received.Load()
		events, err := wire.Range(ctx, sid, head+1, head+2)
		rangeBytes := received.Load() - before
		if err != nil || len(events) != 2 || events[0].Kind != event.KindModelReply || events[1].Kind != event.KindToolPlanned {
			t.Fatalf("read committed reply and plan: %v, %v", events, err)
		}
		started.CallID = call
		ev := mustEvent(t, event.KindToolStarted, event.AuthorExecutor, started)
		seqs, err := wire.Write(ctx, sid, epoch, ev)
		if err != nil || !slices.Equal(seqs, []int64{head + 3}) {
			t.Fatalf("start committed at %v, %v; want %d", seqs, err, head+3)
		}
		wireBytes := received.Load() - trace.openedAt
		head += 3
		if i == 0 {
			continue
		}
		if len(trace.queries) != 4 || rangeBytes != 586 || wireBytes != 62 {
			t.Fatalf("warm tool start: %d exchanges, %d PostgreSQL response bytes for the reply and plan, and %d for the start after BEGIN; want 4, 586 and 62; SQL: %q",
				len(trace.queries), rangeBytes, wireBytes, trace.queries)
		}
	}
}

func TestReplyAndPlanAreOneStatementAndRollBackTogether(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	reply := func(seq int64, step int) event.Event {
		return mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: step, RequestSeq: seq, Model: "m"})
	}
	plan := mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: "c", Turn: 1, Placement: event.PlacementExecutor})

	trace := new(appendTrace)
	cfg := l.pool.Config()
	cfg.ConnConfig.Tracer = trace
	raw, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	writer := &PG{pool: pg.Wrap(raw)}
	t.Cleanup(writer.Close)
	seqs, err := writer.Write(ctx, sid, epoch, reply(1, 1), plan)
	if err != nil || !slices.Equal(seqs, []int64{2, 3}) {
		t.Fatalf("reply and plan got %v, %v; want [2 3], nil", seqs, err)
	}
	if q := trace.queries; len(q) != 3 || q[0] != "batch: begin isolation level read committed ; select pg_current_xact_id()::text" ||
		strings.Count(q[1], "public.agentsession_append_event(") != 2 || q[2] != "commit" {
		t.Errorf("reply and plan sent %d round trips, want the opening batch, one statement containing both appends, and COMMIT: %q", len(q), q)
	}
	if seqs, err := writer.Write(ctx, sid, epoch, reply(3, 2), plan); !errors.Is(err, ErrWriter) || len(seqs) != 0 {
		t.Fatalf("duplicate plan with a new reply got %v, %v; want no sequences and ErrWriter", seqs, err)
	}
	late, err := l.Range(ctx, sid, 4, 4)
	if err != nil || len(late) != 0 {
		t.Fatalf("reply after its plan failed: %v, %v; want no event", late, err)
	}
	if head := actorHead(t, l, sid); head.HeadSeq != 3 || !slices.Equal(head.OpenCalls, []string{"c"}) {
		t.Fatalf("head after failed batch: seq %d, open calls %v; want 3, [c]", head.HeadSeq, head.OpenCalls)
	}
}

func TestReplyAndPlanWaitingOnTheSessionLockChecksTheFenceAfterIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, 2*time.Second)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "writer")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	reply := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, RequestSeq: 1, Model: "m"})
	plan := mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: "c", Turn: 1, Placement: event.PlacementExecutor})

	held, release := make(chan int32, 1), make(chan struct{})
	holderDone, done := make(chan error, 1), make(chan error, 1)
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	go func() {
		holderDone <- l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			var pid int32
			if err := tx.QueryRow(ctx, pg.Write(`select pg_backend_pid() from sessions where id = $1 for share`, sid)).Scan(&pid); err != nil {
				return err
			}
			held <- pid
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	var holder int32
	select {
	case holder = <-held:
	case err := <-holderDone:
		t.Fatalf("could not hold the session row: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() {
		_, err := l.Write(ctx, sid, epoch, reply, plan)
		done <- err
	}()
	testwait.Eventually(t, "the reply-plan write to wait on the held row with a live lease", func() bool {
		select {
		case err := <-done:
			t.Fatalf("reply and plan answered before getting the row: %v", err)
		default:
		}
		var waiting, live bool
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Observe(`select exists (select 1 from pg_stat_activity
				where datname = current_database() and $1 = any(pg_blocking_pids(pid))),
				lease_expires_at > clock_timestamp()
				from sessions where id = $2`, holder, sid)).Scan(&waiting, &live)
		})
		if err != nil || waiting && !live {
			t.Fatalf("waiting on row: %v, lease live: %v, query: %v; want waiting with live lease", waiting, live, err)
		}
		return waiting
	})
	waitPastExpiry(t, l, sid)
	unblock()
	if err := testwait.Receive(t, "the holder to finish", holderDone); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the expired reply and plan to be refused", done); !errors.Is(err, ErrFenced) {
		t.Fatalf("reply and plan after lease expiry: %v; want ErrFenced", err)
	}
	got, err := l.Range(ctx, sid, 2, 3)
	if err != nil || len(got) != 0 {
		t.Fatalf("reply or plan committed after expiry: %v, %v; want no events", got, err)
	}
}

// The outer SELECT can take its snapshot before the cancel commits. The call check still
// has to see the cancel after acquiring the row lock.
func TestToolStartWaitingOnCancelSeesItsCommit(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
		event.ToolPlanned{Turn: 1, CallID: "c", Placement: event.PlacementExecutor}))
	cancelled := mustEvent(t, event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: 1})
	start := mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{CallID: "c"})
	held := make(chan int32, 1)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	cancelDone := make(chan error, 1)
	go func() {
		cancelDone <- l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			if _, err := l.Write(ctx, sid, epoch, cancelled); err != nil {
				return err
			}
			var pid int32
			if err := tx.QueryRow(ctx, pg.Observe(`select pg_backend_pid()`)).Scan(&pid); err != nil {
				return err
			}
			held <- pid
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	var holder int32
	select {
	case holder = <-held:
	case err := <-cancelDone:
		t.Fatalf("cancel before holding the transaction: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	startDone := make(chan error, 1)
	go func() {
		_, err := l.Write(ctx, sid, epoch, start)
		startDone <- err
	}()
	testwait.Eventually(t, "tool start to wait for the cancel's session lock", func() bool {
		select {
		case err := <-startDone:
			t.Fatalf("start returned before cancel committed: %v", err)
		default:
		}
		var waiting bool
		if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Observe(`select exists (
				select 1 from pg_stat_activity where datname = current_database()
				and $1 = any(pg_blocking_pids(pid)))`, holder)).Scan(&waiting)
		}); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	unblock()
	if err := testwait.Receive(t, "cancel commit", cancelDone); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "start refusal", startDone); !errors.Is(err, ErrCancelled) {
		t.Fatalf("start after the cancel committed: %v, want ErrCancelled", err)
	}
	if got := actorHead(t, l, sid).HeadSeq; got != 2 {
		t.Fatalf("refused start advanced the head to %d; want 2", got)
	}
}

func TestToolStepAppendSettlesALostCommitReply(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_step_settle")
	observer, _ := openLogAt(t, dsn, time.Minute)
	sid := newSession(t, observer)
	epoch := acquire(t, observer, sid, "driver")
	through, fault := testdb.CommitFaults(t, dsn)
	writer, err := Open(ctx, through, Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(writer.Close)
	reply := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, Model: "m"})

	fired := fault.Cut("", testdb.CutBeforeCommit)
	seqs, err := writer.Write(ctx, sid, epoch, reply)
	testdb.Met(t, fired)
	if err == nil || len(seqs) != 0 {
		t.Fatalf("append whose COMMIT never reached Postgres returned %v, %v; want an error and no sequence", seqs, err)
	}
	if h := actorHead(t, observer, sid); h.HeadSeq != 0 {
		t.Fatalf("aborted append advanced the head to %d", h.HeadSeq)
	}

	fired = fault.Cut("", testdb.CutAfterCommit)
	seqs, err = writer.Write(ctx, sid, epoch, reply)
	testdb.Met(t, fired)
	if err != nil || !slices.Equal(seqs, []int64{1}) {
		t.Fatalf("append whose COMMIT reached Postgres returned %v, %v; want [1], nil", seqs, err)
	}
	if h := actorHead(t, observer, sid); h.HeadSeq != 1 {
		t.Fatalf("committed append left the head at %d; want 1", h.HeadSeq)
	}
}

func TestAcquireRefusesALiveLease(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Hour)
	sid := newSession(t, l)
	first := acquire(t, l, sid, "first")

	begin := make(chan struct{})
	results := make(chan error, 8)
	for range cap(results) {
		go func() {
			<-begin
			_, err := l.Acquire(ctx, sid, "second")
			results <- err
		}()
	}
	close(begin)
	for range cap(results) {
		switch err := testwait.Receive(t, "a competing acquire to finish", results); {
		case err == nil:
			t.Error("a second holder acquired a live lease")
		case !errors.Is(err, ErrHeld):
			t.Errorf("competing acquire returned %v, want ErrHeld", err)
		}
	}
	if t.Failed() {
		return
	}
	head := actorHead(t, l, sid)
	if head.Epoch != first || head.LeaseOwner != "first" {
		t.Fatalf("refused acquires changed the holder: epoch %d, owner %q", head.Epoch, head.LeaseOwner)
	}
	expireAuditLease(t, l, sid)
	if epoch := acquire(t, l, sid, "second"); epoch != first+1 {
		t.Fatalf("takeover epoch = %d, want %d", epoch, first+1)
	}
}

func expireAuditLease(t *testing.T, l *PG, sid uuid.UUID) {
	t.Helper()
	if err := l.pool.Write(testwait.Context(t), func(ctx context.Context, tx pg.Tx) error {
		tag, err := tx.Exec(ctx, pg.Write(`update sessions set lease_expires_at = clock_timestamp()
			where id = $1 and lease_expires_at > clock_timestamp()`, sid))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("expire the live lease of %s: updated %d rows, want 1", sid, tag.RowsAffected())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func acquire(t *testing.T, l *PG, sid uuid.UUID, owner string) int64 {
	t.Helper()
	epoch, err := l.Acquire(testwait.Context(t), sid, owner)
	if err != nil {
		t.Fatal(err)
	}
	return epoch
}

func waitPastExpiry(t *testing.T, l *PG, sid uuid.UUID) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, "the database clock to pass the lease's expiry", func() bool {
		var past bool
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Read(`select lease_expires_at <= clock_timestamp() from sessions where id = $1`, sid)).Scan(&past)
		})
		if err != nil {
			t.Fatal(err)
		}
		return past
	})
}

// The fenced write's SQL predicate, the one Write, Renew and Release send, agrees with the core's
// Accept on generated heads, write epochs and clock readings, the boundaries among them: the
// same epoch one microsecond before, at and after the expiry, a lower and a higher epoch, and a
// session never leased. Control: drop the expiry from fence and the test fails.
func TestTheFenceAgreesWithTheCoresAccept(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	const n = 20000
	base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC).UnixMicro()
	var (
		headEpochs, writeEpochs []int64
		expires, nows           []*time.Time
		heads                   []core.Head
	)
	for range n {
		h := core.Head{Epoch: rng.Int64N(6)}
		var exp *time.Time
		if rng.IntN(10) > 0 {
			h.ExpiresAt = base + rng.Int64N(20_000_000) - 10_000_000
			at := time.UnixMicro(h.ExpiresAt).UTC()
			exp = &at
		}
		w := h.Epoch + rng.Int64N(3) - 1
		if rng.IntN(4) == 0 {
			w = rng.Int64N(6)
		}
		now := h.ExpiresAt + rng.Int64N(3) - 1
		if rng.IntN(4) == 0 || exp == nil {
			now = base + rng.Int64N(20_000_000) - 10_000_000
		}
		nowAt := time.UnixMicro(now).UTC()
		heads = append(heads, h)
		headEpochs, writeEpochs = append(headEpochs, h.Epoch), append(writeEpochs, w)
		expires, nows = append(expires, exp), append(nows, &nowAt)
	}
	var sqlSays []bool
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		sqlSays = sqlSays[:0]
		rows, err := tx.Query(ctx, pg.Read(`select coalesce(`+fence("w", "n")+`, false)
			from unnest($1::bigint[], $2::timestamptz[], $3::bigint[], $4::timestamptz[])
				with ordinality as t(lease_epoch, lease_expires_at, w, n, i)
			order by i`, headEpochs, expires, writeEpochs, nows))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ok bool
			if err := rows.Scan(&ok); err != nil {
				return err
			}
			sqlSays = append(sqlSays, ok)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sqlSays) != n {
		t.Fatalf("the predicate judged %d cases, want %d", len(sqlSays), n)
	}
	accepted, disagree := 0, 0
	for i, ok := range sqlSays {
		want := core.Accept(heads[i], core.Write{Epoch: writeEpochs[i]}, nows[i].UnixMicro())
		if ok != want {
			disagree++
			if disagree <= 5 {
				t.Errorf("head %+v (expires set: %v), write epoch %d, now %d: SQL accepts %v, Accept %v",
					heads[i], expires[i] != nil, writeEpochs[i], nows[i].UnixMicro(), ok, want)
			}
		}
		if want {
			accepted++
		}
	}
	t.Logf("%d cases: %d accepted, %d refused, %d disagreements", n, accepted, n-accepted, disagree)
	if accepted < n/20 || n-accepted < n/20 {
		t.Fatalf("the generator covered too few of one side: %d accepted of %d", accepted, n)
	}
}

// A driver paused past its lease writes nothing: its writes, its renewal and its release answer
// ErrFenced, a new driver takes the next epoch, and the old epoch stays fenced. An executor's
// tool_started fenced by its Run's epoch follows the same rule, and is refused once the call's
// turn has a cancel applied.
func TestAPausedWriterPastItsLeaseIsFenced(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Hour)
	ctx := testwait.Context(t)
	sid, liveStart := registeredToolWorkspace(t, l, "x")
	liveStart.CallID, liveStart.PID, liveStart.PGID = "c2", 1, 1

	first := acquire(t, l, sid, "driver-a")
	if _, err := l.Acquire(ctx, sid, "driver-b"); !errors.Is(err, ErrHeld) {
		t.Fatalf("acquire while a lease is live: %v, want ErrHeld", err)
	}
	if _, err := l.Write(ctx, sid, first, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1})); err != nil {
		t.Fatal(err)
	}
	expireAuditLease(t, l, sid)
	reply := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, Model: "m"})
	if _, err := l.Write(ctx, sid, first, reply); !errors.Is(err, ErrFenced) {
		t.Fatalf("write past expiry: %v, want ErrFenced", err)
	}
	if err := renewOne(ctx, l, sid, first); !errors.Is(err, ErrFenced) {
		t.Fatalf("renew past expiry: %v, want ErrFenced", err)
	}
	if err := l.Release(ctx, sid, first); !errors.Is(err, ErrFenced) {
		t.Fatalf("release past expiry: %v, want ErrFenced", err)
	}
	second := acquire(t, l, sid, "driver-b")
	if second != first+1 {
		t.Fatalf("the next lease's epoch is %d, want %d", second, first+1)
	}
	if _, err := l.Write(ctx, sid, first, reply); !errors.Is(err, ErrFenced) {
		t.Fatalf("write at the old epoch under a live new lease: %v, want ErrFenced", err)
	}
	seqs, err := l.Write(ctx, sid, second, reply)
	if err != nil || !slices.Equal(seqs, []int64{2}) {
		t.Fatalf("write at the live epoch: %v, %v; want [2]", seqs, err)
	}
	if err := renewOne(ctx, l, sid, second); err != nil {
		t.Fatal(err)
	}
	if err := l.Release(ctx, sid, second); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write(ctx, sid, second, reply); !errors.Is(err, ErrFenced) {
		t.Fatalf("write after release: %v, want ErrFenced", err)
	}
	third := acquire(t, l, sid, "driver-c")

	planned := func(turn int, call string) event.Event {
		return mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
			Turn: turn, CallID: call, Name: "bash", Args: json.RawMessage(`{"command":"true"}`), Placement: event.PlacementExecutor,
		})
	}
	started := func(call string) event.Event {
		return mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{CallID: call, ExecutorID: "x", PID: 1, PGID: 1})
	}
	if _, err := l.Write(ctx, sid, third, planned(2, "c1"), planned(3, "c2"),
		mustEvent(t, event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: 2})); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write(ctx, sid, second, started("c2")); !errors.Is(err, ErrFenced) {
		t.Fatalf("tool_started at a stale Run epoch: %v, want ErrFenced", err)
	}
	if _, err := l.Write(ctx, sid, third, started("c1")); !errors.Is(err, ErrCancelled) {
		t.Fatalf("tool_started of a cancelled turn's call: %v, want ErrCancelled", err)
	}
	if _, err := l.Write(ctx, sid, third, started("c9")); !errors.Is(err, ErrNotPlanned) {
		t.Fatalf("tool_started of an unplanned call: %v, want ErrNotPlanned", err)
	}
	if _, err := l.Write(ctx, sid, third, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, liveStart)); err != nil {
		t.Fatalf("tool_started of a live turn's call: %v", err)
	}
	if _, err := l.Write(ctx, sid, third, started("c2")); !errors.Is(err, ErrStarted) {
		t.Fatalf("a second tool_started: %v, want ErrStarted", err)
	}
	exact := [][]byte{[]byte("mcp\x00out"), []byte("\xff\xfe")}
	if err := l.WriteChunks(ctx, sid, second, "c2", 0, exact); !errors.Is(err, ErrFenced) {
		t.Fatalf("chunks at a stale epoch: %v, want ErrFenced", err)
	}
	if out, err := l.Chunks(ctx, sid, "c2", 0, 2); err != nil || len(out) != 0 {
		t.Fatalf("a fenced chunk write stored %q, %v", out, err)
	}
	if err := l.WriteChunks(ctx, sid, third, "c2", 0, exact); err != nil {
		t.Fatal(err)
	}
	if out, err := l.Chunks(ctx, sid, "c2", 0, 2); err != nil || string(out) != "mcp\x00out\xff\xfe" {
		t.Fatalf("chunks at the live epoch read back %q, %v", out, err)
	}
	snap, err := l.Load(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []event.Kind
	for _, ev := range snap.Tail {
		kinds = append(kinds, ev.Kind)
	}
	want := []event.Kind{event.KindTurnStarted, event.KindModelReply, event.KindToolPlanned, event.KindToolPlanned,
		event.KindCancelApplied, event.KindToolStarted}
	if !slices.Equal(kinds, want) || snap.Head.HeadSeq != 6 || snap.Head.Epoch != third {
		t.Fatalf("the log holds %v at seq %d epoch %d; want %v at seq 6 epoch %d", kinds, snap.Head.HeadSeq, snap.Head.Epoch, want, third)
	}
}

// The same delivery sent at once by many gateways is one entry, and every sender gets its seq;
// concurrent appends take gapless seqs; each commit that adds an event notifies {session, seq},
// and a repeat commits no notification. A repeated chunk appends nothing, and a second result for
// a call, the executor's or the driver's, appends nothing and answers the first result's seq.
func TestADuplicateDeliveryAppendsOnce(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)

	listener, err := pgx.ConnectConfig(ctx, l.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(context.Background())
	if _, err := listener.Exec(ctx, "listen "+Channel); err != nil {
		t.Fatal(err)
	}

	const senders = 8
	type answer struct {
		seq int64
		dup bool
		err error
	}
	answers := make([]answer, senders)
	var wg sync.WaitGroup
	for i := range senders {
		wg.Go(func() {
			seq, dup, err := l.AppendInput(ctx, sid, testOwner, input(t, "delivery-1", true, "hello"), AppendOpts{})
			answers[i] = answer{seq, dup, err}
		})
	}
	wg.Wait()
	firsts := 0
	for _, a := range answers {
		if a.err != nil || a.seq != 1 {
			t.Fatalf("a concurrent send of one delivery answered %+v, want seq 1", a)
		}
		if !a.dup {
			firsts++
		}
	}
	if firsts != 1 {
		t.Fatalf("%d sends were not repeats, want 1", firsts)
	}
	if seq, dup, err := l.AppendInput(ctx, sid, testOwner, input(t, "delivery-1", true, "hello again"), AppendOpts{}); err != nil || seq != 1 || !dup {
		t.Fatalf("a later repeat answered %d, %v, %v; want 1, true", seq, dup, err)
	}

	var mu sync.Mutex
	var seqs []int64
	for g := range senders {
		wg.Go(func() {
			for i := range 10 {
				seq, dup, err := l.AppendInput(ctx, sid, testOwner, input(t, uuid.NewString(), g%2 == 0, "x"), AppendOpts{})
				if err != nil || dup {
					t.Errorf("append %d of sender %d: %d, %v, %v", i, g, seq, dup, err)
					return
				}
				mu.Lock()
				seqs = append(seqs, seq)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	slices.Sort(seqs)
	for i, seq := range seqs {
		if seq != int64(i+2) {
			t.Fatalf("concurrent appends took %v, want 2 to 81 once each", seqs)
		}
	}

	var notified []int64
	for len(notified) == 0 || notified[len(notified)-1] != 81 {
		waiting, cancel := context.WithTimeout(ctx, 10*time.Second)
		n, err := listener.WaitForNotification(waiting)
		cancel()
		if err != nil {
			t.Fatalf("after %d notifications %v: %v", len(notified), notified, err)
		}
		var note Notice
		if err := json.Unmarshal([]byte(n.Payload), &note); err != nil || note.Session != sid {
			t.Fatalf("notification %q: %v", n.Payload, err)
		}
		notified = append(notified, note.Seq)
	}
	if want := 81; len(notified) != want || !slices.IsSorted(notified) {
		t.Fatalf("the commits notified %v, want seqs 1 to 81 once each, in order", notified)
	}

	epoch := acquire(t, l, sid, "driver")
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
		event.ToolPlanned{Turn: 1, CallID: "call-1", Name: "bash", Placement: event.PlacementExecutor})); err != nil {
		t.Fatal(err)
	}
	result := mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: "call-1", Status: event.StatusOK, Result: event.TextResult("done", false), OutputRef: &event.OutputRef{From: 0, To: 1},
	})
	result.Epoch = epoch
	chunk := mustEvent(t, event.KindOutputChunk, event.AuthorExecutor, event.OutputChunk{CallID: "call-1", N: 0})
	chunk.Raw = []byte("done\n")
	got, err := l.AppendResult(ctx, sid, chunk, result)
	if err != nil || !slices.Equal(got, []int64{0, 83}) {
		t.Fatalf("append a chunk and a result: %v, %v; want [0 83]", got, err)
	}
	chunk.Raw = []byte("other\n")
	got, err = l.AppendResult(ctx, sid, chunk, result)
	if err != nil || !slices.Equal(got, []int64{0, 83}) {
		t.Fatalf("append them again: %v, %v; want [0 83]", got, err)
	}
	if out, err := l.Chunks(ctx, sid, "call-1", 0, 1); err != nil || string(out) != "done\n" {
		t.Fatalf("chunks after a repeat: %q, %v", out, err)
	}
	mayHaveRun := mustEvent(t, event.KindToolResult, event.AuthorDriver, event.ToolResult{CallID: "call-1", Status: event.StatusMayHaveRun})
	if got, err := l.Write(ctx, sid, epoch, mayHaveRun); err != nil || !slices.Equal(got, []int64{83}) {
		t.Fatalf("a driver's second result: %v, %v; want [83]", got, err)
	}
	snap, err := l.Load(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Head.HeadSeq != 83 || len(snap.Head.PendingInputs) != 41 || len(snap.Head.OpenCalls) != 0 {
		t.Fatalf("head at seq %d with %d pending inputs and open calls %v; want 83, 41 (the wake inputs), none",
			snap.Head.HeadSeq, len(snap.Head.PendingInputs), snap.Head.OpenCalls)
	}
	kept, err := event.Decode[event.ToolResult](snap.Tail[len(snap.Tail)-1].Body)
	if err != nil || kept.Status != event.StatusOK {
		t.Fatalf("the call's one result is %+v, %v; want the executor's ok", kept, err)
	}
}

// Creates of one parent's child under one key, at once from many drivers, make one child and
// answer its id to each; another key makes another child, and a key with no parent is refused.
func TestACreateWithAKeyTheParentHoldsMakesOneChild(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	parent := newSession(t, l)
	child := SessionSpec{Parent: &parent, Key: "task-call-1", Agent: "reviewer", AgentDigest: "sha256:test", Depth: 1}

	const drivers = 8
	ids := make([]uuid.UUID, drivers)
	var wg sync.WaitGroup
	for i := range drivers {
		wg.Go(func() {
			id, err := l.Create(ctx, testOwner, child)
			if err != nil {
				t.Errorf("create %d: %v", i, err)
			}
			ids[i] = id
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] || id == uuid.Nil {
			t.Fatalf("concurrent creates under one key answered %v, want one id", ids)
		}
	}
	other := child
	other.Key = "task-call-2"
	second, err := l.Create(ctx, testOwner, other)
	if err != nil || second == ids[0] {
		t.Fatalf("a create under another key: %s, %v; want a new child", second, err)
	}
	var children int
	err = l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select count(*) from sessions where parent_id = $1`, parent)).Scan(&children)
	})
	if err != nil || children != 2 {
		t.Fatalf("the parent has %d children, %v; want 2", children, err)
	}
	snap, err := l.Load(ctx, ids[0])
	if err != nil || snap.Head.Spec.Key != "task-call-1" || snap.Head.Spec.Root != parent {
		t.Fatalf("the child's head: key %q, root %s, %v", snap.Head.Spec.Key, snap.Head.Spec.Root, err)
	}
	rootSpec := SessionSpec{Key: "session-new-1", Agent: "a", AgentDigest: "d"}
	rootA, errA := l.Create(ctx, testOwner, rootSpec)
	rootB, errB := l.Create(ctx, testOwner, rootSpec)
	if errA != nil || errB != nil || rootA != rootB {
		t.Fatalf("two root creates under one key: %s, %v and %s, %v; want one session", rootA, errA, rootB, errB)
	}
}

// A resume after a long history reads the newest checkpoint, the events after the seq it covers,
// and the unfinished input and call before it: not the history. The log holds 200 MiB of events;
// Load must read under a fiftieth of it. Control: a Load that ignores the checkpoint reads it all.
func TestLoadReadsTheNewestCheckpointAndTheTailOnly(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Hour)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	head := &event.WindowHead{
		SystemPrompt: "role prompt",
		Tools:        []event.ToolSpec{{Name: "bash", Description: "run a command", Schema: json.RawMessage(`{"type":"object"}`)}},
		Digest:       "sha256:head",
	}
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindCheckpoint, event.AuthorDriver,
		event.Checkpoint{Method: event.MethodOpen, WindowHead: head})); err != nil {
		t.Fatal(err)
	}

	if _, _, err := l.AppendInput(ctx, sid, testOwner, input(t, "early", true, "an input no turn took"), AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
		event.ToolPlanned{Turn: 1, CallID: "open-call", Name: "bash", Placement: event.PlacementExecutor})); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.AppendInput(ctx, sid, testOwner, input(t, "quiet-early", false, "a quiet input, in the window"), AppendOpts{}); err != nil {
		t.Fatal(err)
	}

	const (
		history   = 200 << 20
		eventSize = 100 << 10
		batch     = 32
	)
	rng := rand.New(rand.NewPCG(1, 2))
	letters := []byte("abcdefghijklmnopqrstuvwxyz ")
	textPool := make([]byte, 1<<20)
	rawPool := make([]byte, 1<<20)
	for i := range textPool {
		textPool[i] = letters[rng.IntN(len(letters))]
		rawPool[i] = byte(rng.Uint32())
	}
	slice := func(pool []byte) []byte {
		at := rng.IntN(len(pool) - eventSize/2)
		return pool[at : at+eventSize/2]
	}
	reply := func(text string, raw []byte) event.Event {
		ev := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
			Turn: 1, Step: 1, Model: "m",
			Items: []event.Item{{Type: event.ItemMessage, Role: event.RoleAssistant, Content: event.Parts{{Type: "output_text", Text: text}}}},
		})
		ev.Raw = raw
		return ev
	}
	randomReply := func() event.Event {
		return reply(string(slice(textPool)), slice(rawPool))
	}
	prefixReply := reply(strings.Repeat("a", eventSize/2), make([]byte, eventSize/2))
	var prefix [batch]event.Event
	for i := range prefix {
		prefix[i] = prefixReply
	}
	start := time.Now()
	for written := 0; written < history; written += batch * eventSize {
		if _, err := l.Write(ctx, sid, epoch, prefix[:]...); err != nil {
			t.Fatal(err)
		}
	}
	tailBefore := []event.Event{randomReply(), randomReply(), randomReply()}
	seqs, err := l.Write(ctx, sid, epoch, tailBefore...)
	if err != nil {
		t.Fatal(err)
	}
	covers := seqs[0] - 1
	cp := mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
		Method: event.MethodSoft, CoversToSeq: covers, CoreState: []byte{1, 2, 3}, WindowHead: head,
		WindowItems: []event.Item{event.Text(event.RoleDeveloper, "summary")},
		Provider:    &event.ProviderRef{Provider: "openai", API: "openai-responses", ModelID: "m", ServedModel: "m-2026"},
		Turn:        &event.CheckpointTurn{Turn: 1, Model: "m-2026", Usage: event.Usage{Input: 7}},
		Totals:      event.CheckpointTotals{Tokens: 1234, CostUSD: 0.5, ChangedFiles: []string{"a.go"}},
		Usage:       &event.Usage{Output: 9},
	})
	cpSeqs, err := l.Write(ctx, sid, epoch, cp, randomReply(), randomReply())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote the history in %s", time.Since(start))

	var total int64
	err = l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select sum(octet_length(body::text) + coalesce(octet_length(raw), 0))
			from events where session_id = $1`, sid)).Scan(&total)
	})
	if err != nil {
		t.Fatal(err)
	}

	start = time.Now()
	snap, err := l.Load(ctx, sid)
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the log holds %d bytes of events to seq %d; Load read %d bytes (%.3f%%) in %s",
		total, snap.Head.HeadSeq, snap.BytesRead, 100*float64(snap.BytesRead)/float64(total), took)
	if total < history {
		t.Fatalf("the history is %d bytes, want at least %d", total, history)
	}
	if snap.BytesRead*50 > total {
		t.Fatalf("Load read %d of %d bytes, more than a fiftieth", snap.BytesRead, total)
	}
	if snap.Checkpoint == nil || snap.Checkpoint.Seq != cpSeqs[0] {
		t.Fatalf("checkpoint %+v, want seq %d", snap.Checkpoint, cpSeqs[0])
	}
	newest, err := event.Decode[event.Checkpoint](snap.Checkpoint.Body)
	if err != nil || newest.Method != event.MethodSoft || newest.WindowHead == nil ||
		len(newest.WindowHead.Tools) != 1 || newest.WindowHead.Tools[0].Name != "bash" ||
		newest.Provider == nil || newest.Provider.ServedModel != "m-2026" ||
		newest.Turn == nil || newest.Turn.Model != "m-2026" || newest.Turn.Usage.Input != 7 ||
		newest.Totals.Tokens != 1234 || !slices.Equal(newest.Totals.ChangedFiles, []string{"a.go"}) ||
		newest.Usage == nil || newest.Usage.Output != 9 {
		t.Fatalf("the newest checkpoint read back %+v, %v", newest, err)
	}
	var tail []int64
	for _, ev := range snap.Tail {
		tail = append(tail, ev.Seq)
	}
	wantTail := []int64{covers + 1, covers + 2, covers + 3, cpSeqs[0], cpSeqs[1], cpSeqs[2]}
	if !slices.Equal(tail, wantTail) {
		t.Fatalf("tail %v, want %v", tail, wantTail)
	}
	if len(snap.Inputs) != 1 || snap.Inputs[0].Seq != 2 || len(snap.Calls) != 1 || snap.Calls[0].Seq != 3 {
		t.Fatalf("unfinished inputs %v and calls %v, want seq 2 and seq 3", seqsOf(snap.Inputs), seqsOf(snap.Calls))
	}
	if raw, err := l.Raw(ctx, sid, snap.Tail[0].Seq); err != nil || !bytes.Equal(raw, tailBefore[0].Raw) {
		t.Fatalf("the tail's raw output read back %d bytes, %v; want the bytes written", len(raw), err)
	}
}

func seqsOf(evs []event.Event) []int64 {
	var out []int64
	for _, ev := range evs {
		out = append(out, ev.Seq)
	}
	return out
}

// A tool's output keeps its exact bytes, NUL and invalid UTF-8 among them, in chunks and in a
// reply's raw output; in a jsonb body the same bytes read back as U+FFFD, and the body the log
// returns is the body the writer holds. Control: an Encode without the text rule leaves \u0000 in
// the writer's body, which then differs from the stored one.
func TestNULAndInvalidUTF8KeepTheirBytesInChunksAndBecomeFFFDInBodies(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")

	every := make([]byte, 256)
	for i := range every {
		every[i] = byte(i)
	}
	odd := []byte("a\x00b\xffc\xc3(d\xed\xa0\x80e")
	planned := mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		Turn: 1, CallID: "call-1", Name: "bash", Placement: event.PlacementExecutor,
		Args: json.RawMessage("{\"nul\":\"\\u0000\",\"lone\":\"\\ud800\",\"byte\":\"\xff\",\"ok\":\"\\ud83d\\ude00\"}"),
	})
	reply := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{
		Turn: 1, Step: 1, Model: "m",
	})
	reply.Raw = odd
	if _, err := l.Write(ctx, sid, epoch, planned, reply); err != nil {
		t.Fatal(err)
	}
	var chunks []event.Event
	for n, b := range [][]byte{every, odd} {
		c := mustEvent(t, event.KindOutputChunk, event.AuthorExecutor, event.OutputChunk{CallID: "call-1", N: n})
		c.Raw = b
		chunks = append(chunks, c)
	}
	if _, err := l.AppendResult(ctx, sid, chunks...); err != nil {
		t.Fatal(err)
	}
	if out, err := l.Chunks(ctx, sid, "call-1", 0, 2); err != nil || !bytes.Equal(out, append(slices.Clone(every), odd...)) {
		t.Fatalf("chunks read back %q, %v", out, err)
	}
	if out, err := l.Chunks(ctx, sid, "call-1", 1, 2); err != nil || !bytes.Equal(out, odd) {
		t.Fatalf("chunk 1 read back %q, %v", out, err)
	}

	in := input(t, "odd", true, string(odd))
	seq, _, err := l.AppendInput(ctx, sid, testOwner, in, AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	evs, err := l.Range(ctx, sid, 1, seq)
	if err != nil || len(evs) != 3 {
		t.Fatalf("range: %d events, %v", len(evs), err)
	}
	if raw, err := l.Raw(ctx, sid, evs[1].Seq); err != nil || !bytes.Equal(raw, odd) {
		t.Fatalf("the reply's raw output read back %q, %v; want %q", raw, err, odd)
	}
	stored, err := event.Decode[event.Input](evs[2].Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := stored.Items[0].Content[0].Text, event.ValidText(odd); got != want || want != "a\uFFFDb\uFFFDc\uFFFD(d\uFFFDe" {
		t.Fatalf("the input's text read back %q, want %q", got, want)
	}
	for _, pair := range [][2]json.RawMessage{{in.Body, evs[2].Body}, {planned.Body, evs[0].Body}} {
		var held, read any
		if err := json.Unmarshal(pair[0], &held); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(pair[1], &read); err != nil {
			t.Fatal(err)
		}
		heldJSON, _ := json.Marshal(held)
		readJSON, _ := json.Marshal(read)
		if !bytes.Equal(heldJSON, readJSON) {
			t.Fatalf("the writer holds %s, the log returns %s", pair[0], pair[1])
		}
	}
	args, err := event.Decode[event.ToolPlanned](evs[0].Body)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal(args.Args, &fields); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"nul": "\uFFFD", "lone": "\uFFFD", "byte": "\uFFFD", "ok": "\U0001F600"}
	for k, v := range want {
		if fields[k] != v {
			t.Fatalf("args read back %q, want %q", fields, want)
		}
	}
}

func TestRangeIsOneRoundTrip(t *testing.T) {
	t.Parallel()
	dsn := testdb.Database(t, "legion_sessionlog_range")
	l, _ := openLogAt(t, dsn, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	for i := range 4 {
		mustAppend(t, l, sid, input(t, fmt.Sprint(i), false, "hello"), AppendOpts{})
	}
	reply := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1})
	reply.Raw = []byte{0, 0xff, 0x01}
	mustWrite(t, l, sid, epoch, reply)

	wire := new(rangeRoundTripTrace)
	pool, err := pg.Open(ctx, testdb.Delayed(t, dsn, 200*time.Millisecond), pg.WithTracer(wire))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	delayed := &PG{pool: pool}
	first, err := delayed.Range(ctx, sid, 1, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 5 || first[0].Seq != 1 || first[4].Seq != 5 ||
		first[0].Actor != testOwner || first[4].Raw != nil || first[4].RawSize != len(reply.Raw) {
		t.Fatalf("first Range returned %+v; want four inputs and the reply with the size of its raw bytes", first)
	}
	if _, err := delayed.Range(ctx, sid, 1, 5); err != nil {
		t.Fatal(err)
	}
	wire.ready.Store(0)
	start := time.Now()
	got, err := delayed.Range(ctx, sid, 1, 5)
	elapsed := time.Since(start)
	trips := wire.ready.Load()
	t.Logf("warm Range took %v and received %d ReadyForQuery messages", elapsed, trips)
	if trips != 1 {
		t.Errorf("warm Range received %d ReadyForQuery messages; want one", trips)
	}
	if elapsed >= 400*time.Millisecond {
		t.Errorf("warm Range took %v with %d ReadyForQuery messages; want under 400 ms with a 200 ms round trip", elapsed, trips)
	}
	if err != nil || !reflect.DeepEqual(got, first) {
		t.Fatalf("warm Range: %+v, %v; want %+v", got, err, first)
	}
}

type rangeRoundTripTrace struct{ ready atomic.Int64 }

func (*rangeRoundTripTrace) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	return ctx
}

func (r *rangeRoundTripTrace) TraceConnectEnd(_ context.Context, data pgx.TraceConnectEndData) {
	if data.Err == nil {
		// Trace at connection setup so an acquire ping is counted too.
		data.Conn.PgConn().Frontend().Trace(r, pgproto3.TracerOptions{SuppressTimestamps: true})
	}
}

func (*rangeRoundTripTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*rangeRoundTripTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *rangeRoundTripTrace) Write(line []byte) (int, error) {
	if bytes.HasPrefix(line, []byte("B\tReadyForQuery\t")) {
		r.ready.Add(1)
	}
	return len(line), nil
}

func TestRangeOutlivesConnectionsTheServerClosed(t *testing.T) {
	t.Parallel()
	dsn := testdb.Database(t, "legion_sessionlog_range_cut")
	l, _ := openLogAt(t, dsn, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	seq, _ := mustAppend(t, l, sid, input(t, "a", false, "hi"), AppendOpts{})
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.ConnectConfig(ctx, config.ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(context.Background())

	pids := func() []int32 {
		pids := make([]int32, 0, 3)
		for range cap(pids) {
			conn, unmark, err := l.pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer unmark()
			defer conn.Release()
			pids = append(pids, int32(conn.Conn().PgConn().PID()))
		}
		return pids
	}()
	var cut int
	if err := admin.QueryRow(ctx, `select count(*) from unnest($1::int[]) as backend(pid)
		where pg_terminate_backend(pid, 5000)`, pids).Scan(&cut); err != nil || cut != len(pids) {
		t.Fatalf("terminate the log's connections: %d, %v; want %d", cut, err, len(pids))
	}
	evs, err := l.Range(ctx, sid, 1, seq)
	if err != nil || len(evs) != 1 || evs[0].Seq != seq {
		t.Fatalf("Range after the server closed the pool's connections: %+v, %v; want the one input", evs, err)
	}
}

func TestWakeCarriesTheCommitsSeq(t *testing.T) {
	t.Parallel()
	l := openLog(t, 5*time.Second)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	s, pending := newSession(t, l), newSession(t, l)
	woken, err := l.Wake(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := func(want Notice) {
		t.Helper()
		select {
		case got, ok := <-woken:
			if !ok || got != want {
				t.Fatalf("Wake yielded %+v (open=%v); want %+v", got, ok, want)
			}
		case <-ctx.Done():
			t.Fatalf("waiting for Wake to yield %+v: %v", want, ctx.Err())
		}
	}

	seq, _ := mustAppend(t, l, s, input(t, "quiet", false, "hi"), AppendOpts{})
	next(Notice{Session: s, Seq: seq})
	epoch := acquire(t, l, s, "driver")
	seqs := mustWrite(t, l, s, epoch,
		mustEvent(t, event.KindDocRevision, event.AuthorDriver, event.DocRevision{Doc: "notes", Text: "one"}),
		mustEvent(t, event.KindDocRevision, event.AuthorDriver, event.DocRevision{Doc: "notes", Text: "two"}))
	next(Notice{Session: s, Seq: seqs[1], Owner: "driver"})

	acquire(t, l, pending, "driver")
	seq, _ = mustAppend(t, l, pending, input(t, "pending", true, "hi"), AppendOpts{})
	next(Notice{Session: pending, Seq: seq, Owner: "driver"})
	next(Notice{Session: pending})
}

// Wake yields the session of each commit, yields Notice{} once after its connection is cut and
// redialled (not before), listens again after the redial, and yields a session whose lease ran out
// with work unfinished, though no commit announces it, and not while its lease is live. The first
// two sessions get quiet inputs, which leave no unfinished work, so only a notification can yield
// them.
func TestWakeYieldsCommitsRedialsAndSweeps(t *testing.T) {
	t.Parallel()
	const lease = 3 * time.Second
	l := openLog(t, lease)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	woken, err := l.Wake(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := func(what string, want func(Notice) bool) {
		t.Helper()
		for {
			var n Notice
			select {
			case got, open := <-woken:
				if !open {
					t.Fatalf("Wake's channel closed while waiting for %s", what)
				}
				n = got
			case <-ctx.Done():
				t.Fatalf("gave up waiting for %s: %v", what, ctx.Err())
			}
			if n == (Notice{}) && !want(n) {
				t.Fatalf("Wake yielded an empty notice while waiting for %s", what)
			}
			if want(n) {
				return
			}
		}
	}

	first := newSession(t, l)
	if _, _, err := l.AppendInput(ctx, first, testOwner, input(t, "d1", false, "hi"), AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	next("the first session's commit", func(n Notice) bool { return n.Session == first })

	cutWake := func() {
		t.Helper()
		var cut int
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Observe(`select count(pg_terminate_backend(pid)) from pg_stat_activity
				where datname = current_database() and application_name = $1`, listenApplication+" wake")).Scan(&cut)
		})
		if err != nil || cut != 1 {
			t.Fatalf("cut Wake's connection: %d backends, %v; want 1", cut, err)
		}
	}
	cutWake()
	next("an empty notice after the redial", func(n Notice) bool { return n == (Notice{}) })

	second := newSession(t, l)
	if _, _, err := l.AppendInput(ctx, second, testOwner, input(t, "d2", false, "hi"), AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	next("the second session's commit, after the redial", func(n Notice) bool { return n.Session == second })

	third := newSession(t, l)
	epoch := acquire(t, l, third, "driver")
	if _, _, err := l.AppendInput(ctx, third, testOwner, input(t, "d3", true, "hi"), AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	next("the third session's commit", func(n Notice) bool { return n.Session == third })
	cutWake()
	next("an empty notice after the second redial, whose sweep runs inside the third session's lease",
		func(n Notice) bool { return n == (Notice{}) })
	var expires time.Time
	readClock := func() (now time.Time) {
		err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Read(`select clock_timestamp(), lease_expires_at from sessions where id = $1`, third)).Scan(&now, &expires)
		})
		if err != nil {
			t.Fatal(err)
		}
		return now
	}
	stop := make(chan struct{})
	var chatter sync.WaitGroup
	chatter.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(300 * time.Millisecond):
			}
			if _, _, err := l.AppendInput(ctx, first, testOwner, input(t, fmt.Sprint("chatter-", i), false, "x"), AppendOpts{}); err != nil {
				t.Errorf("chatter: %v", err)
				return
			}
		}
	})
	next("the third session again, once its lease ran out", func(n Notice) bool {
		if n.Session != third {
			return false
		}
		if now := readClock(); now.Before(expires) {
			t.Fatalf("Wake yielded the third session at %s, inside its lease to %s (epoch %d), with no commit", now, expires, epoch)
		}
		return true
	})
	close(stop)
	chatter.Wait()

	child, err := l.Create(ctx, testOwner, SessionSpec{Parent: &first, Agent: "reviewer", AgentDigest: "sha256:test", Depth: 1})
	if err != nil {
		t.Fatal(err)
	}
	childEpoch := acquire(t, l, child, "driver")
	if _, err := l.Write(ctx, child, childEpoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1})); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.AppendInput(ctx, child, testOwner, input(t, "during-last-turn", true, "x"), AppendOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write(ctx, child, childEpoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver,
		event.TurnEnded{Turn: 1, Code: event.CodeDone})); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Write(ctx, child, childEpoch, mustEvent(t, event.KindSessionEnded, event.AuthorDriver,
		event.SessionEnded{Code: event.CodeDone})); err != nil {
		t.Fatal(err)
	}
	next("the child's end", func(n Notice) bool { return n.Session == child })
	if err := l.Release(ctx, child, childEpoch); err != nil {
		t.Fatal(err)
	}
	next("the ended child again, from a sweep, while its end is unpublished", func(n Notice) bool { return n.Session == child })
	childEpoch = acquire(t, l, child, "driver")
	if _, err := l.Write(ctx, child, childEpoch, mustEvent(t, event.KindChildEndPublished, event.AuthorDriver,
		event.ChildEndPublished{Parent: first, DeliveryID: event.ChildEndDeliveryID(child)})); err != nil {
		t.Fatal(err)
	}
	snap, err := l.Load(ctx, child)
	if err != nil {
		t.Fatal(err)
	}
	var unfinished bool
	err = l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select unfinished from sessions where id = $1`, child)).Scan(&unfinished)
	})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Head.Spec.Root != first || snap.Head.State != StateEnded || !snap.Head.ChildEndPublished || unfinished {
		t.Fatalf("the published child: root %s (want %s), state %s, published %v, unfinished %v",
			snap.Head.Spec.Root, first, snap.Head.State, snap.Head.ChildEndPublished, unfinished)
	}
	if _, _, err := l.AppendInput(ctx, child, testOwner, input(t, "late", true, "to an ended child"), AppendOpts{}); !errors.Is(err, ErrEnded) {
		t.Fatalf("a wake input to an ended child: %v, want ErrEnded", err)
	}
	err = l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select unfinished from sessions where id = $1`, child)).Scan(&unfinished)
	})
	if err != nil || unfinished {
		t.Fatalf("an ended child with a wake input is unfinished %v, %v; want false", unfinished, err)
	}
}

// A reply's raw provider output stays in the log when a reader takes a range or a snapshot: Range
// and Load answer its size alone and read none of its bytes, and Raw reads the bytes for the
// reader that uses them.
func TestRangeAndLoadAnswerTheSizeOfRawOutputNotItsBytes(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	raw := make([]byte, 1<<20)
	for i := range raw {
		raw[i] = byte(i * 7)
	}
	reply := mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, Model: "m"})
	reply.Raw = raw
	seq := mustWrite(t, l, sid, epoch, reply)[0]

	evs, err := l.Range(ctx, sid, seq, seq)
	if err != nil || len(evs) != 1 || evs[0].Raw != nil || evs[0].RawSize != len(raw) {
		t.Fatalf("Range: %d events, %v; want the reply with no raw bytes and their size %d", len(evs), err, len(raw))
	}
	snap, err := l.Load(ctx, sid)
	if err != nil || len(snap.Tail) != 1 || snap.Tail[0].Raw != nil || snap.Tail[0].RawSize != len(raw) {
		t.Fatalf("Load: tail %+v, %v; want the reply with no raw bytes and their size %d", snap.Tail, err, len(raw))
	}
	if snap.BytesRead >= int64(len(raw)) {
		t.Fatalf("Load read %d bytes; want fewer than the reply's %d raw bytes, which it does not read", snap.BytesRead, len(raw))
	}
	if got, err := l.Raw(ctx, sid, seq); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("Raw: %d bytes, %v; want the %d bytes written", len(got), err, len(raw))
	}
	if got, err := l.Raw(ctx, sid, seq+1); err == nil {
		t.Fatalf("Raw of a seq the log does not hold: %d bytes; want an error", len(got))
	}
}
