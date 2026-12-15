// Package sqlcheck checks, on a test's pools, the SQL the daemon sends against the tree fences'
// rules. A transaction that holds some trees' keys (treelock.ForTrees and the other tree scopes,
// and treelock.None) must not read tree state across the project: its fact would decide on state of
// trees it does not hold. Each such read answers treelock.ProjectRead's refusal before it is sent,
// and the runner runs the fact again exclusive. A Tracer on a pool classes each statement sent
// under a context where treelock.ProjectRead refuses (a context treelock.AllowProjectRead marked
// passes): a statement whose top-level command is a SELECT, that reads a table of tree state and
// that no key binds (isProjectRead) is a read the fence let through. Only what the daemon's own
// code sends counts: a statement a test's own function sends is not the product's.
//
// The tables of tree state are those the write fence's triggers hold with the tree, issue, claim
// or pull_request class (Load). testpg puts Process on every pool it opens, testpg.Main loads the
// tables from its template and fails the test binary on any read Process records (Check), and the
// daemon's tests put Process on the store of every daemon they boot.
package sqlcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// Read is a statement a traced pool sent that reads tree state project-wide, or that the tracer
// could not class (Err).
type Read struct {
	SQL  string
	Args []any
	// Refused is whether treelock.ProjectRead refused under the context that sent it: a read the
	// fence should have stopped before it was sent.
	Refused bool
	// Taken is whether the transaction that sent it holds a take of the project barrier, in any
	// mode (treelock.Held.Mark): a read in a transaction a scope governs, not in one a function
	// opens for itself, which takes nothing.
	Taken bool
	// Err is why the statement could not be classed.
	Err error
	// Callers are the daemon's function frames at the send, innermost first.
	Callers []string
}

func (r Read) String() string {
	if r.Err != nil {
		return fmt.Sprintf("%q with %v could not be classed: %v (callers: %s)", r.SQL, r.Args, r.Err, strings.Join(r.Callers, " < "))
	}
	return fmt.Sprintf("%q with %v (callers: %s)", r.SQL, r.Args, strings.Join(r.Callers, " < "))
}

// Tracer records the reads of tree state across the project that the daemon's code sends on the
// pools it is put on (pgx.QueryTracer and pgx.BatchTracer).
type Tracer struct {
	// All classes every statement, not only one sent where treelock.ProjectRead refuses: a test
	// that asks whether a call reads tree state project-wide at all sets it.
	All bool

	mu    sync.Mutex
	reads []Read
	// scoped counts the statements sent where treelock.ProjectRead refuses, the ones the check
	// reads.
	scoped int
	// sent counts every statement the tracer saw.
	sent int
}

// Sent is how many statements the tracer saw, of every kind and in every transaction: what a step
// sends is the difference of two readings.
func (t *Tracer) Sent() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sent
}

// Process is the tracer testpg puts on the pools it opens and the daemon's tests on the store of
// every daemon they boot; Check fails the test binary on what it records.
var Process = &Tracer{}

func (t *Tracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.trace(ctx, data.SQL, data.Args)
	return ctx
}

