package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The issue references read runs with JIT off and under the generic plan, whatever its session
// starts with (inClosureRead, closureSettings): stock Postgres starts every session at jit = on,
// under which JIT's compilation alone once took the read past its bound, and at
// plan_cache_mode = auto, under which the in statement was planned again on every call, 12.7 to
// 14.5 ms against 2.1 to 2.8 ms to run it on a sparse issue of a database ten times production's
// size. GET /api/v1/issues/{key}/references is served by a handler whose store is a pool of one
// connection whose sessions start at jit = on, so the session the route reads in and the session
// read after it are the one connection's, and a tracer on that pool records each statement the
// connection sends, in order (jitOnRoutes). The route answers 200; the statements of its closure,
// each starting with refs.ClosureTag, run in one transaction, whose first statement after its
// begin is the closure's one setting statement, before any other statement of the closure; and
// after the read the same session reads jit on and plan_cache_mode auto, so both settings were the
// transaction's alone.
//
// The negative controls: inClosureRead without its setting statement, under which the
// transaction's first statement after its begin is the budget's set_config of statement_timeout;
// the setting statement with its plan_cache_mode dropped, which this test names as the first
// statement and fails on; and the route running refs.Closure on the pool rather than inside
// inClosureRead, under which the closure's statements run in no transaction.
func TestTheIssueReferencesReadRunsWithJITOffAndTheGenericPlan(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	routes, jitOn, sent := jitOnRoutes(t, database, deps)
	if response := issueReferencesRequest(t, routes, issue.Key, ""); response.Code != http.StatusOK {
		t.Fatalf("references of %s on a session that starts at jit = on: status=%d body=%s, want 200", issue.Key, response.Code, response.Body.String())
	}
	first := sent.all()
	backend := jitOffTransactionBackend(t, first, closureJITOff)
	for _, setting := range []string{"set_config('jit', 'off', true)", "set_config('plan_cache_mode', 'force_generic_plan', true)"} {
		if !strings.Contains(closureSettings, setting) {
			t.Errorf("the closure read's setting statement is %q, which holds no %s", closureSettings, setting)
		}
	}
	requireSessionSettings(t, jitOn, backend, map[string]string{"jit": "on", "plan_cache_mode": "auto"})
}

