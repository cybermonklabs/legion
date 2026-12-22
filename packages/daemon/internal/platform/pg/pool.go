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
	"github.com/sjawhar/legion/daemon/internal/lockobserve"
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
// connection beside the body, and append to its hook list from a second goroutine. Nor does it hold
// ctx's declared first statements or a body's tags (withoutFirst): its own transaction declares its
// own, and Opened in its body is its own.
func ForConcurrentWorker(ctx context.Context) context.Context {
	return lockobserve.WithScope(context.WithValue(withoutFirst(poolguard.ForConcurrentWorker(ctx)), commitHooksKey{}, (*commitScope)(nil)), nil)
}

// refusalSites records stacks already logged by one diagnostic. Its fixed-size key avoids
// allocating or formatting a stack again when the same path is observed.
type refusalSites struct {
	sync.Mutex
	seen map[[refusalDepth]uintptr]struct{}
}

// refusalDepth is how many frames of a diagnostic's calling stack make up its key. The frames
// nearest the diagnostic — the guarded method, pgx's wrapper, a forwarder the compiler keeps whole
// — are the same program counters on every path through them; the frames beyond them
// are the ones that tell the paths into the pool apart, so two stacks that differ only beyond this
// depth share one line.
const refusalDepth = 32

// unseen reports whether the calling stack of its caller's caller is one sites has not recorded,
// and records it. The stack, read into a fixed array, is itself the key: a function that only
// passes a call on to the pool — TransactRaw, a Store method, intake's ApplyFact or any function
// of the daemon's own — stands in the stacks of all its callers without making them one, so no
// caller's line silences another's. A stack already seen costs the read of its program counters
// and a map lookup.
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

// logRefusal logs a refusal once per distinct calling stack (refusalSites.unseen), with that
// stack, which is what names the path to repair. The stack is formatted only on a stack's first
// refusal.
func (p *Pool) logRefusal() {
	if !p.refused.unseen() {
		return
	}
	p.logger().Error("legion: second pooled connection requested while one is held",
		"error", poolguard.ErrNestedAcquire, "stack", string(debug.Stack()))
}

// Pool is the daemon's connection pool. Every way it hands out a connection refuses one asked for
// while the caller already holds one; see poolguard.ErrNestedAcquire. The pgx pool is private so no caller
// can reach past the refusal: Store.Pool hands out this type and nothing else.
type Pool struct {
	pool *pgxpool.Pool
	// maxConns is the pgx pool's size, read once when it is wrapped, which bounds BeginTx's retries.
	maxConns int
	// log receives the pool's refusals and commit warnings, or the process default when nil.
	log *slog.Logger
	// refused records stacks that logged a nested-acquire refusal on this pool.
	refused refusalSites
	// counts holds each class's connections in use and its waits for a hand-out (Acquire).
	counts       classCounters
	lockObserver LockObserver
	// gate is the pool's leader gate (WithGate); the zero Gate is none.
	gate Gate
	// epoch is the leader epoch the pool took (TakeEpoch), 0 before the take.
	epoch atomic.Int64
	// deposed is the deposal a write of the pool found, nil while none has; from it on, the pool
	// refuses each write (admitWrite).
	deposed atomic.Pointer[DeposedError]
	// wroteNothing records stacks that logged a write transaction that committed with no write.
	wroteNothing refusalSites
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
	return &Pool{pool: pool, maxConns: int(pool.Config().MaxConns), log: o.log, gate: o.gate,
		lockObserver: o.lockObserver,
		refused:      refusalSites{seen: map[[refusalDepth]uintptr]struct{}{}},
		wroteNothing: refusalSites{seen: map[[refusalDepth]uintptr]struct{}{}}}
}

// logger is the pool's log (Pool.log), the process's default logger where it has none.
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

// storableArgs is the argument rule: args, with each string argument that the store's text rule
// changes (storetext.Changes) given as a *string to the same text, in a copy of args. pgx sends a
// plain string in text format as it is, without asking the codec of its parameter's type, and a
// *string reaches that codec (the codec rule, registerStorableCodecs), which knows whether the
// parameter is text or jsonb and applies that type's rule. A pgx.NamedArgs or pgx.StrictNamedArgs
// gets the same rule on its values, in a copy of the map, since pgx binds those values as it binds
// positional ones. Every other argument stays as it is, and so does a leading pgx option such as
// pgx.QueryExecModeSimpleProtocol. A call whose strings the rule keeps gets args itself back, with
// no allocation.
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

// storableBatch applies the argument rule (storableArgs) to each query b queues, before b is sent.
func storableBatch(b *pgx.Batch) {
	for _, query := range b.QueuedQueries {
		query.Arguments = storableArgs(query.Arguments)
	}
}

// storableNamed is named with the argument rule on its string values, in a copy, and whether the
// rule changed any.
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

// guard refuses a connection to a caller that already holds one, and logs the stack that asked
// (logRefusal). Every exported method that hands out a connection runs it before it asks pgx for
// anything, so a refusal touches neither the pool nor the database.
func (p *Pool) guard(ctx context.Context) error {
	if err := poolguard.Check(ctx); err != nil {
		p.logRefusal()
		return err
	}
	return nil
}

