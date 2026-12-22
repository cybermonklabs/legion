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
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/legion/daemon/internal/claim"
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
	Alias  string
}

// HeadRef names the head branch of every pull request recorded on it in a repository. A branch
// can hold several pull requests, of one tree or of several, so a head resolves to the tree of
// each recorded pull request on it, and to LGT03 where none is recorded.
type HeadRef struct{ Repo, Branch string }

// BaseRef names a branch whose open pull requests a scope may read across trees
// (ProjectReadOfBase): the base a linked head's push moves, since that push is also the base push
// of its branch.
type BaseRef struct{ Repo, Branch string }

// Scope is what a write locks: its mode, and for KindTrees what it names, which the take resolves
// to tree roots (legion_tree_scope).
type Scope struct {
	Kind                                  Kind
	Issues, OptionalIssues, Trees, Claims []string
	PullRequests                          []PullRequestRef
	// OptionalPullRequests are pull requests whose tree the scope takes where the record holds them,
	// and no tree where it does not (ForPullRequestIfRecorded, recordedPullRequests).
	OptionalPullRequests []PullRequestRef
	Heads                []HeadRef
	// OptionalHeads are heads whose pull requests' trees the scope takes where the record holds
	// one on the head, and no tree where it does not (ForPullRequestHeadIfRecorded, recordedHeads).
	OptionalHeads []HeadRef
	Base          *BaseRef
	ExtraBases    []BaseRef
	// LinkOwners names pull requests whose existing links a recorder can refuse or reassign.
	LinkOwners []PullRequestRef
	// IssueKeys are issues whose own key, `issue/<key>`, the take holds beside the tree keys: the
	// key of an issue that is not recorded, which a resting step's writers and readers of an
	// unrecorded ancestor all hold (ProjectReadOfAncestors, the design_gates fence).
	IssueKeys []string
	// OwnProjectOnly drops, before the take, each optional issue of a project other than the
	// transaction's own (ForOwnIssueIfRecorded). It drops no other part of the scope: heads,
	// pull requests and trees of other projects stay.
	OwnProjectOnly bool
	// Sessions are agent sessions whose claims' trees the take holds: a session no claim of the
	// project holds gives no tree, as an unknown claim gives none (ForClaims).
	Sessions []string
	// NewsOfIssues are issues whose tree's told news the write reads (record.TreeTold): the take
	// also holds the tree of each claim whose standing delivery carries news of that tree, read
	// before the take (ProjectReadOfNews refuses a credit of a tree it does not hold).
	NewsOfIssues []string
	// Merged is a merged pull request whose merge the write records (ForMergedPullRequest): the
	// take also holds, read before it, the trees of the pull requests the merge's reads touch
	// (withMergedTrees), and its base is the merged pull request's branch.
	Merged *MergedRef
	// Approval is a pull request whose approval the write applies (ForApproval): before it takes
	// any lock, the take reads whether that pull request's issue stands in reviewing, where the
	// approval owes the issue's slot (an admission grant), and answers ErrSlotOwed there, so the
	// write begins exclusive; it reads that again once it holds the tree's key.
	Approval *PullRequestRef
	// Resting names the steps of other trees a cue writes onto (their pending-basis seeds and
	// notices): those resting on an issue, on an ancestor's document, or pending on an ancestor's
	// request. The take also holds, read before it, the tree of each such step (withRestingTrees); a
	// step that starts resting after that read is of a tree the take does not hold, and the write to
	// it trips the write fence, so the write runs again exclusive.
	Resting *RestingRef
	// Admits is a labelled issue whose Dispatch update the write applies: before it takes any
	// lock, the take reads whether the record holds the issue, and where it does not answers
	// ErrAdmission, so the write begins exclusive (its record is admission's). It needs no read
	// under the keys: a record that appears after this read is a stale positive, which only runs
	// exclusive, and one that goes is no issue the scope resolves, so the take raises LGT03.
	Admits string
	// Moves is a Dispatch update that may move its issue between trees (MoveRef): before it takes
	// any lock, the take reads whether it does, and where it does answers ErrTreeMove, so the write
	// begins exclusive; it reads that again once it holds its keys, and ends a shared attempt with
	// no write where it now does (ErrConditionFailed).
	Moves *MoveRef
	// ClaimsOfIssues are issues whose claims' trees the take holds, read before it: a claim fact
	// writes its claim's rows, in the claim's tree, which for an operator tree's root is the
	// operator tree, of no issue the record holds (withIssueClaims).
	ClaimsOfIssues []string
	// Projects are projects whose barriers the take holds beside its own and those of the trees
	// it resolves: the projects an earlier attempt of the same write resolved (spec R2), and for
	// an exclusive take every project whose barrier it takes, in exclusive mode.
	Projects []string
	// unfenced is SharedUnfencedForTests: the shared barrier with no write fence and no read
	// fence.
	unfenced bool
}

// needsResolve is whether the scope names something other than tree roots, which a take reads
// the issues, pull requests, heads or claims to resolve.
func (s Scope) needsResolve() bool {
	return len(s.Issues) != 0 || len(s.OptionalIssues) != 0 || len(s.PullRequests) != 0 || len(s.OptionalPullRequests) != 0 ||
		len(s.Claims) != 0 || len(s.Heads) != 0 || len(s.OptionalHeads) != 0 || len(s.Sessions) != 0
}

// Exclusive is the scope of a write that crosses trees: the barrier exclusive.
func Exclusive() Scope { return Scope{Kind: KindExclusive} }

// ExclusiveOf is Exclusive holding, also exclusive, the barriers of projects besides its own.
func ExclusiveOf(projects ...string) Scope { return Scope{Kind: KindExclusive, Projects: projects} }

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

