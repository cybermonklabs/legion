// Package treelock takes the project barrier and the keys held by a transaction.
package treelock

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
}

func Exclusive() Scope                             { return Scope{Kind: KindExclusive} }
func None() Scope                                  { return Scope{Kind: KindNone} }
func ForIssues(issues ...string) Scope             { return Scope{Kind: KindTrees, Issues: issues} }
func ForTrees(roots ...string) Scope               { return Scope{Kind: KindTrees, Trees: roots} }
func ForPullRequests(refs ...PullRequestRef) Scope { return Scope{Kind: KindTrees, PullRequests: refs} }
func ForClaims(tokens ...string) Scope             { return Scope{Kind: KindTrees, Claims: tokens} }
func ForIssueIfRecorded(issue string) Scope {
	return Scope{Kind: KindTrees, OptionalIssues: []string{issue}}
}

var (
	ErrNeedsExclusive   = errors.New("tree lock: the transaction needs the exclusive barrier")
	ErrNotReadCommitted = errors.New("tree lock: transaction is not read committed")
	ErrNoHeld           = errors.New("tree lock: transaction has no held record with a project")
	// ErrNotFacts refuses a take on a transaction whose connection does not count in the facts
	// connection class, so every transaction that holds the barrier counts there.
	ErrNotFacts = errors.New("tree lock: transaction's connection does not count in facts")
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

type hold struct {
	kind  Kind
	roots []string
}

// Held follows a transaction and its savepoints. Each entry is a successful first take.
type Held struct {
	project string
	iso     pgx.TxIsoLevel
	holds   []hold
	ended   bool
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

// Project is the project whose barrier the record's transaction takes.
func (h *Held) Project() string { return h.project }

// Mark is the record's position, to which Rewind returns it.
func (h *Held) Mark() int { return len(h.holds) }

// Rewind forgets every take after mark: a savepoint rolled back to releases what it took.
func (h *Held) Rewind(mark int) {
	for len(h.holds) > mark {
		endFlight(h.holds[len(h.holds)-1].kind)
		h.holds = h.holds[:len(h.holds)-1]
	}
}

// End forgets every take of the record's transaction, which has ended; a take after it refuses.
func (h *Held) End() {
	if !h.ended {
		h.Rewind(0)
		h.ended = true
	}
}

// Take takes the barrier and keys once, or refuses an upgrade before asking PostgreSQL.
func Take(ctx context.Context, tx pgx.Tx, scope Scope) error {
	if scope.Kind != KindExclusive && scope.Kind != KindTrees && scope.Kind != KindNone {
		return errors.New("tree lock: invalid scope")
	}
	if Serial() {
		scope = Exclusive()
	}
	h := HeldOf(ctx)
	if h == nil || h.project == "" {
		return ErrNoHeld
	}
	if h.ended {
		return errors.New("tree lock: transaction has ended")
	}
	if h.iso != "" && h.iso != pgx.ReadCommitted {
		return ErrNotReadCommitted
	}
	if !countsInFacts(tx) {
		return ErrNotFacts
	}
	if len(h.holds) != 0 {
		current := h.holds[len(h.holds)-1]
		if current.kind == KindExclusive {
			return runAfterTake(ctx, scope, current.roots)
		}
		if scope.Kind == KindExclusive {
			return ErrNeedsExclusive
		}
		roots := scope.Trees
		if len(scope.Issues) != 0 || len(scope.OptionalIssues) != 0 || len(scope.PullRequests) != 0 || len(scope.Claims) != 0 {
			var err error
			roots, err = resolve(ctx, tx, scope)
			if err != nil {
				return err
			}
		}
		for _, root := range roots {
			if !slices.Contains(current.roots, root) {
				return ErrNeedsExclusive
			}
		}
		return runAfterTake(ctx, scope, current.roots)
	}
	var roots []string
	if scope.Kind == KindExclusive {
		waiting := beginExclusiveWait()
		_, err := tx.Exec(ctx, "select legion_take_exclusive($1)", h.project)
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
	h.holds = append(h.holds, hold{kind: scope.Kind, roots: roots})
	startFlight(scope.Kind)
	return runAfterTake(ctx, scope, roots)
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
	if h := HeldOf(ctx); h != nil && len(h.holds) != 0 {
		return nil
	}
	return Take(ctx, tx, Exclusive())
}

func RequireTrees(ctx context.Context, tx pgx.Tx, roots ...string) error {
	h := HeldOf(ctx)
	if h == nil || len(h.holds) == 0 {
		return Take(ctx, tx, Exclusive())
	}
	current := h.holds[len(h.holds)-1]
	if current.kind == KindExclusive {
		return nil
	}
	for _, root := range roots {
		if !slices.Contains(current.roots, root) {
			return ErrNeedsExclusive
		}
	}
	return nil
}

func RequireIssues(ctx context.Context, tx pgx.Tx, issues ...string) error {
	if h := HeldOf(ctx); h == nil || len(h.holds) == 0 {
		if err := Take(ctx, tx, Exclusive()); err != nil {
			return err
		}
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
	if allowed, _ := ctx.Value(allowReadKey{}).(bool); allowed {
		return nil
	}
	if h := HeldOf(ctx); h != nil && len(h.holds) != 0 && h.holds[len(h.holds)-1].kind != KindExclusive {
		return ErrNeedsExclusive
	}
	return nil
}

func AllowProjectRead(ctx context.Context, reason string) context.Context {
	return context.WithValue(ctx, allowReadKey{}, reason != "")
}

type Fallback string

const MaxAttempts = 3

func Next(scope Scope, err error, attempt int) (Scope, Fallback, bool) {
	var hookErr afterTakeError
	if errors.As(err, &hookErr) || scope.Kind == KindExclusive || attempt >= MaxAttempts {
		return Scope{}, "", false
	}
	if errors.Is(err, ErrNeedsExclusive) {
		return Exclusive(), "needs exclusive", true
	}
	var pgerr *pgconn.PgError
	if !errors.As(err, &pgerr) {
		return Scope{}, "", false
	}
	switch pgerr.Code {
	case "LGT01":
		return Exclusive(), "fence", true
	case "LGT03":
		return Exclusive(), "unrecorded", true
	case "25P02":
		return Exclusive(), "aborted", true
	case "LGT02", "40P01", "40001":
		reason := Fallback("placement")
		if pgerr.Code == "40P01" {
			reason = "deadlock"
		}
		if pgerr.Code == "40001" {
			reason = "aborted"
		}
		if attempt < 2 {
			return scope, reason, true
		}
		return Exclusive(), reason, true
	default:
		return Scope{}, "", false
	}
}
