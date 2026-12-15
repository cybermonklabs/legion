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

// treeState is the tables of tree state, by name, once Load has read them.
var treeState atomic.Pointer[map[string]bool]

// errNotLoaded refuses every classing before Load has read the tables of tree state.
var errNotLoaded = errors.New("the tables of tree state are not loaded: sqlcheck.Load reads them from the write fence's triggers")

// Load reads the tables of tree state from the database q reaches: each table whose
// <table>_tree_fence trigger calls legion_tree_fence with the tree, issue, claim or pull_request
// class as its first argument. testpg.Main loads them from its template, which carries every
// migration. A database with none refuses: the check would see no read.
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
	tables := map[string]bool{}
	for _, name := range names {
		tables[name] = true
	}
	treeState.Store(&tables)
	return nil
}
