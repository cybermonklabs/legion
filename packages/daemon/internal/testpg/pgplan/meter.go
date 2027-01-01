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

type Form int

const (
	Generic Form = iota
	Custom
)

func (f Form) String() string {
	if f == Generic {
		return "generic"
	}
	return "custom"
}

type Measurement struct {
	Form                      Form
	Plan                      json.RawMessage
	RowsRead, HeapRowsFetched int64
	Workers                   int64
	Isolated                  bool
	ExecutionTime             float64
}

type Statement struct {
	SQL      string
	Args     []any
	Writes   bool
	Measured []Measurement
}

type Option func(*Meter)

func WritesOn(open func(testing.TB) *pgxpool.Pool) Option {
	return func(m *Meter) { m.writesOn = open }
}

type Meter struct {
	t                           testing.TB
	relation                    string
	writesOn                    func(testing.TB) *pgxpool.Pool
	readsPattern, writesPattern *regexp.Regexp

	mu         sync.Mutex
	measuring  bool
	seq        int
	statements []*Statement
	forwarded  []sentStatement
	nonHOT     map[string]int
}

type sentStatement struct {
	sql  string
	args []any
}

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

func (m *Meter) Statements() []*Statement {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.statements)
}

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

func (m *Meter) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.statements, m.forwarded, m.nonHOT = nil, nil, map[string]int{}
}

func (m *Meter) NonHOTWrites(token string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nonHOT[token]
}

func (m *Meter) reads(sql string) bool {
	return m.readsPattern.MatchString(sql)
}

func (m *Meter) writes(sql string) bool {
	return m.writesPattern.MatchString(sql)
}

var (
	startsTransaction = regexp.MustCompile(`(?i)^\s*(begin|start\s+transaction)\b`)
	endsTransaction   = regexp.MustCompile(`(?i)^\s*(commit|rollback|end|abort)\b`)
	savepointCommand  = regexp.MustCompile(`(?i)^\s*(savepoint|release|rollback\s+to)\b`)
)

type traceKey struct{}

type pendingWrite struct {
	token          string
	updated, hot   int64
	sampledOK      bool
	sql            string
	args           []any
	recordForwards bool
}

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
			m.t.Errorf("pgplan: measure the %s plan of\n%s\nwith %d arguments: %v", form, sql, len(args), err)
			continue
		}
		statement.Measured = append(statement.Measured, measured)
	}
	return pending
}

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

