// Package treelock takes the locks a transaction holds against the project's other writes: the
// project barrier, shared or exclusive, and the keys of the issue trees it writes, in one order.
// Only a transaction store.TransactScoped opened takes them, so every holder waits in the fact
// gate first and a refusal runs the write again exclusive (Next). Older comments' "fact lock" and
// "serializer" (the fact or lifecycle serializer) are this barrier held exclusive.
package treelock

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/legion/daemon/internal/fault"
)

// Kind is a scope's mode. Take refuses the zero value.
type Kind uint8

const (
	// KindExclusive takes the project barrier exclusive, then the lock every project's exclusive
	// holders share: today's one fact lock.
	KindExclusive Kind = iota + 1
	// KindTrees takes the barrier shared, then the key of each tree the scope resolves to.
	KindTrees
	// KindNone takes the barrier shared and no tree key.
	KindNone
)

// PullRequestRef names a pull request by its repository and number.
type PullRequestRef struct {
	Repo   string
	Number int
}

// Scope is what a write locks: its mode, and for KindTrees what it names, which the take resolves
// to tree roots (legion_tree_scope).
type Scope struct {
	Kind                                  Kind
	Issues, OptionalIssues, Trees, Claims []string
	PullRequests                          []PullRequestRef
}

// needsResolve is whether the scope names something other than tree roots, which a take reads
// the issues, pull requests or claims to resolve.
func (s Scope) needsResolve() bool {
	return len(s.Issues) != 0 || len(s.OptionalIssues) != 0 || len(s.PullRequests) != 0 || len(s.Claims) != 0
}

// Exclusive is the scope of a write that crosses trees: the barrier exclusive.
func Exclusive() Scope { return Scope{Kind: KindExclusive} }

// None is the scope of a write that writes no tree: the barrier shared and no key.
func None() Scope { return Scope{Kind: KindNone} }

// ForIssues is the scope of the trees of issues; an issue that is not recorded raises LGT03.
func ForIssues(issues ...string) Scope { return Scope{Kind: KindTrees, Issues: issues} }

// ForTrees is the scope of the trees with these roots.
func ForTrees(roots ...string) Scope { return Scope{Kind: KindTrees, Trees: roots} }

// ForPullRequests is the scope of the trees of the recorded pull requests' issues; a pull request
// that is not recorded raises LGT03.
func ForPullRequests(refs ...PullRequestRef) Scope { return Scope{Kind: KindTrees, PullRequests: refs} }

// ForClaims is the scope of the trees of claims; an unknown claim gives no tree.
func ForClaims(tokens ...string) Scope { return Scope{Kind: KindTrees, Claims: tokens} }

// ForIssueIfRecorded is the scope of issue's tree, or of no tree where the issue has no record, as
// an unknown claim gives none.
func ForIssueIfRecorded(issue string) Scope {
	return Scope{Kind: KindTrees, OptionalIssues: []string{issue}}
}

var (
	// ErrNeedsExclusive refuses an exclusive take, or a take of a tree not held, under a shared
	// hold, and a project-wide read under a shared scope; the runner runs the write again exclusive.
	ErrNeedsExclusive = errors.New("tree lock: the transaction needs the exclusive barrier")
	// ErrNotReadCommitted refuses a take in a transaction that is not read committed: a programming
	// error, never a fallback.
	ErrNotReadCommitted = errors.New("tree lock: transaction is not read committed")
	// ErrNoHeld refuses a take in a transaction whose context carries no held record, or one with
	// no project: a pool that names no project takes no barrier.
	ErrNoHeld = errors.New("tree lock: transaction has no held record with a project")
	// ErrNotFacts refuses a take on a transaction whose connection does not count in the facts
	// connection class, so every transaction that holds the barrier counts there.
	ErrNotFacts = errors.New("tree lock: transaction's connection does not count in facts")
	// ErrNotRunner refuses a take in a transaction that store.TransactScoped did not open, at any
	// depth of its callers: such a transaction waited in no fact gate and has no runner to run it
	// again exclusive.
	ErrNotRunner = errors.New("tree lock: the barrier is taken only in a transaction store.TransactScoped opened")
)

// factsCounted is a transaction that says which connection class its connection counts in
// (pg's transaction layer).
type factsCounted interface{ CountsInFacts() bool }