func (*Tracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*Tracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (t *Tracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	t.trace(ctx, data.SQL, data.Args)
}

func (*Tracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// trace notes who sent sql where it names pull_requests (writers), and records it when it reads
// tree state project-wide, or cannot be classed, the daemon's code, not a test's, sent it, and no
// function of allowed is on the stack.
func (t *Tracer) trace(ctx context.Context, sql string, args []any) {
	if t == Process && strings.Contains(sql, "pull_requests") {
		if _, sender, product := senders(); product {
			noteWriter(sql, sender)
		}
	}
	refused := treelock.ProjectRead(ctx) != nil
	held := treelock.HeldOf(ctx)
	taken := held != nil && held.Mark()
	t.mu.Lock()
	t.sent++
	t.mu.Unlock()
	if !refused && !t.All {
		return
	}
	read, err := isProjectRead(sql)
	if refused {
		t.mu.Lock()
		t.scoped++
		t.mu.Unlock()
	}
	if err == nil && !read {
		return
	}
	callers, _, product := senders()
	if !product || slices.ContainsFunc(callers, isAllowed) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reads = append(t.reads, Read{SQL: sql, Args: slices.Clone(args), Refused: refused, Taken: taken, Err: err, Callers: callers})
}

// allowed are the functions under which a read of tree state across the project may be sent under
// a tree scope, by frame name, with the reason. A frame of a function's closure or of a generic
// function's instance counts as the function's.
var allowed = map[string]string{
	"internal/treelock.": "the fence's own reads: those that resolve a scope before its take, and the guards' reads of " +
		"what the held scope covers (ProjectReadOfNews, projectReadOfIssueTrees)",
	"internal/record.(*Postgres).OpenPullRequestsOnBase": "treelock.ProjectReadOfBase: the read of a base the held scope names",
	"internal/record.(*Postgres).StackedCheckWaits":      "treelock.ProjectReadOfBase: the read of a base the held scope names",
	"internal/record.(*Postgres).GatesRestingOn":         "treelock.ProjectReadOfAncestors: every writer of these steps holds the ancestors' keys",
	"internal/record.(*Postgres).GatesByPendingAsk":      "treelock.ProjectReadOfAncestors: every writer of these steps holds the ancestors' keys",
	"internal/record.(*Postgres).GatesForBasisArtifact":  "treelock.ProjectReadOfAncestors: every writer of these steps holds the ancestors' keys",
	"internal/record.(*Postgres).TreeTold":               "treelock.ProjectReadOfNews: the held scope holds every tree whose deliveries carry the tree's news",
	"internal/workflow.(*Engine).stackedBaseRow":         "treelock.ProjectReadOfIssues: the held scope holds the trees of the pull requests on the stacked base",
	"internal/record.(*Postgres).SessionClaim": "one session's claim, by the key (project, kind, name) of claim_sessions, " +
		"which the classifier does not read as a key",
	"internal/store.(*PodRecords).ClaimBySession": "one session's claim, by the claims' session index (md5(session) = md5($2) and session = $2), " +
		"which the classifier does not read as a key",
	"internal/store.(*PodRecords).ClaimInReleaseBySession": "one session's claim in a release, by the claims' session index, " +
		"which the classifier does not read as a key",
}

// isAllowed is whether frame is of a function allowed names.
func isAllowed(frame string) bool {
	for name := range allowed {
		if strings.HasSuffix(name, ".") && strings.HasPrefix(frame, name) ||
			frame == name || strings.HasPrefix(frame, name+".func") || strings.HasPrefix(frame, name+"[") {
			return true
		}
	}
	return false
}

// Mark is how many reads the tracer holds: what a step sends is read from there (Since).
func (t *Tracer) Mark() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.reads)
}

// Since is every read recorded from mark on, in the order sent.
func (t *Tracer) Since(mark int) []Read {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.reads[mark:])
}

// Scoped is how many statements the tracer saw sent where treelock.ProjectRead refuses.
func (t *Tracer) Scoped() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.scoped
}

// Refused is every read recorded that was sent where treelock.ProjectRead refuses, or that could
// not be classed there.
func (t *Tracer) Refused() []Read {
	t.mu.Lock()
	defer t.mu.Unlock()
	var refused []Read
	for _, read := range t.reads {
		if read.Refused {
			refused = append(refused, read)
		}
	}
	return refused
}

// Check runs run, a test binary's tests, then writes what Process saw to standard error and
// fails the binary (1, where run answered 0) when Process recorded a read the fence let through.
func Check(run func() int) int {
	code := run()
	if failed := report(os.Stderr, Process); failed && code == 0 {
		return 1
	}
	return code
}

// report writes what tracer saw to w, and whether it recorded a read the fence let through. With
// no statement sent under a tree scope, the binary's tests checked none, and it says so.
func report(w io.Writer, tracer *Tracer) bool {
	scoped, refused := tracer.Scoped(), tracer.Refused()
	if scoped == 0 {
		fmt.Fprintln(w, "sqlcheck: no statement was sent under a tree scope, so this binary's tests checked none")
		return false
	}
	fmt.Fprintf(w, "sqlcheck: %d statements sent under a tree scope; %d of them the daemon's reads of tree state across the project, or not classed\n", scoped, len(refused))
	for _, read := range refused {
		fmt.Fprintf(w, "sqlcheck: sent under a tree scope without treelock.ProjectRead's refusal: %s\n", read)
	}
	return len(refused) > 0
}

