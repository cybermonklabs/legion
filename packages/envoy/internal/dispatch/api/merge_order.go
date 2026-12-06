package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// mergeOrderDependent is an issue holding a merge order as mergeOrderDependentsRead answers it:
// the repository it resolves to, nil for none, and whether the walk to it ran out of depth.
// name is how a refusal names the issue where that is not its key: newIssueName for the issue a
// create files (refuseUnenforcedMergeOrderOfNew).
type mergeOrderDependent struct {
	key     string
	repo    *string
	tooDeep bool
	name    string
}

// mergeOrderDependentsRead reads each issue of $1 that holds a merge order (an issue_links row of
// kind merge_after), with the repository it resolves to by the server's one rule
// (refs.IssueRepoTerms, as refs.IssueRepository resolves one key). Each statement below ends it.
var mergeOrderDependentsRead = `
	with recursive subjects as (
		select distinct l.issue_key as key from issue_links l
		where l.kind = 'merge_after' and l.issue_key = any($1::text[])
	), ` + refs.IssueRepoTerms + `
	select i.key, ` + refs.IssueRepoResolved + `, ` + refs.IssueRepoTooDeep + `
	from issues i ` + refs.IssueRepoJoin + `
	where i.key in (select key from subjects)`

// mergeOrderDependentsStatement is mergeOrderDependentsRead of every such issue, at any status, in
// key order. A write that names a nonempty merge_after reads with it
// (refuseUnenforcedMergeOrderOf, refuseUnenforcedMergeOrderOfNew), so that write is refused
// whatever the issue's status after it, a PATCH that closes the issue beside it included.
var mergeOrderDependentsStatement = mergeOrderDependentsRead + `
	order by i.key`

// openMergeOrderDependentsStatement is mergeOrderDependentsRead of the open issues alone
// (closed_at is null), in key order, which a move reads (readMergeOrderMove,
// refuseUnenforcedMove). A closed issue merges nothing more, so no window need enforce its order,
// and its relation lists take no write (409 ISSUE_CLOSED), so a refusal for it would tell the
// caller to make a write that no write can make.
var openMergeOrderDependentsStatement = mergeOrderDependentsRead + `
	and i.closed_at is null
	order by i.key`

// readMergeOrderDependents reads, through q, each issue of keys that holds a merge order as
// statement (mergeOrderDependentsStatement or openMergeOrderDependentsStatement) answers it. An
// issue of keys holding none, or that statement leaves out, is left out.
func readMergeOrderDependents(ctx context.Context, q queryer, statement string, keys []string) ([]mergeOrderDependent, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, statement, keys)
	if err != nil {
		return nil, fmt.Errorf("read the merge orders of %d issues: %w", len(keys), err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergeOrderDependent, error) {
		var dependent mergeOrderDependent
		return dependent, row.Scan(&dependent.key, &dependent.repo, &dependent.tooDeep)
	})
}

// mergeOrderReasons says each coverage reason (mergewindow.CoverageOf) as the refusal writes it.
var mergeOrderReasons = map[string]string{
	mergewindow.CoverageUnread:      "the merge window has no readable observation of its rules",
	mergewindow.CoverageWrongTrunk:  "the merge window's latest observation is of another branch than its trunk",
	mergewindow.CoverageNotRequired: "its trunk's rules do not require the merge-window check",
	mergewindow.CoverageWrongApp:    "its trunk's rules bind the required merge-window check to another App than the one the window posts as, or to none",
	mergewindow.CoverageNoWriter:    "the merge window names no active check writer",
	mergewindow.CoverageStale:       fmt.Sprintf("the merge window's latest observation of its rules is more than %s old", mergewindow.CoverageFresh),
}