// countsInFacts is whether tx's connection counts in facts: tx says so itself, or wraps, on the
// same connection, a transaction that does. Any other transaction does not.
func countsInFacts(tx pgx.Tx) bool {
	for tx != nil {
		if counted, ok := tx.(factsCounted); ok {
			return counted.CountsInFacts()
		}
		wrapped, ok := tx.(interface{ Unwrap() pgx.Tx })
		if !ok {
			return false
		}
		inner := wrapped.Unwrap()
		if inner == nil || inner.Conn() != tx.Conn() {
			return false
		}
		tx = inner
	}
	return false
}

type heldKey struct{}
type allowReadKey struct{}

// hold is a transaction's one successful take: its mode and the roots it resolved.
type hold struct {
	kind  Kind
	roots []string
}

// covers is whether the hold has the key of every root.
func (h *hold) covers(roots []string) bool {
	for _, root := range roots {
		if !slices.Contains(h.roots, root) {
			return false
		}
	}
	return true
}

// Held follows one transaction and its savepoints: its project and isolation, whether the runner
// opened it, whether a test waived its barrier (WaiveForTests), its one take, and whether it holds a
// composed apply's locks (Compose). A transaction takes once (Take's first take); every later take
// is answered from that hold, so the record holds at most one.
type Held struct {
	project  string
	iso      pgx.TxIsoLevel
	runner   bool
	waived   bool
	taken    *hold
	composed bool
	ended    bool
}

// WithHeld is ctx carrying a fresh held record of one transaction of project, opened at iso. The
// store's transaction layer (pg.TransactRaw) installs one for every transaction it begins.
func WithHeld(ctx context.Context, project string, iso pgx.TxIsoLevel) context.Context {
	return context.WithValue(ctx, heldKey{}, &Held{project: project, iso: iso})
}

// HeldOf is ctx's held record, or nil for a context no transaction scopes.
func HeldOf(ctx context.Context) *Held {
	held, _ := ctx.Value(heldKey{}).(*Held)
	return held
}

// MarkRunner notes that store.TransactScoped opened the record's transaction, which takes and
// ensures refuse otherwise (ErrNotRunner). Production calls it only in the runner; a test calls it
// for a transaction it began itself in the runner's place (testpg.Held, testpg.TakeExclusive).
func (h *Held) MarkRunner() { h.runner = true }

// WaiveForTests marks the record's transaction as one whose takes send nothing: a test's fact that
// runs with no fact gate and no barrier anywhere in its transaction (testpg.TransactUnserialized),
// so only the identity keys put it in series with another fact. Taking the barrier inside it, in a
// handler that asks for it after the identity keys, would take the two in the reverse of a normal
// fact's order, and PostgreSQL ends one of two such facts as a deadlock (40P01). Outside a test
// binary it panics (testing.Testing), and the writer walk refuses any production call of it, so
// production never waives a barrier.
func (h *Held) WaiveForTests() {
	if !testing.Testing() {
		panic("treelock: WaiveForTests outside a test binary")
	}
	h.waived = true
}

// Project is the project whose barrier the record's transaction takes.
func (h *Held) Project() string { return h.project }

// Mark is whether the record holds a take, the position Rewind returns it to.
func (h *Held) Mark() bool { return h.taken != nil }

// Rewind forgets a take made after mark: a savepoint rolled back to releases what it took.
func (h *Held) Rewind(mark bool) {
	if !mark && h.taken != nil {
		endFlight(h.taken.kind)
		h.taken = nil
	}
}

// Compose counts the record's transaction as one composed apply in flight, from the moment the
// apply holds its composition's locks (corerun's lock) until the transaction commits or rolls back
// (End), for the minute's ComposedPeak: once, however many applies the transaction composes. A
// savepoint rolled back keeps the count, since its transaction still runs. It does nothing on a nil
// record, a context no transaction scopes, or an ended one.
func (h *Held) Compose() {
	if h == nil || h.composed || h.ended {
		return
	}
	h.composed = true
	startComposed()
}

// End forgets the take of the record's transaction, which has ended, and its count as a composed
// apply; a take after it refuses.
func (h *Held) End() {
	if !h.ended {
		h.Rewind(false)
		if h.composed {
			endComposed()
		}
		h.ended = true
	}
}

// heldFor is ctx's held record when tx may take the barrier under it, else the refusal: no record
// or no project (ErrNoHeld), an ended transaction, one not read committed (ErrNotReadCommitted), a
// connection not counted in facts (ErrNotFacts), or a transaction the runner did not open
// (ErrNotRunner). None of them sends anything.
func heldFor(ctx context.Context, tx pgx.Tx) (*Held, error) {
	h := HeldOf(ctx)
	switch {
	case h == nil || h.project == "":
		return nil, ErrNoHeld
	case h.ended:
		return nil, errors.New("tree lock: transaction has ended")
	case h.iso != "" && h.iso != pgx.ReadCommitted:
		return nil, ErrNotReadCommitted
	case !countsInFacts(tx):
		return nil, ErrNotFacts
	case !h.runner:
		return nil, ErrNotRunner
	}
	return h, nil
}