const module = "github.com/sjawhar/legion/daemon/"

// plumbing are the frames between pgx and the function that sends a statement: the pool's and
// transaction's send methods, and this package.
var plumbing = []string{
	module + "internal/platform/pg.",
	module + "internal/store.(*Pool).Query", module + "internal/store.(*Pool).QueryRow", module + "internal/store.(*Pool).Exec",
	module + "internal/testpg/sqlcheck.",
}

// senders is the daemon's function frames at the send, innermost first; the innermost one that is
// no plumbing, the sender; and whether the sender is the daemon's own code, not a test's: a test's
// function that sends its own SQL inside a transaction the store opens is the test's statement, not
// the product's.
func senders() ([]string, string, bool) {
	size := 64
	for {
		pcs := make([]uintptr, size)
		n := runtime.Callers(3, pcs)
		if n == len(pcs) {
			size *= 2
			continue
		}
		frames := runtime.CallersFrames(pcs[:n])
		var callers []string
		sender, product := "", false
		for {
			frame, more := frames.Next()
			if strings.HasPrefix(frame.Function, module) {
				callers = append(callers, strings.TrimPrefix(frame.Function, module))
				if sender == "" && !slices.ContainsFunc(plumbing, func(prefix string) bool { return strings.HasPrefix(frame.Function, prefix) }) {
					sender, product = strings.TrimPrefix(frame.Function, module), !strings.HasSuffix(frame.File, "_test.go")
				}
			}
			if !more {
				return callers, sender, product
			}
		}
	}
}

// querier reads rows, as a pool does.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// schema is what Load read of the database: the tables of tree state, by name; the database's own
// functions, by name (loadFunctions); the column names of its relations and of the rows of its
// functions, by name, in order, and the functions one of whose overloads answers one result, which
// say what a column of an SQL function's body hides (unhidden) and what a FROM item's columns are
// (fromColumns); and the names of its aggregates.
type schema struct {
	tables          map[string]bool
	functions       map[string]function
	relationColumns map[string][]string
	functionColumns map[string][]string
	scalarFunctions map[string]bool
	aggregates      map[string]bool
}

// loaded is the schema once Load has read it.
var loaded atomic.Pointer[schema]

// errNotLoaded refuses every classing before Load has read the tables of tree state.
var errNotLoaded = errors.New("the tables of tree state are not loaded: sqlcheck.Load reads them from the write fence's triggers")

// Load reads from the database q reaches the tables of tree state — each table whose
// <table>_tree_fence trigger calls legion_tree_fence with the tree, issue, claim or pull_request
// class as its first argument — the bodies of the database's own functions, so a read inside a
// function a statement calls is classed as the statement's own are (loadFunctions), and the
// columns of its relations and functions (loadColumns). testpg.Main loads them from its template,
// which carries every migration. A database with no fence trigger refuses: the check would see no
// read.
func Load(ctx context.Context, q querier) error {
	rows, err := q.Query(ctx, `select c.relname::text
  from pg_trigger t
  join pg_class c on c.oid = t.tgrelid
  join pg_proc p on p.oid = t.tgfoid
 where p.proname = 'legion_tree_fence'
   and t.tgname = c.relname || '_tree_fence'
   and split_part(encode(t.tgargs, 'escape'), '\000', 1) in ('tree', 'issue', 'claim', 'pull_request')`)
	if err != nil {
		return fmt.Errorf("read the tables of tree state from the write fence's triggers: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the tables of tree state from the write fence's triggers: %w", err)
	}
	if len(names) == 0 {
		return errors.New("the database has no write fence trigger of the tree, issue, claim or pull_request class, so no read of tree state could be seen")
	}
	read := schema{tables: map[string]bool{}}
	for _, name := range names {
		read.tables[name] = true
	}
	if read.functions, err = loadFunctions(ctx, q); err != nil {
		return err
	}
	if read.relationColumns, read.functionColumns, read.scalarFunctions, read.aggregates, err = loadColumns(ctx, q); err != nil {
		return err
	}
	loaded.Store(&read)
	return nil
}