// The references list read runs with JIT off whatever its session starts with
// (inReferencesListRead): its statement over graph_edges took 136.5 ms a call with JIT on and 21.6
// to 27.8 ms with JIT off. GET /api/v1/references is served as the issue references read is above,
// on one traced connection whose sessions start at jit = on (jitOnRoutes). A comment on one issue
// cites another, and the route reads ?to= the cited issue and ?from= the comment, each of which
// lists the comment's mention. Each read answers 200 with an edge; the statements of its list -
// its statement over graph_edges, and on the ?to= read its read of the excerpts stored on document
// mentions - run in one transaction, whose first statement after its begin is the list read's set
// local jit = off, before any other statement of the list; and after the read the same session
// reads jit on, so the setting was the transaction's alone. A page of the cited issue's Referenced
// by list and its count (listReferenceRowsV2, getReferenceRowCountV2), which run the list read's
// statement over graph_edges, run their own statements so too, each answering the comment's
// mention. The negative controls: inReferencesListRead without its set local jit = off, under
// which the transaction's first statement after its begin is the statement over graph_edges; and
// the route reading refs.Edges on the pool, under which that statement runs in no transaction; and
// a page or a count read on the pool, under which its statements run in no transaction.
func TestTheReferencesListReadRunsWithJITOff(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "CORE")
	createReferenceAPIProject(t, handler, "OPS")
	cited := createReferenceAPIIssue(t, handler, "CORE")
	citing := createReferenceAPIIssue(t, handler, "OPS")
	comment := createReferenceAPIComment(t, handler, citing.Key, "see dispatch://"+cited.Key)
	routes, jitOn, sent := jitOnRoutes(t, database, deps)
	for _, read := range []struct {
		name  string
		query url.Values
	}{
		{"to", url.Values{"to": {"dispatch://" + cited.Key}}},
		{"from", url.Values{"from": {"dispatch://" + citing.Key + "/comment/" + comment.ID}}},
	} {
		t.Run(read.name, func(t *testing.T) {
			before := len(sent.all())
			response := graphRequest(t, routes, read.query)
			if response.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/references?%s on a session that starts at jit = on: status=%d body=%s, want 200", read.query.Encode(), response.Code, response.Body.String())
			}
			if edges := decodeBody[model.GraphReferences](t, response).Edges; len(edges) == 0 {
				t.Fatalf("GET /api/v1/references?%s lists no edge, want the comment's mention: body=%s", read.query.Encode(), response.Body.String())
			}
			requireSessionJITOn(t, jitOn, jitOffTransactionBackend(t, sent.all()[before:], listJITOff))
		})
	}
	listed := url.Values{"to": {"dispatch://" + cited.Key}, "surface": {"header"}, "kind": {"mentions"}, "node_kind": {"block"}}.Encode()
	for _, read := range []struct {
		name, target string
		jitOff       jitOffRead
	}{
		{"a page of the Referenced by list", "/api/v2/reference-rows?" + listed, pageJITOff},
		{"the Referenced by list's count", "/api/v2/reference-row-count?" + listed, countJITOff},
	} {
		t.Run(read.name, func(t *testing.T) {
			before := len(sent.all())
			response := dispatchRequest(t, routes, http.MethodGet, read.target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s on a session that starts at jit = on: status=%d body=%s, want 200", read.target, response.Code, response.Body.String())
			}
			answer := decodeBody[struct {
				Items []json.RawMessage `json:"items"`
				Count int               `json:"count"`
			}](t, response)
			if len(answer.Items)+answer.Count != 1 {
				t.Fatalf("GET %s answers %s, want the comment's mention as its one row", read.target, response.Body.String())
			}
			requireSessionJITOn(t, jitOn, jitOffTransactionBackend(t, sent.all()[before:], read.jitOff))
		})
	}
}

// jitOnRoutes serves deps's routes on a store of one connection whose sessions start at jit = on,
// so a read the routes serve and a statement on the store after it run in the one session, and a
// tracer on that store records each statement the connection sends, in order. It answers the
// routes, the store and the tracer.
func jitOnRoutes(t *testing.T, database *store.Store, deps Deps) (http.Handler, *store.Store, *jitStatements) {
	t.Helper()
	sent := &jitStatements{}
	jitOn := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 1
		config.MinConns = 0
		config.MinIdleConns = 0
		config.ConnConfig.RuntimeParams["jit"] = "on"
		config.ConnConfig.Tracer = sent
	})
	deps.Store = jitOn
	routes := http.NewServeMux()
	served := register(routes, t.Context(), deps)
	served.referencesBound = testReferencesClosureBound
	// Registered after the one-connection store, so this server's wait runs before that store
	// closes.
	testcleanup.Add(t, served.waitBackground)
	return routes, jitOn, sent
}

// requireSessionSettings requires that the session of jitOn's one connection after a read is the
// read's own, backend readBackend, and that it reads each setting of want at the value its
// sessions start with, so that the read's settings were its transaction's alone.
func requireSessionSettings(t *testing.T, jitOn *store.Store, readBackend uint32, want map[string]string) {
	t.Helper()
	settings := make([]string, 0, len(want))
	for name := range want {
		settings = append(settings, name)
	}
	slices.Sort(settings)
	read := make([]any, len(settings)+1)
	values := make([]string, len(settings))
	columns := make([]string, len(settings))
	for index, name := range settings {
		read[index], columns[index] = &values[index], "current_setting('"+name+"')"
	}
	var backend int32
	read[len(settings)] = &backend
	if err := jitOn.Pool.QueryRow(context.Background(), "select "+strings.Join(columns, ", ")+", pg_backend_pid()").Scan(read...); err != nil {
		t.Fatalf("read %v on the pool after the read: %v", settings, err)
	}
	if uint32(backend) != readBackend {
		t.Fatalf("the session after the read is backend %d, want the read's own, backend %d", backend, readBackend)
	}
	for index, name := range settings {
		if values[index] != want[name] {
			t.Errorf("%s on the read's own session after the read reads %q, want %q, the value its sessions start with", name, values[index], want[name])
		}
	}
}

