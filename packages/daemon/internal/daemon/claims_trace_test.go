package daemon

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// claimsTrace records statements, their arguments and the calling methods.
type claimsTrace struct {
	mu   sync.Mutex
	sent []tracedStatement
	// begun is the begin statement of the transaction open on each connection, by the PID of its
	// backend.
	begun map[uint32]string
}

// tracedStatement is one statement a traced pool sent.
type tracedStatement struct {
	SQL  string
	Args []any
	// PID is the backend of the connection the statement was sent on (pgconn.PgConn.PID).
	PID uint32
	// Begin is the begin statement of the transaction the statement was sent in, the last begin
	// sent on its connection before it (a begin is its own), and empty where the connection was
	// in no transaction. A read-only transaction's begin is a statement of its own; a write's is
	// the first statement of its opening batch, which the tracer records statement by statement.
	Begin string
	// Callers are the daemon's function frames at the moment pgx was called.
	Callers []string
}

func (c *claimsTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	var callers []string
	if claimsRelation.MatchString(data.SQL) {
		callers = claimsCallers()
	}
	c.record(conn, data.SQL, data.Args, conn.PgConn().TxStatus() == 'I', callers)
	return ctx
}

func (*claimsTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TraceBatchStart records each statement of a batch, a write's opening batch among them, whose
// first statement is the transaction's begin, as one statement sent.
func (c *claimsTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	idle := conn.PgConn().TxStatus() == 'I'
	for i, query := range data.Batch.QueuedQueries {
		var callers []string
		if claimsRelation.MatchString(query.SQL) {
			callers = claimsCallers()
		}
		c.record(conn, query.SQL, query.Arguments, idle && i == 0, callers)
	}
	return ctx
}

func (*claimsTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*claimsTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// record appends one statement sent on conn; the caller holds c.mu. idle is the connection's
// status as the server answered the last statement before it: idle, it is in no transaction,
// whatever begin it sent before. A batch reads it once, before its first statement.
func (c *claimsTrace) record(conn *pgx.Conn, sql string, args []any, idle bool, callers []string) {
	pid := conn.PgConn().PID()
	if c.begun == nil {
		c.begun = map[uint32]string{}
	}
	if idle {
		delete(c.begun, pid)
	}
	if sql == "begin" || strings.HasPrefix(sql, "begin ") {
		c.begun[pid] = sql
	}
	c.sent = append(c.sent, tracedStatement{SQL: sql, Args: slices.Clone(args), PID: pid, Begin: c.begun[pid], Callers: callers})
}

// mark is how many statements the trace holds: what a step sends is read from there (since).
func (c *claimsTrace) mark() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.sent)
}

// since is every statement sent from mark on, in the order sent.
func (c *claimsTrace) since(mark int) []tracedStatement {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sent[mark:])
}

// tracedStore is a store on dsn's database whose every statement trace sees.
func tracedStore(t *testing.T, dsn string, trace *claimsTrace) *store.Store {
	t.Helper()
	st, err := store.OpenGated(context.Background(), dsn, pg.Gate{}, trace)
	if err != nil {
		t.Fatalf("open the traced store: %v", err)
	}
	testpg.ForProject(st.Pool())
	t.Cleanup(st.Close)
	return st
}

// claimsRead is one statement that names claims and its recognized calling methods.
type claimsRead struct {
	tracedStatement
	methods []claimsMethod
}

// claimsMethod names one plan-tested method and the kind of read it sends.
type claimsMethod struct {
	key, kind string
}

// matches reports whether the method named by key is on the captured stack.
func (r claimsRead) matches(key string) bool {
	fields := strings.Fields(key)
	if len(fields) != 3 {
		return false
	}
	function := fields[1]
	if receiver, method, ok := strings.Cut(function, "."); ok {
		function = "(*" + receiver + ")." + method
	}
	want := "github.com/sjawhar/legion/daemon/" + fields[0] + "." + function
	return slices.ContainsFunc(r.Callers, func(frame string) bool {
		return frame == want || strings.HasPrefix(frame, want+".func")
	})
}

// is reports whether a recognized method on the stack has key.
func (r claimsRead) is(key string) bool {
	return slices.ContainsFunc(r.methods, func(method claimsMethod) bool { return method.key == key })
}

// ofKind reports whether every recognized method on the stack has kind.
func (r claimsRead) ofKind(kind string) bool {
	return len(r.methods) > 0 && !slices.ContainsFunc(r.methods, func(method claimsMethod) bool {
		return method.kind != kind
	})
}