// windowCoverage is the merge window's coverage of repo, owner/name lower-cased, as one write
// judges it: its rules observation (Deps.MergeWindowRules) against its window trunk
// (Deps.MergeWindowTrunks), on the server's clock (mergewindow.CoverageAt), each read through q
// where its source can (mergeWindowSources). A source that is not wired, or that fails, gives the
// zero observation or the empty trunk, which mergewindow.CoverageOf judges unavailable, so no
// merge order is written that no read shows enforced.
func (s *server) windowCoverage(ctx context.Context, q queryer, repo string) mergewindow.Coverage {
	rules, trunks := s.mergeWindowSources(q)
	return mergewindow.CoverageAt(ctx, rules, trunks, repo, s.clock().Now())
}

// mergeWindowSourceOn is a merge window source that reads through a queryer of its caller's
// (delivery.WindowRulesSource.On). A write's check reads through its own transaction: a second
// connection of the pool, taken while the transaction holds one, is refused
// (store.ErrNestedAcquire).
type mergeWindowSourceOn interface {
	On(q refs.Queryer) *delivery.WindowRulesSource
}

// mergeWindowSources is Deps' rules and trunk sources, each reading through q where it can
// (mergeWindowSourceOn); any other source, a test's fixture, is read as it is.
func (s *server) mergeWindowSources(q queryer) (mergewindow.RulesSource, mergewindow.TrunkSource) {
	rules, trunks := s.deps.MergeWindowRules, s.deps.MergeWindowTrunks
	if on, ok := rules.(mergeWindowSourceOn); ok {
		rules = on.On(q)
	}
	if on, ok := trunks.(mergeWindowSourceOn); ok {
		trunks = on.On(q)
	}
	return rules, trunks
}

// refuseUnenforcedMergeOrder refuses, 409 MERGE_ORDER_UNAVAILABLE, a write that leaves any issue of
// dependents with a merge order that the merge window of its repository does not enforce. The
// window enforces it only where the issue resolves to a repository DISPATCH_MERGE_WINDOW_REPOS
// names and the window's rules observation of that repository is enforced
// (mergewindow.CoverageOf): fresh, read for the window's exact trunk, and requiring merge-window
// bound to the App the window's active writer posts as. The caller runs it in the write's
// transaction tx after the write's own statements, so the refusal rolls back both relation lists
// and every other change of the write. It reads the observation through its source, in tx, never
// GitHub, and each repository once.
func (s *server) refuseUnenforcedMergeOrder(ctx context.Context, tx pgx.Tx, dependents []mergeOrderDependent) error {
	judged := map[string]mergewindow.Coverage{}
	for _, dependent := range dependents {
		why := ""
		switch {
		case dependent.tooDeep:
			why = "its parent chain is too deep to resolve its repository"
		case dependent.repo == nil:
			why = "it resolves to no repository, and only a repository's merge window enforces a merge order"
		default:
			repo := strings.ToLower(*dependent.repo)
			if !slices.Contains(s.deps.MergeWindowRepos, repo) {
				why = fmt.Sprintf("its repository %s is not one this Dispatch runs a merge window for (DISPATCH_MERGE_WINDOW_REPOS)", repo)
				break
			}
			coverage, seen := judged[repo]
			if !seen {
				coverage = s.windowCoverage(ctx, tx, repo)
				judged[repo] = coverage
			}
			if !coverage.Enforced {
				why = fmt.Sprintf("on its repository %s, %s (%s)", repo, mergeOrderReasons[coverage.Reason], coverage.Reason)
			}
		}
		if why != "" {
			name := dependent.key
			if dependent.name != "" {
				name = dependent.name
			}
			return errorf(apicode.MergeOrderUnavailable,
				"%s cannot hold a merge order (merge_after): %s. %s", name, why, mergeOrderUnavailableRule)
		}
	}
	return nil
}

// mergeOrderUnavailableRule is what the 409 MERGE_ORDER_UNAVAILABLE refusal tells its caller to
// write instead: the wait as blocked_by, which is what main's rule records for a merge-only wait,
// and no second merge_after that would be refused the same way (the architect prompts and
// skills/legion-architect/references/waits.md say the same).
const mergeOrderUnavailableRule = "Record the wait as blocked_by instead, which holds the issue's start until the other issue is done, " +
	"and write no more merge_after where no merge window enforces merge order"

