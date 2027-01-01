package issuekit

import (
	"context"
	"encoding/json"
	"errors"

	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/treelocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func parseIssueParent(raw json.RawMessage) (parent *string, provided bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var key string
		if err := json.Unmarshal(raw, &key); err != nil {
			return nil, core.Errorf(apicode.ParentInput, "parent must be an issue key or null")
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, core.Errorf(apicode.ParentInput, "parent must not be blank")
		}
		return &key, nil
	})
}

func normalizeNeedsChange(add, remove *[]string) (adds, removes []string, err error) {
	if add != nil {
		if adds, err = boundedIssueKeys(apicode.BlockedByInput, "needs_add", *add); err != nil {
			return nil, nil, err
		}
	}
	if remove != nil {
		if removes, err = boundedIssueKeys(apicode.BlockedByInput, "needs_remove", *remove); err != nil {
			return nil, nil, err
		}
	}
	for _, key := range adds {
		if _, both := slices.BinarySearch(removes, key); both {
			return nil, nil, core.Errorf(apicode.BlockedByInput, "%s is in both needs_add and needs_remove", key)
		}
	}
	return adds, removes, nil
}

func NeedsAddWaits(adds []string) core.IssueWaitsInput {
	return core.IssueWaitsInput{Targets: adds, Provided: true, Field: core.BlockedByMember}
}

// RefuseUnseenDependencies refuses a parent or a blocker that the caller may not see, in the words
// of one that does not exist. A write runs it before it waits for a lock.
func RefuseUnseenDependencies(ctx context.Context, q core.Queryer, caller core.ProjectTie, waits core.IssueWaitsInput, parent string) error {
	keys := waits.Targets
	if parent != "" {
		keys = append([]string{parent}, waits.Targets...)
	}
	named, err := core.ReadDependencyKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	seen, credential := core.ReferenceSeen(ctx), core.ListedCredential(ctx, caller)
	if parent != "" {
		if !named[0].SeenBy(caller, credential, seen) {
			return parentNotFound(parent)
		}
		named = named[1:]
	}
	for _, target := range named {
		if !target.SeenBy(caller, credential, seen) {
			return waits.NotFound(target.Key)
		}
	}
	return nil
}

// SeesDependencies says whether each issue of keys exists and the caller may see it. A write that names
// another one is refused, so it takes no tree for what it names: a count of those trees would tell the
// caller which of the issues exist.
func SeesDependencies(ctx context.Context, q core.Queryer, caller core.ProjectTie, keys []string) (bool, error) {
	visible, err := core.IssuesVisibleTo(ctx, q, caller, keys)
	return !slices.Contains(slices.Collect(maps.Values(visible)), false), err
}

func MovesSeenParent(ctx context.Context, q core.Queryer, key string, parent *string, named bool) (bool, error) {
	if !named || parent != nil || !core.ViewerHidesRows(ctx) {
		return named, nil
	}
	current, err := ParentOf(ctx, q, key)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, err
	}
	return core.ParentSeen(ctx, current), nil
}

func parentNotFound(parent string) error {
	return core.Errorf(apicode.ParentInput, core.ParentNotFoundText, parent)
}

func LockIssueOwners(ctx context.Context, tx pgx.Tx, key string, others ...string) (*string, error) {
	var parent *string
	err := lockIssueOwnersAndRead(ctx, tx, key, others, parentKeyRead, &parent)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return parent, nil
}

const parentKeyRead = `select parent_key from issues where key = $1`

// ParentOf answers the parent of issue key, and pgx.ErrNoRows where no issue has that key.
func ParentOf(ctx context.Context, q core.Queryer, key string) (parent *string, err error) {
	err = q.QueryRow(ctx, parentKeyRead, key).Scan(&parent)
	return parent, err
}

func lockIssueOwnersAndRead(ctx context.Context, tx pgx.Tx, key string, others []string, read string, dest ...any) error {
	owners := make([]store.Owner, 0, len(others)+1)
	owners = append(owners, store.IssueOwner(key))
	for _, other := range others {
		owners = append(owners, store.IssueOwner(other))
	}
	return store.LockOwnersAndRead(ctx, tx, owners, read, []any{key}, dest...)
}

const ParentLockAttempts = 2

func LockPatchOwners(ctx context.Context, tx pgx.Tx, key string, named ...string) error {
	_, err := LockIssueOwners(ctx, tx, key, named...)
	return err
}

