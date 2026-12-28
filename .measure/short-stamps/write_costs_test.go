package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	writeCostsCasesEnv    = "DISPATCH_WRITE_COSTS"
	writeCostsVariantsEnv = "DISPATCH_WRITE_COSTS_VARIANTS"
	// writeCostsByFunctionEnv, where it is set, makes one request after the first instead of five, and prints what it cost
	// by function, by table and by statement. The counting slows the request, so no such time is one of the measurement.
	writeCostsByFunctionEnv = "DISPATCH_WRITE_COSTS_BY_FUNCTION"
	writeCostsTuples        = 14_000
)

const (
	// writeCostsRepeatsEnv is how many requests each variant times.
	writeCostsRepeatsEnv = "DISPATCH_WRITE_COSTS_REPEATS"
	// writeCostsFunctionsEnv, where it is set, names a file of functions that replace those of the database before the first
	// request, so that one binary times both forms.
	writeCostsFunctionsEnv = "DISPATCH_WRITE_COSTS_FUNCTIONS"
	// writeCostsPrivateEnv, where it is set, makes the requests while one project of the database is private to somebody else.
	writeCostsPrivateEnv = "DISPATCH_WRITE_COSTS_PRIVATE"
	// writeCostsWithoutEnv names what the stamps go without: their short way (short), or their short way and their generic plan
	// (plan), so that PostgreSQL plans their full way for each row.
	writeCostsWithoutEnv = "DISPATCH_WRITE_COSTS_WITHOUT"
	// writeCostsByStatementEnv, where it is set, prints what each statement of each repeat took, which slows the request a
	// little.
	writeCostsByStatementEnv = "DISPATCH_WRITE_COSTS_BY_STATEMENT"
	// writeCostsLeaveEnv names the database in which TestWriteCostsDocuments leaves its documents. Like each database that
	// storetest.CopyOf copies, it begins with dispatch_test_.
	writeCostsLeaveEnv = "DISPATCH_WRITE_COSTS_LEAVE"
	// writeCostsStandingEnv names a database that TestWriteCostsDocuments left. The cases of another build's documents edit those.
	writeCostsStandingEnv = "DISPATCH_WRITE_COSTS_STANDING"
	// writeCostsFillToEnv, where it is set, names the table at whose beginning TestWriteCostsDocuments stops the key fill.
	writeCostsFillToEnv = "DISPATCH_WRITE_COSTS_FILL_TO"
)

var writeCostsRepeats = writeCostsRepeatsOf(os.Getenv(writeCostsRepeatsEnv))

func writeCostsRepeatsOf(named string) int {
	repeats, err := strconv.Atoi(cmp.Or(named, "5"))
	if err != nil || repeats < 1 {
		panic(writeCostsRepeatsEnv + " is " + named + ", want a number above 0")
	}
	return repeats
}

// TestOrdinaryWriteCosts times whole requests through the mounted routes, with every project public unless
// writeCostsPrivateEnv is set. It judges no time. It fails where a request fails or a stated precondition does not hold.
//
// DISPATCH_WRITE_COSTS names the cases, with commas between them, or is all. DISPATCH_WRITE_COSTS_VARIANTS names the
// variants (writeCostsVariants) in the same way, and is as-built where it is unset. Each variant of a case has a
// database of its own and makes one request that it does not report before the repeats.
//
// It writes one JSON line for each repeat and one for each variant to the standard output. statements counts what the
// server sent, so also begin, commit and what installs the viewer. statements_ms adds up the times of statements that
// ran beside each other. The row counts include what the server wrote for the request after its answer. followed_ms is
// the time that work outside the request then took to bring the tuples of a session up to date.
//
// The file compiles on trees with and without row security, so it reaches the methods and tables of row security by
// name at run time.
//
//nolint:paralleltest // it times requests in wall-clock time, which tests beside it on the same server would stretch.
func TestOrdinaryWriteCosts(t *testing.T) {
	selected := os.Getenv(writeCostsCasesEnv)
	if selected == "" {
		t.Skipf("set %s to all, or to some of %s, to measure what ordinary writes cost, minutes of wall clock",
			writeCostsCasesEnv, writeCostsNames(writeCostsCases))
	}
	cases := writeCostsSelected(t, writeCostsCasesEnv, selected, writeCostsCases)
	variants := writeCostsVariants[:1]
	if named := os.Getenv(writeCostsVariantsEnv); named != "" {
		variants = writeCostsSelected(t, writeCostsVariantsEnv, named, writeCostsVariants)
	}
	for _, measured := range cases {
		t.Run(measured.name, func(t *testing.T) {
			for _, variant := range variants {
				t.Run(variant.name, func(t *testing.T) { writeCostsMeasure(t, measured, variant) })
			}
		})
	}
}

