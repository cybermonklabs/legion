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

	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// ForConcurrentWorker returns a context for one of a caller's goroutines that run side by side
// for as long as the caller lives: ctx's deadline, cancellation and values, with a hold mark of
// its own, always a fresh one, and no commit scope. A worker that takes a connection — a
// transaction, a cursor — marks only itself, so its siblings are still free to take theirs, and
// the pool still refuses each worker a second connection of its own. A goroutine that runs beside
// others and reaches this pool takes one. The guard cannot see a caller whose context has no mark.
//
// It differs from poolguard.WithTransactionTracking by never reusing ctx's mark: that form hands
// back the mark ctx already carries, which siblings sharing it would set and
// clear under each other. A worker's mark is its own whatever the parent carries, so the caller
// must start these goroutines outside any transaction or connection of this pool's — a
// process-lifetime context, as the daemon's loops run off — since a fresh mark cannot see a
// connection the parent holds. For the same reason it holds no commit scope: a goroutine started
// inside a TransactRaw body would otherwise join that body's transaction, run statements on its
// connection beside the body, and append to its hook list from a second goroutine.
func ForConcurrentWorker(ctx context.Context) context.Context {
	return context.WithValue(poolguard.ForConcurrentWorker(ctx), commitHooksKey{}, (*commitScope)(nil))
}

type refusalSites struct {
	sync.Mutex
	seen map[[refusalDepth]uintptr]struct{}
}

const refusalDepth = 32

func (p *Pool) logRefusal() {
	var stack [refusalDepth]uintptr
	runtime.Callers(2, stack[:])
	p.refused.Lock()
	_, seen := p.refused.seen[stack]
	if !seen {
		p.refused.seen[stack] = struct{}{}
	}
	p.refused.Unlock()
	if seen {
		return
	}
	p.logger().Error("legion: second pooled connection requested while one is held",
		"error", poolguard.ErrNestedAcquire, "stack", string(debug.Stack()))
}

// Pool is the daemon's connection pool. Every way it hands out a connection refuses one asked for
// while the caller already holds one; see poolguard.ErrNestedAcquire. The pgx pool is private so no caller
// can reach past the refusal: Store.Pool hands out this type and nothing else.
type Pool struct {
	pool     *pgxpool.Pool
	maxConns int
	log      *slog.Logger
	refused  refusalSites
	counts   classCounters
}

// Wrap applies the daemon's connection guard and argument rule to an open pgx pool.
func Wrap(pool *pgxpool.Pool, opts ...Option) *Pool {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	return wrap(pool, o)
}

func wrap(pool *pgxpool.Pool, o options) *Pool {
	return &Pool{pool: pool, maxConns: int(pool.Config().MaxConns), log: o.log,
		refused: refusalSites{seen: map[[refusalDepth]uintptr]struct{}{}}}
}

func (p *Pool) logger() *slog.Logger {
	if p.log != nil {
		return p.log
	}
	return slog.Default()
}

// Logger is the pool's log, where its refusals and Transact's lines about a commit are written:
// the logger its Wrap or Open was given (WithLog), else the process's default logger. The store
// writes its own lines about the pool's work there too.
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

