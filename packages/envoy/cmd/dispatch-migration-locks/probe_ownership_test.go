package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func probeOwnershipDatabase(t *testing.T) (context.Context, *server, string, *pgx.Conn) {
	t.Helper()
	ctx := judgingContext(t)
	rawURL := testdb.DatabaseOn(t, serverURL(t), "", "probe_ownership")
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{url: parsed, prefix: "probe_ownership"}
	database := strings.TrimPrefix(parsed.Path, "/")
	conn, err := s.connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	return ctx, s, database, conn
}

func TestProbeStartupLeavesEstablishedCensusAvailable(t *testing.T) {
	ctx, s, database, _ := probeOwnershipDatabase(t)
	blocked, resume := make(chan int32, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	var attempts atomic.Int32
	p := probes{ctx: ctx, server: s, database: database}
	p.connectForTest = func(ctx context.Context, conn *pgx.Conn) error {
		if attempts.Add(1) != 1 {
			return nil
		}
		if _, err := conn.Exec(ctx, "set application_name = 'an_applying_name'"); err != nil {
			return err
		}
		blocked <- int32(conn.PgConn().PID())
		select {
		case <-resume:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := p.ensureLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { release(); _ = p.finish(true) })
	first := make(chan error, 1)
	go func() {
		conn, err := p.connect()
		if err == nil {
			err = p.closeConnection(conn)
		}
		first <- err
	}()
	pendingPID := testwait.Receive(t, "the real unregistered startup connection", blocked)
	snapshot := make(chan []backendIdentity, 1)
	go func() { snapshot <- p.identities() }()
	if got := testwait.Receive(t, "the census while startup is blocked", snapshot); len(got) != 0 {
		t.Fatalf("unregistered startup entered the census: %+v", got)
	}
	second, err := p.connect()
	if err != nil {
		t.Fatal(err)
	}
	identities := p.identities()
	if len(identities) != 1 || identities[0].PID != int32(second.PgConn().PID()) || identities[0].PID == pendingPID || identities[0].BackendStartMicros == 0 || identities[0].ServerStartMicros == 0 || identities[0].DatabaseOID == 0 {
		t.Fatalf("the independent established connection did not register exactly: %+v", identities)
	}
	if err := p.closeConnection(second); err != nil {
		t.Fatal(err)
	}
	release()
	if err := testwait.Receive(t, "the original startup owner and its cleanup", first); err != nil {
		t.Fatal(err)
	}
	if err := p.finish(false); err != nil {
		t.Fatal(err)
	}
}

type probeOwnershipBarrier struct {
	probes                    *probes
	first, second             chan int32
	resumeFirst, resumeSecond <-chan struct{}
	violations                chan string
	last                      string
	rollbacks                 int
}

func (b *probeOwnershipBarrier) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	b.last = data.SQL
	if data.SQL != ownershipIdentitySQL && !slices.ContainsFunc(b.probes.identities(), func(identity backendIdentity) bool { return identity.PID == int32(conn.PgConn().PID()) }) {
		select {
		case b.violations <- fmt.Sprintf("probe SQL before exact registration on pid %d: %s", conn.PgConn().PID(), data.SQL):
		default:
		}
	}
	return ctx
}

func (b *probeOwnershipBarrier) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	if b.last != "rollback" {
		return
	}
	b.rollbacks++
	var resume <-chan struct{}
	switch b.rollbacks {
	case 1:
		b.first <- int32(conn.PgConn().PID())
		resume = b.resumeFirst
	case 2:
		b.second <- int32(conn.PgConn().PID())
		resume = b.resumeSecond
	default:
		return
	}
	select {
	case <-resume:
	case <-ctx.Done():
	}
}