// TestWriteCostsDocuments leaves a database with the documents that writeCostsEdit changes. It writes them itself, or takes
// those of writeCostsStandingEnv, which another build wrote, and brings their database to this tree's schema with the key
// fill paused, as a release does. Where writeCostsFillToEnv is set, the key fill runs up to that table first.
//
//nolint:paralleltest // it runs alone, for the processes after it.
func TestWriteCostsDocuments(t *testing.T) {
	name := os.Getenv(writeCostsLeaveEnv)
	if name == "" {
		t.Skipf("set %s to the name of the database to leave", writeCostsLeaveEnv)
	}
	ctx := testwait.Context(t)
	var database *store.Store
	if os.Getenv(writeCostsStandingEnv) == "" {
		database = storetest.OpenFilled(t, writeCostsDocuments(t, writeCostsParagraphs, 0))
	} else {
		database = writeCostsStanding(t)
		if err := database.Migrate(ctx); err != nil {
			t.Fatalf("bring the documents to this tree's schema: %v", err)
		}
		if _, err := database.BuildSearchIndexes(ctx); err != nil {
			t.Fatalf("build the search indexes beside the documents: %v", err)
		}
		if _, err := database.RetireIndexes(ctx); err != nil {
			t.Fatalf("retire the indexes beside the documents: %v", err)
		}
		if table := os.Getenv(writeCostsFillToEnv); table != "" {
			writeCostsFillTo(t, database, table)
		}
		if writeCostsHasTable(t, database, "key_fill_control") {
			seedExec(t, database, "the pause of the key fill", `update key_fill_control set paused = true`)
		}
	}
	var source string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&source); err != nil {
		t.Fatalf("read the name of the documents' database: %v", err)
	}
	database.Pool.Close()
	admin, err := pgx.Connect(ctx, os.Getenv(storetest.DatabaseURLEnv))
	if err != nil {
		t.Fatalf("connect beside the documents' database: %v", err)
	}
	defer admin.Close(context.Background())
	testwait.Until(t, "the documents' database has no session", func() (int64, bool) {
		var sessions int64
		if err := admin.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = $1`, source).Scan(&sessions); err != nil {
			t.Fatalf("count the sessions of the documents' database: %v", err)
		}
		return sessions, sessions == 0
	})
	if _, err := admin.Exec(ctx, `create database `+pgx.Identifier{name}.Sanitize()+` template `+pgx.Identifier{source}.Sanitize()+` strategy file_copy`); err != nil {
		t.Fatalf("leave the documents in %s: %v", name, err)
	}
}

// writeCostsStanding opens a copy of the database that writeCostsStandingEnv names.
func writeCostsStanding(t *testing.T) *store.Store {
	t.Helper()
	name := os.Getenv(writeCostsStandingEnv)
	if name == "" {
		t.Skipf("set %s to a database that TestWriteCostsDocuments left", writeCostsStandingEnv)
	}
	server, err := url.Parse(os.Getenv(storetest.DatabaseURLEnv))
	if err != nil {
		t.Fatalf("%s is no URL", storetest.DatabaseURLEnv)
	}
	server.Path = "/" + name
	database, err := store.Open(t.Context(), storetest.CopyOf(t, server.String()))
	if err != nil {
		t.Fatalf("open the copy of %s: %v", name, err)
	}
	t.Cleanup(database.Pool.Close)
	return database
}

// writeCostsFillTo runs the key fill until it has begun table and filled no row of it. The fill waits there for the lock on
// the table. A share lock takes no transaction id, for which the fill would wait before each table.
func writeCostsFillTo(t *testing.T, database *store.Store, table string) {
	t.Helper()
	filler, fills := writeCostsFiller(t, database)
	if !fills {
		t.Fatalf("this tree has no key fill to run up to %s", table)
	}
	ctx := testwait.Context(t)
	seedExec(t, database, "the key fill runs", `update key_fill_control set paused = false`)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds %s: %v", table, err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	for _, statement := range []string{`set local idle_in_transaction_session_timeout = 0`,
		`lock table ` + pgx.Identifier{"public", table}.Sanitize() + ` in share mode`} {
		if _, err := holder.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	filling, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- filler.FillKeys(filling, testServerLogger(t)) }()
	testwait.Until(t, "the key fill begins "+table, func() (bool, bool) {
		select {
		case err := <-ended:
			t.Fatalf("the key fill ended before it began %s: %v", table, err)
		default:
		}
		begun := countRows(t, database, `select count(*) from key_fills where table_name = $1 and started_at is not null`, table) == 1
		return begun, begun
	})
	stop()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("stop the key fill at %s: %v", table, err)
	}
	var done, left string
	if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(table_name, ' ' order by done_at) filter (where done_at is not null), ''),
		coalesce(string_agg(table_name, ' ') filter (where done_at is null and table_name <> $1), '') from key_fills`, table).Scan(&done, &left); err != nil {
		t.Fatalf("read what the key fill has done before %s: %v", table, err)
	}
	if left != "" {
		t.Fatalf("the key fill began %s and had not ended %s", table, left)
	}
	fmt.Printf("KEY FILL begins %s after %s\n", table, done)
}

type writeCostsCase struct {
	name string
	open func(t *testing.T, trace *writeCostsTrace) writeCostsRun
}

func (c writeCostsCase) called() string { return c.name }

const writeCostsParagraphs = 1000

var writeCostsCases = []writeCostsCase{
	{name: "session-first-use", open: writeCostsFirstUse},
	{name: "session-first-project", open: writeCostsFirstProject},
	{name: "edit-1000-blocks-809kb", open: writeCostsEdit(1000, 809_000, 1, "")},
	{name: "edit-75-blocks-58kb", open: writeCostsEdit(75, 58_000, 1, "")},
	{name: "edit-one-of-1000-blocks", open: writeCostsEdit(writeCostsParagraphs, 0, 1, "")},
	{name: "edit-all-of-1000-blocks", open: writeCostsEdit(writeCostsParagraphs, 0, writeCostsParagraphs, "")},
	{name: "old-edit-one-of-1000-blocks", open: writeCostsEdit(writeCostsParagraphs, 0, 1, writeCostsPaused)},
	{name: "old-edit-100-of-1000-blocks", open: writeCostsEdit(writeCostsParagraphs, 0, 100, writeCostsPaused)},
	{name: "old-edit-all-of-1000-blocks", open: writeCostsEdit(writeCostsParagraphs, 0, writeCostsParagraphs, writeCostsPaused)},
	{name: "nodes-filled-edit-all-of-1000-blocks", open: writeCostsEdit(writeCostsParagraphs, 0, writeCostsParagraphs, writeCostsAtTuples)},
	{name: "create-23-blocks", open: writeCostsCreate(23)},
	{name: "create-169-blocks", open: writeCostsCreate(169)},
	{name: "create-1000-blocks", open: writeCostsCreate(writeCostsParagraphs)},
	{name: "comment", open: writeCostsComment},
	{name: "comment-with-three-links", open: writeCostsLinkingComment},
	{name: "message", open: writeCostsMessage},
}

// A writeCostsVariant is a case with each trigger off for which triggers, a condition on pg_trigger t and pg_class c,
// holds. The conditions name what a tree may not have.
type writeCostsVariant struct{ name, triggers string }

func (v writeCostsVariant) called() string { return v.name }

var writeCostsVariants = []writeCostsVariant{
	{name: "as-built"},
	{name: "without-row-security", triggers: `starts_with(t.tgname::text, 'zz_row_security_')`},
	{name: "without-graph-row-security",
		triggers: `starts_with(t.tgname::text, 'zz_row_security_') and c.relname in ('graph_nodes', 'graph_tuples')`},
	{name: "without-mark-source", triggers: `t.tgfoid = to_regproc('public.comment_list_mark_source_capture')::oid`},
}

func writeCostsNames[T interface{ called() string }](all []T) string {
	names := make([]string, len(all))
	for index, one := range all {
		names[index] = one.called()
	}
	return strings.Join(names, ", ")
}

func writeCostsSelected[T interface{ called() string }](t *testing.T, variable, list string, all []T) []T {
	t.Helper()
	if list == "all" {
		return all
	}
	var selected []T
	for name := range strings.SplitSeq(list, ",") {
		index := slices.IndexFunc(all, func(one T) bool { return one.called() == name })
		if index < 0 {
			t.Fatalf("%s names %q, want all or some of %s", variable, name, writeCostsNames(all))
		}
		selected = append(selected, all[index])
	}
	return selected
}

// A writeCostsRun is a case on its database, with everything written that its requests need. Run 0 is the one that is
// not reported.
type writeCostsRun struct {
	handler  http.Handler
	database *store.Store
	status   int
	// fills is the state of the key fill where it is not done: writeCostsPaused or writeCostsAtTuples.
	fills string
	// ready, where a case has one, writes or checks what must hold just before the request of run.
	ready   func(t *testing.T, run int)
	request func(t *testing.T, run int) *http.Request
	// missing, where a case has one, says what the request of run left unwritten though it answered status.
	missing func(t *testing.T, run int, response *httptest.ResponseRecorder) string
}