// Take takes scope's locks as the first statement of the write: the barrier, exclusive or shared,
// and for KindTrees each resolved root's key in ascending hashtext order. Under Serial every scope
// is Exclusive. A transaction takes once; a later take sends nothing for an exclusive hold or a
// shared hold whose keys cover the scope, and answers ErrNeedsExclusive for any other, never
// asking PostgreSQL for an upgrade. It refuses what heldFor refuses, and an invalid scope. In a
// transaction a test waived (WaiveForTests) it sends nothing, records no hold and runs no hook.
func Take(ctx context.Context, tx pgx.Tx, scope Scope) error {
	if scope.Kind != KindExclusive && scope.Kind != KindTrees && scope.Kind != KindNone {
		return errors.New("tree lock: invalid scope")
	}
	if Serial() {
		scope = Exclusive()
	}
	h, err := heldFor(ctx, tx)
	if err != nil {
		return err
	}
	if h.waived {
		return nil
	}
	if current := h.taken; current != nil {
		if current.kind == KindExclusive {
			return runAfterTake(ctx, scope, current.roots)
		}
		if scope.Kind == KindExclusive {
			return ErrNeedsExclusive
		}
		roots := scope.Trees
		if scope.needsResolve() {
			if roots, err = resolve(ctx, tx, scope); err != nil {
				return err
			}
		}
		if !current.covers(roots) {
			return ErrNeedsExclusive
		}
		return runAfterTake(ctx, scope, current.roots)
	}
	var roots []string
	if scope.Kind == KindExclusive {
		waiting := beginExclusiveWait()
		_, err := tx.Exec(ctx, takeExclusive, h.project)
		endExclusiveWait(waiting)
		if err != nil {
			return fmt.Errorf("take exclusive barrier: %w", err)
		}
	} else {
		repos, numbers, err := pullRequestArgs(scope.PullRequests)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, "select legion_take_trees($1, $2::text[], $3::text[], $4::text[], $5::text[], $6::int[], $7::text[])",
			h.project, scope.Issues, scope.OptionalIssues, scope.Trees, repos, numbers, scope.Claims).Scan(&roots); err != nil {
			return fmt.Errorf("take tree barrier and keys: %w", err)
		}
	}
	h.taken = &hold{kind: scope.Kind, roots: roots}
	startFlight(scope.Kind)
	return runAfterTake(ctx, scope, roots)
}

// takeExclusive takes a project's barrier exclusive and then the key every project's exclusive
// holders share (legion_take_exclusive). Go sends it only from this package.
const takeExclusive = "select legion_take_exclusive($1)"

// HoldExclusiveForTests takes in tx what an exclusive take takes, project's barrier exclusive and
// the shared key, for a test's holder that a write under test must wait behind
// (testpg.WaitsBehindTheBarrier). It needs no held record and marks none. Outside a test binary
// it panics (testing.Testing), so production takes the barrier only through Take.
func HoldExclusiveForTests(ctx context.Context, tx pgx.Tx, project string) error {
	if !testing.Testing() {
		panic("treelock: HoldExclusiveForTests outside a test binary")
	}
	if _, err := tx.Exec(ctx, takeExclusive, project); err != nil {
		return fmt.Errorf("hold project %s's barrier exclusive for a test: %w", project, err)
	}
	return nil
}

func pullRequestArgs(refs []PullRequestRef) ([]string, []int32, error) {
	repos := make([]string, len(refs))
	numbers := make([]int32, len(refs))
	for i, pr := range refs {
		if int(int32(pr.Number)) != pr.Number {
			return nil, nil, fmt.Errorf("tree lock: pull request number %d is out of range", pr.Number)
		}
		repos[i], numbers[i] = pr.Repo, int32(pr.Number)
	}
	return repos, numbers, nil
}

func resolve(ctx context.Context, tx pgx.Tx, scope Scope) ([]string, error) {
	repos, numbers, err := pullRequestArgs(scope.PullRequests)
	if err != nil {
		return nil, err
	}
	var roots []string
	err = tx.QueryRow(ctx, "select legion_tree_scope($1::text[], $2::text[], $3::text[], $4::text[], $5::int[], $6::text[])",
		scope.Issues, scope.OptionalIssues, scope.Trees, repos, numbers, scope.Claims).Scan(&roots)
	return roots, err
}

