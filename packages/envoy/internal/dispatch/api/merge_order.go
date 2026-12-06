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
var mergeOrderDependentsRead = mergeOrderDependentsReadOver(refs.IssueRepoTerms)

// mergeOrderDependentsReadOver is mergeOrderDependentsRead with terms, the repository terms over
// the term subjects that resolve each issue (refs.IssueRepoTerms, or
// refs.IssueRepoTermsUnlinkedFrom for unlinkedMergeOrderDependentsStatement).
func mergeOrderDependentsReadOver(terms string) string {
	return `
	with recursive subjects as (
		select distinct l.issue_key as key from issue_links l
		where l.kind = 'merge_after' and l.issue_key = any($1::text[])
	), ` + terms + `
	select i.key, ` + refs.IssueRepoResolved + `, ` + refs.IssueRepoTooDeep + `
	from issues i ` + refs.IssueRepoJoin + `
	where i.key in (select key from subjects)`
}

// mergeOrderDependentsStatement is mergeOrderDependentsRead of every such issue, at any status, in
// key order. A write that names a nonempty merge_after reads with it
// (refuseUnenforcedMergeOrderOf, refuseUnenforcedMergeOrderOfNew), so that write is refused
// whatever the issue's status after it, a PATCH that closes the issue beside it included. A
// reopen of an issue holding a merge order reads with it too (refuseUnenforcedReopen).
var mergeOrderDependentsStatement = mergeOrderDependentsRead + `
	order by i.key`

// openMergeOrderDependentsStatement is mergeOrderDependentsRead of the open issues alone
// (closed_at is null), in key order, which a move reads (readMergeOrderMove,
// refuseUnenforcedMove). A closed issue merges nothing more, so no window need enforce its order
// while it stays closed. Its order is judged again when it reopens (refuseUnenforcedReopen), and a
// clear of the order (merge_after: [], which a closed issue takes) answers that refusal.
var openMergeOrderDependentsStatement = mergeOrderDependentsRead + `
	and i.closed_at is null
	order by i.key`

// unlinkedMergeOrderDependentsStatement is openMergeOrderDependentsStatement with each issue
// resolved as it stands once the children of the issue $2 names are unlinked from it
// (refs.IssueRepoTermsUnlinkedFrom), which the check of a plan's unlinks reads before any of them
// is written (refuseUnenforcedUnlink).
var unlinkedMergeOrderDependentsStatement = mergeOrderDependentsReadOver(refs.IssueRepoTermsUnlinkedFrom("$2")) + `
	and i.closed_at is null
	order by i.key`

// readMergeOrderDependents reads, through q, each issue of keys that holds a merge order as
// statement (mergeOrderDependentsStatement, openMergeOrderDependentsStatement or
// unlinkedMergeOrderDependentsStatement) answers it, with args the statement's parameters after
// $1. An issue of keys holding none, or that statement leaves out, is left out.
func readMergeOrderDependents(ctx context.Context, q queryer, statement string, keys []string, args ...any) ([]mergeOrderDependent, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, statement, append([]any{keys}, args...)...)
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
// dependents with a merge order that the merge window of its repository does not enforce
// (mergeOrderUnenforced). The caller runs it in the write's transaction, through q, after the
// write's own statements, so the refusal rolls back both relation lists and every other change of
// the write.
func (s *server) refuseUnenforcedMergeOrder(ctx context.Context, q queryer, dependents []mergeOrderDependent) error {
	judged := map[string]mergewindow.Coverage{}
	for _, dependent := range dependents {
		why := s.mergeOrderUnenforced(ctx, q, judged, dependent)
		if why == "" {
			continue
		}
		name := dependent.key
		if dependent.name != "" {
			name = dependent.name
		}
		return errorf(apicode.MergeOrderUnavailable,
			"%s cannot hold a merge order (merge_after): %s. %s", name, why, mergeOrderUnavailableRule)
	}
	return nil
}