type writeCostsRecord struct {
	Case              string  `json:"case"`
	Variant           string  `json:"variant"`
	TriggersOff       int     `json:"triggers_off"`
	Repeat            int     `json:"repeat"`
	Status            int     `json:"status"`
	ElapsedMS         float64 `json:"elapsed_ms"`
	Statements        int     `json:"statements"`
	StatementsMS      float64 `json:"statements_ms"`
	FollowedMS        float64 `json:"followed_ms"`
	NodeRows          int64   `json:"graph_nodes"`
	TupleRows         int64   `json:"graph_tuples"`
	BlockTextRows     int64   `json:"document_block_texts"`
	EventRows         int64   `json:"events"`
	LinkRows          int64   `json:"block_refs"`
	PrivateProjects   int64   `json:"private_projects"`
	Roles             string  `json:"roles"`
	KeyFills          string  `json:"key_fills"`
	ShortStamps       int64   `json:"short_stamps"`
	ServerVersion     string  `json:"server_version"`
	Fsync             string  `json:"fsync"`
	SynchronousCommit string  `json:"synchronous_commit"`
}

func writeCostsMeasure(t *testing.T, measured writeCostsCase, variant writeCostsVariant) {
	if variant.triggers != "" && len(writeCostsTriggers(t, storetest.Open(t).Pool, variant.triggers)) == 0 {
		writeCostsPrint(t, map[string]any{"case": measured.name, "variant": variant.name,
			"not_measured": "this tree has none of the variant's triggers"})
		return
	}
	trace := &writeCostsTrace{}
	run := measured.open(t, trace)
	record := writeCostsRecord{Case: measured.name, Variant: variant.name, KeyFills: "none on this tree"}
	if file := os.Getenv(writeCostsFunctionsEnv); file != "" {
		functions, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		seedExec(t, run.database, "the functions of "+file, string(functions))
	}
	if without := os.Getenv(writeCostsWithoutEnv); without != "" {
		seedExec(t, run.database, "the stamps without their short way", writeCostsFullWay)
		if without == "plan" {
			seedExec(t, run.database, "the stamps with a plan for each row", writeCostsPlanEachRow)
		}
	}
	if os.Getenv(writeCostsPrivateEnv) != "" {
		writeCostsHide(t, run)
	}
	record.PrivateProjects = countRows(t, run.database, `select count(*) from projects where visibility <> 'public'`)
	seedExec(t, run.database, "the note of each request's role", writeCostsRoleNote)
	record.ShortStamps = countRows(t, run.database, `select count(*) from pg_proc where proname::text like '%\_row\_security\_stamp' and strpos(prosrc, '<<plain>>') > 0`)
	if writeCostsHasTable(t, run.database, "key_fills") {
		record.KeyFills = cmp.Or(run.fills, "done")
	}
	if err := run.database.Pool.QueryRow(t.Context(), `select current_setting('server_version'), current_setting('fsync'),
		current_setting('synchronous_commit')`).Scan(&record.ServerVersion, &record.Fsync, &record.SynchronousCommit); err != nil {
		t.Fatalf("read the server's settings: %v", err)
	}
	if variant.triggers != "" {
		if err := pgx.BeginFunc(t.Context(), run.database.Pool, func(tx pgx.Tx) error {
			triggers := writeCostsTriggers(t, tx, variant.triggers)
			record.TriggersOff = len(triggers)
			return writeCostsSwitchOff(t.Context(), tx, triggers)
		}); err != nil {
			t.Fatalf("switch the triggers of %s off: %v", variant.name, err)
		}
	}
	var took []time.Duration
	failed := 0
	byFunction, repeats := os.Getenv(writeCostsByFunctionEnv) != "", writeCostsRepeats
	if byFunction {
		repeats = 1
	}
	for index := range repeats + 1 {
		if run.ready != nil {
			run.ready(t, index)
		}
		writeCostsRequireFill(t, run.database, run.fills == "")
		awaitQuietDatabase(t, run.database, false)
		seedExec(t, run.database, "no role before the request", `truncate measured_roles`)
		before := writeCostsRows(t, run.database)
		request, response := run.request(t, index), httptest.NewRecorder()
		named := byFunction && index == 1
		var counted map[string]writeCostsCounter
		if named {
			counted, trace.texts = writeCostsCounters(t, run.database), map[string]writeCostsTotal{}
		}
		byStatement := os.Getenv(writeCostsByStatementEnv) != "" && index != 0
		if byStatement {
			trace.texts = map[string]writeCostsTotal{}
		}
		trace.start()
		began := time.Now()
		run.handler.ServeHTTP(response, request)
		elapsed := time.Since(began)
		statements, spent := trace.stop()
		awaitQuietDatabase(t, run.database, false)
		after := writeCostsRows(t, run.database)
		if err := run.database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(distinct role, ' ' order by role), '') from measured_roles`).Scan(&record.Roles); err != nil {
			t.Fatalf("read the roles of run %d: %v", index, err)
		}
		if named {
			writeCostsPrintCounters(t, record, counted, writeCostsCounters(t, run.database), trace.texts)
			trace.texts = nil
		}
		if byStatement {
			for text, total := range trace.texts {
				writeCostsPrint(t, writeCostsCounter{Case: record.Case, Variant: record.Variant, Repeat: index,
					SQL: fmt.Sprintf("%.6000s", text), Calls: total.calls, TotalMS: readMilliseconds(total.spent)})
			}
			trace.texts = nil
		}
		var fault string
		if response.Code != run.status {
			fault = fmt.Sprintf("answered %d %.500s, want %d", response.Code, response.Body.String(), run.status)
		} else if run.missing != nil {
			fault = run.missing(t, index, response)
		}
		followed := writeCostsFollow(t, run.database)
		if fault != "" {
			t.Errorf("%s, %s, run %d after %s: the request %s", measured.name, variant.name, index, elapsed, fault)
		}
		if index == 0 {
			continue
		}
		record.Repeat, record.Status = index, response.Code
		record.ElapsedMS, record.FollowedMS = readMilliseconds(elapsed), readMilliseconds(followed)
		record.Statements, record.StatementsMS = statements, readMilliseconds(spent)
		record.NodeRows, record.TupleRows = after[0]-before[0], after[1]-before[1]
		record.BlockTextRows, record.EventRows, record.LinkRows = after[2]-before[2], after[3]-before[3], after[4]-before[4]
		writeCostsPrint(t, record)
		if fault != "" {
			failed++
			continue
		}
		took = append(took, elapsed)
	}
	summary := map[string]any{"case": measured.name, "variant": variant.name, "triggers_off": record.TriggersOff,
		"repeats": repeats, "failed": failed}
	if len(took) != 0 {
		slices.Sort(took)
		summary["min_ms"], summary["max_ms"] = readMilliseconds(took[0]), readMilliseconds(took[len(took)-1])
		summary["median_ms"] = readMilliseconds((took[(len(took)-1)/2] + took[len(took)/2]) / 2)
	}
	writeCostsPrint(t, summary)
}

func writeCostsPrint(t *testing.T, line any) {
	t.Helper()
	encoded, err := json.Marshal(line)
	if err != nil {
		t.Fatalf("encode a measurement: %v", err)
	}
	fmt.Printf("%s\n", encoded)
}

type writeCostsTrace struct {
	mu         sync.Mutex
	counting   bool
	statements int
	spent      time.Duration
	// texts holds the time of each statement by its text, in a run that names them, and is nil in every other run.
	texts map[string]writeCostsTotal
}

type writeCostsBegan struct{}

func (c *writeCostsTrace) start() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counting, c.statements, c.spent = true, 0, 0
}

func (c *writeCostsTrace) stop() (statements int, spent time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counting = false
	return c.statements, c.spent
}

func (c *writeCostsTrace) sent(ctx context.Context, statements int) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.counting {
		return ctx
	}
	c.statements += statements
	return context.WithValue(ctx, writeCostsBegan{}, time.Now())
}

func (c *writeCostsTrace) answered(ctx context.Context) {
	began, sent := ctx.Value(writeCostsBegan{}).(time.Time)
	c.mu.Lock()
	defer c.mu.Unlock()
	if sent && c.counting {
		c.spent += time.Since(began)
	}
}

func (c *writeCostsTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return c.named(c.sent(ctx, 1), data.SQL)
}

func (c *writeCostsTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	c.answered(ctx)
	c.note(ctx, "")
}

func (c *writeCostsTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	return c.named(c.sent(ctx, data.Batch.Len()), "")
}

func (c *writeCostsTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	c.note(ctx, data.SQL)
}

func (c *writeCostsTrace) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	c.answered(ctx)
	c.note(ctx, "(the end of a batch)")
}

// writeCostsSent is a query or a batch on its way. last is when the answer before the next one arrived.
type writeCostsSent struct {
	sql  string
	last time.Time
}

type writeCostsSentKey struct{}

// named keeps the text of what was sent, for note. It does nothing in a run that is only timed.
func (c *writeCostsTrace) named(ctx context.Context, sql string) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.counting || c.texts == nil {
		return ctx
	}
	return context.WithValue(ctx, writeCostsSentKey{}, &writeCostsSent{sql: sql, last: time.Now()})
}

// note adds the time since the answer before this one to the statement's text. The answers of a batch arrive in the
// order in which the server runs its statements, so that is the statement's own time.
func (c *writeCostsTrace) note(ctx context.Context, sql string) {
	sent, held := ctx.Value(writeCostsSentKey{}).(*writeCostsSent)
	if !held {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.counting || c.texts == nil {
		return
	}
	now := time.Now()
	text := strings.Join(strings.Fields(cmp.Or(sql, sent.sql)), " ")
	total := c.texts[text]
	total.calls, total.spent = total.calls+1, total.spent+now.Sub(sent.last)
	c.texts[text], sent.last = total, now
}

type writeCostsTotal struct {
	calls int64
	spent time.Duration
}

type writeCostsCounter struct {
	Case     string  `json:"case"`
	Variant  string  `json:"variant"`
	Function string  `json:"function,omitempty"`
	Table    string  `json:"table,omitempty"`
	SQL      string  `json:"statement,omitempty"`
	Repeat   int     `json:"repeat,omitempty"`
	Calls    int64   `json:"calls,omitempty"`
	SelfMS   float64 `json:"self_ms,omitempty"`
	TotalMS  float64 `json:"total_ms,omitempty"`
	Inserted int64   `json:"inserted,omitempty"`
	Updated  int64   `json:"updated,omitempty"`
	Deleted  int64   `json:"deleted,omitempty"`
}

// writeCostsStatsDelay is longer than the 10 seconds for which an idle server process can keep its counts to itself.
const writeCostsStatsDelay = 11 * time.Second

// writeCostsCounters reads what the functions of the database cost so far and what its tables took.
func writeCostsCounters(t *testing.T, database *store.Store) map[string]writeCostsCounter {
	t.Helper()
	if countRows(t, database, `select count(*) from pg_settings where name = 'track_functions' and setting = 'all'`) != 1 {
		t.Fatalf("%s is set, but the server does not count its functions: set track_functions to all first", writeCostsByFunctionEnv)
	}
	time.Sleep(writeCostsStatsDelay)
	rows, err := database.Pool.Query(t.Context(), `
		select funcid::regprocedure::text, '', calls, self_time, total_time, 0::bigint, 0::bigint, 0::bigint from pg_stat_user_functions
		union all
		select '', relname::text, 0, 0, 0, n_tup_ins, n_tup_upd, n_tup_del from pg_stat_user_tables`)
	if err != nil {
		t.Fatalf("read what the functions and the tables counted: %v", err)
	}
	counters := map[string]writeCostsCounter{}
	var read writeCostsCounter
	if _, err := pgx.ForEachRow(rows, []any{&read.Function, &read.Table, &read.Calls, &read.SelfMS, &read.TotalMS,
		&read.Inserted, &read.Updated, &read.Deleted}, func() error {
		counters[read.Function+"\x00"+read.Table] = read
		return nil
	}); err != nil {
		t.Fatalf("read what the functions and the tables counted: %v", err)
	}
	return counters
}

const writeCostsStatements = 25

func writeCostsPrintCounters(t *testing.T, record writeCostsRecord, before, after map[string]writeCostsCounter, texts map[string]writeCostsTotal) {
	t.Helper()
	for key, now := range after {
		then := before[key]
		now.Case, now.Variant = record.Case, record.Variant
		now.Calls, now.SelfMS, now.TotalMS = now.Calls-then.Calls, now.SelfMS-then.SelfMS, now.TotalMS-then.TotalMS
		now.Inserted, now.Updated, now.Deleted = now.Inserted-then.Inserted, now.Updated-then.Updated, now.Deleted-then.Deleted
		if now.Calls != 0 || now.Inserted != 0 || now.Updated != 0 || now.Deleted != 0 {
			writeCostsPrint(t, now)
		}
	}
	slowest := slices.SortedFunc(maps.Keys(texts), func(a, b string) int { return cmp.Compare(texts[b].spent, texts[a].spent) })
	for _, text := range slowest[:min(len(slowest), writeCostsStatements)] {
		writeCostsPrint(t, writeCostsCounter{Case: record.Case, Variant: record.Variant, SQL: fmt.Sprintf("%.400s", text),
			Calls: texts[text].calls, TotalMS: readMilliseconds(texts[text].spent)})
	}
}

func writeCostsRows(t *testing.T, database *store.Store) [5]int64 {
	t.Helper()
	var rows [5]int64
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from graph_nodes), (select count(*) from graph_tuples),
		(select count(*) from document_block_texts), (select count(*) from events), (select count(*) from block_refs)`).
		Scan(&rows[0], &rows[1], &rows[2], &rows[3], &rows[4]); err != nil {
		t.Fatalf("count the rows of the measured tables: %v", err)
	}
	return rows
}