// requireSessionJITOn requires of the session after a read that it is the read's own and reads jit
// on, the value its sessions start with.
func requireSessionJITOn(t *testing.T, jitOn *store.Store, readBackend uint32) {
	t.Helper()
	requireSessionSettings(t, jitOn, readBackend, map[string]string{"jit": "on"})
}

// jitOffRead is a read a route runs with JIT off, as jitOffTransactionBackend finds it among the
// statements a pool's connections sent: name, the read as a failure names it; statement, whether
// one statement's SQL is the read's, and none, what a failure says of a route that sent none of
// them; jitOff, the setting the read's transaction sends first; and outside, what a statement of
// the read that ran in no transaction says of the route.
type jitOffRead struct {
	name, none, jitOff, outside string
	statement                   func(sql string) bool
}

// closureJITOff is the issue references read (inClosureRead): every statement of refs.Closure, and
// the one statement its transaction starts with, starts with refs.ClosureTag. That statement sets
// jit off and the generic plan together (closureSettings), so the read sends no statement of its
// own for the plan mode.
var closureJITOff = jitOffRead{
	name:      "the closure",
	none:      "none starting with refs.ClosureTag",
	jitOff:    closureSettings,
	outside:   "the route ran refs.Closure outside inClosureRead's transaction",
	statement: func(sql string) bool { return strings.HasPrefix(sql, refs.ClosureTag) },
}

// listJITOff is the references list read (inReferencesListRead), found by its two statements of its
// own: readEdgeRows's over graph_edges, which opens with `select` and then refs.EdgesTag, and
// StoredExcerptsOf's of the excerpts stored on document mentions, found by its head, which refs
// does not export, so it is written again here. The statements of the loaders refs.Edges runs for
// the far ends of its edges carry no tag and run after the first. Its setting carries no tag.
var listJITOff = jitOffRead{
	name:    "the list read",
	none:    "neither its statement over graph_edges nor its read of stored excerpts",
	jitOff:  "set local jit = off",
	outside: "the route read its edges or their stored excerpts outside inReferencesListRead's transaction",
	statement: func(sql string) bool {
		return strings.HasPrefix(sql, "select "+refs.EdgesTag) ||
			strings.HasPrefix(strings.TrimSpace(sql), "select r.from_id, coalesce(r.excerpt_block_id, ''), r.excerpt_text from refs r")
	},
}

// pageJITOff is a page of an issue's Referenced by list (listReferenceRowsV2), found by its two
// statements of its own over the links into the issue: the candidate read
// (refs.candidatesStatement), found by its head, which refs does not export, so it is written
// again here, and the whole read's statement over graph_edges, which checks the candidates and
// opens with `select` and then refs.EdgesTag.
var pageJITOff = jitOffRead{
	name:    "the page",
	none:    "neither its candidate read nor its statement over graph_edges",
	jitOff:  "set local jit = off",
	outside: "the route read the page outside listReferenceRowsV2's transaction",
	statement: func(sql string) bool {
		return strings.HasPrefix(sql, "select kind, from_kind, from_id, ref_key from (") ||
			strings.HasPrefix(sql, "select "+refs.EdgesTag)
	},
}

// countJITOff is the count of an issue's Referenced by list (getReferenceRowCountV2): the whole
// read's statement over graph_edges counting the rows, in the transaction of its own pipeline
// (refs.ReferencedByCount).
var countJITOff = jitOffRead{
	name:      "the count",
	none:      "its statement over graph_edges",
	jitOff:    "set local jit = off",
	outside:   "the route counted the list outside the count's own transaction",
	statement: func(sql string) bool { return strings.HasPrefix(sql, "select count(*) from (") },
}