// function is the bodies of the functions of the database's own schema that share one name, or why
// this package could not read one of them: a read inside a body it cannot read would be seen as
// none, so a statement that calls such a function is not classed ((*level).call).
type function struct {
	bodies []body
	err    error
	// argumentRows is whether the rows of each body are values of its arguments (rowsOfArguments):
	// it is an SQL function whose statements name no table and call one of the database's own
	// functions only to filter rows (design_news_credits reads jsonb_to_recordset over its
	// argument), so its rows over parameters are values of parameters too (levelParameters).
	argumentRows bool
}

// body is the statements of one function's body, with what binds them: inside the body an input
// argument the caller binds is a parameter, as $n is (bindArguments).
type body struct {
	statements []string
	// inputs is the name of each input argument, in order ("" for an unnamed one), and variadic
	// whether the last of them is VARIADIC.
	inputs   []string
	variadic bool
	// written are the arguments a PL/pgSQL body writes: there an argument holds what the body put
	// in it, not what the caller bound.
	written []string
	// sql is whether the body is an SQL function's, where a column takes the place of an argument
	// of the same name (unhidden).
	sql bool
}

// loadFunctions is each function of the database's own schema, by name, with the statements of its
// body and its input arguments: an SQL function's body is its statements, and a PL/pgSQL
// function's are the queries of its parse tree, read under its own definition
// (pg_get_functiondef), which bodyStatements reads. A name two functions share (an overload) keeps
// the bodies of both, so a call of either is classed against all of them.
func loadFunctions(ctx context.Context, q querier) (map[string]function, error) {
	rows, err := q.Query(ctx, `select p.proname::text, l.lanname::text, coalesce(p.prosrc, ''),
		  case when p.prosqlbody is null then '' else pg_get_function_sqlbody(p.oid)::text end,
		  case when l.lanname = 'plpgsql' then pg_get_functiondef(p.oid) else '' end,
		  p.pronargs::int, coalesce(p.proargnames, '{}'::text[]), coalesce(p.proargmodes::text[], '{}'::text[])
	  from pg_proc p join pg_language l on l.oid = p.prolang
	 where p.pronamespace = current_schema()::regnamespace and l.lanname in ('sql', 'plpgsql')`)
	if err != nil {
		return nil, fmt.Errorf("read the bodies of the database's own functions: %w", err)
	}
	found := map[string]function{}
	defer rows.Close()
	for rows.Next() {
		var name, language, source, sqlBody, definition string
		var inputCount int
		var argumentNames, argumentModes []string
		if err := rows.Scan(&name, &language, &source, &sqlBody, &definition, &inputCount, &argumentNames, &argumentModes); err != nil {
			return nil, fmt.Errorf("read the bodies of the database's own functions: %w", err)
		}
		statements, writes, err := bodyStatements(language, source, sqlBody, definition)
		held := found[name]
		if err != nil {
			held.err = fmt.Errorf("read the body of the function %s: %w", name, err)
		}
		inputs, variadic := inputArguments(inputCount, argumentNames, argumentModes)
		held.bodies = append(held.bodies, body{statements: statements, inputs: inputs, variadic: variadic, written: writes, sql: language == "sql"})
		found[name] = held
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the bodies of the database's own functions: %w", err)
	}
	for name, held := range found {
		held.argumentRows = rowsOfArguments(held, found)
		found[name] = held
	}
	return found, nil
}

// inputArguments is the name of each of a function's count input arguments, in order: each
// argument whose mode (pg_proc.proargmodes, all inputs where it is empty) is in, inout or variadic,
// "" where it has no name, and whether the last is variadic. An output column of RETURNS TABLE is a
// variable the body writes, not a value the caller binds.
func inputArguments(count int, names, modes []string) ([]string, bool) {
	inputs := make([]string, 0, count)
	variadic := false
	for i := 0; len(inputs) < count; i++ {
		if len(modes) != 0 {
			if i >= len(modes) {
				break
			}
			if !slices.Contains([]string{"i", "b", "v"}, modes[i]) {
				continue
			}
			variadic = modes[i] == "v"
		}
		name := ""
		if i < len(names) {
			name = names[i]
		}
		inputs = append(inputs, name)
	}
	return inputs, variadic
}

