package treelock

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// A fact with no tree holds the barrier shared and no tree key because what it would write is in
// no tree: a base push of a branch on which no open recorded pull request is based, and the
// synchronize, close and dequeue of a pull request the record does not hold (spec R2). That
// condition can change under a fact of another tree, which no key of this fact excludes, so the
// fact's handler reads it again inside its transaction, under the shared barrier, and where it is
// false ends the attempt with ErrConditionFailed before it writes anything: the runner then runs
// the fact again exclusive (Next).

// ErrConditionFailed ends the attempt of a fact with no tree (NoTree) whose own read, in its
// transaction, finds the condition it runs with no tree on false: a base push finds an open
// recorded pull request based on its branch, and a synchronize, close or dequeue finds its pull
// request recorded. It also ends the shared attempt of an approval whose read under its tree's key
// finds the issue in reviewing, which its read before the take did not (ForApproval). The attempt
// has written nothing. The runner runs the fact again exclusive, with the fallback "condition"
// (Next).
var ErrConditionFailed = errors.New("tree lock: the condition a fact with no tree runs on is false, so it runs again exclusive")

// SlotOwed is the reason an approval begins exclusive: it owes its issue's slot, which admission
// restores in the same fact, an admission grant (ForApproval, Verification v34). The census line of
// such a fact names it as the reason it began exclusive; it is no fallback.
const SlotOwed Fallback = "slot_owed"

// ErrSlotOwed ends, before it takes anything, the first attempt of an approval whose read before
// the take finds the issue in reviewing (ForApproval): the runner begins the fact again under the
// exclusive barrier with the start reason SlotOwed, and counts no fallback (StartOf).
var ErrSlotOwed = errors.New("tree lock: the approval owes its issue's slot, an admission grant, so it begins exclusive")

// Admission is the reason a Dispatch update of a labelled issue the record does not hold begins
// exclusive: its record is admission's (an admission grant, spec R2), which reads the project
// (Scope.Admits).
const Admission Fallback = "admission"

// ErrAdmission ends, before it takes anything, the first attempt of a Dispatch update whose read
// before the take finds its labelled issue unrecorded (Scope.Admits): the fact begins exclusive with
// the start reason Admission.
var ErrAdmission = errors.New("tree lock: the issue is not recorded, and its record is admission's, so the update begins exclusive")

// TreeMove is the reason a Dispatch update that moves a child of a tree to a root of its own
// begins exclusive: a move between trees (spec R2), whose write names the tree it leaves and the
// one it opens (Scope.Moves).
const TreeMove Fallback = "tree_move"

// ErrTreeMove ends, before it takes anything, the first attempt of a Dispatch update whose read
// before the take finds it moves its issue out of its tree (Scope.Moves): the fact begins exclusive
// with the start reason TreeMove.
var ErrTreeMove = errors.New("tree lock: the update moves its issue out of its tree, so it begins exclusive")

// StartOf is the reason the first attempt of a write that err ended begins the write exclusive,
// and whether it does: SlotOwed, Admission or TreeMove, which a take answers before it takes
// anything. Any other error is a fallback, which Next names.
func StartOf(err error) (Fallback, bool) {
	switch {
	case errors.Is(err, ErrSlotOwed):
		return SlotOwed, true
	case errors.Is(err, ErrAdmission):
		return Admission, true
	case errors.Is(err, ErrTreeMove):
		return TreeMove, true
	}
	return "", false
}

// ForBase is the scope of a base push of branch in repo (intake.BasePush): the barrier shared and
// no tree key, under which the push's read of the open pull requests based on branch passes
// (ProjectReadOfBase). The push writes nothing where none is; where one is, its handler ends the
// attempt with ErrConditionFailed.
func ForBase(repo, branch string) Scope {
	return Scope{Kind: KindNone, Base: &BaseRef{Repo: repo, Branch: branch}}
}

// ForPullRequestIfRecorded is the scope of a fact of pull request ref: its issue's tree where the
// record holds it, and no tree where it does not (recordedPullRequests), which the fact's handler
// reads again in its transaction (ErrConditionFailed).
func ForPullRequestIfRecorded(ref PullRequestRef) Scope {
	return Scope{Kind: KindTrees, OptionalPullRequests: []PullRequestRef{ref}}
}

// ForPullRequestHeadIfRecorded is the scope of a push to branch, the head branch of a pull request
// an issue links in repo: the tree of every pull request recorded on that head, and no tree where
// none is (recordedHeads), since such a push writes nothing on the head; its handler reads the
// head's pull requests again in its transaction (ErrConditionFailed). The push is also the base push
// of branch in baseRepo, the repository GitHub sent it in, so the scope allows that base's read of
// its open pull requests (ProjectReadOfBase); a write that read leads to on a pull request of
// another tree trips the write fence.
func ForPullRequestHeadIfRecorded(repo, branch, baseRepo string) Scope {
	return Scope{Kind: KindTrees, OptionalHeads: []HeadRef{{Repo: repo, Branch: branch}}, Base: &BaseRef{Repo: baseRepo, Branch: branch}}
}