func writeCostsHasTable(t *testing.T, database *store.Store, name string) bool {
	t.Helper()
	return countRows(t, database, `select count(*) from pg_class where oid = to_regclass('public.' || $1::text)`, name) == 1
}

type writeCostsTrigger struct{ table, name, mode string }

func writeCostsTriggers(t *testing.T, q store.Queryer, condition string) []writeCostsTrigger {
	t.Helper()
	rows, err := q.Query(t.Context(), `
		select format('public.%I', c.relname), quote_ident(t.tgname), t.tgenabled::text
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and t.tgparentid = 0 and t.tgenabled <> 'D'
			and (`+condition+`)
		order by c.relname, t.tgname`)
	if err != nil {
		t.Fatalf("list the triggers where %s: %v", condition, err)
	}
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (writeCostsTrigger, error) {
		var trigger writeCostsTrigger
		err := row.Scan(&trigger.table, &trigger.name, &trigger.mode)
		return trigger, err
	})
	if err != nil {
		t.Fatalf("list the triggers where %s: %v", condition, err)
	}
	return triggers
}

func writeCostsSwitchOff(ctx context.Context, tx pgx.Tx, triggers []writeCostsTrigger) error {
	for _, trigger := range triggers {
		if _, err := tx.Exec(ctx, `alter table `+trigger.table+` disable trigger `+trigger.name); err != nil {
			return fmt.Errorf("switch %s of %s off: %w", trigger.name, trigger.table, err)
		}
	}
	return nil
}