// ErrWriteOutsideTransaction is a gated pool's refusal of a raw-text statement outside a
// transaction (QueryText, QueryRowText, ExecText): the layer cannot tell its text's class, and a
// write outside a transaction would hold no leader gate. Only tests of ungated pools send them.
var ErrWriteOutsideTransaction = errors.New("platform/pg: a gated pool sends a write only inside a transaction")

// rawText is a connection for a raw-text statement outside a transaction, refused on a gated pool.
func (p *Pool) rawText(ctx context.Context) (*pgxpool.Conn, func(), error) {
	if p.gate.Project != "" {
		return nil, nil, ErrWriteOutsideTransaction
	}
	return p.Acquire(ctx)
}

// QueryText holds a connection until the returned rows close.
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

// trackedRows returns its connection and clears its mark when the rows close.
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

// ExecText runs a statement and returns its connection before returning.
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

// acquire is the one pooled hand-out, shared by Acquire and BeginRaw.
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

// handout is one connection Acquire handed out, until its release.
type handout struct {
	counter  *classCounter
	class    Class
	unmark   func()
	released atomic.Bool
}

// release counts the connection out of its class and clears the caller's guard mark, once.
func (h *handout) release() {
	if h.released.CompareAndSwap(false, true) {
		h.counter.inUse.Add(-1)
		h.unmark()
	}
}

// admitBegin refuses a begin before anything is sent: options that carry SQL text pgx would send as
// given (refuseOptionsText), which could open a read-only transaction read-write or run a statement
// after its COMMIT, past the leader gate; declared first statements (WithFirst) on a read-only
// transaction (ErrFirstUnsent); and for a write the refusals of admitWrite and admitFirst. A read
// still chooses its level, through one of pgx's IsoLevel constants. It returns the statements a
// write's opening batch sends.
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
	return first, admitFirst(first, p.lockObserver != nil, p.gate.Project != "")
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
// A write begins with its opening batch (beginOn), whose failure on a closed connection began
// nothing either and is tried again the same way. Before it asks for a connection it refuses what
// admitBegin refuses.
//
// The transaction it gives is always the store's own (storeTx), so every statement of it passes
// the argument rule. Its release gives the connection back and then clears the caller's hold mark,
// which does nothing for a context the pool cannot see, as acquire's does.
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
		// pgxpool destroys a connection given back closed, and pools again one that a non-fatal
		// error left open.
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

// storeTx is every transaction the pool hands out, and every savepoint opened inside one. Its
// Exec, Query and QueryRow, and each query a SendBatch sends, pass their arguments through the
// argument rule (storableArgs). A savepoint its Begin opens is a storeTx too. CopyFrom needs no
// rule of its own: COPY sends every value in binary format, through the codec rule
// (registerStorableCodecs). Prepare takes no arguments. Conn gives pgx's own connection: a
// statement run on it reaches the codecs but not the argument rule, and no code of the daemon
// calls it.
//
// release returns an outer transaction's connection and clears its guard mark. A savepoint
// holds no connection of its own, and repeated calls after an end do nothing.
//
// handedOut is the moment the pool handed the transaction its first connection (BeginTx), which a
// bounded transaction's write bound counts from (BoundAfterAcquire), so a BEGIN tried again on
// another connection does not extend it; zero for a savepoint.
//
// readOnly is whether the transaction began READ ONLY, which its savepoints keep, so that a typed
// transaction over it (FromRaw) refuses a write before it sends it.
//
// xid is the id a write's opening batch read, which its savepoints keep; "" in a read-only
// transaction. opened is the command tag of each first statement it declared (WithFirst).
// Only a typed opener that counts no-write transactions sets writeTracker; its savepoints share it.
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
	locks        *lockobserve.Scope
	lockBatch    *lockBatchResults
	ended        bool
	nested       bool
	lockMark     int
}

func (t *storeTx) Begin(ctx context.Context) (pgx.Tx, error) {
	savepoint, err := t.Tx.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &storeTx{Tx: savepoint, handout: t.handout, readOnly: t.readOnly, xid: t.xid, writeTracker: t.writeTracker,
		locks: t.locks, nested: true, lockMark: t.locks.Mark()}, nil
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
	err := t.Tx.Commit(ctx)
	t.endBatch()
	if !t.nested {
		t.locks.EndFrom(0)
	}
	return err
}

func (t *storeTx) Rollback(ctx context.Context) error {
	defer t.release()
	err := t.Tx.Rollback(ctx)
	t.endBatch()
	if !t.nested {
		t.locks.EndFrom(0)
	} else if err == nil {
		t.locks.EndFrom(t.lockMark)
	}
	return err
}

// endBatch discards unused observations without consuming results on the caller's behalf.
func (t *storeTx) endBatch() {
	t.ended = true
	t.lockBatch.discard()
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

// errRow carries a refusal through the single-row surface, which has no error return of its own:
// the caller reads it where it would read a query's failure, out of Scan.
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

// pingAfterIdle is how long a connection sits idle in the pool before an acquire pings it, which
// is pgxpool's own default (pgx v5.13.0 pgxpool/pool.go:278-279). PoolConfig's ShouldPing keeps it
// for every acquire but a bounded one, whose BEGIN is the check (Pool.BeginRaw).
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
