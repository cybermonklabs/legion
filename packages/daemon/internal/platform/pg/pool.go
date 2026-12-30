package pg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

func ForConcurrentWorker(ctx context.Context) context.Context {
	return context.WithValue(withoutFirst(poolguard.ForConcurrentWorker(ctx)), commitHooksKey{}, (*commitScope)(nil))
}

type refusalSites struct {
	sync.Mutex
	seen map[[refusalDepth]uintptr]struct{}
}

const refusalDepth = 32

func (sites *refusalSites) unseen() bool {
	var stack [refusalDepth]uintptr
	runtime.Callers(3, stack[:])
	sites.Lock()
	defer sites.Unlock()
	if _, seen := sites.seen[stack]; seen {
		return false
	}
	sites.seen[stack] = struct{}{}
	return true
}

func (p *Pool) logRefusal() {
	if !p.refused.unseen() {
		return
	}
	p.logger().Error("legion: second pooled connection requested while one is held",
		"error", poolguard.ErrNestedAcquire, "stack", string(debug.Stack()))
}

type Pool struct {
	pool         *pgxpool.Pool
	maxConns     int
	log          *slog.Logger
	refused      refusalSites
	counts       classCounters
	clock        clock.Clock
	gate         Gate
	epoch        atomic.Int64
	deposed      atomic.Pointer[DeposedError]
	wroteNothing refusalSites
	beforeCommit atomic.Pointer[beforeCommitHook]
}

type beforeCommitHook struct {
	run func(context.Context, pgx.Tx) error
}

// SetBeforeCommit installs the pool's transaction-final write.
func (p *Pool) SetBeforeCommit(fn func(context.Context, pgx.Tx) error) {
	if fn == nil {
		p.beforeCommit.Store(nil)
		return
	}
	p.beforeCommit.Store(&beforeCommitHook{run: fn})
}

func Wrap(pool *pgxpool.Pool, opts ...Option) *Pool {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	return wrap(pool, o)
}

func wrap(pool *pgxpool.Pool, o options) *Pool {
	return &Pool{pool: pool, maxConns: int(pool.Config().MaxConns), log: o.log, gate: o.gate,
		refused:      refusalSites{seen: map[[refusalDepth]uintptr]struct{}{}},
		wroteNothing: refusalSites{seen: map[[refusalDepth]uintptr]struct{}{}}}
}

func (p *Pool) logger() *slog.Logger {
	if p.log != nil {
		return p.log
	}
	return slog.Default()
}

func (p *Pool) Logger() *slog.Logger { return p.logger() }

func storableArgs(args []any) []any {
	var storable []any
	for i, arg := range args {
		var replaced any
		changed := false
		switch arg := arg.(type) {
		case string:
			if changed = storetext.Changes(arg); changed {
				replaced = new(arg)
			}
		case pgx.NamedArgs:
			replaced, changed = storableNamed(arg)
		case pgx.StrictNamedArgs:
			replaced, changed = storableNamed(arg)
		}
		if !changed {
			continue
		}
		if storable == nil {
			storable = slices.Clone(args)
		}
		storable[i] = replaced
	}
	if storable == nil {
		return args
	}
	return storable
}

func storableBatch(b *pgx.Batch) {
	for _, query := range b.QueuedQueries {
		query.Arguments = storableArgs(query.Arguments)
	}
}

func storableNamed[M ~map[string]any](named M) (M, bool) {
	var storable M
	for name, value := range named {
		s, ok := value.(string)
		if !ok || !storetext.Changes(s) {
			continue
		}
		if storable == nil {
			storable = maps.Clone(named)
		}
		storable[name] = new(s)
	}
	return storable, storable != nil
}

func (p *Pool) guard(ctx context.Context) error {
	if err := poolguard.Check(ctx); err != nil {
		p.logRefusal()
		return err
	}
	return nil
}

var ErrWriteOutsideTransaction = errors.New("platform/pg: a gated pool sends a write only inside a transaction")

func (p *Pool) rawText(ctx context.Context) (*pgxpool.Conn, func(), error) {
	if p.gate.Project != "" {
		return nil, nil, ErrWriteOutsideTransaction
	}
	return p.AcquireUngated(ctx)
}

func (p *Pool) QueryText(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	conn, unmark, err := p.rawText(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, sql, storableArgs(args)...)
	if err != nil {
		conn.Release()
		unmark()
		return nil, err
	}
	return &trackedRows{Rows: rows, conn: conn, unmark: unmark}, nil
}