// Ensure is nil when the transaction holds any mode, else Take(Exclusive()): a *Tx helper's take
// inside its caller's transaction.
func Ensure(ctx context.Context, tx pgx.Tx) error {
	if h := HeldOf(ctx); h != nil && h.taken != nil {
		return nil
	}
	return Take(ctx, tx, Exclusive())
}

// RequireTrees is nil under an exclusive hold or a shared hold that covers roots, and
// ErrNeedsExclusive under one that does not; with nothing held it is Take(Exclusive()) until C5,
// which makes it Take(ForTrees(roots...)).
func RequireTrees(ctx context.Context, tx pgx.Tx, roots ...string) error {
	h := HeldOf(ctx)
	if h == nil || h.taken == nil {
		return Take(ctx, tx, Exclusive())
	}
	if h.taken.kind == KindExclusive || h.taken.covers(roots) {
		return nil
	}
	return ErrNeedsExclusive
}

// RequireIssues is RequireTrees of the issues' trees: nil under an exclusive hold, and with
// nothing held Take(Exclusive()); under a shared hold it reads each issue's tree first, and an
// issue with no record raises LGT03.
func RequireIssues(ctx context.Context, tx pgx.Tx, issues ...string) error {
	h := HeldOf(ctx)
	if h == nil || h.taken == nil {
		return Take(ctx, tx, Exclusive())
	}
	if h.taken.kind == KindExclusive {
		return nil
	}
	roots := make([]string, 0, len(issues))
	for _, issue := range issues {
		var root string
		if err := tx.QueryRow(ctx, "select tree from issues where key = $1", issue).Scan(&root); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return &pgconn.PgError{Code: "LGT03", Message: "tree lock: issue is not recorded"}
			}
			return err
		}
		roots = append(roots, root)
	}
	return RequireTrees(ctx, tx, roots...)
}

// ProjectRead is ErrNeedsExclusive under a KindTrees or KindNone hold and nil otherwise, and nil
// under a context AllowProjectRead marked: a project-wide read of tree state needs the exclusive
// barrier.
func ProjectRead(ctx context.Context) error {
	if reason, _ := ctx.Value(allowReadKey{}).(string); reason != "" {
		return nil
	}
	if h := HeldOf(ctx); h != nil && h.taken != nil && h.taken.kind != KindExclusive {
		return ErrNeedsExclusive
	}
	return nil
}

// AllowProjectRead is ctx under which ProjectRead allows a project-wide read for reason, which the
// context keeps. It has one named use, the repository-cache refresh (M7), whose caller record's
// TestOnlyTheCacheRefreshAllowsAProjectRead lists with this reason; a read with no reason is a
// programming error.
func AllowProjectRead(ctx context.Context, reason string) context.Context {
	if reason == "" {
		panic("treelock.AllowProjectRead needs the reason the read decides no tree state")
	}
	return context.WithValue(ctx, allowReadKey{}, reason)
}

// Fallback names why the runner ran a write again under another scope: "fence", "placement",
// "unrecorded", "needs exclusive", "aborted" or "deadlock".
type Fallback string

// MaxAttempts is the most attempts the runner makes of one write.
const MaxAttempts = 3

// Next is the scope of the attempt after one that failed with err, as PostgreSQL's boundary policy
// sorts err (fault.TreeLockFallback): a Transient failure (LGT02, 40P01, 40001) keeps the scope
// while attempt < 2 and then moves to Exclusive; a Permanent one (LGT01, LGT03, 25P02) and
// ErrNeedsExclusive move to Exclusive at once. The policy's code names the fallback. An Exclusive
// scope, an AfterTake hook's error, a failure the policy names no fallback for, or attempt >=
// MaxAttempts answers ok = false.
func Next(scope Scope, err error, attempt int) (Scope, Fallback, bool) {
	var hookErr afterTakeError
	if errors.As(err, &hookErr) || scope.Kind == KindExclusive || attempt >= MaxAttempts {
		return Scope{}, "", false
	}
	if errors.Is(err, ErrNeedsExclusive) {
		return Exclusive(), "needs exclusive", true
	}
	sorted := fault.Postgres(fault.TreeLockFallback, err)
	if sorted == nil {
		return Scope{}, "", false
	}
	if sorted.Class == fault.Transient && attempt < 2 {
		return scope, Fallback(sorted.Code), true
	}
	return Exclusive(), Fallback(sorted.Code), true
}