func writeCostsSwitchOn(ctx context.Context, tx pgx.Tx, triggers []writeCostsTrigger) error {
	for _, trigger := range triggers {
		enable := map[string]string{"O": "enable", "A": "enable always", "R": "enable replica"}[trigger.mode]
		if _, err := tx.Exec(ctx, `alter table `+trigger.table+` `+enable+` trigger `+trigger.name); err != nil {
			return fmt.Errorf("switch %s of %s on: %w", trigger.name, trigger.table, err)
		}
	}
	return nil
}

type writeCostsKeyFiller interface {
	FillKeys(ctx context.Context, log *slog.Logger) error
	KeyFillsDone(ctx context.Context) (bool, error)
}

func writeCostsFiller(t *testing.T, database *store.Store) (filler writeCostsKeyFiller, fills bool) {
	t.Helper()
	if !writeCostsHasTable(t, database, "key_fills") {
		return nil, false
	}
	filler, fills = any(database).(writeCostsKeyFiller)
	if !fills {
		t.Fatal("this tree has key_fills, but its Store does not have FillKeys and KeyFillsDone as writeCostsKeyFiller states them")
	}
	return filler, true
}

func writeCostsFill(t *testing.T, database *store.Store) {
	t.Helper()
	if filler, fills := writeCostsFiller(t, database); fills {
		if err := filler.FillKeys(testwait.Context(t), testServerLogger(t)); err != nil {
			t.Fatalf("fill the stored keys: %v", err)
		}
	}
}

func writeCostsRequireFill(t *testing.T, database *store.Store, want bool) {
	t.Helper()
	if filler, fills := writeCostsFiller(t, database); fills {
		if done, err := filler.KeyFillsDone(t.Context()); err != nil || done != want {
			t.Fatalf("before the clock starts the key fills are done: %t (%v), want %t", done, err, want)
		}
	}
}

type writeCostsTupleDrainer interface {
	DrainSessionTuplesInBackground(ctx context.Context, log *slog.Logger, c clock.Clock, wait func(time.Duration, int64) time.Duration) error
}

func writeCostsFollow(t *testing.T, database *store.Store) time.Duration {
	t.Helper()
	const marks = `select count(*) from session_tuple_marks`
	if !writeCostsHasTable(t, database, "session_tuple_marks") || countRows(t, database, marks) == 0 {
		return 0
	}
	drainer, drains := any(database).(writeCostsTupleDrainer)
	if !drains {
		t.Fatal("this tree has session_tuple_marks, but its Store does not have DrainSessionTuplesInBackground as writeCostsTupleDrainer states it")
	}
	began := time.Now()
	atOnce := func(time.Duration, int64) time.Duration { return 0 }
	if err := drainer.DrainSessionTuplesInBackground(testwait.Context(t), testServerLogger(t), clock.Real(), atOnce); err != nil {
		t.Fatalf("bring the tuples of the marked sessions up to date: %v", err)
	}
	took := time.Since(began)
	if left := countRows(t, database, marks); left != 0 {
		t.Fatalf("%d sessions still have a mark after their tuples were brought up to date", left)
	}
	return took
}

func writeCostsSession(run int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", run) }

// writeCostsNamedSessions holds one session for each run, which nothing used yet and 14,000 tuples name. The product
// writes the first tuple of each session and the node of its source. The others are copies of those rows, with the
// triggers off, so they hold the stored keys that this tree gives them. Each source has one tuple to each session,
// and a copied source is a node without a comment.
func writeCostsNamedSessions(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: "api sessions that nothing used and 14,000 tuples each name (writeCostsNamedSessions)",
		Fill: func(ctx context.Context, database *store.Store) error {
			writeCostsFill(t, database)
			handler, _, _, stop := newStoppableTestServer(t, testServerOptions{store: database})
			defer stop()
			issue := createInteractionIssue(t, handler, brokerTestProject, "An issue that the sessions write on", "A spec.\n")
			comment := writeCostsPost(t, handler, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "A comment."})
			stop()
			sessions := make([]string, writeCostsRepeats+1)
			for run := range sessions {
				sessions[run] = writeCostsSession(run)
			}
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					for _, session := range sessions {
						if err := graphstore.QueueAuthored(b, graphstore.KindComment, comment,
							model.Actor{Kind: "session", ID: session}, time.Now(), graphstore.NoEvent); err != nil {
							return err
						}
					}
					return nil
				})
			}); err != nil {
				return fmt.Errorf("write the first tuple of each session: %w", err)
			}
			nodeColumns, nodeValues := writeCostsColumns(t, database, "graph_nodes")
			tupleColumns, tupleValues := writeCostsColumns(t, database, "graph_tuples")
			const source = `jsonb_build_object($2::text, md5('write-costs-source-' || n)::uuid::text)`
			if err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
				triggers := writeCostsTriggers(t, tx, `c.relname in ('graph_nodes', 'graph_tuples')`)
				if err := writeCostsSwitchOff(ctx, tx, triggers); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into graph_nodes (`+nodeColumns+`) select `+nodeValues+`
					from graph_nodes origin cross join generate_series(2, $1::int) n cross join lateral jsonb_populate_record(origin, `+source+`) copied
					where origin.kind = 'comment' and origin.id = $3`, writeCostsTuples, "id", comment); err != nil {
					return fmt.Errorf("copy the node of the first source: %w", err)
				}
				if _, err := tx.Exec(ctx, `insert into graph_tuples (`+tupleColumns+`) select `+tupleValues+`
					from graph_tuples origin cross join generate_series(2, $1::int) n cross join lateral jsonb_populate_record(origin, `+source+`) copied
					where origin.from_kind = 'comment' and origin.from_id = $3 and origin.to_kind = 'session' and origin.to_id = any($4::text[])`,
					writeCostsTuples, "from_id", comment, sessions); err != nil {
					return fmt.Errorf("copy the first tuple of each session: %w", err)
				}
				return writeCostsSwitchOn(ctx, tx, triggers)
			}); err != nil {
				return err
			}
			for _, table := range []string{"graph_nodes", "graph_tuples"} {
				seedExec(t, database, "the statistics of "+table, `analyze public.`+table)
			}
			return nil
		},
	}
}

// writeCostsColumns lists the columns of table that a copy of a row sets, and their values in the row copied.
func writeCostsColumns(t *testing.T, database *store.Store, table string) (columns, values string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select string_agg(quote_ident(attname), ', ' order by attnum), string_agg('copied.' || quote_ident(attname), ', ' order by attnum)
		from pg_attribute
		where attrelid = to_regclass('public.' || $1::text) and attnum > 0 and not attisdropped and attgenerated = '' and attname <> 'seq'`,
		table).Scan(&columns, &values); err != nil {
		t.Fatalf("list the columns of %s: %v", table, err)
	}
	return columns, values
}