func (r claimsRead) String() string {
	return fmt.Sprintf("%s with %v (callers: %v)", r.SQL, r.Args, r.Callers)
}

// claimsRelation recognizes the claims table in the statement forms these paths send.
// A comma needs a preceding FROM: pod_releases has a column named claims.
var claimsRelation = regexp.MustCompile(`(?is)(?:\b(?:from|join|using|update|into)\s+claims\b|\bfrom\b[^;]*,\s*claims\s+\w+)`)

// claimsCallers captures the complete stack, including inlined function frames. A full buffer
// may have omitted callers, so grow it until runtime.Callers says they all fit.
func claimsCallers() []string {
	size := 64
	for {
		pcs := make([]uintptr, size)
		n := runtime.Callers(2, pcs)
		if n == len(pcs) {
			size *= 2
			continue
		}
		frames := runtime.CallersFrames(pcs[:n])
		var callers []string
		for {
			frame, more := frames.Next()
			if strings.HasPrefix(frame.Function, "github.com/sjawhar/legion/daemon/") {
				callers = append(callers, frame.Function)
			}
			if !more {
				return callers
			}
		}
	}
}

// claimsMethods reads the plan-tested method names and categories once.
var claimsMethods = sync.OnceValues(func() ([]claimsMethod, error) {
	file, err := os.Open("../store/testdata/claims-statements.txt")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var methods []claimsMethod
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) != 4 {
			return nil, fmt.Errorf("invalid claims plan row %q", scanner.Text())
		}
		methods = append(methods, claimsMethod{key: strings.Join(fields[:3], " "), kind: fields[3]})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(methods) == 0 {
		return nil, fmt.Errorf("claims plan list has no methods")
	}
	return methods, nil
})

// claimsPlumbingFrames are the frames that sit between a pgx send and the catalog function that
// owns it: the tracer, the pool and transaction send wrappers, the transaction runners, and the
// shared claim readers that are not catalog entries. recognizeClaimsRead skips them to reach the
// catalog function. A line whose function sends its own statement — tx.Query/QueryRow/Exec in its
// own body or in a closure of its own TransactWith/ReadOnly/Transact — needs nothing here, since
// that closure is the innermost daemon frame. A line that delegates to a shared sender names that
// sender below:
//   - queryClaims, readClaims, liveRead, (*Store).readClaimsOnly, (*Store).claimColumn and
//     (*Store).claimWhere are store's generic claim readers, used by ClaimTx, EveryClaimOfProjectTx,
//     LiveClaimsTx, TreeLiveClaims, IssueClaimsTx, IssuesClaimsTx, RecordClaimsTx, ClaimOfProjectTx,
//     GrantClaim, ClaimsPage, ClaimIssue, ClaimRole, ReadClaim and ClaimByBootTokenHash;
//   - record.holderClaims is HolderClaims' and HolderClaimsOfIssue's sender;
//   - record.queryIssues is the sender of Issues, LiveIssues, IssuesOf, IssuesByKey, AncestorsOf,
//     QueuedRootsUnder, UnfilledIssues, UnnamedIssues and PublicationIssues;
//   - store.(*PodRecords).listenerClaim is ClaimByToken's and ClaimBySession's;
//   - store.claimInRelease is ClaimInReleaseByToken's and ClaimInReleaseBySession's.
//
// TransactWith, ReadOnly, Transact and the platform/pg runners they call (TransactRaw, runWrite)
// appear between a shared sender's own transaction closure (claimWhere, claimColumn,
// readClaimsOnly) and its catalog caller, so they are skipped too. The pool's and the
// transaction's sends are platform/pg's ((*Pool).QueryText, QueryRowText, ExecText, and
// (*storeTx).Query, QueryRow, Exec), behind store's Pool wrappers, and a migration's are its
// transaction's ((*MigrationTx).Exec, Query, QueryRow), behind the migrator's own closure. None
// of these names is a catalog function, so skipping them cannot hide a catalog read.
var claimsPlumbingFrames = []string{
	"/daemon.(*claimsTrace).TraceQueryStart",
	"/store.(*Pool).Query", "/store.(*Pool).QueryRow", "/store.(*Pool).Exec",
	"/pg.(*Pool).QueryText", "/pg.(*Pool).QueryRowText", "/pg.(*Pool).ExecText",
	"/pg.(*storeTx).Query", "/pg.(*storeTx).QueryRow", "/pg.(*storeTx).Exec",
	"/pg.(*MigrationTx).Exec", "/pg.(*MigrationTx).Query", "/pg.(*MigrationTx).QueryRow",
	"/store.TransactWith", "/store.Transact", "/store.ReadOnly", "/pg.TransactRaw", "/pg.runWrite",
	"/store.queryClaims", "/store.readClaims", "/store.liveRead",
	"/store.(*Store).readClaimsOnly", "/store.(*Store).claimColumn", "/store.(*Store).claimWhere",
	"/record.holderClaims", "/record.queryIssues",
	"/store.(*PodRecords).listenerClaim",
	"/store.claimInRelease",
}

