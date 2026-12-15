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
	"maps"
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
// tree state project-wide, or cannot be classed, the daemon's code, not a test's, sent it, and the
// allow table does not admit its sender.
func (t *Tracer) trace(ctx context.Context, sql string, args []any) {
	refused := treelock.ProjectRead(ctx) != nil
	held := treelock.HeldOf(ctx)
	taken := held != nil && held.Mark()
	t.mu.Lock()
	t.sent++
	t.mu.Unlock()
	names := strings.Contains(sql, "pull_requests")
	if !refused && !t.All && !names {
		return
	}
	callers, sender, product := senders()
	if names && t == Process && product {
		noteWriter(sql, sender)
	}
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
	if !product || isAllowed(sender, callers) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reads = append(t.reads, Read{SQL: sql, Args: slices.Clone(args), Refused: refused, Taken: taken, Err: err, Callers: callers})
}

// Allowance is why a read of tree state across the project may be sent under a tree scope.
type Allowance struct {
	// Guard is the function of treelock that admits the read where the held scope holds what the
	// read names, and "" for a read the classifier reads as unkeyed that one key does bind. A read
	// with a guard refuses under a scope that holds none of it, which record's
	// TestEveryProjectReadOfTreeStateRefusesUnderATreeScope holds it to (scopeGuarded); a read
	// without one never refuses.
	Guard string
	// Under is the function that must be on the stack beneath the sender, and "" where the sender
	// is admitted whoever called it: a read one caller's guard admits is allowed under that caller
	// alone.
	Under string
	// Reason is why the read is admitted.
	Reason string
}

// allowed are the senders of a read of tree state across the project that may be sent under a tree
// scope, by frame name. A key ending in a dot names a package, every sender of which is admitted.
// A sender's closure, and a generic function's instance, count as the sender.
var allowed = map[string]Allowance{
	"internal/treelock.": {Reason: "the fence's own reads: those that resolve a scope before its take, and the guards' reads of " +
		"what the held scope covers (ProjectReadOfNews, projectReadOfIssueTrees)"},
	"internal/record.(*Postgres).OpenPullRequestsOnBase": {Guard: "treelock.ProjectReadOfBase",
		Reason: "the read of a base the held scope names"},
	"internal/record.(*Postgres).StackedCheckWaits": {Guard: "treelock.ProjectReadOfBase",
		Reason: "the read of a base the held scope names"},
	"internal/record.(*Postgres).GatesRestingOn": {Guard: "treelock.ProjectReadOfAncestors",
		Reason: "every writer of these steps holds the ancestors' keys"},
	"internal/record.(*Postgres).GatesByPendingAsk": {Guard: "treelock.ProjectReadOfAncestors",
		Reason: "every writer of these steps holds the ancestors' keys"},
	"internal/record.(*Postgres).GatesForBasisArtifact": {Guard: "treelock.ProjectReadOfAncestors",
		Reason: "every writer of these steps holds the ancestors' keys"},
	"internal/record.(*Postgres).TreeTold": {Guard: "treelock.ProjectReadOfNews",
		Reason: "the held scope holds every tree whose deliveries carry the tree's news"},
	"internal/record.(*Postgres).SessionClaim": {
		Reason: "one session's claim, by the key (project, kind, name) of claim_sessions, which the classifier does not read as a key"},
	"internal/store.(*PodRecords).ClaimBySession": {
		Reason: "one session's claim, by the claims' session index (md5(session) = md5($2) and session = $2), " +
			"which the classifier does not read as a key"},
	"internal/store.(*PodRecords).ClaimInReleaseBySession": {
		Reason: "one session's claim in a release, by the claims' session index, which the classifier does not read as a key"},
}

// Allowed is the allow table: each sender admitted, by frame name.
func Allowed() map[string]Allowance { return maps.Clone(allowed) }

// isAllowed is whether allowed admits the read that sender sent with callers beneath it: a sender
// the table names, under the caller its entry names where it names one.
func isAllowed(sender string, callers []string) bool {
	for name, allowance := range allowed {
		if !frameIs(sender, name) {
			continue
		}
		if allowance.Under == "" || slices.ContainsFunc(callers, func(frame string) bool { return frameIs(frame, allowance.Under) }) {
			return true
		}
	}
	return false
}

// frameIs is whether frame is of the function name, or of name's package where name ends in a dot:
// the function itself, a closure of it, or an instance of a generic one.
func frameIs(frame, name string) bool {
	if strings.HasSuffix(name, ".") {
		return strings.HasPrefix(frame, name)
	}
	return frame == name || strings.HasPrefix(frame, name+".func") || strings.HasPrefix(frame, name+"[")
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

// plumbing are the frames between pgx and the function whose statement it is: the pool's and
// transaction's send methods, this package, and the shared senders, each of which sends the
// statement of the function that handed it a predicate. The read's owner is the innermost frame
// that is none of them, so an allowance is judged against the function the read belongs to and not
// against a caller above it, which would admit every read beneath that caller.
var plumbing = []string{
	module + "internal/platform/pg.",
	module + "internal/store.(*Pool).Query", module + "internal/store.(*Pool).QueryRow", module + "internal/store.(*Pool).Exec",
	module + "internal/testpg/sqlcheck.",
	module + "internal/record.gatesWhere",
	module + "internal/store.(*PodRecords).listenerClaim", module + "internal/store.claimInRelease",
}

// senders is the daemon's function frames at the send, innermost first; the read's owner, the
// innermost frame that is no plumbing; and whether the owner is the daemon's own code, not a
// test's: a test's function that sends its own SQL inside a transaction the store opens is the
// test's statement, not the product's.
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