type writeCostsSessions struct {
	*brokerTokenRig
	caller *brokerCaller
	// records is whether this tree has agent_sessions, which records a session's use and its project. A tree without
	// it ties the session to its person in session_owners, and stores no project of a session.
	records bool
}

func newWriteCostsSessions(t *testing.T, trace *writeCostsTrace) *writeCostsSessions {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{
		store: storetest.OpenFilled(t, writeCostsNamedSessions(t)), tracer: trace, settle: time.Hour,
	})
	sessions := &writeCostsSessions{brokerTokenRig: rig, caller: newBrokerCaller(t), records: writeCostsHasTable(t, rig.database, "agent_sessions")}
	for run := range writeCostsRepeats + 1 {
		unplaced, placed := personScopedTokenAnswer(sessions.caller.jkt), liveNamedToken(sessions.caller.jkt)
		unplaced.Session, placed.Session = writeCostsSession(run), writeCostsSession(run)
		rig.broker.Says("unplaced-"+unplaced.Session, unplaced)
		rig.broker.Says("placed-"+placed.Session, placed)
	}
	return sessions
}

// present authenticates the session of run with a broker's token, which is the request that records its use. An
// unplaced token acts for its person and is held to no project, and a placed one is held to one project.
func (s *writeCostsSessions) present(t *testing.T, token string, run int) *http.Request {
	t.Helper()
	return s.caller.presenting(t, http.MethodGet, "/api/v1/whoami", token+"-"+writeCostsSession(run), nil)
}

func (s *writeCostsSessions) used(t *testing.T, run int) int64 {
	t.Helper()
	if !s.records {
		return countRows(t, s.database, `select count(*) from session_owners where session_id = $1`, writeCostsSession(run))
	}
	return countRows(t, s.database, `select count(*) from agent_sessions where id = $1`, writeCostsSession(run))
}

func (s *writeCostsSessions) placed(t *testing.T, run int) int64 {
	t.Helper()
	if !s.records {
		return 0
	}
	return countRows(t, s.database, `select count(*) from agent_sessions where id = $1 and project_key is not null`, writeCostsSession(run))
}

func (s *writeCostsSessions) requireUnmeasured(t *testing.T, run int, used int64) {
	t.Helper()
	tuples := countRows(t, s.database, `select count(*) from graph_tuples where to_kind = 'session' and to_id = $1`, writeCostsSession(run))
	if got, placed := s.used(t, run), s.placed(t, run); tuples != writeCostsTuples || got != used || placed != 0 {
		t.Fatalf("before run %d the session has %d tuples, %d records of its use and %d of its project, want %d, %d and 0",
			run, tuples, got, placed, writeCostsTuples, used)
	}
}

func writeCostsFirstUse(t *testing.T, trace *writeCostsTrace) writeCostsRun {
	sessions := newWriteCostsSessions(t, trace)
	return writeCostsRun{
		handler: sessions.handler, database: sessions.database, status: http.StatusOK,
		ready:   func(t *testing.T, run int) { sessions.requireUnmeasured(t, run, 0) },
		request: func(t *testing.T, run int) *http.Request { return sessions.present(t, "unplaced", run) },
		missing: func(t *testing.T, run int, _ *httptest.ResponseRecorder) string {
			if used := sessions.used(t, run); used != 1 {
				return fmt.Sprintf("left %d records of the session's use, want 1", used)
			}
			return ""
		},
	}
}

// writeCostsFirstProject gives a project to a session that was used without one. Where the tree does not store a
// session's project, it times the same request, which then stores nothing for the session.
func writeCostsFirstProject(t *testing.T, trace *writeCostsTrace) writeCostsRun {
	sessions := newWriteCostsSessions(t, trace)
	for run := range writeCostsRepeats + 1 {
		if used := sessions.serve(sessions.present(t, "unplaced", run)); used.Code != http.StatusOK {
			t.Fatalf("use the session of run %d: %d %s", run, used.Code, used.Body.String())
		}
	}
	writeCostsFollow(t, sessions.database)
	return writeCostsRun{
		handler: sessions.handler, database: sessions.database, status: http.StatusOK,
		ready:   func(t *testing.T, run int) { sessions.requireUnmeasured(t, run, 1) },
		request: func(t *testing.T, run int) *http.Request { return sessions.present(t, "placed", run) },
		missing: func(t *testing.T, run int, _ *httptest.ResponseRecorder) string {
			if placed := sessions.placed(t, run); sessions.records && placed != 1 {
				return fmt.Sprintf("left %d records of the session's project, want 1", placed)
			}
			return ""
		},
	}
}

const (
	writeCostsProject       = "COSTS"
	writeCostsHiddenProject = "HIDDEN"
)

const writeCostsFullWay = `
	do $full$
	declare stamp record;
	begin
		for stamp in select pg_get_functiondef(oid) as definition from pg_proc
			where pronamespace = 'public'::regnamespace and proname::text like '%\_row\_security\_stamp' and strpos(prosrc, '<<plain>>') > 0
		loop
			execute regexp_replace(stamp.definition, '<<plain>>.*\nend plain;\n', '');
		end loop;
	end $full$`

const writeCostsPlanEachRow = `
	do $each$
	declare stamp record;
	begin
		for stamp in select oid::regprocedure as named from pg_proc
			where pronamespace = 'public'::regnamespace and proname::text like '%\_row\_security\_stamp'
				and 'plan_cache_mode=force_generic_plan' = any (proconfig)
		loop
			execute format('alter function %s set plan_cache_mode = force_custom_plan', stamp.named);
		end loop;
	end $each$`

// writeCostsRoleNote writes down the role that the transaction of each graph write got for its request, or none where it got
// none, as on a tree without row security.
const writeCostsRoleNote = `
	create table public.measured_roles (role text not null);
	create function public.measured_roles_note() returns trigger language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
	begin
		insert into public.measured_roles values (coalesce(nullif(current_setting('dispatch.request_role', true), ''), 'none'));
		return null;
	end $$;
	create trigger measured_roles_note after insert or update or delete on public.graph_tuples
		for each statement execute function public.measured_roles_note()`

