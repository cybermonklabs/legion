// Package pgplan measures each statement a store method sends that reads a named relation, as
// PostgreSQL plans and runs it, so a test can hold the statement to the index it must read and to
// the rows its answer needs. The daemon's plan tests of claims (internal/store, internal/record,
// internal/daemon) read every statement through it.
//
// A Meter sees each statement before it is sent: as a pgx.QueryTracer on the pool a store is
// built on (TraceQueryStart), or through Tx, a pgx.Tx handed to a store method that takes one.
// For each statement that reads the relation it measures two plans, each run with the values the
// statement was sent with inside a savepoint it rolls back, so a measured write changes no row:
// the generic plan (Generic, a prepared statement under plan_cache_mode = force_generic_plan, the
// technique of envoy's internal/explaintest.AnalyzedGenericPlan, written again here because the
// daemon module cannot import envoy's internal packages) and the custom plan (Custom, the
// statement with its values written in as typed literals, prepared the same way). Automatic
// measurements set nothing that changes the plan PostgreSQL chooses. Then it forwards the statement.
//
// Each plan form is measured from a cached plan: a plan-only EXPLAIN EXECUTE plans it and fills
// the cache, the first sample of the counters is read, and EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)
// EXECUTE runs it from that plan. So the counts hold the execution alone and no planning:
// PostgreSQL's planner probes an index's end for a value past its histogram
// (get_actual_variable_range), which moves the same counters. RowsRead is the rows of the relation
// its scans read (the change of pg_stat_get_xact_tuples_returned of the table, its sequential
// reads, plus that of each of its indexes, the entries each returned) and HeapRowsFetched the heap
// rows its index and bitmap scans fetched (pg_stat_get_xact_tuples_fetched of the table plus that
// of each index): exact counts, where a plan reports a node's rows as an average over its loops.
// A run whose index searches of the relation's indexes differ from the searches its plan reports
// (plus one probe of each arbiter index for each row an `insert ... on conflict` into the relation
// handles) was planned again with a read of the relation, and fails, naming the statement.
//
// Where the measured execution launched parallel workers, each worker counts its own reads and
// writes them to the shared statistics when it exits, so the Meter adds the change of the
// cumulative counters too, read with stats_fetch_consistency = none. Those count every backend's
// reads, so before it runs the execution it reads pg_stat_activity: where no other backend is
// connected to the database it takes `lock table <relation> in access exclusive mode` in the
// savepoint and reads pg_stat_activity again, so no backend that connects later reads the
// relation before the last sample. Where another backend is connected it takes no lock and counts
// from its own transaction's counters, which are exact for a plan that launches no worker; an
// execution there that launched workers fails, naming the statement and those backends. An
// autovacuum worker is not one of them: it can connect even when table options disable
// autovacuum, but VACUUM and ANALYZE move none of the counters the Meter reads
// (TestVacuumAndAnalyzeMoveNoCounterTheMeterReads). The lock also keeps maintenance off the
// relation during the samples (otherBackends). Only the measured statement plans under the
// transaction's planner settings: every statement measureOn sends, its counters and its
// read of the relation's indexes among them, runs with max_parallel_workers_per_gather = 0, so a
// test's parallel settings take workers from the server's pool for the measured statement alone.
//
// A statement that writes the relation is measured on a database of its own (WritesOn), a copy of
// the seeded template, in a transaction that first replays the statements the store's transaction
// sent so far, and that it rolls back; the store's transaction gets the write unmeasured. So the
// store's transaction holds no dead index entry but the old version each forwarded write that
// was not HOT left, which the Meter records by the claim's token (NonHOTWrites) for a later
// scan's allowance.
package pgplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Form is one of the two plans the Meter measures of a statement.
type Form int

const (
	// Generic is the plan a prepared statement settles on, which knows no value: the plan an index
	// whose use depends on the value is lost in (envoy's explaintest.AnalyzedGenericPlan).
	Generic Form = iota
	// Custom is the plan PostgreSQL makes for the statement's own values (envoy's
	// explaintest.AnalyzedPlan).
	Custom
)

func (f Form) String() string {
	if f == Generic {
		return "generic"
	}
	return "custom"
}