// isPlumbingFrame reports whether frame is one of claimsPlumbingFrames, its closure, or, for a
// generic function, its instantiation (ReadOnly[...]).
func isPlumbingFrame(frame string) bool {
	return slices.ContainsFunc(claimsPlumbingFrames, func(plumbing string) bool {
		return strings.HasSuffix(frame, plumbing) ||
			strings.Contains(frame, plumbing+".func") || strings.Contains(frame, plumbing+"[")
	})
}

// recognizeClaimsRead finds the catalog function that owns statement: the innermost daemon frame
// that is not plumbing (isPlumbingFrame). That frame must name a catalog method, or the statement
// is an unknown sender, left unrecognized so claimsReads fails it. A known method higher on the
// stack does not excuse an unknown sender below it.
func recognizeClaimsRead(statement tracedStatement, methods []claimsMethod) claimsRead {
	read := claimsRead{tracedStatement: statement}
	for _, frame := range statement.Callers {
		if !strings.HasPrefix(frame, "github.com/sjawhar/legion/daemon/internal/") || isPlumbingFrame(frame) {
			continue
		}
		sender := claimsRead{tracedStatement: tracedStatement{Callers: []string{frame}}}
		for _, method := range methods {
			if sender.matches(method.key) {
				read.methods = append(read.methods, method)
			}
		}
		return read
	}
	return read
}

// claimsReads fails when a statement naming claims has no plan-tested caller.
func claimsReads(t *testing.T, sent []tracedStatement) []claimsRead {
	t.Helper()
	methods, err := claimsMethods()
	if err != nil {
		t.Fatalf("read claims plan methods: %v", err)
	}
	var reads []claimsRead
	for _, statement := range sent {
		if claimsRelation.MatchString(statement.SQL) {
			read := recognizeClaimsRead(statement, methods)
			if len(read.methods) == 0 {
				t.Errorf("a statement of claims has no plan-tested caller:\n%s\ncallers: %v", statement.SQL, statement.Callers)
			}
			reads = append(reads, read)
		}
	}
	return reads
}

