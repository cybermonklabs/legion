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

type Read struct {
	SQL     string
	Args    []any
	Refused bool
	Taken   bool
	Err     error
	Callers []string
}

func (r Read) String() string {
	if r.Err != nil {
		return fmt.Sprintf("%q with %v could not be classed: %v (callers: %s)", r.SQL, r.Args, r.Err, strings.Join(r.Callers, " < "))
	}
	return fmt.Sprintf("%q with %v (callers: %s)", r.SQL, r.Args, strings.Join(r.Callers, " < "))
}

type Tracer struct {
	All bool

	mu     sync.Mutex
	reads  []Read
	scoped int
	sent   int
}

func (t *Tracer) Sent() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sent
}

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

func (t *Tracer) trace(ctx context.Context, sql string, args []any) {
	refused := treelock.ProjectRead(ctx) != nil
	held := treelock.HeldOf(ctx)
	taken := held != nil && held.Taken()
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
	callers, product := senders()
	if !product {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reads = append(t.reads, Read{SQL: sql, Args: slices.Clone(args), Refused: refused, Taken: taken, Err: err, Callers: callers})
}

func (t *Tracer) Mark() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.reads)
}

func (t *Tracer) Since(mark int) []Read {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.reads[mark:])
}

func (t *Tracer) Scoped() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.scoped
}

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

func Check(run func() int) int {
	code := run()
	if failed := report(os.Stderr, Process); failed && code == 0 {
		return 1
	}
	return code
}

func report(w io.Writer, tracer *Tracer) bool {
	scoped, refused := tracer.Scoped(), tracer.Refused()
	if scoped == 0 {
		fmt.Fprintln(w, "sqlcheck: no statement was sent under a tree scope, so this binary's tests checked none")
		return false
	}
	if slices.ContainsFunc(refused, func(read Read) bool { return errors.Is(read.Err, errNoParser) }) {
		fmt.Fprintf(w, "sqlcheck: %d statements were sent under a tree scope, and none of them was checked: %v\n", scoped, errNoParser)
		return true
	}
	var reads, unclassed []Read
	for _, read := range refused {
		if read.Err != nil {
			unclassed = append(unclassed, read)
		} else {
			reads = append(reads, read)
		}
	}
	fmt.Fprintf(w, "sqlcheck: %d statements sent under a tree scope; %d of them the daemon's reads of tree state across the project, or not classed\n", scoped, len(refused))
	for _, read := range reads {
		fmt.Fprintf(w, "sqlcheck: sent under a tree scope without treelock.ProjectRead's refusal: %s\n", read)
	}
	for _, read := range unclassed {
		fmt.Fprintf(w, "sqlcheck: sent under a tree scope and not checked: %s\n", read)
	}
	return len(refused) > 0
}

const module = "github.com/sjawhar/legion/daemon/"

var plumbing = []string{
	module + "internal/platform/pg.",
	module + "internal/store.(*Pool).Query", module + "internal/store.(*Pool).QueryRow", module + "internal/store.(*Pool).Exec",
	module + "internal/testpg/sqlcheck.",
}

func senders() ([]string, bool) {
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
		product, placed := false, false
		for {
			frame, more := frames.Next()
			if caller, ok := strings.CutPrefix(frame.Function, module); ok {
				callers = append(callers, caller)
				if !placed && !slices.ContainsFunc(plumbing, func(prefix string) bool { return strings.HasPrefix(frame.Function, prefix) }) {
					placed, product = true, !strings.HasSuffix(frame.File, "_test.go")
				}
			}
			if !more {
				return callers, product
			}
		}
	}
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type schema struct {
	tables          map[string]bool
	functions       map[string]function
	relationColumns map[string][]string
	functionColumns map[string][]string
	scalarFunctions map[string]bool
	aggregates      map[string]bool
}

var loaded atomic.Pointer[schema]

var errNotLoaded = errors.New("the tables of tree state are not loaded: sqlcheck.Load reads them from the write fence's triggers")

var errNoParser = errors.New("sqlcheck classes SQL with PostgreSQL's parser (libpg_query through pg_query_go), which needs cgo (CGO_ENABLED=1), and this build has cgo off")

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

type function struct {
	bodies       []body
	err          error
	argumentRows bool
}

type body struct {
	statements []string
	inputs     []string
	variadic   bool
	written    []string
	sql        bool
}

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
	var name, language, source, sqlBody, definition string
	var inputCount int
	var argumentNames, argumentModes []string
	if _, err := pgx.ForEachRow(rows, []any{&name, &language, &source, &sqlBody, &definition, &inputCount, &argumentNames, &argumentModes}, func() error {
		statements, writes, err := bodyStatements(language, source, sqlBody, definition)
		held := found[name]
		if err != nil {
			held.err = fmt.Errorf("read the body of the function %s: %w", name, err)
		}
		inputs, variadic := inputArguments(inputCount, argumentNames, argumentModes)
		held.bodies = append(held.bodies, body{statements: statements, inputs: inputs, variadic: variadic, written: writes, sql: language == "sql"})
		found[name] = held
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the bodies of the database's own functions: %w", err)
	}
	for name, held := range found {
		held.argumentRows = rowsOfArguments(held, found)
		found[name] = held
	}
	return found, nil
}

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

func loadColumns(ctx context.Context, q querier) (relations, functions map[string][]string, scalar, aggregates map[string]bool, err error) {
	read := func(sql string) (map[string][]string, map[string]bool, error) {
		rows, err := q.Query(ctx, sql)
		if err != nil {
			return nil, nil, fmt.Errorf("read the columns of the database's relations and functions: %w", err)
		}
		columns, none := map[string][]string{}, map[string]bool{}
		var name string
		var names []string
		if _, err := pgx.ForEachRow(rows, []any{&name, &names}, func() error {
			columns[name] = append(columns[name], names...)
			if len(names) == 0 {
				none[name] = true
			}
			return nil
		}); err != nil {
			return nil, nil, fmt.Errorf("read the columns of the database's relations and functions: %w", err)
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