// Measurement is one measured execution of a statement in one plan form.
type Measurement struct {
	Form Form
	// Plan is the plan's one "Plan" node, analyzed with BUFFERS.
	Plan json.RawMessage
	// RowsRead and HeapRowsFetched are the counters' exact counts of the relation (the package
	// comment).
	RowsRead, HeapRowsFetched int64
	// LeaderRowsRead is RowsRead as this backend's own transaction counters give it, without its
	// workers' reads, which a parallel execution's RowsRead adds.
	LeaderRowsRead int64
	// Workers is the workers the execution launched; Isolated whether it ran under the lock with
	// no backend connected that can move the counters (otherBackends).
	Workers  int64
	Isolated bool
	// ExecutionTime is the plan's Execution Time, in milliseconds.
	ExecutionTime float64
}

// Statement is one statement a store method sent that reads the relation, with the arguments it
// was sent with and its two measurements (none where it writes the relation and the Meter has no
// WritesOn, which fails the test).
type Statement struct {
	SQL      string
	Args     []any
	Writes   bool
	Measured []Measurement
	replay   []sentStatement
}

// Option sets one of a Meter's choices.
type Option func(*Meter)

// WritesOn names where a statement that writes the relation is measured: open answers a pool on a
// new copy of the seeded template each time it is called, built with the store's own pool
// configuration, so the replayed statements pass the rule the store's do.
func WritesOn(open func(testing.TB) *pgxpool.Pool) Option {
	return func(m *Meter) { m.writesOn = open }
}

// Meter measures each statement that reads its relation. It is a pgx.QueryTracer: set it on a
// pool's ConnConfig.Tracer before the pool connects, and build the store on that pool.
type Meter struct {
	t        testing.TB
	relation string
	writesOn func(testing.TB) *pgxpool.Pool
	// readsPattern and writesPattern match a statement that reads the relation and one that
	// writes it (reads, writes), compiled once in New.
	readsPattern, writesPattern *regexp.Regexp

	mu         sync.Mutex
	measuring  bool
	seq        int
	statements []*Statement
	// forwarded is each statement the store's open transaction sent so far, which a write's
	// measurement replays; begin starts it again.
	forwarded []sentStatement
	nonHOT    map[string]int
	// betweenSamples runs between the first sample and the measured execution: pgplan's own tests
	// connect another backend there.
	betweenSamples func(context.Context)
	// afterCacheFilled runs after the plan-only EXPLAIN that fills the plan cache and before the
	// first sample: pgplan's own tests make the cached plan invalid there.
	afterCacheFilled func(context.Context, queryer)
}

type sentStatement struct {
	sql  string
	args []any
}

// New is a Meter of relation for t.
func New(t testing.TB, relation string, options ...Option) *Meter {
	name := regexp.QuoteMeta(relation)
	m := &Meter{
		t: t, relation: relation, nonHOT: map[string]int{},
		readsPattern:  regexp.MustCompile(`(?is)(?:\bfrom|\bjoin|\busing|\bupdate|\binto|,)\s+` + name + `\b`),
		writesPattern: regexp.MustCompile(`(?is)(?:\binsert\s+into|\bdelete\s+from|\bupdate)\s+` + name + `\b`),
	}
	for _, option := range options {
		option(m)
	}
	return m
}

// Statements is each statement the Meter measured since it was made or last Reset, in the order
// it was sent.
func (m *Meter) Statements() []*Statement {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.statements)
}

// MeasureWith measures a recorded statement's SQL and Args again in one plan form, on a pool
// traced by m. It applies settings locally inside the measurement's own transaction; rolling
// that transaction back ends every setting. It records neither its own statements nor the result
// in Statements or statement.Measured.
func (m *Meter) MeasureWith(ctx context.Context, pool *pgxpool.Pool, statement *Statement, form Form, settings map[string]string) (Measurement, error) {
	if err := m.startMeasurement(); err != nil {
		return Measurement{}, err
	}
	defer m.endMeasurement()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return Measurement{}, fmt.Errorf("acquire a connection for measurement: %w", err)
	}
	defer conn.Release()
	return m.measureOn(ctx, conn, false, statement.SQL, statement.Args, form, settings)
}

// MeasureWithConn measures on a connection the caller already holds.
func (m *Meter) MeasureWithConn(ctx context.Context, conn *pgxpool.Conn, statement *Statement, form Form, settings map[string]string) (Measurement, error) {
	if err := m.startMeasurement(); err != nil {
		return Measurement{}, err
	}
	defer m.endMeasurement()
	return m.measureOn(ctx, conn, false, statement.SQL, statement.Args, form, settings)
}