type trackedRows struct {
	pgx.Rows
	conn   *pgxpool.Conn
	unmark func()
	once   sync.Once
}

func (r *trackedRows) release() {
	r.once.Do(func() { r.conn.Release(); r.unmark() })
}

func (r *trackedRows) Close() {
	defer r.release()
	r.Rows.Close()
}

func (r *trackedRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.release()
	return false
}

func (r *trackedRows) Scan(dest ...any) error {
	err := r.Rows.Scan(dest...)
	if err != nil {
		r.release()
	}
	return err
}

func (r *trackedRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.release()
	}
	return values, err
}

func (p *Pool) QueryRowText(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := p.guard(ctx); err != nil {
		return errRow{err: err}
	}
	conn, unmark, err := p.rawText(poolguard.ForConcurrentWorker(ctx))
	if err != nil {
		return errRow{err: err}
	}
	return &singleRow{row: conn.QueryRow(ctx, sql, storableArgs(args)...), conn: conn, unmark: unmark}
}

type singleRow struct {
	row    pgx.Row
	conn   *pgxpool.Conn
	unmark func()
}

func (r *singleRow) Scan(dest ...any) error {
	defer r.unmark()
	defer r.conn.Release()
	return r.row.Scan(dest...)
}

// ReadRow sends one read with no transaction around it, on a gated pool too: it takes a Read
// statement alone, so no write goes past the leader's gate.
func ReadRow(ctx context.Context, pool BeginPool, s Statement) Row {
	p := layerOf(pool)
	if err := s.refusal(); err != nil {
		return errRow{err: err}
	}
	if p == nil || s.kind != KindRead {
		return errRow{err: fmt.Errorf("platform/pg: ReadRow takes a %s and a pool of this layer, not a %s", KindRead, s.kind)}
	}
	conn, unmark, err := p.AcquireUngated(poolguard.ForConcurrentWorker(ctx))
	if err != nil {
		return errRow{err: err}
	}
	return &singleRow{row: conn.QueryRow(ctx, s.sql, storableArgs(s.args)...), conn: conn, unmark: unmark}
}

func (p *Pool) ExecText(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := p.guard(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	conn, unmark, err := p.rawText(poolguard.ForConcurrentWorker(ctx))
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer func() { conn.Release(); unmark() }()
	return conn.Exec(ctx, sql, storableArgs(args)...)
}

func (p *Pool) AcquireUngated(ctx context.Context) (*pgxpool.Conn, func(), error) {
	conn, handed, err := p.acquire(ctx)
	if err != nil {
		return nil, nil, err
	}
	return conn, handed.release, nil
}

func (p *Pool) acquire(ctx context.Context) (*pgxpool.Conn, *handout, error) {
	if err := p.guard(ctx); err != nil {
		return nil, nil, err
	}
	counter, class := p.counts.of(ClassOf(ctx))
	asked := time.Now()
	conn, err := p.pool.Acquire(ctx)
	counter.observe(time.Since(asked))
	if err != nil {
		return nil, nil, err
	}
	counter.inUse.Add(1)
	return conn, &handout{counter: counter, class: class, unmark: poolguard.Hold(ctx)}, nil
}

type handout struct {
	counter  *classCounter
	class    Class
	unmark   func()
	released atomic.Bool
}

func (h *handout) release() {
	if h.released.CompareAndSwap(false, true) {
		h.counter.inUse.Add(-1)
		h.unmark()
	}
}

func (p *Pool) admitBegin(ctx context.Context, options pgx.TxOptions) ([]Statement, error) {
	if err := refuseOptionsText(options); err != nil {
		return nil, err
	}
	first := firstOf(ctx)
	if options.AccessMode == pgx.ReadOnly {
		if first != nil {
			return nil, ErrFirstUnsent
		}
		return nil, nil
	}
	if err := p.admitWrite(options); err != nil {
		return nil, err
	}
	return first, admitFirst(first)
}

func (p *Pool) BeginRaw(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
		return nil, err
	}
	first, err := p.admitBegin(ctx, options)
	if err != nil {
		return nil, err
	}
	bound := afterAcquireOf(ctx)
	acquiring, stopAcquiring := bound.acquiring(ctx)
	defer stopAcquiring()
	waiting := acquiring
	var handedOut time.Time
	var writing context.Context
	var failed error
	for range p.maxConns + 1 {
		conn, handed, err := p.acquire(waiting)
		if err != nil {
			if failed != nil {
				return nil, fmt.Errorf("store: no other connection after a BEGIN failed on a closed one: %w", errors.Join(err, failed))
			}
			return nil, bound.notBegun(ctx, acquiring, err)
		}
		if writing == nil {
			handedOut = time.Now()
			var stopWriting context.CancelFunc
			writing, stopWriting = bound.writingFrom(ctx, handedOut)
			defer stopWriting()
		}
		tx, err := p.beginOn(writing, conn, options, first)
		if err == nil {
			tx.conn, tx.handout, tx.handedOut = conn, handed, handedOut
			return tx, nil
		}
		closed := conn.Conn().IsClosed()
		conn.Release()
		handed.release()
		if !closed || writing.Err() != nil {
			return nil, err
		}
		if deadline, ok := writing.Deadline(); ok && failed == nil {
			var stopWaiting context.CancelFunc
			waiting, stopWaiting = context.WithDeadline(acquiring, deadline)
			defer stopWaiting()
		}
		failed = err
	}
	return nil, fmt.Errorf("store: every connection the pool handed out failed its BEGIN: %w", failed)
}