// writeCostsHide adds a project with an issue, and makes it private to somebody who sends none of the requests. The documents
// stay in their public project. Row security goes on first, as the server requires before a project can be private.
func writeCostsHide(t *testing.T, run writeCostsRun) {
	t.Helper()
	if !writeCostsHasTable(t, run.database, "row_security_switch") {
		t.Fatalf("%s is set, but this tree has no row security", writeCostsPrivateEnv)
	}
	writeCostsPost(t, run.handler, "/api/v1/projects", map[string]any{"key": writeCostsHiddenProject, "name": "Hidden"})
	writeCostsPost(t, run.handler, "/api/v1/issues", map[string]any{
		"project": writeCostsHiddenProject, "title": "Hidden", "spec": "A spec that nobody else reads.\n", "force": true,
	})
	awaitQuietDatabase(t, run.database, false)
	seedExec(t, run.database, "row security on", `update row_security_switch set turned_on_at = clock_timestamp(), seen_at = null`)
	seedExec(t, run.database, "row security seen", `update row_security_switch set seen_at = clock_timestamp()`)
	seedExec(t, run.database, "a private project", `update projects set visibility = 'private', owner = 'bob' where key = $1`, writeCostsHiddenProject)
}

// newWriteCostsServer serves an empty database whose key fills are done. Its documents settle after the test, so no
// settlement runs beside a request.
func newWriteCostsServer(t *testing.T, trace *writeCostsTrace) (http.Handler, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	writeCostsFill(t, database)
	handler, traced, _ := newTestServer(t, testServerOptions{store: database, tracer: trace, settle: time.Hour})
	writeCostsPost(t, handler, "/api/v1/projects", map[string]any{"key": writeCostsProject, "name": "Write costs"})
	return handler, traced
}

// writeCostsPost creates what target creates and answers its key, or its id where it has no key.
func writeCostsPost(t *testing.T, handler http.Handler, target string, body map[string]any) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, target, body, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("POST %s before the clock starts: %d %.500s", target, response.Code, response.Body.String())
	}
	created := decodeBody[struct {
		Key string `json:"key"`
		ID  string `json:"id"`
	}](t, response)
	return cmp.Or(created.Key, created.ID)
}

func writeCostsIssues(t *testing.T, handler http.Handler, title string) []string {
	t.Helper()
	issues := make([]string, writeCostsRepeats+1)
	for run := range issues {
		issues[run] = writeCostsPost(t, handler, "/api/v1/issues", map[string]any{
			"project": writeCostsProject, "title": fmt.Sprintf("%s %d", title, run), "spec": "A spec.\n", "force": true,
		})
	}
	return issues
}

// writeCostsText is a document of paragraphs that each cite issue, one sentence each, or filled up to size bytes in
// all where size is not 0.
func writeCostsText(issue string, paragraphs, size int) string {
	filler := strings.Repeat("a save writes each block that its author changed and ", 20)
	var text strings.Builder
	for paragraph := range paragraphs {
		line := fmt.Sprintf("Paragraph %d cites dispatch://%s and creates a graph block.", paragraph, issue)
		if room := size/paragraphs - len(line) - len(" \n\n"); room > 0 {
			line += " " + filler[:room]
		}
		text.WriteString(line + "\n\n")
	}
	return text.String()
}

func writeCostsBlockTexts(t *testing.T, database *store.Store, artifact string) int64 {
	t.Helper()
	return countRows(t, database, `select count(*) from document_block_texts where artifact_id = $1`, artifact)
}

func writeCostsDocumentName(run int) string { return fmt.Sprintf("measured-%d.md", run) }

func writeCostsDocuments(t *testing.T, paragraphs, size int) storetest.Filled {
	t.Helper()
	return storetest.Filled{
		Key: fmt.Sprintf("api %d documents of %d paragraphs and %d bytes (writeCostsDocuments)", writeCostsRepeats+1, paragraphs, size),
		Fill: func(_ context.Context, database *store.Store) error {
			writeCostsFill(t, database)
			handler, _, _, stop := newStoppableTestServer(t, testServerOptions{store: database, settle: time.Hour})
			defer stop()
			writeCostsPost(t, handler, "/api/v1/projects", map[string]any{"key": writeCostsProject, "name": "Write costs"})
			for run, issue := range writeCostsIssues(t, handler, "Edited") {
				document := createIssueDocument(t, handler, issue, writeCostsDocumentName(run), writeCostsText(issue, paragraphs, size))
				if texts := writeCostsBlockTexts(t, database, document.ID); texts != int64(paragraphs) {
					return fmt.Errorf("the document of run %d has %d block texts, want %d", run, texts, paragraphs)
				}
			}
			seedExec(t, database, "the statistics of every table", `analyze`)
			return nil
		},
	}
}

const (
	// writeCostsPaused is the state of a release: no stored row has protection keys.
	writeCostsPaused = "is paused"
	// writeCostsAtTuples is the state in which the key fill has ended every table before graph_tuples.
	writeCostsAtTuples = "is at graph_tuples"
)