// rowsOfArguments is whether every body of held is an SQL function's whose statements parse, name
// no table (namesTable), and call a function of functions only in a WHERE, which filters the rows
// and gives them no value (function.argumentRows).
func rowsOfArguments(held function, functions map[string]function) bool {
	if held.err != nil || len(held.bodies) == 0 {
		return false
	}
	for _, body := range held.bodies {
		if !body.sql {
			return false
		}
		for _, statement := range body.statements {
			tree, err := parseJSON(statement)
			if err != nil {
				return false
			}
			var parsed any
			if err := json.Unmarshal([]byte(tree), &parsed); err != nil || namesTable(parsed, nil) || callsOutsideWhere(parsed, functions) {
				return false
			}
		}
	}
	return true
}

// loadColumns is the column names of each relation of the database's own schema and of pg_catalog,
// a table's own in their order and then its system columns, and of the rows of each function
// there, in order: its output arguments, or the columns of the composite type it returns; the
// functions one of whose overloads answers one result (unnest(anyarray) beside unnest(tsvector)'s
// three columns); and the name of each aggregate there.
func loadColumns(ctx context.Context, q querier) (relations, functions map[string][]string, scalar, aggregates map[string]bool, err error) {
	read := func(sql string) (map[string][]string, map[string]bool, error) {
		rows, err := q.Query(ctx, sql)
		if err != nil {
			return nil, nil, fmt.Errorf("read the columns of the database's relations and functions: %w", err)
		}
		type named struct {
			Name    string
			Columns []string
		}
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[named])
		if err != nil {
			return nil, nil, fmt.Errorf("read the columns of the database's relations and functions: %w", err)
		}
		columns, none := map[string][]string{}, map[string]bool{}
		for _, each := range found {
			columns[each.Name] = append(columns[each.Name], each.Columns...)
			if len(each.Columns) == 0 {
				none[each.Name] = true
			}
		}
		return columns, none, nil
	}
	if relations, _, err = read(`select c.relname::text, array_agg(a.attname::text order by a.attnum < 0, a.attnum)
	  from pg_class c join pg_attribute a on a.attrelid = c.oid
	 where c.relnamespace in (current_schema()::regnamespace, 'pg_catalog'::regnamespace)
	   and c.relkind in ('r', 'p', 'v', 'm', 'f') and a.attnum <> 0 and not a.attisdropped
	 group by c.oid, c.relname`); err != nil {
		return nil, nil, nil, nil, err
	}
	if functions, scalar, err = read(`select p.proname::text, coalesce(array_agg(o.name order by o.position) filter (where o.name is not null), '{}')
	  from pg_proc p
	  left join lateral (
	    select n.name, n.position from unnest(p.proargnames, p.proargmodes::text[]) with ordinality n(name, mode, position)
	     where n.mode in ('o', 'b', 't')
	    union all
	    select a.attname::text, a.attnum from pg_type t join pg_attribute a on a.attrelid = t.typrelid
	     where t.oid = p.prorettype and t.typrelid <> 0 and a.attnum > 0 and not a.attisdropped) o on true
	 where p.pronamespace in (current_schema()::regnamespace, 'pg_catalog'::regnamespace)
	 group by p.oid, p.proname`); err != nil {
		return nil, nil, nil, nil, err
	}
	rows, err := q.Query(ctx, `select distinct p.proname::text from pg_proc p
	 where p.prokind = 'a' and p.pronamespace in (current_schema()::regnamespace, 'pg_catalog'::regnamespace)`)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("read the database's aggregates: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("read the database's aggregates: %w", err)
	}
	aggregates = map[string]bool{}
	for _, name := range names {
		aggregates[name] = true
	}
	return relations, functions, scalar, aggregates, nil
}

// bodyStatements is the statements of one function's body and the variables it writes: an SQL
// function's source, or the body PostgreSQL rewrote where the function was written with BEGIN
// ATOMIC and keeps no source; and a PL/pgSQL function's queries, read from the parse tree of its
// whole definition (plpgsqlQueries), so its arguments, its result and RETURN QUERY read as they do
// in the database. A body this package cannot read answers the error that says so.
func bodyStatements(language, source, sqlBody, definition string) (statements, writes []string, err error) {
	switch {
	case language == "plpgsql":
		return plpgsqlQueries(definition)
	case source != "":
		return []string{source}, nil, nil
	case sqlBody != "":
		return []string{sqlBody}, nil, nil
	}
	return nil, nil, errors.New("the database holds neither its source nor a rewritten body")
}