func TestProbeOverlappingOwnersKeepConnectionsThroughSuccessorsAndTerminalSQL(t *testing.T) {
	ctx, s, database, holder := probeOwnershipDatabase(t)
	if _, err := holder.Exec(ctx, "create table owned_probe (id bigint)"); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, "begin; lock table owned_probe in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	const streams = 12
	first, second := make(chan int32, streams*4), make(chan int32, streams*2)
	resumeFirst, resumeSecond := make(chan struct{}), make(chan struct{})
	violations := make(chan string, streams*16)
	releaseFirst := sync.OnceFunc(func() { close(resumeFirst) })
	releaseSecond := sync.OnceFunc(func() { close(resumeSecond) })
	p := probes{ctx: ctx, server: s, database: database, relation: relationInfo{Name: "owned_probe", Schema: "public", Relname: "owned_probe", Kind: "r"}, run: "overlapping", reader: 50 * time.Millisecond}
	p.configForTest = func(config *pgx.ConnConfig) {
		config.Tracer = &probeOwnershipBarrier{probes: &p, first: first, second: second, resumeFirst: resumeFirst, resumeSecond: resumeSecond, violations: violations}
	}
	if err := p.ensureLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	ends := make([]chan struct{}, streams)
	endAll := sync.OnceFunc(func() {
		for _, ended := range ends {
			if ended != nil {
				close(ended)
			}
		}
	})
	t.Cleanup(func() { endAll(); releaseFirst(); releaseSecond(); _ = p.finish(true) })
	for i := range streams {
		key := applyingTxKey{incarnation: incarnationKey{Run: "overlapping", Child: "child", backendIdentity: backendIdentity{ServerStartMicros: 1, DatabaseOID: 2, PID: int32(100 + i), BackendStartMicros: int64(200 + i)}}, transaction: fmt.Sprintf("%d/19", i+1)}
		ends[i] = make(chan struct{})
		p.startQueuedFor(key)
		p.startLoopsFor(key, ends[i])
	}
	seen := map[int32]bool{}
	for range streams * 4 {
		pid := testwait.Receive(t, "each overlapping owner's first real rollback", first)
		if seen[pid] {
			t.Fatalf("overlapping owners shared backend %d", pid)
		}
		seen[pid] = true
	}
	if got := p.identities(); len(got) != streams*4 {
		t.Fatalf("established %d owners, want %d with no reserve or skipped stream", len(got), streams*4)
	}
	releaseFirst()
	for range streams * 2 {
		pid := testwait.Receive(t, "each granted owner's immediate successor rollback", second)
		if !seen[pid] {
			t.Fatalf("a successor changed its owner's backend to %d", pid)
		}
	}
	endAll()
	if _, err := holder.Exec(ctx, "rollback"); err != nil {
		t.Fatal(err)
	}
	releaseSecond()
	if err := p.finish(false); err != nil {
		t.Fatal(err)
	}
	select {
	case violation := <-violations:
		t.Fatal(violation)
	default:
	}
	results := p.qualifiedResults(nil)
	byOwner := map[string][]probeResult{}
	for _, result := range results {
		if result.ProbeIdentity.BackendStartMicros == 0 || result.Incarnation.Child != "child" || result.StatementError == "" && result.TimedOut || result.Err != "" || result.RollbackError != "" || result.CloseError != "" {
			t.Fatalf("lost identity, statement or cleanup evidence: %+v", result)
		}
		owner := fmt.Sprintf("%s/%s/%s", result.Transaction, result.Kind, result.Trigger)
		byOwner[owner] = append(byOwner[owner], result)
	}
	if len(byOwner) != streams*4 {
		t.Fatalf("recorded %d stream owners, want %d: %+v", len(byOwner), streams*4, results)
	}
	for owner, rows := range byOwner {
		want := 1
		if rows[0].Trigger == "granted" {
			want = 3
		}
		if len(rows) != want {
			t.Fatalf("%s recorded %d statements, want %d", owner, len(rows), want)
		}
		for i, row := range rows {
			if row.ProbeIdentity != rows[0].ProbeIdentity || row.TimedOut != (i < want-1 || want == 1) || row.Started.IsZero() || row.Ended.Before(row.Started) || row.Took != row.Ended.Sub(row.Started) {
				t.Fatalf("%s lost sole ownership or statement outcome: %+v", owner, rows)
			}
		}
	}
}