func (m *Meter) startMeasurement() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.measuring {
		return errors.New("pgplan: a measurement is already running")
	}
	m.measuring = true
	return nil
}

func (m *Meter) endMeasurement() {
	m.mu.Lock()
	m.measuring = false
	m.mu.Unlock()
}

// WritePair holds two measurements of one write on the same PostgreSQL backend.
type WritePair struct {
	First, Second Measurement
	BackendPID    uint32
}

// MeasureWriteTwice repeats the same write measurement on one fresh copy and backend. It replays
// the statements that preceded the original write, and each measurement rolls its own write back.
func (m *Meter) MeasureWriteTwice(ctx context.Context, statement *Statement, form Form) (WritePair, error) {
	var result WritePair
	m.mu.Lock()
	if m.measuring {
		m.mu.Unlock()
		return result, errors.New("pgplan: a measurement is already running")
	}
	if !statement.Writes || m.writesOn == nil {
		m.mu.Unlock()
		return result, errors.New("pgplan: a write and its copy factory are required")
	}
	m.measuring = true
	replay := slices.Clone(statement.replay)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.measuring = false
		m.mu.Unlock()
	}()
	pool := m.writesOn(m.t)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return result, fmt.Errorf("acquire a connection for the write pair: %w", err)
	}
	defer conn.Release()
	result.BackendPID = conn.Conn().PgConn().PID()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return result, fmt.Errorf("begin the write pair: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, sent := range replay {
		if _, err := tx.Exec(ctx, sent.sql, sent.args...); err != nil {
			return result, fmt.Errorf("replay %q before the write pair: %w", sent.sql, err)
		}
	}
	result.First, err = m.measureOn(ctx, tx, true, statement.SQL, statement.Args, form, nil)
	if err != nil {
		return result, fmt.Errorf("measure the first write: %w", err)
	}
	if conn.Conn().PgConn().PID() != result.BackendPID {
		return result, errors.New("pgplan: the write pair changed PostgreSQL backends")
	}
	result.Second, err = m.measureOn(ctx, tx, true, statement.SQL, statement.Args, form, nil)
	if err != nil {
		return result, fmt.Errorf("measure the second write: %w", err)
	}
	return result, nil
}

// Reset forgets the statements measured so far and the writes recorded, so the next store call
// is measured alone.
func (m *Meter) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.statements, m.forwarded, m.nonHOT = nil, nil, map[string]int{}
}

// NonHOTWrites is how many writes of token's claim forwarded since the last Reset were not HOT,
// each of which left an old version a later scan of a key that holds the claim may read.
func (m *Meter) NonHOTWrites(token string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nonHOT[token]
}

// reads matches a statement in which the relation is read or written: in a from, join, using or
// update clause, a comma list of one, or the target of insert into. A longer name that begins with
// the relation's (claim_sessions, claims_x) does not match.
func (m *Meter) reads(sql string) bool {
	return m.readsPattern.MatchString(sql)
}

func (m *Meter) writes(sql string) bool {
	return m.writesPattern.MatchString(sql)
}

// startsTransaction and endsTransaction match the statements that begin or end the store's
// transaction, which bound what a write's measurement replays.
var (
	startsTransaction = regexp.MustCompile(`(?i)^\s*(begin|start\s+transaction)\b`)
	endsTransaction   = regexp.MustCompile(`(?i)^\s*(commit|rollback|end|abort)\b`)
	savepointCommand  = regexp.MustCompile(`(?i)^\s*(savepoint|release|rollback\s+to)\b`)
)

type traceKey struct{}

// pendingWrite is a forwarded write of the relation whose HOT count the Meter reads at its end.
type pendingWrite struct {
	token          string
	updated, hot   int64
	sampledOK      bool
	sql            string
	args           []any
	recordForwards bool
}

// TraceQueryStart measures a statement that reads the relation before the connection sends it.
func (m *Meter) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	m.mu.Lock()
	if m.measuring {
		m.mu.Unlock()
		return ctx
	}
	m.measuring = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.measuring = false
		m.mu.Unlock()
	}()
	pending := m.before(ctx, conn, conn.PgConn().TxStatus(), data.SQL, data.Args)
	return context.WithValue(ctx, traceKey{}, pending)
}