// mergeOrderUnenforced is why the merge window does not enforce dependent's merge order, as a
// refusal says it, or "" where the window enforces it. The window enforces it only where the issue
// resolves to a repository DISPATCH_MERGE_WINDOW_REPOS names and the window's rules observation of
// that repository is enforced (mergewindow.CoverageOf): fresh, read for the window's exact trunk,
// and requiring merge-window bound to the App the window's active writer posts as. It reads the
// observation through its source, in q, never GitHub, and keeps each repository's coverage in
// judged, so a write that judges several issues reads each repository once.
func (s *server) mergeOrderUnenforced(ctx context.Context, q queryer, judged map[string]mergewindow.Coverage, dependent mergeOrderDependent) string {
	switch {
	case dependent.tooDeep:
		return "its parent chain is too deep to resolve its repository"
	case dependent.repo == nil:
		return "it resolves to no repository, and only a repository's merge window enforces a merge order"
	}
	repo := strings.ToLower(*dependent.repo)
	if !slices.Contains(s.deps.MergeWindowRepos, repo) {
		return fmt.Sprintf("its repository %s is not one this Dispatch runs a merge window for (DISPATCH_MERGE_WINDOW_REPOS)", repo)
	}
	coverage, seen := judged[repo]
	if !seen {
		coverage = s.windowCoverage(ctx, q, repo)
		judged[repo] = coverage
	}
	if coverage.Enforced {
		return ""
	}
	return fmt.Sprintf("on its repository %s, %s (%s)", repo, mergeOrderReasons[coverage.Reason], coverage.Reason)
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

// mergeOrderReopenRule is what the 409 MERGE_ORDER_UNAVAILABLE refusal of a reopen tells its
// caller to do instead, which a PATCH and a status change can each send: clear the order first,
// with a write of merge_after: [] that a closed issue takes alone, and then change the status
// again, or first move the issue back to a repository whose window enforces the order. A status
// change takes no merge_after, and a PATCH also takes the clear beside the status. A closed issue
// takes no write of its own repository or parent, so that move is a write of the issue above it
// or of its project's default repository.
const mergeOrderReopenRule = "Clear the order first with a write of merge_after: [], which a closed issue takes alone, " +
	"then change the status again. A PATCH also takes merge_after: [] beside the status. " +
	"To keep the order, first move the issue back to a repository whose merge window enforces merge order, " +
	"through the issue above it or its project's default repository"

// mergeOrderReopenRefusal is the 409 MERGE_ORDER_UNAVAILABLE refusal of a reopen of key, which
// holds a merge order that the merge window does not enforce for the reason why
// (mergeOrderUnenforced). It reads the order's keys through q, names them, and says how to reopen
// the issue (mergeOrderReopenRule). The reopen of a write (refuseUnenforcedReopen) and the check
// of a status change's plan (refuseUnenforcedReopensOf) both refuse with it, so the two refusals
// say the same.
func mergeOrderReopenRefusal(ctx context.Context, q queryer, key, why string) error {
	rows, err := q.Query(ctx, `
		select target_key from issue_links where issue_key = $1 and kind = $2 order by target_key
	`, key, mergeAfterLink.name)
	if err != nil {
		return fmt.Errorf("read the merge order of %s: %w", key, err)
	}
	order, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the merge order of %s: %w", key, err)
	}
	return errorf(apicode.MergeOrderUnavailable,
		"%s cannot reopen while it holds a merge order (merge_after: %s): %s. %s",
		key, strings.Join(order, ", "), why, mergeOrderReopenRule)
}

// refuseUnenforcedReopen refuses, 409 MERGE_ORDER_UNAVAILABLE, a reopen that leaves key holding a
// merge order that the merge window of the repository it resolves to does not enforce
// (mergeOrderUnenforced). A move reads open issues alone (readMergeOrderMove), so it can carry a
// closed issue holding an order to such a repository, and a window can stop enforcing an order
// while its issue is closed: the order is judged again here, when the issue reopens. The refusal
// names the issue and its order, and says how to reopen it (mergeOrderReopenRefusal). writeIssue
// runs it in the write's transaction after the write's own statements, so it reads the issue as
// the write left it, at any status (mergeOrderDependentsStatement): a reopen that clears the order
// is not refused, and a refusal rolls back the whole write.
//
// Every judgement of a merge order runs under the dependency lock (lockIssueDependencyWrite),
// which every move takes too, so a move and a reopen cannot each judge the other's old state.
// locked is whether the write holds it: writeIssue takes it for a write that reopens an issue it
// read, before any lock, as closed and holding an order. An issue that was closed holding an order
// after that read finds no dependency lock held here, and the write cannot take one behind its
// owner lock, so it is refused 409 ISSUE_CHANGED, to be sent again.
func (s *server) refuseUnenforcedReopen(ctx context.Context, tx pgx.Tx, key string, locked bool) error {
	dependents, err := readMergeOrderDependents(ctx, tx, mergeOrderDependentsStatement, []string{key})
	if err != nil || len(dependents) == 0 {
		return err
	}
	if !locked {
		return errorf(apicode.IssueChanged,
			"%s was closed holding a merge order (merge_after) after this write began. Send the write again", key)
	}
	why := s.mergeOrderUnenforced(ctx, tx, map[string]mergewindow.Coverage{}, dependents[0])
	if why == "" {
		return nil
	}
	return mergeOrderReopenRefusal(ctx, tx, key, why)
}