func TestProbeQualifiedWaitingRequiresExactIncarnationAndLiveRead(t *testing.T) {
	identity := backendIdentity{ServerStartMicros: 10, DatabaseOID: 20, PID: 30, BackendStartMicros: 40}
	start := time.Now()
	for _, row := range []struct {
		name     string
		identity backendIdentity
		state    evidenceState
		fixture  bool
		at       time.Time
		want     bool
	}{
		{"exact", identity, resolvedPresent, false, start, true},
		{"reused_pid", backendIdentity{ServerStartMicros: 10, DatabaseOID: 20, PID: 30, BackendStartMicros: 41}, resolvedPresent, false, start, false},
		{"unresolved", identity, unresolved, false, start, false},
		{"fixture", identity, resolvedPresent, true, start, false},
		{"outside_statement", identity, resolvedPresent, false, start.Add(2 * time.Second), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := probes{}
			p.record(probeRun{pid: identity.PID, identity: identity, start: start, end: start.Add(time.Second)})
			key := incarnationKey{backendIdentity: row.identity}
			read := qualifiedRead{raw: observation{Client: row.at, WaitingProbes: []int32{identity.PID}}, incarnation: map[incarnationKey]stateEvidence{key: {state: row.state}}, purpose: map[incarnationKey]connectionPurpose{key: purposeProbe}, fixture: row.fixture}
			got := p.qualifiedResults([]qualifiedRead{read})
			if len(got) != 1 || got[0].ObservedWaiting != row.want {
				t.Fatalf("waiting attribution = %+v, want %t", got, row.want)
			}
		})
	}
}

func TestProbeLifecycleRequiresTheExistingAbsoluteDeadline(t *testing.T) {
	p := probes{}
	if err := p.ensureLifecycle(context.Background()); err == nil {
		t.Fatal("an unbounded run silently acquired a fresh cleanup allowance")
	}
}

func TestProbeTransportDeadlineInterruptsStartupAndRejectsLateSockets(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	deadline := time.Now().Add(time.Second)
	registry := newProbeTransports(deadline)
	t.Cleanup(func() { _ = registry.finish() })
	owner := registry.owner()
	original := (&net.Dialer{}).DialContext
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	conn, err := owner.dial(original)(ctx, "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	peer := testwait.Receive(t, "the actual startup socket", accepted)
	t.Cleanup(func() { peer.Close() })
	read := make(chan error, 1)
	go func() { var byte [1]byte; _, err := conn.Read(byte[:]); read <- err }()
	if err := testwait.Receive(t, "the raw startup socket interrupted at D", read); err == nil {
		t.Fatal("the startup read succeeded without server data")
	}
	if time.Now().Before(deadline) {
		t.Fatal("startup was interrupted before the original deadline")
	}
	if err := owner.finish(); err != nil {
		t.Fatal(err)
	}
	if err := registry.finish(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline cleanup = %v, want retained interruption", err)
	}
	if _, err := owner.dial(original)(context.Background(), "tcp", listener.Addr().String()); err == nil {
		t.Fatal("a late transport was admitted after D")
	}
}

func TestProbeTransportRegistryCapturesFallbackAndCancellationSockets(t *testing.T) {
	ctx, s, database, _ := probeOwnershipDatabase(t)
	fallback, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { fallback.Close() })
	fallbackClosed := make(chan error, 1)
	go func() {
		conn, err := fallback.Accept()
		if err != nil {
			fallbackClosed <- err
			return
		}
		defer conn.Close()
		fallbackClosed <- conn.Close()
	}()
	var sockets atomic.Int32
	p := probes{ctx: ctx, server: s, database: database}
	p.configForTest = func(config *pgx.ConnConfig) {
		prior := &pgconn.FallbackConfig{Host: config.Host, Port: config.Port, TLSConfig: config.TLSConfig}
		config.Fallbacks = append([]*pgconn.FallbackConfig{prior}, config.Fallbacks...)
		original := config.DialFunc
		var first atomic.Bool
		config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			if first.CompareAndSwap(false, true) {
				network, address = "tcp", fallback.Addr().String()
			}
			conn, err := original(ctx, network, address)
			if err == nil {
				sockets.Add(1)
			}
			return conn, err
		}
	}
	if err := p.ensureLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.finish(true) })
	conn, err := p.connect()
	if err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the failed first transport's close", fallbackClosed); err != nil {
		t.Fatal(err)
	}
	if err := conn.PgConn().CancelRequest(ctx); err != nil {
		t.Fatal(err)
	}
	if sockets.Load() < 3 {
		t.Fatalf("captured %d real sockets, want initial fallback, established and cancellation", sockets.Load())
	}
	if err := p.closeConnection(conn); err != nil {
		t.Fatal(err)
	}
	if err := p.finish(false); err != nil {
		t.Fatal(err)
	}
	p.transports.mu.Lock()
	remaining := len(p.transports.connections)
	p.transports.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("%d raw sockets outlived their owners", remaining)
	}
}