func lockPatchOwnersAndParent(ctx context.Context, tx pgx.Tx, key string, chainOnReopen, authorityChain bool, named ...string) ([]string, error) {
	checkChain := chainOnReopen || authorityChain
	rows := make([]string, 0, len(named)+2)
	for range ParentLockAttempts {
		var (
			parent, lockedParent *string
			closed, lockedClosed bool
			chain, lockedChain   []string
			err                  error
		)
		read := lockChainRead
		if authorityChain {
			read = authorityLockChainRead
		}
		if checkChain {
			err = tx.QueryRow(ctx, read, key).Scan(&parent, &closed, &chain)
		} else {
			parent, err = ParentOf(ctx, tx, key)
		}
		if err != nil {
			return nil, err
		}
		rows = append(rows[:0], named...)
		if parent != nil {
			rows = append(rows, *parent)
		}
		chainLocked := authorityChain || closed
		if chainLocked {
			rows = append(rows, chain...)
		}
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return nil, err
		}
		if checkChain {
			err = lockIssueOwnersAndRead(ctx, attempt, key, rows, read, &lockedParent, &lockedClosed, &lockedChain)
		} else {
			lockedParent, err = LockIssueOwners(ctx, attempt, key, rows...)
		}
		if err != nil {
			_ = attempt.Rollback(ctx)
			return nil, err
		}
		chainNeeded := authorityChain || lockedClosed
		chainHeld := !chainNeeded || (chainLocked && slices.Equal(chain, lockedChain))
		if core.StringPointersEqual(parent, lockedParent) && chainHeld {
			return lockedChain, attempt.Commit(ctx)
		}
		if err := attempt.Rollback(ctx); err != nil {
			return nil, err
		}
	}
	if !checkChain {
		return nil, core.Errorf(apicode.ParentContended,
			"%s's parent changed at each of %d attempts while this request waited to lock it, so nothing was applied: read the issue and retry", key, ParentLockAttempts)
	}
	return nil, core.Errorf(apicode.ParentContended,
		"%s's parent or the issues above it changed at each of %d attempts while this request waited to lock them, so nothing was applied: read the issue and retry",
		key, ParentLockAttempts)
}

var lockChainRead = `select i.parent_key, i.closed_at is not null,
	case when i.closed_at is not null then ` + refs.IssueAncestorsTerm("i.parent_key") + ` end
	from issues i where i.key = $1`

var authorityLockChainRead = `select i.parent_key, i.closed_at is not null,
	case when i.closed_at is not null then ` + refs.IssueAncestorsTerm("i.parent_key") + `
		else ` + sameProjectAncestorsTerm("i.parent_key", "i.project_key") + ` end
	from issues i where i.key = $1`

func sameProjectAncestorsTerm(parent, project string) string {
	return `(with recursive ` + core.IssueChainSQL(`
			select p.key, p.parent_key, p.labels, p.project_key, 1 as depth
			from issues p where p.key = `+parent+` and p.project_key = `+project+`
		`) + `
		select coalesce(array_agg(key order by depth), '{}') from chain)`
}

func ValidateIssueParent(ctx context.Context, q core.Queryer, key string, caller core.ProjectTie, parent string) error {
	if parent == key {
		return core.Errorf(apicode.ParentInput, "an issue cannot be its own parent")
	}
	parentProject, parentPrivate, err := core.IssueProject(ctx, q, parent)
	if err != nil {
		return err
	}
	if parentProject == "" || (caller.Tied() && !access.CredentialCovers(core.ListedCredential(ctx, caller), parentProject, parentPrivate)) {
		return parentNotFound(parent)
	}
	above, err := refs.IssueAncestors(ctx, q, parent)
	if err != nil {
		return err
	}
	chain := append([]string{parent}, above...)
	for index, ancestor := range chain {
		if ancestor == key {
			seen := core.IssueKeySeen(ctx)
			pathKeys := slices.DeleteFunc(slices.Clone(chain[:index+1]), func(ancestor string) bool { return !seen(ancestor) })
			path := key + " → " + strings.Join(pathKeys, " → ")
			return core.Errorf(apicode.ParentCycle, "would create a cycle: %s", path)
		}
	}
	return RefuseParentTooDeep(ctx, q, key, parent)
}