// TraceQueryEnd records a forwarded write's HOT count and the statement among those a later
// write's measurement replays.
func (m *Meter) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	pending, _ := ctx.Value(traceKey{}).(*pendingWrite)
	if pending == nil {
		return
	}
	m.mu.Lock()
	if m.measuring {
		m.mu.Unlock()
		return
	}
	m.measuring = true
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.measuring = false
		m.mu.Unlock()
	}()
	m.after(ctx, conn, pending, data.Err)
}

// before measures sql where it reads the relation and answers what after needs.
func (m *Meter) before(ctx context.Context, q queryer, status byte, sql string, args []any) *pendingWrite {
	pending := &pendingWrite{sql: sql, args: args, recordForwards: true}
	switch {
	case startsTransaction.MatchString(sql), endsTransaction.MatchString(sql) && !savepointCommand.MatchString(sql):
		m.mu.Lock()
		m.forwarded = nil
		m.mu.Unlock()
		pending.recordForwards = false
		return pending
	case savepointCommand.MatchString(sql):
		pending.recordForwards = false
		return pending
	}
	if !m.reads(sql) || status == 'E' {
		return pending
	}
	statement := &Statement{SQL: sql, Args: slices.Clone(args), Writes: m.writes(sql)}
	m.mu.Lock()
	m.statements = append(m.statements, statement)
	m.mu.Unlock()
	if statement.Writes {
		m.measureWrite(ctx, statement)
		if updated, hot, err := updateCounts(ctx, q, m.relation); err == nil {
			pending.updated, pending.hot, pending.sampledOK = updated, hot, true
		}
		if len(args) > 0 {
			if token, ok := args[0].(string); ok {
				pending.token = token
			}
		}
		return pending
	}
	for _, form := range []Form{Generic, Custom} {
		measured, err := m.measureOn(ctx, q, status == 'T', sql, args, form, nil)
		if err != nil {
			// The arguments are left out by value: a store call's arguments can carry what a
			// request's headers gave it, such as a session's secret.
			m.t.Errorf("pgplan: measure the %s plan of\n%s\nwith %d arguments: %v", form, sql, len(args), err)
			continue
		}
		statement.Measured = append(statement.Measured, measured)
	}
	return pending
}

// after records a forwarded statement for a later write's replay and, for a write of the
// relation, whether it was HOT.
func (m *Meter) after(ctx context.Context, q queryer, pending *pendingWrite, sent error) {
	if sent != nil {
		return
	}
	if pending.sampledOK {
		if updated, hot, err := updateCounts(ctx, q, m.relation); err == nil {
			if notHOT := (updated - pending.updated) - (hot - pending.hot); notHOT > 0 && pending.token != "" {
				m.mu.Lock()
				m.nonHOT[pending.token] += int(notHOT)
				m.mu.Unlock()
			}
		}
	}
	if pending.recordForwards {
		m.mu.Lock()
		m.forwarded = append(m.forwarded, sentStatement{sql: pending.sql, args: slices.Clone(pending.args)})
		m.mu.Unlock()
	}
}

// measureWrite measures each plan form of a write of the relation on a copy of the seeded template
// of its own, in a transaction that first replays what the store's transaction sent so far.
func (m *Meter) measureWrite(ctx context.Context, statement *Statement) {
	if m.writesOn == nil {
		m.t.Errorf("pgplan: a write of %s has nowhere to be measured (WritesOn):\n%s", m.relation, statement.SQL)
		return
	}
	m.mu.Lock()
	replay := slices.Clone(m.forwarded)
	statement.replay = replay
	m.mu.Unlock()
	for _, form := range []Form{Generic, Custom} {
		measured, err := m.measureWriteForm(ctx, replay, statement, form)
		if err != nil {
			m.t.Errorf("pgplan: measure the %s plan of the write\n%s\nwith %d arguments: %v", form, statement.SQL, len(statement.Args), err)
			continue
		}
		statement.Measured = append(statement.Measured, measured)
	}
}

func (m *Meter) measureWriteForm(ctx context.Context, replay []sentStatement, statement *Statement, form Form) (Measurement, error) {
	pool := m.writesOn(m.t)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return Measurement{}, fmt.Errorf("acquire a connection on the write's copy: %w", err)
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return Measurement{}, fmt.Errorf("begin on the write's copy: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, sent := range replay {
		if _, err := tx.Exec(ctx, sent.sql, sent.args...); err != nil {
			return Measurement{}, fmt.Errorf("replay %q on the write's copy: %w", sent.sql, err)
		}
	}
	return m.measureOn(ctx, tx, true, statement.SQL, statement.Args, form, nil)
}