func TestProbeCancellationRetainsStatementBeforeRollbackAndJoinsCleanup(t *testing.T) {
	ctx, s, database, holder := probeOwnershipDatabase(t)
	if _, err := holder.Exec(ctx, "create table cancelled_probe (id bigint)"); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, "begin; lock table cancelled_probe in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	p := probes{ctx: ctx, server: s, database: database, relation: relationInfo{Name: "cancelled_probe", Kind: "r"}, run: "cancelled", reader: time.Hour}
	if err := p.ensureLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.finish(true) })
	key := applyingTxKey{incarnation: incarnationKey{Run: "cancelled", Child: "child", backendIdentity: backendIdentity{PID: 7}}, transaction: "3/19"}
	p.startQueuedFor(key)
	testwait.Until(t, "the reader probe's real relation lock wait", func() (bool, bool) {
		pids := make([]int32, 0)
		for _, identity := range p.identities() {
			pids = append(pids, identity.PID)
		}
		var waiting bool
		err := holder.QueryRow(ctx, `select exists(select from pg_catalog.pg_locks where pid = any($1::pg_catalog.int4[]) and locktype = 'relation' and mode = 'AccessShareLock' and not granted)`, pids).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	if err := p.finish(true); err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("aborted cleanup = %v, want the retained cancellation", err)
	}
	results := p.qualifiedResults(nil)
	if len(results) != 2 {
		t.Fatalf("cancelled queued streams = %+v", results)
	}
	if !slices.ContainsFunc(results, func(result probeResult) bool {
		return !result.Started.IsZero() && !result.Ended.Before(result.Started) && result.Took == result.Ended.Sub(result.Started) && result.StatementError != "" && result.RollbackError != "" && result.Err != "" && result.ProbeIdentity.PID != 0
	}) {
		t.Fatalf("statement cancellation or rollback evidence was discarded: %+v", results)
	}
}

func TestProbeFinalizationRejectsActivationAndFreezesMeasurements(t *testing.T) {
	ctx := judgingContext(t)
	p := probes{}
	if err := p.ensureLifecycle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.finish(false); err != nil {
		t.Fatal(err)
	}
	if err := p.startQueuedFor(applyingTxKey{transaction: "3/19"}); err == nil {
		t.Fatal("finalization silently skipped a requested queued activation")
	}
	if err := p.startLoopsFor(applyingTxKey{transaction: "3/19"}, make(chan struct{})); err == nil {
		t.Fatal("finalization silently skipped a requested granted activation")
	}
	if got := p.qualifiedResults(nil); len(got) != 0 {
		t.Fatalf("late activation mutated frozen measurements: %+v", got)
	}
}

type probeCloseFailureConn struct {
	net.Conn
	failure error
}

func (c *probeCloseFailureConn) Close() error { return errors.Join(c.Conn.Close(), c.failure) }

func TestProbeOwnerKeepsStatementAndSQLStateAfterRollbackAndCloseFailures(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		t.Run(fmt.Sprintf("blocked_%t", blocked), func(t *testing.T) {
			ctx, s, database, holder := probeOwnershipDatabase(t)
			if _, err := holder.Exec(ctx, "create table cleanup_probe (id bigint)"); err != nil {
				t.Fatal(err)
			}
			if blocked {
				if _, err := holder.Exec(ctx, "begin; lock table cleanup_probe in access exclusive mode"); err != nil {
					t.Fatal(err)
				}
			}
			closeFailure := errors.New("the actual probe socket reported a close failure")
			p := probes{ctx: ctx, server: s, database: database, relation: relationInfo{Name: "cleanup_probe", Kind: "r"}, run: "cleanup", reader: 50 * time.Millisecond}
			p.configForTest = func(config *pgx.ConnConfig) {
				original := config.DialFunc
				config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := original(ctx, network, address)
					if err != nil {
						return conn, err
					}
					return &probeCloseFailureConn{Conn: conn, failure: closeFailure}, nil
				}
				config.Tracer = &probeCloseAfterStatement{}
			}
			if err := p.ensureLifecycle(ctx); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = p.finish(true) })
			if err := p.startQueuedFor(applyingTxKey{transaction: "3/19"}); err != nil {
				t.Fatal(err)
			}
			if err := p.finish(false); !errors.Is(err, closeFailure) {
				t.Fatalf("owner cleanup lost the raw close error: %v", err)
			}
			got := p.qualifiedResults(nil)
			if len(got) != 2 {
				t.Fatalf("cleanup lost measurements: %+v", got)
			}
			for _, result := range got {
				if result.Started.IsZero() || result.Ended.Before(result.Started) || result.Took != result.Ended.Sub(result.Started) || result.TimedOut != blocked || result.RollbackError == "" || result.CloseError == "" || !strings.Contains(result.Err, closeFailure.Error()) {
					t.Fatalf("statement or cleanup outcome changed: %+v", result)
				}
				if blocked && (result.SQLState != "55P03" || result.StatementError == "" || !strings.Contains(result.Err, result.StatementError)) {
					t.Fatalf("rollback or close erased SQLSTATE 55P03: %+v", result)
				}
				if !blocked && (result.SQLState != "" || result.StatementError != "") {
					t.Fatalf("cleanup invented a statement failure: %+v", result)
				}
			}
		})
	}
}