func (m *Meter) measureWrite(ctx context.Context, statement *Statement) {
	if m.writesOn == nil {
		m.t.Errorf("pgplan: a write of %s has nowhere to be measured (WritesOn):\n%s", m.relation, statement.SQL)
		return
	}
	m.mu.Lock()
	replay := slices.Clone(m.forwarded)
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

// measureWriteForm measures one form of a write of the meter's relation on a copy of the database from m.writesOn,
// after the statements that the write's transaction sent before it. A run whose counts its planning may hold
// (plannedAgainError) is measured again on a new copy, for at most plannedAgainRuns copies.
func (m *Meter) measureWriteForm(ctx context.Context, replay []sentStatement, statement *Statement, form Form) (Measurement, error) {
	var plannedAgain []string
	for run := 1; ; run++ {
		measured, err := m.measureWriteOnCopy(ctx, replay, statement, form)
		var again *plannedAgainError
		if !errors.As(err, &again) {
			return measured, err
		}
		plannedAgain = append(plannedAgain, plannedAgainRun(run, again.searches, again.planned, again.planning))
		if run == plannedAgainRuns {
			return measured, fmt.Errorf("the runs searched the indexes of %s a number of times that differs from their plans' in each of %d runs, each on a new copy of the database, and each run's planning read shared blocks, so each count may hold a search by planning and no run's counts are its execution's alone: %s",
				m.relation, run, strings.Join(plannedAgain, "; "))
		}
		m.t.Logf("pgplan: measured run %d of the %s plan of the write\n%s\nsearched the indexes of %s %d times while its plan reports %d, and its planning read %d shared blocks, so PostgreSQL may have planned it again with a search of them; the meter measures a new run of the write on a new copy of the database",
			run, form, statement.SQL, m.relation, again.searches, again.planned, again.planning)
	}
}

func (m *Meter) measureWriteOnCopy(ctx context.Context, replay []sentStatement, statement *Statement, form Form) (Measurement, error) {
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

// plannedAgainError is a measured run of a statement that writes the meter's relation whose index searches of the
// relation differ from its plan's while its planning read shared blocks. A rollback to a savepoint would hide the rows
// that the run wrote, but it leaves their index entries, and the visibility-map bits that the run cleared stay clear, so
// a next run on the same database can read more of the relation than the first run did. measureWriteForm measures the
// write again on a new copy of the database; with no copy, the meter refuses the run.
type plannedAgainError struct {
	relation                    string
	searches, planned, planning int64
}

func (e *plannedAgainError) Error() string {
	return fmt.Sprintf("the run searched the indexes of %s %d times and its plan reports %d, and its planning read %d shared blocks, so its count may hold a search by planning; the run wrote %s, and a rollback leaves the index entries of the rows that it wrote, so no next run on this database reads what the first run read",
		e.relation, e.searches, e.planned, e.planning, e.relation)
}

func plannedAgainRun(run int, searches, planned, planning int64) string {
	return fmt.Sprintf("run %d searched them %d times, its plan reports %d, and its planning read %d shared blocks", run, searches, planned, planning)
}

type queryer interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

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

func updateCounts(ctx context.Context, q queryer, relation string) (updated, hot int64, err error) {
	err = q.QueryRow(ctx, "select pg_stat_get_xact_tuples_updated($1::regclass), pg_stat_get_xact_tuples_hot_updated($1::regclass)",
		relation).Scan(&updated, &hot)
	return updated, hot, err
}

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

var placeholder = regexp.MustCompile(`\$(\d+)`)

func withLiterals(sql string, literals []string) string {
	return placeholder.ReplaceAllStringFunc(sql, func(found string) string {
		n, err := strconv.Atoi(found[1:])
		if err != nil || n < 1 || n > len(literals) {
			return found
		}
		return literals[n-1]
	})
}

const plannedAgainRuns = 3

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
	// A run whose counts its planning may hold is measured again, after a rollback to this savepoint, so that its next run
	// finds the rows that its first run found. The rollback hides the rows that the run wrote, but it leaves their index
	// entries, and the visibility-map bits that the run cleared stay clear, so a next run can read more of a relation that
	// the run wrote than the first run did. So a write of the meter's relation is not measured again here
	// (plannedAgainError): measureWriteForm measures it again on a new copy of the database. Any other statement wrote no
	// row of the meter's relation itself, so its next run finds that relation as its first run found it.
	if _, err := q.Exec(ctx, "savepoint pgplan_run", simple); err != nil {
		return measured, fmt.Errorf("savepoint pgplan_run: %w", err)
	}
	var plannedAgain []string
	for run := 1; ; run++ {
		first, err := sample(ctx, q, m.relation)
		if err != nil {
			return measured, err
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
			Plan     json.RawMessage `json:"Plan"`
			Planning struct {
				SharedHitBlocks  int64 `json:"Shared Hit Blocks"`
				SharedReadBlocks int64 `json:"Shared Read Blocks"`
			} `json:"Planning"`
			ExecutionTime float64 `json:"Execution Time"`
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
		planned := indexSearchesOf(nodes, m.relation, indexes)
		if searches == planned {
			measured.RowsRead, measured.HeapRowsFetched = rows, fetched
			return measured, nil
		}
		planning := top[0].Planning.SharedHitBlocks + top[0].Planning.SharedReadBlocks
		if planning == 0 {
			return measured, fmt.Errorf("the run searched the indexes of %s %d times and its plan reports %d, and its planning read no shared block, so no planning searched an index: its counts and its plan disagree",
				m.relation, searches, planned)
		}
		if m.writes(sql) {
			return measured, &plannedAgainError{relation: m.relation, searches: searches, planned: planned, planning: planning}
		}
		plannedAgain = append(plannedAgain, plannedAgainRun(run, searches, planned, planning))
		if run == plannedAgainRuns {
			return measured, fmt.Errorf("the runs searched the indexes of %s a number of times that differs from their plans' in each of %d runs, and each run's planning read shared blocks, so each count may hold a search by planning and no run's counts are its execution's alone: %s",
				m.relation, run, strings.Join(plannedAgain, "; "))
		}
		m.t.Logf("pgplan: measured run %d of the %s plan of\n%s\nsearched the indexes of %s %d times while its plan reports %d, and its planning read %d shared blocks, so PostgreSQL may have planned it again with a search of them; the meter measures a new run of the plan that PostgreSQL cached",
			run, form, sql, m.relation, searches, planned, planning)
		if _, err := q.Exec(ctx, "rollback to savepoint pgplan_run", simple); err != nil {
			return measured, fmt.Errorf("rollback to savepoint pgplan_run: %w", err)
		}
	}
}