// queryer is what a measurement sends its statements through: the store's own connection (in the
// tracer) or its transaction (Tx).
type queryer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// counters is one sample of the relation's counters: this transaction's (xact) and the shared,
// cumulative ones.
type counters struct {
	returned, fetched, searches                   int64
	sharedReturned, sharedFetched, sharedSearches int64
}

const countersSQL = `select
	pg_stat_get_xact_tuples_returned(r.oid) + coalesce(sum(pg_stat_get_xact_tuples_returned(i.indexrelid)), 0),
	pg_stat_get_xact_tuples_fetched(r.oid) + coalesce(sum(pg_stat_get_xact_tuples_fetched(i.indexrelid)), 0),
	coalesce(sum(pg_stat_get_xact_numscans(i.indexrelid)), 0),
	pg_stat_get_tuples_returned(r.oid) + coalesce(sum(pg_stat_get_tuples_returned(i.indexrelid)), 0),
	pg_stat_get_tuples_fetched(r.oid) + coalesce(sum(pg_stat_get_tuples_fetched(i.indexrelid)), 0),
	coalesce(sum(pg_stat_get_numscans(i.indexrelid)), 0)
	from pg_class r left join pg_index i on i.indrelid = r.oid
	where r.oid = $1::regclass group by r.oid`

func sample(ctx context.Context, q queryer, relation string) (counters, error) {
	if _, err := q.Exec(ctx, "select pg_stat_clear_snapshot()", pgx.QueryExecModeSimpleProtocol); err != nil {
		return counters{}, fmt.Errorf("clear the statistics snapshot: %w", err)
	}
	var c counters
	err := q.QueryRow(ctx, countersSQL, relation).Scan(&c.returned, &c.fetched, &c.searches,
		&c.sharedReturned, &c.sharedFetched, &c.sharedSearches)
	if err != nil {
		return counters{}, fmt.Errorf("read the counters of %s: %w", relation, err)
	}
	return c, nil
}

// updateCounts is this transaction's count of updated rows of relation and of those that were HOT.
func updateCounts(ctx context.Context, q queryer, relation string) (updated, hot int64, err error) {
	err = q.QueryRow(ctx, "select pg_stat_get_xact_tuples_updated($1::regclass), pg_stat_get_xact_tuples_hot_updated($1::regclass)",
		relation).Scan(&updated, &hot)
	return updated, hot, err
}