// NoTree says whether ctx's transaction holds the barrier shared and no tree key: the take of a
// fact with no tree, ForBase or a ForPullRequestIfRecorded whose pull request was not recorded. It
// is false under the exclusive barrier, with nothing taken and under SharedUnfencedForTests.
func NoTree(ctx context.Context) bool {
	h := HeldOf(ctx)
	return h != nil && h.taken != nil && h.taken.kind != KindExclusive && !h.taken.unfenced && len(h.taken.roots) == 0
}

// recordedPullRequests is scope with each of its optional pull requests that the record holds
// moved into its pull requests, whose trees the take resolves, and the rest dropped. It reads
// before the take, which resolves the scope under the barrier: a pull request recorded between the
// two is in no key the take holds, and the handler's own read in the transaction finds it
// (ErrConditionFailed). A pull request counts as recorded as legion_tree_scope resolves one: its
// row, the repository compared without case, joined to its issue. Each is read by its repository
// and number, one statement apiece, so the read binds one pull request's row, as the read fence's
// walk requires of a read of tree state (record's TestEveryProjectReadOfTreeStateRefusesUnderATreeScope);
// a scope names one (ForPullRequestIfRecorded).
func recordedPullRequests(ctx context.Context, tx pgx.Tx, scope Scope) (Scope, error) {
	if len(scope.OptionalPullRequests) == 0 {
		return scope, nil
	}
	prs := slices.Clone(scope.PullRequests)
	for _, ref := range scope.OptionalPullRequests {
		repo, err := recordedRepository(ctx, tx, ref)
		if err != nil {
			return Scope{}, err
		}
		if repo != "" {
			ref.Repo = repo
			prs = append(prs, ref)
		}
	}
	scope.PullRequests, scope.OptionalPullRequests = prs, nil
	return scope, nil
}

// recordedRepository uses the repository the fact names first, then its configured rename
// partner. The scope's second resolution still checks that the selected row stays in its tree.
func recordedRepository(ctx context.Context, tx pgx.Tx, ref PullRequestRef) (string, error) {
	var repo string
	err := tx.QueryRow(ctx, `select p.repo from pull_requests p join issues i on i.key = p.issue
		where lower(p.repo) in (lower($1), lower($3)) and p.number = $2
		order by (lower(p.repo) <> lower($1)) limit 1`, ref.Repo, ref.Number, ref.Alias).Scan(&repo)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read whether %s#%d is recorded: %w", ref.Repo, ref.Number, err)
	}
	return repo, nil
}

func resolveRequiredRenames(ctx context.Context, tx pgx.Tx, scope Scope) (Scope, error) {
	if !slices.ContainsFunc(scope.PullRequests, func(ref PullRequestRef) bool { return ref.Alias != "" }) {
		return scope, nil
	}
	scope.PullRequests = slices.Clone(scope.PullRequests)
	for i, ref := range scope.PullRequests {
		if ref.Alias == "" {
			continue
		}
		repo, err := recordedRepository(ctx, tx, ref)
		if err != nil {
			return scope, err
		}
		if repo != "" {
			scope.PullRequests[i].Repo = repo
		}
	}
	return scope, nil
}

// recordedHeads is scope with each of its optional heads on which the record holds a pull request
// moved into its heads, whose trees the take resolves, and the rest dropped, read before the take
// as recordedPullRequests reads: a pull request recorded on the head between the two is in no key
// the take holds, and the handler's own read in the transaction finds it (ErrConditionFailed). A
// head counts as recorded as legion_tree_scope resolves one: a row on its branch, the repository
// compared without case, joined to its issue; one statement a head.
func recordedHeads(ctx context.Context, tx pgx.Tx, scope Scope) (Scope, error) {
	if len(scope.OptionalHeads) == 0 {
		return scope, nil
	}
	heads := slices.Clone(scope.Heads)
	for _, ref := range scope.OptionalHeads {
		var recorded bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from pull_requests p join issues i on i.key = p.issue
			where lower(p.repo) = lower($1) and p.branch = $2)`, ref.Repo, ref.Branch).Scan(&recorded); err != nil {
			return Scope{}, fmt.Errorf("read whether a pull request is recorded on %s:%s: %w", ref.Repo, ref.Branch, err)
		}
		if recorded {
			heads = append(heads, ref)
		}
	}
	scope.Heads, scope.OptionalHeads = heads, nil
	return scope, nil
}