// writeCostsEdit gives the middle paragraphs of a document, changed of them, other words and a link to another issue. An edit
// of its first paragraph runs just before, so each measured request finds the document loaded, as it is while somebody works
// on it. Where fills is set, another build wrote the documents (writeCostsStandingEnv), and fills is the state of the key fill.
func writeCostsEdit(paragraphs, size, changed int, fills string) func(*testing.T, *writeCostsTrace) writeCostsRun {
	return func(t *testing.T, trace *writeCostsTrace) writeCostsRun {
		var standing *store.Store
		if fills != "" {
			standing = writeCostsStanding(t)
		} else {
			standing = storetest.OpenFilled(t, writeCostsDocuments(t, paragraphs, size))
		}
		handler, database, _ := newTestServer(t, testServerOptions{store: standing, tracer: trace, settle: time.Hour})
		documents, issues := make([]string, writeCostsRepeats+1), make([]string, writeCostsRepeats+1)
		for run := range documents {
			if err := database.Pool.QueryRow(t.Context(), `select id::text, issue_key from artifacts where name = $1`,
				writeCostsDocumentName(run)).Scan(&documents[run], &issues[run]); err != nil {
				t.Fatalf("find the document of run %d: %v", run, err)
			}
		}
		other := func(run int) string { return issues[(run+1)%len(issues)] }
		change := func(paragraph int, from, to string) map[string]any {
			return map[string]any{"op": "replace",
				"find": fmt.Sprintf("Paragraph %d %s", paragraph, from), "with": fmt.Sprintf("Paragraph %d %s", paragraph, to)}
		}
		relinked := func(run, paragraph int, from string) map[string]any {
			return change(paragraph, from+" dispatch://"+issues[run]+" and", "then cites dispatch://"+other(run)+" and")
		}
		loading := []map[string]any{change(0, "cites", "now cites")}
		measured := func(run int) []map[string]any {
			var changes []map[string]any
			first := (paragraphs - changed + 1) / 2
			for paragraph := first; paragraph < first+changed; paragraph++ {
				from := "cites"
				if paragraph == 0 {
					from = "now cites"
				}
				changes = append(changes, relinked(run, paragraph, from))
			}
			return changes
		}
		edit := func(t *testing.T, run int, ops []map[string]any) *http.Request {
			return newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+documents[run]+"/edits", map[string]any{"ops": ops}, "alice")
		}
		unwritten := func(t *testing.T, response *httptest.ResponseRecorder, ops []map[string]any) string {
			if edited := decodeBody[editArtifactResponse](t, response); edited.Applied != len(ops) || !edited.Changed || edited.Version == nil {
				return fmt.Sprintf("applied %d edits, changed the document: %t, and wrote a version: %t, want %d, true and true",
					edited.Applied, edited.Changed, edited.Version != nil, len(ops))
			}
			return ""
		}
		return writeCostsRun{
			handler: handler, database: database, status: http.StatusOK, fills: fills,
			ready: func(t *testing.T, run int) {
				if fills != "" && writeCostsHasTable(t, database, "key_fills") {
					var bare, filled, tuples int
					if err := database.Pool.QueryRow(t.Context(), writeCostsStoredKeys, documents[run]).Scan(&bare, &filled, &tuples); err != nil {
						t.Fatalf("read the keys of the document of run %d: %v", run, err)
					}
					wantBare, wantFilled := paragraphs, 0
					if fills == writeCostsAtTuples {
						wantBare, wantFilled = 0, paragraphs
					}
					if bare != wantBare || filled != wantFilled || tuples != 0 {
						t.Fatalf("the key fill %s, and the document of run %d has %d blocks without keys, %d with keys and %d tuples with keys, want %d, %d and 0",
							fills, run, bare, filled, tuples, wantBare, wantFilled)
					}
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, edit(t, run, loading))
				if response.Code != http.StatusOK {
					t.Fatalf("load the document of run %d with an edit: %d %.500s", run, response.Code, response.Body.String())
				}
				if fault := unwritten(t, response, loading); fault != "" {
					t.Fatalf("the edit that loads the document of run %d %s", run, fault)
				}
			},
			request: func(t *testing.T, run int) *http.Request { return edit(t, run, measured(run)) },
			missing: func(t *testing.T, run int, response *httptest.ResponseRecorder) string {
				changes := measured(run)
				if links := countRows(t, database, `select count(*) from block_refs where artifact_id = $1 and to_kind = 'issue' and to_id = $2`,
					documents[run], other(run)); links != int64(len(changes)) {
					return fmt.Sprintf("left %d links to %s, want %d", links, other(run), len(changes))
				}
				return unwritten(t, response, changes)
			},
		}
	}
}

// writeCostsStoredKeys counts the blocks of a document that have no keys on their row and their node, those that have them on
// both, and the tuples of its blocks that have them.
const writeCostsStoredKeys = `
	select count(*) filter (where b.project_key is null and n.subject_project is null and n.owner is null),
		count(*) filter (where b.project_key is not null and n.subject_project is not null),
		(select count(*) from document_blocks held join graph_tuples t on t.from_kind = held.node_kind and t.from_id = held.node_address
			where held.artifact_id = $1 and t.project_key is not null)
	from document_blocks b join graph_nodes n on n.kind = b.node_kind and n.id = b.node_address
	where b.artifact_id = $1`

func writeCostsCreate(paragraphs int) func(*testing.T, *writeCostsTrace) writeCostsRun {
	return func(t *testing.T, trace *writeCostsTrace) writeCostsRun {
		handler, database := newWriteCostsServer(t, trace)
		issues := writeCostsIssues(t, handler, "Written")
		return writeCostsRun{
			handler: handler, database: database, status: http.StatusCreated,
			request: func(t *testing.T, run int) *http.Request {
				return newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issues[run]+"/artifacts", map[string]any{
					"name": writeCostsDocumentName(run), "content": writeCostsText(issues[run], paragraphs, 0),
				}, "alice")
			},
			missing: func(t *testing.T, _ int, response *httptest.ResponseRecorder) string {
				created := decodeBody[struct {
					Artifact model.Artifact `json:"artifact"`
				}](t, response).Artifact
				if texts := writeCostsBlockTexts(t, database, created.ID); texts != int64(paragraphs) {
					return fmt.Sprintf("left %d block texts, want %d", texts, paragraphs)
				}
				return ""
			},
		}
	}
}

func writeCostsCommentRequest(t *testing.T, issue, body string) *http.Request {
	t.Helper()
	return newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, "alice")
}

func writeCostsComment(t *testing.T, trace *writeCostsTrace) writeCostsRun {
	handler, database := newWriteCostsServer(t, trace)
	issues := writeCostsIssues(t, handler, "Discussed")
	return writeCostsRun{
		handler: handler, database: database, status: http.StatusCreated,
		request: func(t *testing.T, run int) *http.Request {
			return writeCostsCommentRequest(t, issues[run], "The build passes on both machines.")
		},
	}
}

// writeCostsLinkingComment links to an issue, to its spec and to a comment on it.
func writeCostsLinkingComment(t *testing.T, trace *writeCostsTrace) writeCostsRun {
	handler, database := newWriteCostsServer(t, trace)
	issues, linked := writeCostsIssues(t, handler, "Discussed"), writeCostsIssues(t, handler, "Linked")
	comments := make([]string, len(linked))
	for run, issue := range linked {
		comments[run] = writeCostsPost(t, handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A comment to link to."})
	}
	return writeCostsRun{
		handler: handler, database: database, status: http.StatusCreated,
		request: func(t *testing.T, run int) *http.Request {
			return writeCostsCommentRequest(t, issues[run], fmt.Sprintf("See dispatch://%[1]s and dispatch://%[1]s/spec and dispatch://%[1]s/comment/%[2]s for the reasons.",
				linked[run], comments[run]))
		},
		missing: func(t *testing.T, _ int, response *httptest.ResponseRecorder) string {
			comment := decodeBody[model.Comment](t, response).ID
			if links := countRows(t, database, `select count(*) from refs where from_kind = 'comment' and from_id = $1`, comment); links != 3 {
				return fmt.Sprintf("left %d links of the comment, want 3", links)
			}
			return ""
		},
	}
}

// writeCostsMessage times the send up to its commit: no relay runs beside the server, so the answer waits for no
// delivery.
func writeCostsMessage(t *testing.T, trace *writeCostsTrace) writeCostsRun {
	handler, database := newWriteCostsServer(t, trace)
	return writeCostsRun{
		handler: handler, database: database, status: http.StatusCreated,
		request: func(t *testing.T, run int) *http.Request {
			return newDispatchRequest(t, http.MethodPost, "/api/v1/agents/"+writeCostsSession(run)+"/messages",
				map[string]any{"body": "Please check the build.", "delivery": "btw"}, "alice")
		},
	}
}