// otherBackends names each backend connected to this database but this one and its autovacuum
// workers, as pg_stat_activity gives it after its snapshot is cleared: each backend that can move
// the relation's shared counters. A client's backend or a background worker is named. An
// autovacuum worker is left out: its vacuum and analyze of the relation move none of the counters
// the Meter reads (TestVacuumAndAnalyzeMoveNoCounterTheMeterReads), and while the Meter holds its
// access exclusive lock on the relation no autovacuum works on it.
func otherBackends(ctx context.Context, q queryer) ([]string, error) {
	if _, err := q.Exec(ctx, "select pg_stat_clear_snapshot()", pgx.QueryExecModeSimpleProtocol); err != nil {
		return nil, err
	}
	rows, err := q.Query(ctx, `select pid::text || ' ' || coalesce(backend_type, '') from pg_stat_activity
		where datid = (select oid from pg_database where datname = current_database()) and pid <> pg_backend_pid()
			and backend_type is distinct from 'autovacuum worker'
		order by pid`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// indexesOf is the name of every index of relation.
func indexesOf(ctx context.Context, q queryer, relation string) (map[string]bool, error) {
	rows, err := q.Query(ctx, "select c.relname::text from pg_index i join pg_class c on c.oid = i.indexrelid where i.indrelid = $1::regclass", relation)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	indexes := map[string]bool{}
	for _, name := range names {
		indexes[name] = true
	}
	return indexes, nil
}

// placeholder matches a statement's parameter.
var placeholder = regexp.MustCompile(`\$(\d+)`)

// withLiterals is sql with each parameter written as its literal.
func withLiterals(sql string, literals []string) string {
	return placeholder.ReplaceAllStringFunc(sql, func(found string) string {
		n, err := strconv.Atoi(found[1:])
		if err != nil || n < 1 || n > len(literals) {
			return found
		}
		return literals[n-1]
	})
}

// measureOn measures one plan form of sql with args on q: in a savepoint where q is inside a
// transaction (inTx), else in a transaction of its own; either is rolled back. Each setting is
// local to that transaction or savepoint and ends when it is rolled back.
func (m *Meter) measureOn(ctx context.Context, q queryer, inTx bool, sql string, args []any, form Form, settings map[string]string) (measured Measurement, err error) {
	measured.Form = form
	m.mu.Lock()
	m.seq++
	name := "pgplan_" + strconv.Itoa(m.seq)
	m.mu.Unlock()
	simple := pgx.QueryExecModeSimpleProtocol
	begin, undo := "begin", "rollback"
	if inTx {
		begin, undo = "savepoint pgplan_measure", "rollback to savepoint pgplan_measure"
	}
	if _, err := q.Exec(ctx, begin, simple); err != nil {
		return measured, fmt.Errorf("%s: %w", begin, err)
	}
	prepared := []string{}
	defer func() {
		cleanup := context.WithoutCancel(ctx)
		if _, undoErr := q.Exec(cleanup, undo, simple); undoErr != nil {
			err = errors.Join(err, fmt.Errorf("%s: %w", undo, undoErr))
			return
		}
		if inTx {
			if _, releaseErr := q.Exec(cleanup, "release savepoint pgplan_measure", simple); releaseErr != nil {
				err = errors.Join(err, releaseErr)
			}
		}
		for _, statement := range prepared {
			if _, deallocErr := q.Exec(cleanup, "deallocate "+statement, simple); deallocErr != nil {
				err = errors.Join(err, deallocErr)
			}
		}
	}()
	for name, value := range settings {
		if _, err := q.Exec(ctx, "select set_config($1, $2, true)", name, value); err != nil {
			return measured, fmt.Errorf("set local %s: %w", name, err)
		}
	}
	// A test's planner settings reach every statement of its transaction, so under forced parallel
	// plans each read of countersSQL would run two Gathers and indexesOf one, each with workers
	// from the server's one pool, which the measured statement and every other client draw from
	// too. So every statement but the measured statement's plan and run gets
	// max_parallel_workers_per_gather = 0, and those two get the value the transaction held, each
	// local to the measurement like every setting here. SHOW is a utility statement and set_config
	// is parallel unsafe, so neither of the two statements that do this plans a worker of its own.
	var perGather string
	if err := q.QueryRow(ctx, "show max_parallel_workers_per_gather", simple).Scan(&perGather); err != nil {
		return measured, fmt.Errorf("read max_parallel_workers_per_gather: %w", err)
	}
	workersPerGather := func(value string) error {
		if _, err := q.Exec(ctx, "select set_config('max_parallel_workers_per_gather', $1, true)", value); err != nil {
			return fmt.Errorf("set local max_parallel_workers_per_gather = %s: %w", value, err)
		}
		return nil
	}
	// asMeasured runs send, which plans or runs the measured statement, under the transaction's own
	// max_parallel_workers_per_gather, and the Meter's statements after it serially again.
	asMeasured := func(send func() error) error {
		if err := workersPerGather(perGather); err != nil {
			return err
		}
		if err := send(); err != nil {
			return err
		}
		return workersPerGather("0")
	}
	if err := workersPerGather("0"); err != nil {
		return measured, err
	}
	if _, err := q.Exec(ctx, "prepare "+name+" as "+sql, simple); err != nil {
		return measured, fmt.Errorf("prepare: %w", err)
	}
	prepared = append(prepared, name)
	var types []string
	if err := q.QueryRow(ctx, "select coalesce(parameter_types::text[], '{}') from pg_prepared_statements where name = $1", name).Scan(&types); err != nil {
		return measured, fmt.Errorf("read the parameter types: %w", err)
	}
	if len(types) != len(args) {
		return measured, fmt.Errorf("the statement takes %d parameters and was sent %d values", len(types), len(args))
	}
	literals := make([]string, len(args))
	for i, arg := range args {
		var quoted string
		if err := q.QueryRow(ctx, "select quote_nullable($1::"+types[i]+")", arg).Scan(&quoted); err != nil {
			return measured, fmt.Errorf("write parameter $%d as a %s literal: %w", i+1, types[i], err)
		}
		literals[i] = quoted + "::" + types[i]
	}
	if _, err := q.Exec(ctx, "set local stats_fetch_consistency = none", simple); err != nil {
		return measured, err
	}
	// A parallel execution's counts take the shared counters, which count every backend's reads:
	// where no backend that can move them is connected (otherBackends, which leaves autovacuum
	// workers out), the lock keeps one that connects later off the relation until the last sample.
	others, err := otherBackends(ctx, q)
	if err != nil {
		return measured, fmt.Errorf("read pg_stat_activity: %w", err)
	}
	if len(others) == 0 {
		if _, err := q.Exec(ctx, "lock table "+pgx.Identifier{m.relation}.Sanitize()+" in access exclusive mode", simple); err != nil {
			return measured, fmt.Errorf("lock %s: %w", m.relation, err)
		}
		if others, err = otherBackends(ctx, q); err != nil {
			return measured, fmt.Errorf("read pg_stat_activity again: %w", err)
		}
		measured.Isolated = len(others) == 0
	}
	execute := "execute " + name
	if len(literals) > 0 {
		execute += "(" + strings.Join(literals, ", ") + ")"
	}
	if form == Generic {
		if _, err := q.Exec(ctx, "set local plan_cache_mode = force_generic_plan", simple); err != nil {
			return measured, err
		}
	} else {
		custom := name + "_custom"
		if _, err := q.Exec(ctx, "prepare "+custom+" as "+withLiterals(sql, literals), simple); err != nil {
			return measured, fmt.Errorf("prepare with literals: %w", err)
		}
		prepared = append(prepared, custom)
		execute = "execute " + custom
	}
	if err := asMeasured(func() error {
		if _, err := q.Exec(ctx, "explain (format json) "+execute, simple); err != nil {
			return fmt.Errorf("plan: %w", err)
		}
		return nil
	}); err != nil {
		return measured, err
	}
	if m.afterCacheFilled != nil {
		m.afterCacheFilled(ctx, q)
	}
	first, err := sample(ctx, q, m.relation)
	if err != nil {
		return measured, err
	}
	if m.betweenSamples != nil {
		m.betweenSamples(ctx)
	}
	var raw []byte
	if err := asMeasured(func() error {
		if err := q.QueryRow(ctx, "explain (analyze, buffers, format json) "+execute, simple).Scan(&raw); err != nil {
			return fmt.Errorf("explain analyze: %w", err)
		}
		return nil
	}); err != nil {
		return measured, err
	}
	second, err := sample(ctx, q, m.relation)
	if err != nil {
		return measured, err
	}
	var top []struct {
		Plan          json.RawMessage `json:"Plan"`
		ExecutionTime float64         `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &top); err != nil || len(top) != 1 {
		return measured, fmt.Errorf("decode the analyzed plan (%v):\n%s", err, raw)
	}
	measured.Plan, measured.ExecutionTime = top[0].Plan, top[0].ExecutionTime
	nodes, err := nodesOf(measured.Plan)
	if err != nil {
		return measured, err
	}
	var workers float64
	for _, node := range nodes {
		if node.Type == "Gather" || node.Type == "Gather Merge" {
			workers += node.WorkersLaunched
		}
	}
	measured.Workers = int64(workers)
	rows, fetched, searches := second.returned-first.returned, second.fetched-first.fetched, second.searches-first.searches
	measured.LeaderRowsRead = rows
	if measured.Workers > 0 {
		if !measured.Isolated {
			return measured, fmt.Errorf("the execution launched %d workers while other backends were connected (%s), so its counts cannot be told from theirs",
				measured.Workers, strings.Join(others, ", "))
		}
		rows += second.sharedReturned - first.sharedReturned
		fetched += second.sharedFetched - first.sharedFetched
		searches += second.sharedSearches - first.sharedSearches
	}
	indexes, err := indexesOf(ctx, q, m.relation)
	if err != nil {
		return measured, fmt.Errorf("read the indexes of %s: %w", m.relation, err)
	}
	if planned := indexSearchesOf(nodes, m.relation, indexes); searches != planned {
		return measured, fmt.Errorf("the run searched the indexes of %s %d times and its plan reports %d: PostgreSQL planned it again with a read of %s, so its counts are not its execution's alone",
			m.relation, searches, planned, m.relation)
	}
	measured.RowsRead, measured.HeapRowsFetched = rows, fetched
	return measured, nil
}