type storeTx struct {
	pgx.Tx
	conn         *pgxpool.Conn
	handout      *handout
	handedOut    time.Time
	readOnly     bool
	xid          string
	opened       []CommandTag
	wrote        bool
	writeTracker *bool
}

func (t *storeTx) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &storeTx{Tx: savepoint, handout: t.handout, readOnly: t.readOnly, xid: t.xid, writeTracker: t.writeTracker}, nil
}

func (t *storeTx) CountsInFacts() bool { return t.handout != nil && t.handout.class == ClassFacts }

func (t *storeTx) release() {
	if t.conn == nil {
		return
	}
	conn := t.conn
	t.conn = nil
	conn.Release()
	t.handout.release()
}

func (t *storeTx) Commit(ctx context.Context) error {
	defer t.release()
	return t.Tx.Commit(ctx)
}

func (t *storeTx) Rollback(ctx context.Context) error {
	defer t.release()
	return t.Tx.Rollback(ctx)
}

func (t *storeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.Tx.Exec(ctx, sql, storableArgs(args)...)
}

func (t *storeTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.Tx.Query(ctx, sql, storableArgs(args)...)
}

func (t *storeTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.Tx.QueryRow(ctx, sql, storableArgs(args)...)
}

func (t *storeTx) SendBatch(ctx context.Context, b *pgx.Batch) pgx.BatchResults {
	storableBatch(b)
	return t.Tx.SendBatch(ctx, b)
}

type errRow struct {
	err error
}

func (r errRow) Scan(...any) error { return r.err }

func (p *Pool) Ping(ctx context.Context) error {
	conn, unmark, err := p.AcquireUngated(ctx)
	if err != nil {
		return err
	}
	defer func() { conn.Release(); unmark() }()
	return conn.Ping(ctx)
}

func (p *Pool) Close() { p.pool.Close() }

func (p *Pool) Reset() { p.pool.Reset() }

func (p *Pool) Config() *pgxpool.Config { return p.pool.Config() }

func (p *Pool) Stat() *pgxpool.Stat { return p.pool.Stat() }

const pingAfterIdle = time.Second

func PoolConfig(dsn string) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	var mode string
	switch config.ConnConfig.DefaultQueryExecMode {
	case pgx.QueryExecModeExec:
		mode = "exec"
	case pgx.QueryExecModeSimpleProtocol:
		mode = "simple_protocol"
	default:
		config.AfterConnect = registerStorableCodecs
		config.BeforeConnect = func(ctx context.Context, connConfig *pgx.ConnConfig) error {
			if bound := afterAcquireOf(ctx); bound != nil && bound.write < connConfig.ConnectTimeout {
				connConfig.ConnectTimeout = bound.write
			}
			return nil
		}
		config.ShouldPing = func(ctx context.Context, params pgxpool.ShouldPingParams) bool {
			return afterAcquireOf(ctx) == nil && params.IdleDuration > pingAfterIdle
		}
		return config, nil
	}
	return nil, fmt.Errorf("default_query_exec_mode=%s is refused: the store's text rule needs the type "+
		"of each parameter, which pgx learns from the server only in cache_statement, cache_describe "+
		"and describe_exec", mode)
}
