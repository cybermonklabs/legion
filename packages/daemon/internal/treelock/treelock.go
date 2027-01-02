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

type Kind uint8

const (
	KindExclusive Kind = iota + 1
	KindTrees
	KindNone
)

type PullRequestRef struct {
	Repo   string
	Number int
}

type Scope struct {
	Kind                                  Kind
	Issues, OptionalIssues, Trees, Claims []string
	PullRequests                          []PullRequestRef
	Admission                             bool
}

func (s Scope) needsResolve() bool {
	return len(s.Issues) != 0 || len(s.OptionalIssues) != 0 || len(s.PullRequests) != 0 || len(s.Claims) != 0
}

func Exclusive() Scope { return Scope{Kind: KindExclusive} }

// WithAdmission is the exclusive barrier, and after it the lock of admission.
func WithAdmission() Scope { return Scope{Kind: KindExclusive, Admission: true} }

// IssueAndAdmission is the lock of the tree that holds issue, and after it the lock of admission.
func IssueAndAdmission(issue string) Scope {
	return Scope{Kind: KindTrees, Issues: []string{issue}, Admission: true}
}

func None() Scope { return Scope{Kind: KindNone} }

func ForIssues(issues ...string) Scope { return Scope{Kind: KindTrees, Issues: issues} }

func ForTrees(roots ...string) Scope { return Scope{Kind: KindTrees, Trees: roots} }

func ForPullRequests(refs ...PullRequestRef) Scope { return Scope{Kind: KindTrees, PullRequests: refs} }

func ForClaims(tokens ...string) Scope { return Scope{Kind: KindTrees, Claims: tokens} }

func ForIssueIfRecorded(issue string) Scope {
	return Scope{Kind: KindTrees, OptionalIssues: []string{issue}}
}

var (
	ErrNeedsExclusive   = errors.New("tree lock: the transaction needs the exclusive barrier")
	ErrNotReadCommitted = errors.New("tree lock: transaction is not read committed")
	ErrNoHeld           = errors.New("tree lock: transaction has no held record with a project")
	ErrNotFacts         = errors.New("tree lock: transaction's connection does not count in facts")
	ErrNotRunner        = errors.New("tree lock: the barrier is taken only in a transaction store.TransactScoped opened")
)

// TakesNone says whether err means that the transaction can take no barrier at all, whatever its scope.
func TakesNone(err error) bool {
	return errors.Is(err, ErrNotRunner) || errors.Is(err, ErrNoHeld) || errors.Is(err, ErrNotReadCommitted) || errors.Is(err, ErrNotFacts)
}

type factsCounted interface{ CountsInFacts() bool }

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

type hold struct {
	kind  Kind
	roots []string
}

func (h *hold) covers(roots []string) bool {
	for _, root := range roots {
		if !slices.Contains(h.roots, root) {
			return false
		}
	}
	return true
}

type Held struct {
	project   string
	iso       pgx.TxIsoLevel
	runner    bool
	waived    bool
	taken     *hold
	admission bool
	rows      []heldRow
	ended     bool
}

func WithHeld(ctx context.Context, project string, iso pgx.TxIsoLevel) context.Context {
	return context.WithValue(ctx, heldKey{}, &Held{project: project, iso: iso})
}

func HeldOf(ctx context.Context) *Held {
	held, _ := ctx.Value(heldKey{}).(*Held)
	return held
}

func (h *Held) MarkRunner() { h.runner = true }

func (h *Held) WaiveForTests() {
	if !testing.Testing() {
		panic("treelock: WaiveForTests outside a test binary")
	}
	h.waived = true
}

func (h *Held) Project() string { return h.project }

func (h *Held) Mark() Mark {
	return Mark{taken: h.taken != nil, admission: h.admission, rows: len(h.rows)}
}

// TookAdmission notes that the transaction of ctx holds the lock of admission.
func TookAdmission(ctx context.Context) {
	if h := HeldOf(ctx); h != nil {
		h.admission = true
	}
}

// HoldsAdmission says whether the transaction of ctx holds the lock of admission.
func HoldsAdmission(ctx context.Context) bool {
	h := HeldOf(ctx)
	return h != nil && h.admission
}

// Taken says whether the transaction holds a barrier.
func (h *Held) Taken() bool { return h.taken != nil }

func (h *Held) Rewind(mark Mark) {
	h.rows = h.rows[:mark.rows]
	h.admission = mark.admission
	if !mark.taken && h.taken != nil {
		endFlight(h.taken.kind)
		h.taken = nil
	}
}

func (h *Held) End() {
	if !h.ended {
		h.Rewind(Mark{})
		h.ended = true
	}
}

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

const takeExclusive = "select legion_take_exclusive($1)"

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

func Ensure(ctx context.Context, tx pgx.Tx) error {
	if h := HeldOf(ctx); h != nil && h.taken != nil {
		return nil
	}
	return Take(ctx, tx, Exclusive())
}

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

func ProjectRead(ctx context.Context) error {
	if reason, _ := ctx.Value(allowReadKey{}).(string); reason != "" {
		return nil
	}
	if h := HeldOf(ctx); h != nil && h.taken != nil && h.taken.kind != KindExclusive {
		return ErrNeedsExclusive
	}
	return nil
}

func AllowProjectRead(ctx context.Context, reason string) context.Context {
	if reason == "" {
		panic("treelock.AllowProjectRead needs the reason the read decides no tree state")
	}
	return context.WithValue(ctx, allowReadKey{}, reason)
}

type Fallback string

const MaxAttempts = 3

// Next answers the scope in which a transaction that ended with err runs again, and whether it does. A transaction whose copy
// of an issue was old runs once more under both locks, so that no fact and no pass of admission runs beside it. A
// transaction that asked for the lock of admission keeps it in each scope in which it runs again.
func Next(scope Scope, err error, attempt int) (Scope, Fallback, bool) {
	exclusive := Exclusive()
	exclusive.Admission = scope.Admission
	var changed *IssueChangedError
	if errors.As(err, &changed) && !(scope.Kind == KindExclusive && scope.Admission) {
		return WithAdmission(), "issue changed", true
	}
	var hookErr afterTakeError
	if errors.As(err, &hookErr) || scope.Kind == KindExclusive || attempt >= MaxAttempts {
		return Scope{}, "", false
	}
	if errors.Is(err, ErrNeedsExclusive) {
		return exclusive, "needs exclusive", true
	}
	sorted := fault.Postgres(fault.TreeLockFallback, err)
	if sorted == nil {
		return Scope{}, "", false
	}
	if sorted.Class == fault.Transient && attempt < 2 {
		return scope, Fallback(sorted.Code), true
	}
	return exclusive, Fallback(sorted.Code), true
}