// ForSessions is the scope of the trees of the claims that hold sessions (claim_sessions); a
// session no claim holds gives no tree.
func ForSessions(sessions ...string) Scope { return Scope{Kind: KindTrees, Sessions: sessions} }

// ForIssueIfRecorded is the scope of issue's tree, or of no tree where the issue has no record, as
// an unknown claim gives none.
func ForIssueIfRecorded(issue string) Scope {
	return Scope{Kind: KindTrees, OptionalIssues: []string{issue}}
}

// ForIssueWithAncestor is the scope of issue's tree and of ancestor's, with ancestor's own issue
// key where no record holds it: the scope of a write that reads or writes a step of issue resting
// on ancestor (ProjectReadOfAncestors, the design_gates fence).
func ForIssueWithAncestor(issue, ancestor string) Scope {
	return Scope{Kind: KindTrees, Issues: []string{issue}, OptionalIssues: []string{ancestor}, IssueKeys: []string{ancestor}}
}

// ForIssueKey is the scope of the tree of the issue key names where a record holds it, as
// ForIssueIfRecorded is, and of that issue's own key whether or not one does: the scope of a write
// of an issue that may not be recorded, which readers and writers of a step resting on it hold.
func ForIssueKey(key string) Scope {
	return Scope{Kind: KindTrees, OptionalIssues: []string{key}, IssueKeys: []string{key}}
}

// ForOwnIssueIfRecorded is ForIssueIfRecorded of an issue of the transaction's own project, and no
// tree for an issue of another project (OwnProjectOnly filters OptionalIssues alone). It is the
// issue half of a push to an issue's branch: the push also writes every pull request recorded on
// that branch, of any project (workflow's pushedTo), whose trees its scope's OptionalHeads hold
// (intake.ScopeOf).
func ForOwnIssueIfRecorded(issue string) Scope {
	return Scope{Kind: KindTrees, OptionalIssues: []string{issue}, OwnProjectOnly: true}
}

// MergedRef names the merge of pull request Number of Repo into Base, as the merge's fact names it,
// and the pull request's Branch where the fact names it (a link read's).
type MergedRef struct {
	Repo   string
	Alias  string
	Number int
	Base   string
	Branch string
}

// ForMergedPullRequest is the scope of the merge of pull request number of repo into base (workflow's
// merged): the tree of that pull request, or LGT03 where it is not recorded, and, read in the
// write's transaction before the take, the trees of the pull requests the merge's reads touch
// (withMergedTrees). Its base is the merged pull request's branch, so the merge may read the pull
// requests on that branch (ProjectReadOfBase); one that joins them after the read before the take
// is of a tree the take does not hold, and a write the merge makes to it trips the write fence.
func ForMergedPullRequest(repo string, number int, base string) Scope {
	return Scope{Kind: KindTrees, OptionalPullRequests: []PullRequestRef{{Repo: repo, Number: number}},
		Merged: &MergedRef{Repo: repo, Number: number, Base: base}}
}

// ForApproval is the scope of an approving review of pull request number of repo: that pull
// request's tree, or LGT03 where it is not recorded. Where its issue stands in reviewing, the
// approval's move out of reviewing binds the issue's slot past the review and admission restores
// it in the same fact (admit's SettleFact): an admission grant, which reads the project's live
// issues and writes its slots. The take reads that before it takes anything, as a hint, and where
// the issue stands in reviewing answers ErrSlotOwed, so the write begins exclusive with the start
// reason SlotOwed, its handlers once. Where it does not, the take reads it again under the tree's
// key, and where a fact that committed between the two reads moved the issue to reviewing, ends the
// shared attempt with no write (ErrConditionFailed): the write runs again exclusive.
func ForApproval(repo string, number int) Scope {
	ref := PullRequestRef{Repo: repo, Number: number}
	return Scope{Kind: KindTrees, OptionalPullRequests: []PullRequestRef{ref}, Approval: &ref}
}