type probeCloseAfterStatement struct{ statement bool }

func (t *probeCloseAfterStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.statement = strings.HasPrefix(data.SQL, "select from ") || strings.HasPrefix(data.SQL, "lock table ")
	return ctx
}

func (t *probeCloseAfterStatement) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	if t.statement {
		_ = conn.Close(ctx)
	}
}

type probeStalledCancelConn struct {
	net.Conn
	started  chan<- time.Time
	deadline time.Time
	closed   chan struct{}
	once     sync.Once
}

func (c *probeStalledCancelConn) Read([]byte) (int, error) {
	c.started <- c.deadline
	<-c.closed
	return 0, net.ErrClosed
}

func (c *probeStalledCancelConn) Close() error {
	var err error
	c.once.Do(func() { err = c.Conn.Close(); close(c.closed) })
	return err
}

func TestProbeDeadlineJoinsStalledCancellationSockets(t *testing.T) {
	ctx, s, database, holder := probeOwnershipDatabase(t)
	if _, err := holder.Exec(ctx, "create table cancel_socket_probe (id bigint)"); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, "begin; lock table cancel_socket_probe in access exclusive mode"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	runCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	cancellationRead := make(chan time.Time, 8)
	p := probes{ctx: runCtx, server: s, database: database, relation: relationInfo{Name: "cancel_socket_probe", Kind: "r"}, run: "cancel-socket", reader: time.Hour}
	p.configForTest = func(config *pgx.ConnConfig) {
		original := config.DialFunc
		var calls atomic.Int32
		config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := original(ctx, network, address)
			if err != nil || calls.Add(1) == 1 {
				return conn, err
			}
			capped, _ := ctx.Deadline()
			return &probeStalledCancelConn{Conn: conn, started: cancellationRead, deadline: capped, closed: make(chan struct{})}, nil
		}
	}
	if err := p.ensureLifecycle(runCtx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.finish(true) })
	if err := p.startQueuedFor(applyingTxKey{transaction: "3/19"}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the real reader before its cancellation socket stalls", func() (bool, bool) {
		pids := make([]int32, 0)
		for _, identity := range p.identities() {
			pids = append(pids, identity.PID)
		}
		var waiting bool
		err := holder.QueryRow(ctx, `select exists(select from pg_catalog.pg_locks where pid = any($1::pg_catalog.int4[]) and locktype = 'relation' and mode = 'AccessShareLock' and not granted)`, pids).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	finished := make(chan error, 1)
	go func() { finished <- p.finish(true) }()
	if got := testwait.Receive(t, "the actual stalled cancellation socket", cancellationRead); !got.Equal(deadline) {
		t.Fatalf("cancellation socket deadline %s, want original D %s", got, deadline)
	}
	if err := testwait.Receive(t, "all cancellation sockets and cleanup owners joined at D", finished); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline interruption was not retained: %v", err)
	}
	if time.Now().Before(deadline) {
		t.Fatal("cleanup returned with the cancellation transport still stalled before D")
	}
	p.transports.mu.Lock()
	remaining := len(p.transports.connections)
	p.transports.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("%d transports survived cleanup", remaining)
	}
	if got := p.qualifiedResults(nil); !slices.ContainsFunc(got, func(result probeResult) bool {
		return !result.Started.IsZero() && result.StatementError != "" && result.RollbackError != "" && result.Err != ""
	}) {
		t.Fatalf("stalled cancellation discarded its original statement: %+v", got)
	}
}