// RefuseParentTooDeep refuses a parent link that would put an issue, or the deepest issue under
func RefuseParentTooDeep(ctx context.Context, q core.Queryer, child, parent string) error {
	var above, below int
	if err := q.QueryRow(ctx, `
		with recursive up as (
			select parent_key, 1 as depth from issues where key = $1
			union all
			select i.parent_key, u.depth + 1
			from issues i join up u on i.key = u.parent_key
			where u.depth <= $3
		), down as (
			select key, 0 as depth from issues where key = $2
			union all
			select i.key, d.depth + 1
			from issues i join down d on i.parent_key = d.key
			where d.depth <= $3
		)
		select coalesce((select max(depth) from up), 0), coalesce((select max(depth) from down), 0)
	`, parent, child, core.ParentDepthCap).Scan(&above, &below); err != nil {
		return err
	}
	if above+below <= core.ParentDepthCap {
		return nil
	}
	depth := strconv.Itoa(above+below) + " links"
	if above > core.ParentDepthCap || below > core.ParentDepthCap {
		depth = "more than " + core.ParentDepthCapSQL + " links"
	}
	if child == "" {
		return core.Errorf(apicode.ParentTooDeep,
			"an issue under %s would sit %s below its root; an issue sits at most %d links below its root", parent, depth, core.ParentDepthCap)
	}
	return core.Errorf(apicode.ParentTooDeep,
		"moving %s under %s would put the deepest issue under it %s below its root; an issue sits at most %d links below its root", child, parent, depth, core.ParentDepthCap)
}

// RefuseOpenForeignChildren refuses the acceptance write of key, to retro or done, while a child of
// another project is open: a close to done waits for each such child to be done, and a sign-off to
// retro for each to be done or in icebox. The refusal lists the children the caller may see.
func RefuseOpenForeignChildren(ctx context.Context, q core.Queryer, key, project string, caller core.ProjectTie, status string) error {
	closed := []string{"done"}
	if status != "done" {
		closed = append(closed, "icebox")
	}
	rows, err := q.Query(ctx, `
		select i.key, i.project_key, i.status, p.visibility = 'private'
		from issues i
		join projects p on p.key = i.project_key
		where i.parent_key = $1 and i.project_key <> $2 and i.status <> all($3::text[])
		order by i.key
	`, key, project, closed)
	if err != nil {
		return err
	}
	children, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (core.ForeignChildOpen, error) {
		var child core.ForeignChildOpen
		err := row.Scan(&child.Key, &child.Project, &child.Status, &child.Private)
		return child, err
	})
	if err != nil {
		return err
	}
	if len(children) == 0 {
		return nil
	}
	return core.OpenForeignChildrenError{Issue: key, Children: seenForeignChildren(ctx, children, caller)}
}

func seenForeignChildren(ctx context.Context, children []core.ForeignChildOpen, caller core.ProjectTie) []core.ForeignChildOpen {
	projectOf := func(child core.ForeignChildOpen) (string, bool) { return child.Project, child.Private }
	return seenByViewer(ctx, seenBy(ctx, caller, children, projectOf), projectOf)
}

func assertParentLeavesNoDependencyCycle(ctx context.Context, tx pgx.Tx, holder treelocks.Holder, child, parent string) error {
	for _, path := range waitsOfParent(child, parent) {
		if err := assertNoWaitPath(ctx, tx, holder, []workflowstore.DependencyNode{path.from}, path.goal); err != nil {
			return err
		}
	}
	return nil
}

type waitPath struct{ from, goal workflowstore.DependencyNode }

func waitsOfParent(child, parent string) [2]waitPath {
	return [2]waitPath{
		{workflowstore.DependencyNode{Issue: child, Milestone: workflowstore.IssueClose}, workflowstore.DependencyNode{Issue: parent, Milestone: workflowstore.IssueClose}},
		{workflowstore.DependencyNode{Issue: parent, Milestone: workflowstore.IssueStart}, workflowstore.DependencyNode{Issue: child, Milestone: workflowstore.IssueStart}},
	}
}