// refuseUnenforcedMergeOrderOf reads each issue of keys that holds a merge order after the write in
// tx, at any status (mergeOrderDependentsStatement), and refuses the write where its repository's
// window does not enforce it (refuseUnenforcedMergeOrder). A write that names a nonempty
// merge_after runs it for its issue, and is refused even where the same write closes the issue.
func (s *server) refuseUnenforcedMergeOrderOf(ctx context.Context, tx pgx.Tx, keys ...string) error {
	dependents, err := readMergeOrderDependents(ctx, tx, mergeOrderDependentsStatement, keys)
	if err != nil {
		return err
	}
	return s.refuseUnenforcedMergeOrder(ctx, tx, dependents)
}

// refuseUnenforcedMergeOrderOfNew is refuseUnenforcedMergeOrderOf for the issue a create files
// under key, read the same way, at any status. Its refusal names that issue as the new issue
// (newIssueName), never by key: a refused create makes no issue, and the project's next issue
// takes key.
func (s *server) refuseUnenforcedMergeOrderOfNew(ctx context.Context, tx pgx.Tx, key string) error {
	dependents, err := readMergeOrderDependents(ctx, tx, mergeOrderDependentsStatement, []string{key})
	if err != nil {
		return err
	}
	for index := range dependents {
		dependents[index].name = newIssueName
	}
	return s.refuseUnenforcedMergeOrder(ctx, tx, dependents)
}

// mergeOrderMove is the open issues holding a merge order that a move can carry to another
// repository, each with the repository it resolved to before the move: a change of an issue's own
// repository or of its parent moves the issue and every issue under it that inherits its
// repository, and a change of a project's default moves every issue of the project that inherits
// it.
type mergeOrderMove map[string]*string

// readMergeOrderMove reads, in tx before the move's write, each open issue holding a merge order
// among keys and the repository it resolves to (openMergeOrderDependentsStatement). A closed issue
// is left out: it merges nothing more, and its relation lists take no write, so a move judges no
// order of its.
func readMergeOrderMove(ctx context.Context, tx pgx.Tx, keys []string) (mergeOrderMove, error) {
	dependents, err := readMergeOrderDependents(ctx, tx, openMergeOrderDependentsStatement, keys)
	if err != nil {
		return nil, err
	}
	before := mergeOrderMove{}
	for _, dependent := range dependents {
		before[dependent.key] = dependent.repo
	}
	return before, nil
}

// refuseUnenforcedMove reads, in tx after the move's write, each issue before names again, open
// issues alone (openMergeOrderDependentsStatement), and refuses the write where one now resolves
// to another repository whose window does not enforce its merge order. An issue the write closed
// is left out, as readMergeOrderMove leaves out one closed before it: it merges nothing more. An
// issue whose repository the move left as it was keeps its order whatever the window observes now:
// the move changed nothing the window judges, and an order whose coverage was lost is the window's
// to report, not a write's to refuse.
func (s *server) refuseUnenforcedMove(ctx context.Context, tx pgx.Tx, before mergeOrderMove) error {
	if len(before) == 0 {
		return nil
	}
	keys := make([]string, 0, len(before))
	for key := range before {
		keys = append(keys, key)
	}
	dependents, err := readMergeOrderDependents(ctx, tx, openMergeOrderDependentsStatement, keys)
	if err != nil {
		return err
	}
	moved := dependents[:0]
	for _, dependent := range dependents {
		if !sameRepo(before[dependent.key], dependent.repo) || dependent.tooDeep {
			moved = append(moved, dependent)
		}
	}
	return s.refuseUnenforcedMergeOrder(ctx, tx, moved)
}

// sameRepo is whether two resolved repositories are one, names compared without case as GitHub
// compares them.
func sameRepo(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return strings.EqualFold(*left, *right)
}