// TestClaimsReadCallers checks the method-name and category controls independently of SQL text.
func TestClaimsReadCallers(t *testing.T) {
	t.Parallel()
	if claimsRelation.MatchString("select roles, claims, at from pod_releases") {
		t.Error("a column named claims was mistaken for the claims table")
	}
	if !claimsRelation.MatchString("select token from claims where token = $1") {
		t.Error("a read of the claims table was not recognized")
	}
	if !claimsRelation.MatchString("update parked_decisions set held_by_claim = $1 from jsonb_to_recordset($2) as named (ref text, at timestamptz),\n claims holder, issues owner where holder.token = $1") {
		t.Error("a comma-joined claims table was not recognized")
	}
	methods := []claimsMethod{
		{key: "internal/store Store.EveryClaimOfProjectTx 1", kind: "project"},
		{key: "internal/store PodRecords.ClaimByToken 1", kind: "token"},
		{key: "internal/store PodRecords.ClaimInReleaseBySession 1", kind: "session"},
		{key: "internal/record Postgres.HolderClaims 1", kind: "issues"},
	}
	const trace = "github.com/sjawhar/legion/daemon/internal/daemon.(*claimsTrace).TraceQueryStart"
	read := recognizeClaimsRead(tracedStatement{Callers: []string{
		trace,
		"github.com/sjawhar/legion/daemon/internal/platform/pg.(*storeTx).Query",
		"github.com/sjawhar/legion/daemon/internal/store.queryClaims",
		"github.com/sjawhar/legion/daemon/internal/store.readClaims",
		"github.com/sjawhar/legion/daemon/internal/store.(*Store).EveryClaimOfProjectTx.func1",
	}}, methods)
	if !read.is("internal/store Store.EveryClaimOfProjectTx 1") || read.is("internal/store Store.LiveClaimsTx 1") {
		t.Errorf("caller matching misidentified %v", read.Callers)
	}
	if len(projectReads([]claimsRead{read})) != 1 || read.ofKind("live") || read.ofKind("token") {
		t.Errorf("caller categories misidentified %v", read.Callers)
	}
	// The three shared senders the catalog delegates to: recognition skips them to the catalog
	// method, which a readClaims-style first-sender rule would miss.
	for _, tc := range []struct {
		name   string
		shared string
		caller string
		key    string
	}{
		{"holderClaims", "github.com/sjawhar/legion/daemon/internal/record.holderClaims",
			"github.com/sjawhar/legion/daemon/internal/record.(*Postgres).HolderClaims", "internal/record Postgres.HolderClaims 1"},
		{"listenerClaim", "github.com/sjawhar/legion/daemon/internal/store.(*PodRecords).listenerClaim",
			"github.com/sjawhar/legion/daemon/internal/store.(*PodRecords).ClaimByToken", "internal/store PodRecords.ClaimByToken 1"},
		{"claimInRelease", "github.com/sjawhar/legion/daemon/internal/store.claimInRelease",
			"github.com/sjawhar/legion/daemon/internal/store.(*PodRecords).ClaimInReleaseBySession", "internal/store PodRecords.ClaimInReleaseBySession 1"},
	} {
		recognized := recognizeClaimsRead(tracedStatement{Callers: []string{
			trace, "github.com/sjawhar/legion/daemon/internal/platform/pg.(*storeTx).Query", tc.shared, tc.caller,
		}}, methods)
		if !recognized.is(tc.key) {
			t.Errorf("the shared sender %s was not seen through to %s: %v", tc.name, tc.key, recognized.Callers)
		}
		// An unknown sender below the shared helper is not excused by the catalog method above it.
		foreign := recognizeClaimsRead(tracedStatement{Callers: []string{
			trace, "github.com/sjawhar/legion/daemon/internal/platform/pg.(*storeTx).Query", tc.shared,
			"github.com/sjawhar/legion/daemon/internal/store.(*Store).UnknownClaimsReader", tc.caller,
		}}, methods)
		if len(foreign.methods) != 0 {
			t.Errorf("an unknown sender through %s was recognized as %v", tc.name, foreign.methods)
		}
	}
	unknown := recognizeClaimsRead(tracedStatement{Callers: []string{
		trace,
		"github.com/sjawhar/legion/daemon/internal/store.(*Store).UnknownClaimsReader",
		"github.com/sjawhar/legion/daemon/internal/store.(*Store).EveryClaimOfProjectTx",
		"github.com/sjawhar/legion/daemon/internal/daemon.TestClaimsReadCallers",
	}}, methods)
	if len(unknown.methods) != 0 || unknown.is("internal/store Store.EveryClaimOfProjectTx 1") || unknown.ofKind("token") {
		t.Errorf("an unknown claims sender was recognized: %v", unknown.Callers)
	}
	callers := claimsCallers()
	if !slices.ContainsFunc(callers, func(frame string) bool {
		return strings.HasSuffix(frame, "/daemon.TestClaimsReadCallers")
	}) {
		t.Errorf("the captured stack does not include this test: %v", callers)
	}
}

// projectReads identifies callers whose plan rows read a project or a page of it.
// A call stack cannot establish a query's selectivity.
func projectReads(reads []claimsRead) []claimsRead {
	return slices.DeleteFunc(slices.Clone(reads), func(read claimsRead) bool {
		return !slices.ContainsFunc(read.methods, func(method claimsMethod) bool {
			return method.kind == "project" || method.kind == "project-page"
		})
	})
}

// argNames is whether one of the read's arguments is value, as a string or a list of strings.
func (r claimsRead) argNames(value string) bool {
	return slices.Contains(r.stringArgs(), value)
}

// stringArgs is every string the read was sent with, each string of a list argument among them,
// a named string type (claim.Token) read as its string.
func (r claimsRead) stringArgs() []string {
	var strs []string
	for _, arg := range r.Args {
		v := reflect.ValueOf(arg)
		switch {
		case v.Kind() == reflect.String:
			strs = append(strs, v.String())
		case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.String:
			for i := range v.Len() {
				strs = append(strs, v.Index(i).String())
			}
		}
	}
	return strs
}