// SharedUnfencedForTests is the shared barrier with no tree key, no write fence and no read
// fence: what a fact would run under if the fences and the exclusive scopes were gone. A test's
// control runs a fact under it to show what an order kept by the exclusive barrier keeps. It
// panics outside a test binary, so production can never take it.
func SharedUnfencedForTests() Scope {
	if !testing.Testing() {
		panic("treelock: SharedUnfencedForTests outside a test binary")
	}
	return Scope{Kind: KindNone, unfenced: true}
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

// hold is a transaction's one successful take: its mode, the roots it resolved, the issue keys and
// the projects whose barriers it holds.
type hold struct {
	kind       Kind
	roots      []string
	issueKeys  []string
	projects   []string
	base       *BaseRef
	extraBases []BaseRef
	unfenced   bool
}

// Projects are the projects whose barriers the record's take holds, its own included where the
// take resolved them; nil before a take.
func (h *Held) Projects() []string {
	if h == nil || h.taken == nil {
		return nil
	}
	return h.taken.projects
}

// HeldTrees returns the roots covered by a shared take. The returned slice is read-only.
func HeldTrees(ctx context.Context) ([]string, bool) {
	h := HeldOf(ctx)
	if h == nil || h.taken == nil || h.taken.kind == KindExclusive || h.taken.unfenced {
		return nil, false
	}
	return h.taken.roots, true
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
	fenced   bool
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

// MarkFenced notes that the runner's own attempt (store.TransactScoped) opened the record's
// transaction, whose exclusive take keeps the cross-project fence legion_take_exclusive sets. A
// test's transaction that stands for the runner (MarkRunner alone) writes fixtures of any project,
// so its exclusive take clears that fence.
func (h *Held) MarkFenced() { h.fenced = true }

// Project is the project whose barrier the record's transaction takes.
func (h *Held) Project() string { return h.project }

// Mark is whether the record holds a take, the position Rewind returns it to.
func (h *Held) Mark() bool { return h.taken != nil }

// Rewind forgets a take made after mark: a savepoint rolled back to releases what it took.
func (h *Held) Rewind(mark bool) {
	if !mark && h.taken != nil {
		endFlight(h.taken.kind, h.taken.roots)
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
// is Exclusive of the projects it names. A transaction takes once; a later take checks the held
// scope, never asks PostgreSQL for an upgrade. A test-only waiver takes nothing and runs no hook.
func Take(ctx context.Context, tx pgx.Tx, scope Scope) error {
	if scope.Kind != KindExclusive && scope.Kind != KindTrees && scope.Kind != KindNone {
		return errors.New("tree lock: invalid scope")
	}
	if Serial() {
		scope = ExclusiveOf(scope.Projects...)
	}
	h, err := heldFor(ctx, tx)
	if err != nil {
		return err
	}
	if h.waived {
		return nil
	}
	if scope.Approval != nil && h.taken == nil {
		// The read before the take is a hint of where the approval begins (ErrSlotOwed); the read
		// after the take decides.
		grant, err := approvalOwesSlot(ctx, tx, *scope.Approval)
		if err != nil {
			return err
		}
		if grant {
			return ErrSlotOwed
		}
	}
	if h.taken == nil {
		if err := startReads(ctx, tx, scope); err != nil {
			return err
		}
	}
	if len(scope.Sessions) != 0 {
		if scope, err = withSessionClaims(ctx, tx, h.project, scope); err != nil {
			return err
		}
	}
	if len(scope.ClaimsOfIssues) != 0 {
		if scope, err = withIssueClaims(ctx, tx, scope); err != nil {
			return err
		}
	}
	if len(scope.NewsOfIssues) != 0 {
		if scope, err = withNewsTrees(ctx, tx, scope); err != nil {
			return err
		}
	}
	if len(scope.LinkOwners) != 0 {
		if scope, err = withLinkOwners(ctx, tx, scope); err != nil {
			return err
		}
	}
	if scope.Merged != nil {
		if scope, err = withMergedTrees(ctx, tx, scope); err != nil {
			return err
		}
	}
	if scope.Resting != nil {
		if scope, err = withRestingTrees(ctx, tx, scope); err != nil {
			return err
		}
	}
	if scope.OwnProjectOnly {
		scope.OptionalIssues = slices.DeleteFunc(slices.Clone(scope.OptionalIssues), func(issue string) bool {
			project, _, _ := strings.Cut(issue, "-")
			return !strings.EqualFold(project, h.project)
		})
	}
	if scope.Kind != KindExclusive && (h.taken == nil || h.taken.kind != KindExclusive) {
		if scope, err = resolveRequiredRenames(ctx, tx, scope); err != nil {
			return err
		}
		if scope, err = recordedPullRequests(ctx, tx, scope); err != nil {
			return err
		}
		if scope, err = recordedHeads(ctx, tx, scope); err != nil {
			return err
		}
	}
	if current := h.taken; current != nil {
		if current.kind == KindExclusive {
			return runAfterTake(ctx, scope, current.roots)
		}
		if scope.Kind == KindExclusive {
			return ErrNeedsExclusive
		}
		if current.unfenced {
			return runAfterTake(ctx, scope, current.roots)
		}
		roots := scope.Trees
		if scope.needsResolve() {
			if roots, err = resolve(ctx, tx, scope); err != nil {
				return err
			}
		}
		if !current.covers(roots) || slices.ContainsFunc(scope.IssueKeys, func(key string) bool { return !slices.Contains(current.issueKeys, key) }) {
			return ErrNeedsExclusive
		}
		return runAfterTake(ctx, scope, current.roots)
	}
	var roots, projects []string
	if scope.Kind == KindExclusive {
		waiting := exclusiveWaitOf(ctx)
		_, err := tx.Exec(ctx, takeExclusive, h.project, nonNil(scope.Projects))
		endExclusiveWait(waiting)
		if err != nil {
			return fmt.Errorf("take exclusive barrier: %w", err)
		}
		if !h.fenced {
			if _, err := tx.Exec(ctx, "select set_config('legion.fence', '', true)"); err != nil {
				return fmt.Errorf("clear the exclusive fence of a test's transaction: %w", err)
			}
		}
		projects = scope.Projects
	} else {
		repos, numbers, err := pullRequestArgs(scope.PullRequests)
		if err != nil {
			return err
		}
		headRepos, headBranches := headArgs(scope.Heads)
		if err := tx.QueryRow(ctx, "select roots, projects from legion_take_trees($1, $2::text[], $3::text[], $4::text[], $5::text[], $6::int[], $7::text[], $8::text[], $9::text[], $10::text[], $11::text[])",
			h.project, scope.Issues, scope.OptionalIssues, scope.Trees, repos, numbers, scope.Claims, headRepos, headBranches,
			nonNil(scope.IssueKeys), nonNil(scope.Projects)).Scan(&roots, &projects); err != nil {
			return fmt.Errorf("take tree barrier and keys: %w", err)
		}
		if scope.unfenced {
			// The test-only scope clears the fence legion_take_trees set, so no row write is
			// refused.
			if _, err := tx.Exec(ctx, "select set_config('legion.fence', '', true)"); err != nil {
				return fmt.Errorf("clear the write fence: %w", err)
			}
		}
	}
	h.taken = &hold{kind: scope.Kind, roots: roots, issueKeys: scope.IssueKeys, projects: projects, base: scope.Base, extraBases: scope.ExtraBases, unfenced: scope.unfenced}
	startFlight(scope.Kind, roots)
	if err := runAfterTake(ctx, scope, roots); err != nil {
		return err
	}
	if scope.Approval != nil && scope.Kind == KindTrees {
		// A fact that committed between the read before the take and the take may have moved the
		// issue to reviewing: read again under the key, and end the shared attempt with no write
		// where the approval now owes the slot.
		grant, err := approvalOwesSlot(ctx, tx, *scope.Approval)
		if err != nil {
			return err
		}
		if grant {
			return ErrConditionFailed
		}
	}
	if scope.Moves != nil && scope.Kind == KindTrees {
		// As for an approval: the read before the take chose the scope, and the read under the
		// keys decides; a move that a fact committed in between makes needs the exclusive barrier.
		moves, err := issueMoves(ctx, tx, *scope.Moves)
		if err != nil {
			return err
		}
		if moves {
			return ErrConditionFailed
		}
	}
	return nil
}

// approvalOwesSlot is an early hint for a default plan's active, unjoined reviewer. It does not
// treat later review-shaped steps, such as acceptance, as part of the current review.
func approvalOwesSlot(ctx context.Context, tx pgx.Tx, ref PullRequestRef) (bool, error) {
	var reviewing bool
	if err := tx.QueryRow(ctx, `select exists (
		select 1 from (
			select issue from pull_requests where lower(repo) in (lower($1), lower($3)) and number = $2
			order by (lower(repo) <> lower($1)) limit 1
		) p join issues i on i.key = p.issue where i.phase = 'reviewing'
		and not exists (
			select 1 from plan_tasks t where t.issue = i.key and t.generation = i.generation
			and (t.task <> 'default' or t.running_kind <> 'step' or not exists (
				select 1 from plan_steps s where s.issue = t.issue and s.generation = t.generation
				and s.task = t.task and s.position = t.position and s.role = 'reviewer'
				and s.type = 'review' and not s.together
			) or exists (
				select 1 from plan_steps s where s.issue = t.issue and s.generation = t.generation
				and s.task = t.task and s.position = t.position + 1 and s.together
			))
		))`,
		ref.Repo, ref.Number, ref.Alias).Scan(&reviewing); err != nil {
		return false, fmt.Errorf("read whether the approval of %s#%d owes its issue's slot: %w", ref.Repo, ref.Number, err)
	}
	return reviewing, nil
}

// startReads answers, before the take, the start error of a write that begins exclusive: an
// update of a labelled issue the record does not hold (Scope.Admits, ErrAdmission), and a todo
// that moves its issue between trees (Scope.Moves, ErrTreeMove).
func startReads(ctx context.Context, tx pgx.Tx, scope Scope) error {
	if scope.Admits != "" {
		var recorded bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, scope.Admits).Scan(&recorded); err != nil {
			return fmt.Errorf("read whether %s is recorded: %w", scope.Admits, err)
		}
		if !recorded {
			return ErrAdmission
		}
	}
	if scope.Moves != nil {
		moves, err := issueMoves(ctx, tx, *scope.Moves)
		if err != nil {
			return err
		}
		if moves {
			return ErrTreeMove
		}
	}
	return nil
}

// MoveRef is a Dispatch update of Issue that may move it between trees: it names the issue's
// Dispatch parent ("" for none), the event's sequence (0 for none), whether it is a todo and
// whether a labelled one, and whether it carries a re-read of the Dispatch chain of roots under the
// issue (intake.DispatchIssue.Reread).
type MoveRef struct {
	Issue, Parent              string
	Seq                        int64
	Todo, LabelledTodo, Reread bool
}

// issueMoves is whether the update ref names moves its issue between trees, the cases admission
// runs its own pass for in the fact (admit's applyFact: a re-read; a parent set, changed or
// removed by an event the record has not applied, as record.Issue.Outdates reads an event's
// sequence; a child first recorded under a live tree) and the ones it re-admits a child as a root
// of its own (its orphan and hand-over: a labelled todo of a child, not already one, whose tree's
// root is missing, done or lingering). It reads more widely than admission decides (no liveness),
// which only begins exclusive an update that need not.
func issueMoves(ctx context.Context, tx pgx.Tx, ref MoveRef) (bool, error) {
	if ref.Reread {
		return true, nil
	}
	var moves bool
	if err := tx.QueryRow(ctx, `select
		exists (select 1 from issues c where c.key = $1 and ($5 = 0 or $5 > c.last_dispatch_seq) and coalesce(c.parent, '') <> $2)
		or (not exists (select 1 from issues where key = $1) and $3 and $2 <> '' and exists (select 1 from issues where key = $2))
		or ($4 and exists (select 1 from issues c left join issues r on r.key = c.tree
			where c.key = $1 and c.tree <> c.key and not (c.status = 'todo' and c.handed_over)
				and (r.key is null or r.phase = 'done' or r.linger_until is not null)))`,
		ref.Issue, ref.Parent, ref.Todo, ref.LabelledTodo, ref.Seq).Scan(&moves); err != nil {
		return false, fmt.Errorf("read whether an update of %s moves it between trees: %w", ref.Issue, err)
	}
	return moves, nil
}

// withSessionClaims keeps the trees of the persisted claims the listener can read, including
// released claims. A session may match a release claim and another row, so keep both trees.
func withSessionClaims(ctx context.Context, tx pgx.Tx, project string, scope Scope) (Scope, error) {
	var claims []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(distinct c.token), '{}')
		from unnest($2::text[]) s(session) join claims c on md5(c.session) = md5(s.session)
			and c.session = s.session and c.session <> '' where c.project = lower($1)`, project, scope.Sessions).Scan(&claims); err != nil {
		return scope, fmt.Errorf("read the claims of the sessions %v: %w", scope.Sessions, err)
	}
	scope.Claims = append(slices.Clone(scope.Claims), claims...)
	return scope, nil
}

// withIssueClaims is scope holding the trees of the claims of its ClaimsOfIssues, read before the
// take (an issue's key names its project, so the read needs no project). A claim that moves tree
// after this read is of a tree the take does not hold: the write to it trips the write fence, and
// the write runs again exclusive.
func withIssueClaims(ctx context.Context, tx pgx.Tx, scope Scope) (Scope, error) {
	var trees []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(distinct tree order by tree), '{}') from claims
		where issue = any($1::text[]) and tree <> ''`, scope.ClaimsOfIssues).Scan(&trees); err != nil {
		return scope, fmt.Errorf("read the trees of the claims of %v: %w", scope.ClaimsOfIssues, err)
	}
	scope.Trees = append(slices.Clone(scope.Trees), trees...)
	return scope, nil
}

// newsCreditTrees is the trees of the claims whose standing deliveries (design_news_standing:
// confirmed, not yet folded, and the copies fresh agents inherited) carry an item or an opening of
// an issue of a tree $1 names; it counts every such item, current or not, so it names at least
// every tree design_news_told_in reads a credit from.
const newsCreditTrees = `select coalesce(array_agg(distinct c.tree order by c.tree), '{}') from design_news_standing() s
	join claims c on c.token = s.claim_token
	where exists (select 1 from jsonb_array_elements(coalesce(s.carried -> 'items', '[]'::jsonb) || coalesce(s.carried -> 'openings', '[]'::jsonb)) e
		join issues i on i.key = e ->> 'issue' where i.tree = any($1::text[]))`

// withNewsTrees is scope holding, beside its trees, the tree of each claim whose standing delivery
// carries news of the tree of an issue NewsOfIssues names, read before the take. A delivery that
// appears between this read and the take is caught where the fact reads it: ProjectReadOfNews
// refuses a credit of a tree the take does not hold, and the fact runs again exclusive.
func withNewsTrees(ctx context.Context, tx pgx.Tx, scope Scope) (Scope, error) {
	var trees []string
	if err := tx.QueryRow(ctx, `with told as (select coalesce(array_agg(tree), '{}') as trees from issues where key = any($1::text[]))
		select coalesce(array_agg(distinct c.tree order by c.tree), '{}') from design_news_standing() s join claims c on c.token = s.claim_token, told
		where exists (select 1 from jsonb_array_elements(coalesce(s.carried -> 'items', '[]'::jsonb) || coalesce(s.carried -> 'openings', '[]'::jsonb)) e
			join issues i on i.key = e ->> 'issue' where i.tree = any(told.trees))`, scope.NewsOfIssues).Scan(&trees); err != nil {
		return scope, fmt.Errorf("read the trees whose deliveries carry news of %v: %w", scope.NewsOfIssues, err)
	}
	scope.Trees = append(slices.Clone(scope.Trees), trees...)
	return scope, nil
}

// mergedRow is pull request $2 of repository $1 (compared without case) as the record holds it:
// its repository, branch and base.
const mergedRow = `select repo, branch, base, issue from pull_requests where lower(repo) in (lower($1), lower($3)) and number = $2
	order by (lower(repo) <> lower($1)) limit 1`

// mergedTrees resolves the owners of the open PRs based on the merged branch, the waits and
// merges on branches it may carry, and the rows of the recorded and delivered merge bases.
// A merge into the default branch may carry waits on other branches of the current plan.
// Read those candidates before the take; the handler still checks which branch actually merges.
const mergedTrees = `with carry_bases(branch) as (
		select $2::text
		union select coalesce(nullif(t.branch, ''), $7)
		from issues s join plan_tasks t on t.issue = s.key and t.generation = s.generation
		where s.key = $6 and s.default_branch <> '' and s.default_branch in ($3, $4)
	)
	select coalesce(array_agg(distinct i.tree order by i.tree), '{}'),
		(select coalesce(array_agg(branch order by branch), '{}') from carry_bases where branch <> $2)
	from pull_requests p join issues i on i.key = p.issue
	where lower(p.repo) in (lower($1), lower($5))
	  and ((p.base = $2 and p.state = 'open')
		   or (p.state = 'merged' and p.merged_into_issue_base and p.base in (select branch from carry_bases))
		   or (p.stacked_check_base <> '' and p.stacked_check_base in (select branch from carry_bases))
		   or (p.branch <> '' and p.branch in ($3, $4)))`

// withMergedTrees is scope holding, beside the merged pull request's tree, the trees of the pull
// requests its merge reads (mergedTrees), read before the take, with the merged pull request's
// branch as its base, which those reads read across trees (ProjectReadOfBase). The branch is the
// record's, or, where the record holds no row, the one the fact names (MergedRef.Branch, a link
// read's); with neither, scope is left as it is (a merge's own pull request then raises LGT03 at
// the take). A pull request that joins the read's rows between this read and the take is of a tree
// the take does not hold: a merge's write to it trips the write fence, and the merge runs again
// exclusive.
func withMergedTrees(ctx context.Context, tx pgx.Tx, scope Scope) (Scope, error) {
	merged := scope.Merged
	repo, branch, base, subject := merged.Repo, merged.Branch, "", ""
	err := tx.QueryRow(ctx, mergedRow, merged.Repo, merged.Number, merged.Alias).Scan(&repo, &branch, &base, &subject)
	if errors.Is(err, pgx.ErrNoRows) {
		repo, branch, err = merged.Repo, merged.Branch, nil
	}
	if err != nil {
		return scope, fmt.Errorf("read the merge of %s#%d: %w", merged.Repo, merged.Number, err)
	}
	scope = scope.WithIssueWork(subject)
	if branch == "" {
		return scope, nil
	}
	other := merged.Alias
	if strings.EqualFold(other, repo) {
		other = merged.Repo
	}
	var trees, carryBases []string
	if err := tx.QueryRow(ctx, mergedTrees, repo, branch, base, merged.Base, other, subject, claim.IssueBranch(subject)).Scan(&trees, &carryBases); err != nil {
		return scope, fmt.Errorf("read the trees a merge of %s#%d reads: %w", merged.Repo, merged.Number, err)
	}
	scope.Trees = append(slices.Clone(scope.Trees), trees...)
	scope.Base = &BaseRef{Repo: repo, Branch: branch}
	if other != "" {
		scope.ExtraBases = append(scope.ExtraBases, BaseRef{Repo: other, Branch: branch})
	}
	for _, base := range carryBases {
		scope.ExtraBases = append(scope.ExtraBases, BaseRef{Repo: repo, Branch: base})
		if other != "" {
			scope.ExtraBases = append(scope.ExtraBases, BaseRef{Repo: other, Branch: base})
		}
	}
	return scope, nil
}

func withLinkOwners(ctx context.Context, tx pgx.Tx, scope Scope) (Scope, error) {
	repos, numbers, err := pullRequestArgs(scope.LinkOwners)
	if err != nil {
		return scope, err
	}
	var roots []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(distinct i.tree), '{}') from unnest($1::text[], $2::int[]) pr(repo, number)
		join pull_request_links l on lower(l.repo) = lower(pr.repo) and l.number = pr.number
		join issues i on i.key = l.issue`, repos, numbers).Scan(&roots); err != nil {
		return scope, fmt.Errorf("read the trees of existing pull request links: %w", err)
	}
	scope.Trees = append(slices.Clone(scope.Trees), roots...)
	return scope, nil
}

// RestingRef names the steps a cue writes onto (Scope.Resting): those resting on one of Issues (an
// ancestor a basis opened the step on, or its basis now names; record's GatesRestingOn), those whose
// basis names one of Artifacts as the ancestor's document (GatesForBasisArtifact), those pending
// on one of Asks, an ancestor's open approval request (GatesByPendingAsk), and the steps of
// StepsOf, each an issue whose own step's basis ancestor the write tells (workflow's
// tellBasisChanges).
type RestingRef struct {
	Issues, Artifacts, Asks, StepsOf, ChildrenOf []string
}

// restingTrees is the trees of the steps a RestingRef names, $1 the issues, $2 the documents, $3
// the requests and $4 the issues whose own steps' basis ancestors the write tells: each read's
// indexed prefilter, which may name a step the read leaves out, so the take holds at least the
// trees the cue writes onto.
const restingTrees = `with keys as (
	select g.issue as key from design_gates g
	where g.rests_on && $1::text[] or g.basis_issue = any($1) or g.basis_artifact_id = any($2)
	   or g.artifact_id = any($2) or g.basis_pending_ask = any($3)
	union
	select a.key from design_gates g cross join lateral
		unnest(coalesce(g.rests_on, '{}') || coalesce(array[g.basis_issue], '{}')) a(key)
		where g.issue = any($4::text[]) or g.artifact_id = any($2) or g.basis_artifact_id = any($2)
	union
	select key from dispatch_issues where parent = any($5::text[]) and status not in ('done', 'icebox')
)
select coalesce(array_agg(distinct i.tree) filter (where i.tree is not null), '{}'),
	coalesce(array_agg(k.key) filter (where i.tree is null), '{}')
from keys k left join issues i on i.key = k.key where k.key <> ''`

// withRestingTrees is scope holding the trees of the steps its cue writes onto (restingTrees),
// read before the take. A step that starts resting between this read and the take is of a tree the
// take does not hold: the cue's write to it trips the write fence, and the cue runs again exclusive.
func withRestingTrees(ctx context.Context, tx pgx.Tx, scope Scope) (Scope, error) {
	resting := scope.Resting
	var trees, issueKeys []string
	if err := tx.QueryRow(ctx, restingTrees, nonNil(resting.Issues), nonNil(resting.Artifacts), nonNil(resting.Asks),
		nonNil(resting.StepsOf), nonNil(resting.ChildrenOf)).Scan(&trees, &issueKeys); err != nil {
		return scope, fmt.Errorf("read the trees of the steps resting on %v: %w", *resting, err)
	}
	scope.Trees = append(slices.Clone(scope.Trees), trees...)
	scope.IssueKeys = append(slices.Clone(scope.IssueKeys), issueKeys...)
	return scope, nil
}

// WithIssueWork adds the children and roots a composed workflow apply reads for subject. Their
// exact ownership is checked again after the take, before the workflow uses their standing.
func (scope Scope) WithIssueWork(subject string) Scope {
	if subject == "" {
		return scope
	}
	var resting RestingRef
	if scope.Resting != nil {
		resting = *scope.Resting
	}
	resting.Issues = append(slices.Clone(resting.Issues), subject)
	resting.ChildrenOf = append(slices.Clone(resting.ChildrenOf), subject)
	scope.Resting = &resting
	return scope
}

// ForIssueWork takes the subject's tree and the keys of the roots and children it reads.
func ForIssueWork(subject string) Scope {
	return ForIssues(subject).WithIssueWork(subject)
}

// ProjectReadOfNews guards a read of the news told in tree (record's TreeTold), which counts the
// credits of standing deliveries of any claim: nil where the held shared scope holds tree and the
// tree of every claim whose standing delivery carries news of it (newsCreditTrees), and ProjectRead
// otherwise; with nothing taken, under the exclusive barrier and under a context AllowProjectRead
// marked, nil.
func ProjectReadOfNews(ctx context.Context, tx pgx.Tx, tree string) error {
	h := HeldOf(ctx)
	if h == nil || h.taken == nil || h.taken.kind == KindExclusive || h.taken.unfenced {
		return ProjectRead(ctx)
	}
	if reason, _ := ctx.Value(allowReadKey{}).(string); reason != "" {
		return nil
	}
	var credits []string
	if err := tx.QueryRow(ctx, newsCreditTrees, []string{tree}).Scan(&credits); err != nil {
		return fmt.Errorf("read the trees whose deliveries carry news of %s: %w", tree, err)
	}
	if h.taken.covers(append(credits, tree)) {
		return nil
	}
	return ErrNeedsExclusive
}

// nonNil is values, or an empty slice for nil, which PostgreSQL reads as '{}' and never as null.
func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// takeExclusive takes, exclusive, the barrier of a project and of each other project it names, in
// one sorted order, and then the key every project's exclusive holders share
// (legion_take_exclusive). Go sends it only from this package.
const takeExclusive = "select legion_take_exclusive($1, $2::text[])"

// HoldExclusiveForTests takes in tx what an exclusive take takes, project's barrier exclusive and
// the shared key, for a test's holder that a write under test must wait behind
// (testpg.WaitsBehindTheBarrier). It needs no held record and marks none. Outside a test binary
// it panics (testing.Testing), so production takes the barrier only through Take.
func HoldExclusiveForTests(ctx context.Context, tx pgx.Tx, project string) error {
	if !testing.Testing() {
		panic("treelock: HoldExclusiveForTests outside a test binary")
	}
	if _, err := tx.Exec(ctx, takeExclusive, project, []string{}); err != nil {
		return fmt.Errorf("hold project %s's barrier exclusive for a test: %w", project, err)
	}
	// A test's holder writes the fixtures of any project (a CAPTURE tree through a LEGION pool),
	// so it clears the exclusive fence legion_take_exclusive set, which would refuse those rows.
	if _, err := tx.Exec(ctx, "select set_config('legion.fence', '', true)"); err != nil {
		return fmt.Errorf("clear the exclusive fence of a test's holder: %w", err)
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

// headArgs is heads as the two parallel arrays legion_tree_scope takes.
func headArgs(heads []HeadRef) ([]string, []string) {
	repos := make([]string, len(heads))
	branches := make([]string, len(heads))
	for i, head := range heads {
		repos[i], branches[i] = head.Repo, head.Branch
	}
	return repos, branches
}

func resolve(ctx context.Context, tx pgx.Tx, scope Scope) ([]string, error) {
	scope, err := recordedPullRequests(ctx, tx, scope)
	if err != nil {
		return nil, err
	}
	repos, numbers, err := pullRequestArgs(scope.PullRequests)
	if err != nil {
		return nil, err
	}
	headRepos, headBranches := headArgs(scope.Heads)
	var roots []string
	err = tx.QueryRow(ctx, "select legion_tree_scope($1::text[], $2::text[], $3::text[], $4::text[], $5::int[], $6::text[], $7::text[], $8::text[])",
		scope.Issues, scope.OptionalIssues, scope.Trees, repos, numbers, scope.Claims, headRepos, headBranches).Scan(&roots)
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
	if h.taken.kind == KindExclusive || h.taken.unfenced || h.taken.covers(roots) {
		return nil
	}
	return ErrNeedsExclusive
}

// HasCurrentIssueTree is true only for a real shared take of the recorded issue's current tree.
// An optional key of an unrecorded issue and a test waiver are not tree coverage.
func HasCurrentIssueTree(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	h, err := heldFor(ctx, tx)
	if err != nil {
		return false, err
	}
	if h.taken == nil || h.taken.kind != KindTrees || h.taken.unfenced || len(h.taken.roots) == 0 {
		return false, nil
	}
	var root string
	err = tx.QueryRow(ctx, `select tree from issues where key = $1`, issue).Scan(&root)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return root != "" && slices.Contains(h.taken.roots, root), nil
}

// RequireIssues checks issue coverage without taking another lock.
func RequireIssues(ctx context.Context, tx pgx.Tx, issues ...string) error {
	h, err := heldFor(ctx, tx)
	if err != nil {
		return err
	}
	if h.waived {
		return nil
	}
	if h.taken == nil {
		return ErrNeedsExclusive
	}
	if h.taken.kind == KindExclusive {
		return requireIssueProjects(ctx, tx, h, issues)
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

// ProjectRead guards a read of tree state across the whole project: ErrNeedsExclusive under a
// tree scope or no tree, so the runner reads it again under the exclusive barrier; nil under the
// exclusive barrier, with nothing taken, under a context AllowProjectRead marked, and under
// SharedUnfencedForTests.
func ProjectRead(ctx context.Context) error {
	if reason, _ := ctx.Value(allowReadKey{}).(string); reason != "" {
		return nil
	}
	if h := HeldOf(ctx); h != nil && h.taken != nil && h.taken.kind != KindExclusive && !h.taken.unfenced {
		return ErrNeedsExclusive
	}
	return nil
}

// ProjectReadOfBase guards the read of the open pull requests on base branch of repo: nil where
// the held scope names that base (ForPullRequestHead's or ForBase's Base, the repository compared
// without case), and ProjectRead otherwise. The read crosses trees, so the writes it leads to on a pull
// request of a tree the scope does not hold trip the write fence (LGT01), and the merge-state
// read a shared fact owes for a pull request it moves onto that base or reopens on it is asked
// in the same write (workflow's putPullRequest), so a pull request this read missed is read after
// both commit.
func ProjectReadOfBase(ctx context.Context, repo, branch string) error {
	if h := HeldOf(ctx); h != nil && h.taken != nil {
		if base := h.taken.base; base != nil && strings.EqualFold(base.Repo, repo) && base.Branch == branch {
			return nil
		}
		for _, base := range h.taken.extraBases {
			if strings.EqualFold(base.Repo, repo) && base.Branch == branch {
				return nil
			}
		}
	}
	return ProjectRead(ctx)
}

// ProjectReadOfAncestors guards a read of the steps of every tree that rest on or wait on
// ancestors (record's GatesRestingOn, GatesByPendingAsk, GatesForBasisArtifact): nil where the held
// shared scope holds, for each ancestor, its tree's key, or its issue key where it is not recorded,
// since every writer of a step resting on an ancestor holds that key (the design_gates fence);
// ProjectRead otherwise.
func ProjectReadOfAncestors(ctx context.Context, tx pgx.Tx, ancestors ...string) error {
	return projectReadOfIssueTrees(ctx, tx, "ancestors", ancestors)
}

// ProjectReadOfIssues guards a read of rows of issues of any tree that decides a write of the held
// scope's own trees (workflow's stackedBaseRow: the pull requests on a stacked base branch, which
// decide the wait of a merged pull request's production check): nil where the held shared scope
// holds, for each issue, its tree's key, or its issue key where it is not recorded, so that this
// fact and a fact that changes those rows (a merge of one of those pull requests) exclude each
// other; ProjectRead otherwise, and for no issue.
func ProjectReadOfIssues(ctx context.Context, tx pgx.Tx, issues ...string) error {
	return projectReadOfIssueTrees(ctx, tx, "issues", issues)
}

// projectReadOfIssueTrees is the guard of ProjectReadOfAncestors and ProjectReadOfIssues: nil where
// the held shared scope holds, for each of issues (named what in an error), its tree's key, or its
// issue key where it is not recorded; ProjectRead otherwise, and for no issue.
func projectReadOfIssueTrees(ctx context.Context, tx pgx.Tx, what string, issues []string) error {
	h := HeldOf(ctx)
	if h != nil && h.taken != nil && h.taken.kind == KindExclusive {
		return requireIssueProjects(ctx, tx, h, issues)
	}
	if len(issues) == 0 || h == nil || h.taken == nil || h.taken.kind != KindTrees || h.taken.unfenced {
		return ProjectRead(ctx)
	}
	var uncovered int
	if err := tx.QueryRow(ctx, `select count(*) from unnest($1::text[]) a
		where not exists (select 1 from issues i where i.key = a and i.tree = any($2::text[]))
		  and not (a = any($3::text[]) and not exists (select 1 from issues i where i.key = a))`,
		issues, nonNil(h.taken.roots), nonNil(h.taken.issueKeys)).Scan(&uncovered); err != nil {
		return fmt.Errorf("read the trees of the %s %v: %w", what, issues, err)
	}
	if uncovered == 0 {
		return nil
	}
	return ErrNeedsExclusive
}

// requireIssueProjects prevents an exclusive fact from acting on a foreign tree on the strength
// of its own project's barrier. Refuse before accessing the dependency's state, even when the
// decision would write only a local row and could never trip the write fence.
func requireIssueProjects(ctx context.Context, tx pgx.Tx, h *Held, issues []string) error {
	if !h.fenced || len(issues) == 0 {
		return nil
	}
	var project string
	err := tx.QueryRow(ctx, `select project from (
		select legion_tree_project(case when i.key is null then k.key else i.tree end) as project
		from unnest($1::text[]) k(key) left join issues i on i.key = k.key
		where i.tree <> '' or (i.key is null and strpos(k.key, '-') > 0)
	) named where project <> '' and project <> upper($3) and not (project = any($2::text[]))
	order by project limit 1`, issues, nonNil(h.taken.projects), h.project).Scan(&project)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read projects of the issues %v: %w", issues, err)
	}
	return &pgconn.PgError{Code: "LGT04", Detail: project,
		Message: fmt.Sprintf("tree lock: the exclusive operation needs the barrier of %s", project)}
}

// AllowProjectRead is ctx under which ProjectRead allows a project-wide read for reason, which the
// context keeps. A read with no reason is a programming error.
func AllowProjectRead(ctx context.Context, reason string) context.Context {
	if reason == "" {
		panic("treelock.AllowProjectRead needs the reason the read decides no tree state")
	}
	return context.WithValue(ctx, allowReadKey{}, reason)
}

// Fallback names why the runner ran a write again under another scope: "fence", "placement",
// "unrecorded", "needs exclusive", "aborted", "deadlock" or "condition" (ErrConditionFailed).
type Fallback string

// MaxAttempts is the most attempts the runner makes of one write.
const MaxAttempts = 3

// Next retries a failed take by PostgreSQL's fault policy, or runs it exclusive on a scope
// refusal. LGT04 adds the missing project's barrier to an exclusive attempt without dropping
// the projects it already holds.
func Next(scope Scope, err error, attempt int) (Scope, Fallback, bool) {
	var hookErr afterTakeError
	if errors.As(err, &hookErr) {
		return Scope{}, "", false
	}
	if project, missing := fault.TreeLockMissingProject(err); missing {
		if scope.Kind != KindExclusive || project == "" || slices.Contains(scope.Projects, project) {
			return Scope{}, "", false
		}
		return ExclusiveOf(append(slices.Clone(scope.Projects), project)...), "fence", true
	}
	if scope.Kind == KindExclusive || attempt >= MaxAttempts {
		return Scope{}, "", false
	}
	// A start error after the first attempt (one that a placement or deadlock retry tried again) is
	// no start: what it read moved between attempts, as a stale read before the take finds it under
	// the key (ErrConditionFailed).
	if _, started := StartOf(err); started || errors.Is(err, ErrConditionFailed) {
		return ExclusiveOf(scope.Projects...), "condition", true
	}
	if errors.Is(err, ErrNeedsExclusive) {
		return ExclusiveOf(scope.Projects...), "needs exclusive", true
	}
	sorted := fault.Postgres(fault.TreeLockFallback, err)
	if sorted == nil {
		return Scope{}, "", false
	}
	if sorted.Class == fault.Transient && attempt < 2 {
		return scope, Fallback(sorted.Code), true
	}
	return ExclusiveOf(scope.Projects...), Fallback(sorted.Code), true
}
