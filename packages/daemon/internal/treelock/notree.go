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

// StartOf is the reason the first attempt of a write that err ended begins the write exclusive,
// and whether it does: SlotOwed for ErrSlotOwed, which an approval answers before it takes
// anything. Any other error is a fallback, which Next names.
func StartOf(err error) (Fallback, bool) {
	if errors.Is(err, ErrSlotOwed) {
		return SlotOwed, true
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
		var recorded bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from pull_requests p join issues i on i.key = p.issue
			where lower(p.repo) = lower($1) and p.number = $2)`, ref.Repo, ref.Number).Scan(&recorded); err != nil {
			return Scope{}, fmt.Errorf("read whether %s#%d is recorded: %w", ref.Repo, ref.Number, err)
		}
		if recorded {
			prs = append(prs, ref)
		}
	}
	scope.PullRequests, scope.OptionalPullRequests = prs, nil
	return scope, nil
}