// QueryText holds a connection until the returned rows close.
func (p *Pool) QueryText(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	conn, unmark, err := p.Acquire(ctx)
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

// QueryRowText holds a connection until the returned row is scanned.
// A refusal is returned from Scan.
func (p *Pool) QueryRowText(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := p.guard(ctx); err != nil {
		return errRow{err: err}
	}
	conn, unmark, err := p.Acquire(poolguard.ForConcurrentWorker(ctx))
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

// ExecText runs a statement and returns its connection before returning.
func (p *Pool) ExecText(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := p.guard(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	conn, unmark, err := p.Acquire(poolguard.ForConcurrentWorker(ctx))
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	defer func() { conn.Release(); unmark() }()
	return conn.Exec(ctx, sql, storableArgs(args)...)
}

// Acquire hands out a connection and a release for its guard mark and its class's count. It is
// the pool's one hand-out: it counts the connection in use in the class ctx names (ClassOf) from
// the hand-out until the release, and records each wait through hand-out or failure in that class's
// histogram. A request refused by the nested-acquire guard records no wait. The caller returns or
// closes the connection before invoking release, which is never nil on success and safe to call
// more than once.
func (p *Pool) Acquire(ctx context.Context) (*pgxpool.Conn, func(), error) {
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

// BeginRaw opens a transaction with options and marks the caller as holding a connection. The
// store's BeginTx door calls it. The boundary guard counts its two steps on pgx's pool: it takes a
// connection from the queue and begins on it, the two steps of pgxpool's own BeginTx (pgx v5.13.0
// pgxpool/pool.go:867-873), which runs both on one context. Here each step has a bound of its own
// under BoundAfterAcquire: the first wait in the queue ends at the acquire bound (ErrAcquireBound),
// and the BEGIN runs under the write bound counted from the first hand-out, which the transaction
// keeps (storeTx.handedOut) for TransactRaw to run it under. A retry's wait (below) answers the
// BEGIN that failed before it rather than ErrAcquireBound. With no bound both steps run on ctx, as
// pgxpool's do.
//
// A BEGIN that failed began nothing, so it is tried on another connection when the connection it
// failed on is closed, while the write bound lasts, at most the pool's size and one more times.
// pgx closes the connection on every BEGIN error but a non-fatal PgError (pgx v5.13.0
// tx.go:128-135), so a connection the server closed while it sat in the pool (a restart,
// pg_terminate_backend, idle_session_timeout: a FATAL, an end of stream or a reset on the BEGIN's
// read) is replaced, as pgxpool's ping replaces it before it hands it out, and a BEGIN the server
// refused on an open connection is answered as it is. A bounded acquire is not pinged
// (PoolConfig's ShouldPing), so for a bounded transaction this retry is that replacement, and the
// BEGIN, under the write bound, is the check. A retry waits in the queue until the earlier of the
// acquire bound and the write deadline, so it extends neither; a retry that gets no connection,
// its wait ended or its dial refused, names the BEGIN that failed before it.
//
// The transaction it gives is always the store's own (storeTx), so every statement of it passes
// the argument rule. Its release gives the connection back and then clears the caller's hold mark,
// which does nothing for a context the pool cannot see, as acquire's does.
func (p *Pool) BeginRaw(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if err := p.guard(ctx); err != nil {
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
		tx, err := conn.BeginTx(writing, options)
		if err == nil {
			return &storeTx{Tx: tx, conn: conn, handout: handed, handedOut: handedOut, readOnly: options.AccessMode == pgx.ReadOnly}, nil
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
	conn      *pgxpool.Conn
	handout   *handout
	handedOut time.Time
	readOnly  bool
}

func (t *storeTx) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &storeTx{Tx: savepoint, handout: t.handout, readOnly: t.readOnly}, nil
}

// CountsInFacts is whether the connection the transaction was handed counts in the facts class,
// which every transaction that takes the project barrier must (treelock.Take refuses the rest). A
// savepoint keeps its transaction's class.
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
	for _, query := range b.QueuedQueries {
		query.Arguments = storableArgs(query.Arguments)
	}
	return t.Tx.SendBatch(ctx, b)
}

type errRow struct {
	err error
}

func (r errRow) Scan(...any) error { return r.err }

// Ping opens a connection and asks the server to answer on it, which is how Open proves the
// database is reachable before a Store is handed to the daemon.
func (p *Pool) Ping(ctx context.Context) error {
	conn, unmark, err := p.Acquire(ctx)
	if err != nil {
		return err
	}
	defer func() { conn.Release(); unmark() }()
	return conn.Ping(ctx)
}

// Close releases every connection the pool holds and returns once every connection in use has
// come back.
func (p *Pool) Close() { p.pool.Close() }

// Reset closes every connection the pool holds idle and takes back every connection in use as it
// is given back, so the work after it runs on connections opened since: the daemon's stop resets
// the pool before it stamps the boot's end (daemon_shutdown.go).
func (p *Pool) Reset() { p.pool.Reset() }

// Config returns a copy of the pool's configuration, which is how a caller reads the DSN the pool
// was opened on.
func (p *Pool) Config() *pgxpool.Config { return p.pool.Config() }

// Stat returns the underlying pool's connection statistics.
func (p *Pool) Stat() *pgxpool.Stat { return p.pool.Stat() }

const pingAfterIdle = time.Second

// PoolConfig is dsn as pgxpool parses it, with the store's codec rule on every connection the pool
// opens (registerStorableCodecs, its AfterConnect). Open builds the daemon's pool with it, and a
// test that builds a pool of its own does too (testpg.ClonePool), so what the test writes passes
// the rule the daemon's writes pass.
//
// It gives a bounded transaction's connection the bounds BoundAfterAcquire states. A dial such a
// transaction waits for runs under the transaction's write bound: BeforeConnect lowers the connect
// timeout pgxpool gives every dial (two minutes where dsn names none) to it, reading the bound
// from the dial's context, which keeps the values of the acquiring one (puddle's constructor
// context). And it pings no connection a bounded transaction is handed: that transaction's BEGIN,
// under its write bound, is the check, and Pool.BeginRaw replaces a connection the BEGIN finds the
// server closed, as the ping would. Without these a database that stops answering in the middle of
// a dial or a ping held such a transaction for the whole of its wait in the pool's queue. Every
// other connection keeps pgxpool's own dial timeout and its ping after pingAfterIdle.
//
// It refuses a dsn whose default_query_exec_mode is exec or simple_protocol. The codec rule picks
// the text rule or the JSON rule by the type of each parameter, and pgx learns that type from the
// server only in the three other modes: cache_statement (pgx's default), cache_describe and
// describe_exec. In exec and simple_protocol pgx encodes each argument with no parameter type, so
// a jsonb argument would get the text rule and keep a \u0000 escape the server refuses. A daemon
// that cannot keep the rule does not start.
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