// jitOffTransactionBackend requires of sent, every statement a pool's connections sent in order,
// that the statements of read ran on one backend in one transaction, and that the first statement
// of that transaction after its begin is read's setting of jit off. It answers that backend.
func jitOffTransactionBackend(t *testing.T, sent []jitStatement, read jitOffRead) uint32 {
	t.Helper()
	isRead := func(statement jitStatement) bool { return read.statement(statement.sql) }
	first := slices.IndexFunc(sent, isRead)
	if first < 0 {
		t.Fatalf("the route sent no statement of %s, %s:\n%s", read.name, read.none, jitStatementLines(sent))
	}
	backend := sent[first].backend
	begun, readBegun := -1, -1
	for index, statement := range sent {
		ofRead := isRead(statement)
		if statement.backend != backend {
			if ofRead {
				t.Fatalf("statement %d, of %s, ran on backend %d, and %s's first on backend %d:\n%s", index, read.name, statement.backend, read.name, backend, jitStatementLines(sent))
			}
			continue
		}
		switch {
		case strings.HasPrefix(statement.sql, "begin"):
			begun = index
		case statement.sql == "commit" || statement.sql == "rollback":
			begun = -1
		case !ofRead:
		case begun < 0:
			t.Fatalf("statement %d, of %s, ran in no transaction: %s, where nothing sets jit off for it:\n%s", index, read.name, read.outside, jitStatementLines(sent))
		case readBegun < 0:
			readBegun = begun
		case begun != readBegun:
			t.Fatalf("statement %d, of %s, ran in the transaction begun at statement %d, and %s's first in the one begun at statement %d, want one transaction:\n%s", index, read.name, begun, read.name, readBegun, jitStatementLines(sent))
		}
	}
	next := readBegun + 1
	for sent[next].backend != backend {
		next++
	}
	if sent[next].sql != read.jitOff {
		t.Fatalf("statement %d, the first of %s's transaction after its begin at statement %d, is %s, want %q, before any other statement of %s:\n%s", next, read.name, readBegun, shownSQL(sent[next].sql), read.jitOff, read.name, jitStatementLines(sent))
	}
	return backend
}

// jitStatement is one statement a connection sent: the backend it ran on and its SQL.
type jitStatement struct {
	backend uint32
	sql     string
}

// jitStatementLines is sent one to a line, each with its index and backend and its SQL
// (shownSQL), for a failure to show.
func jitStatementLines(sent []jitStatement) string {
	lines := make([]string, len(sent))
	for index, statement := range sent {
		lines[index] = fmt.Sprintf("%d backend %d: %s", index, statement.backend, shownSQL(statement.sql))
	}
	return shownLines(lines)
}

// shownSQL is sql quoted and cut to 120 bytes, for a failure to show.
func shownSQL(sql string) string {
	quoted := strconv.Quote(sql)
	if len(quoted) > 120 {
		quoted = quoted[:120] + "..."
	}
	return quoted
}

// jitStatements records each statement the connections of the pool it traces send, with the
// backend each ran on, in the order they started (pgx.QueryTracer), and each statement of a batch
// as its answer is read, which is the order the batch sent them in (pgx.BatchTracer).
type jitStatements struct {
	mu   sync.Mutex
	sent []jitStatement
}

func (b *jitStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent = append(b.sent, jitStatement{backend: conn.PgConn().PID(), sql: data.SQL})
	return ctx
}

func (b *jitStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b *jitStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (b *jitStatements) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent = append(b.sent, jitStatement{backend: conn.PgConn().PID(), sql: data.SQL})
}

func (b *jitStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// all is every statement b has recorded, in the order they started.
func (b *jitStatements) all() []jitStatement {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.sent)
}