// refuseUnenforcedReopensOf refuses, 409 MERGE_ORDER_UNAVAILABLE, a plan of several writes, each
// in a transaction of its own, that reopens an issue of reopened holding a merge order that the
// merge window of the repository it resolves to does not enforce (mergeOrderUnenforced), with the
// refusal that the reopen's own write gives (mergeOrderReopenRefusal). The plan's check runs it in
// tx, its transaction, before any write, so a refusal leaves every write of the plan unwritten.
// reopened is in the order of the plan's writes, and the refusal names the first such issue in
// that order, whose write refuseUnenforcedReopen would refuse first. It reads the orders at any
// status (mergeOrderDependentsStatement) and judges each repository once.
func (s *server) refuseUnenforcedReopensOf(ctx context.Context, tx pgx.Tx, reopened []string) error {
	dependents, err := readMergeOrderDependents(ctx, tx, mergeOrderDependentsStatement, reopened)
	if err != nil || len(dependents) == 0 {
		return err
	}
	holders := make(map[string]mergeOrderDependent, len(dependents))
	for _, dependent := range dependents {
		holders[dependent.key] = dependent
	}
	judged := map[string]mergewindow.Coverage{}
	for _, key := range reopened {
		dependent, holds := holders[key]
		if !holds {
			continue
		}
		if why := s.mergeOrderUnenforced(ctx, tx, judged, dependent); why != "" {
			return mergeOrderReopenRefusal(ctx, tx, key, why)
		}
	}
	return nil
}

// mergeOrderMove is the open issues holding a merge order that a move can carry to another
// repository, each with the repository it resolved to before the move: a change of an issue's own
// repository or of its parent moves the issue and every issue under it that inherits its
// repository, and a change of a project's default moves every issue of the project that inherits
// it.
type mergeOrderMove map[string]*string

// readMergeOrderMove reads, in tx before the move's write, each open issue holding a merge order
// among keys and the repository it resolves to (openMergeOrderDependentsStatement). A closed issue
// is left out: it merges nothing more, so a move judges no order of its. Its order is judged again
// when it reopens (refuseUnenforcedReopen), and a clear of the order (merge_after: [], which a
// closed issue takes) answers that refusal.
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
// to another repository whose window does not enforce its merge order (refuseMovedMergeOrders).
// An issue the write closed is left out, as readMergeOrderMove leaves out one closed before it: it
// merges nothing more, and its order is judged again when it reopens (refuseUnenforcedReopen). An
// issue whose repository the move left as it was keeps its order whatever the window observes
// now: the move changed nothing the window judges, and an order whose coverage was lost is the
// window's to report, not a write's to refuse.
func (s *server) refuseUnenforcedMove(ctx context.Context, tx pgx.Tx, before mergeOrderMove) error {
	return s.refuseMovedMergeOrders(ctx, tx, before, openMergeOrderDependentsStatement)
}

// refuseUnenforcedUnlink refuses, 409 MERGE_ORDER_UNAVAILABLE, a plan of several writes whose
// unlinks of children of parent carry an open issue holding a merge order to another repository
// whose window does not enforce it, as refuseUnenforcedMove refuses each unlink's own write. keys
// are each unlinked child and every issue under it: once the child is a root, it and each issue
// under it that took its repository from parent or from above it take the nearest repository
// below parent on their chain, else their project's default. The plan's check runs it in tx, its
// transaction, before any write: it reads what each open holder of keys resolves to now
// (readMergeOrderMove) and once the children are unlinked from parent
// (unlinkedMergeOrderDependentsStatement), and refuses where one moves (refuseMovedMergeOrders).
func (s *server) refuseUnenforcedUnlink(ctx context.Context, tx pgx.Tx, parent string, keys []string) error {
	before, err := readMergeOrderMove(ctx, tx, keys)
	if err != nil {
		return err
	}
	return s.refuseMovedMergeOrders(ctx, tx, before, unlinkedMergeOrderDependentsStatement, parent)
}

// refuseMovedMergeOrders reads each issue before names again through statement, with args its
// parameters after $1, and refuses where one resolves to another repository than before holds, or
// its walk ran out of depth, and the window of what it resolves to does not enforce its merge
// order (refuseUnenforcedMergeOrder). An issue the statement leaves out is left out.
func (s *server) refuseMovedMergeOrders(ctx context.Context, q queryer, before mergeOrderMove, statement string, args ...any) error {
	if len(before) == 0 {
		return nil
	}
	keys := make([]string, 0, len(before))
	for key := range before {
		keys = append(keys, key)
	}
	dependents, err := readMergeOrderDependents(ctx, q, statement, keys, args...)
	if err != nil {
		return err
	}
	moved := dependents[:0]
	for _, dependent := range dependents {
		if !sameRepo(before[dependent.key], dependent.repo) || dependent.tooDeep {
			moved = append(moved, dependent)
		}
	}
	return s.refuseUnenforcedMergeOrder(ctx, q, moved)
}

// sameRepo is whether two resolved repositories are one, names compared without case as GitHub
// compares them.
func sameRepo(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return strings.EqualFold(*left, *right)
}