func writeBlockedBy(ctx context.Context, tx pgx.Tx, holder treelocks.Holder, issue, project string, caller core.ProjectTie, waits core.IssueWaitsInput, removed []string) error {
	targets := waits.Targets
	if err := RefuseBlockedByTargets(ctx, tx, issue, project, caller, waits); err != nil {
		return err
	}
	if err := AssertBlockersLeaveNoWaitPath(ctx, tx, holder, issue, targets); err != nil {
		return err
	}
	if err := core.RemoveBlockers(ctx, tx, issue, removed); err != nil {
		return err
	}
	if len(targets) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		insert into issue_links (issue_key, kind, target_key)
		select $1, 'blocked_by', wanted.target_key from unnest($2::text[]) as wanted(target_key)
		where not exists (
			select 1 from issue_links held
			where held.issue_key = $1 and held.kind = 'blocked_by' and held.target_key = wanted.target_key)
	`, issue, targets)
	return err
}

func RefuseBlockedByTargets(ctx context.Context, q core.Queryer, issue, project string, caller core.ProjectTie, waits core.IssueWaitsInput) error {
	targets := waits.Targets
	if slices.Contains(targets, issue) {
		return waits.SelfRefused(issue)
	}
	for _, target := range targets {
		targetProject, targetPrivate, err := core.IssueProject(ctx, q, target)
		if err != nil {
			return err
		}
		if targetProject == "" || waits.Absent[target] {
			return waits.NotFound(target)
		}
		if targetProject != project && caller.Tied() &&
			!access.CredentialCovers(core.ListedCredential(ctx, caller), targetProject, targetPrivate) {
			return waits.NotFound(target)
		}
	}
	return nil
}

func AssertBlockersLeaveNoWaitPath(ctx context.Context, q core.Queryer, holder treelocks.Holder, issue string, targets []string) error {
	return assertNoWaitPath(ctx, q, holder, deliveriesOf(targets), workflowstore.DependencyNode{Issue: issue, Milestone: workflowstore.IssueStart})
}

func deliveriesOf(issues []string) []workflowstore.DependencyNode {
	nodes := make([]workflowstore.DependencyNode, len(issues))
	for index, issue := range issues {
		nodes[index] = workflowstore.DependencyNode{Issue: issue, Milestone: workflowstore.IssueDelivery}
	}
	return nodes
}

func walkBlockers(targets []string) func(context.Context, pgx.Tx, treelocks.Holder) error {
	return func(ctx context.Context, tx pgx.Tx, holder treelocks.Holder) error {
		return workflowstore.NewDependencyGraph(tx, holder).ReadAll(ctx, deliveriesOf(targets), core.ParentDepthCap)
	}
}

func BlockerChangeOf(ctx context.Context, q core.Queryer, caller core.ProjectTie, before model.Issue, read core.IssueWriteRead) (core.IssueNeedsChange, error) {
	if !read.Waits.Provided && !read.ChangesBlockers {
		return core.IssueNeedsChange{}, nil
	}
	seen, err := core.VisibleBlockers(ctx, q, caller, before.BlockedBy)
	if err != nil {
		return core.IssueNeedsChange{}, err
	}
	removes := read.BlockerRemoves
	if read.Waits.Provided {
		removes = slices.DeleteFunc(slices.Clone(seen), func(key string) bool { return slices.Contains(read.Waits.Targets, key) })
	}
	return mergeNeeds(seen, read.Targets.Targets, removes)
}

func mergeNeeds(seen, adds, removes []string) (core.IssueNeedsChange, error) {
	change := core.IssueNeedsChange{Added: []string{}, Removed: []string{}}
	for _, key := range adds {
		if !slices.Contains(seen, key) {
			change.Added = append(change.Added, key)
		}
	}
	for _, key := range removes {
		if slices.Contains(seen, key) {
			change.Removed = append(change.Removed, key)
		}
	}
	if count := len(seen) + len(change.Added) - len(change.Removed); len(change.Added) > 0 && count > contracts.MaxIssueBlockers {
		return core.IssueNeedsChange{}, apiform.CountExceeded(apicode.BlockedByInput, "blocked_by", count, contracts.MaxIssueBlockers)
	}
	return change, nil
}

func writeNeedsChange(ctx context.Context, tx pgx.Tx, holder treelocks.Holder, issue, project string, caller core.ProjectTie, adds core.IssueWaitsInput, change core.IssueNeedsChange) error {
	if err := RefuseBlockedByTargets(ctx, tx, issue, project, caller, adds); err != nil {
		return err
	}
	if err := AssertBlockersLeaveNoWaitPath(ctx, tx, holder, issue, change.Added); err != nil {
		return err
	}
	if err := core.RemoveBlockers(ctx, tx, issue, change.Removed); err != nil {
		return err
	}
	if len(change.Added) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		insert into issue_links (issue_key, kind, target_key)
		select $1, 'blocked_by', target_key from unnest($2::text[]) as target_key
	`, issue, change.Added)
	return err
}
