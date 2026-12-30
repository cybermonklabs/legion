package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func parseIssueParent(raw json.RawMessage) (parent *string, provided bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var key string
		if err := json.Unmarshal(raw, &key); err != nil {
			return nil, Errorf(apicode.ParentInput, "parent must be an issue key or null")
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, Errorf(apicode.ParentInput, "parent must not be blank")
		}
		return &key, nil
	})
}

// would put an issue deeper is refused (refuseParentTooDeep), so it bounds every recursive issue
const ParentDepthCap = refs.IssueDepthCap

var ParentDepthCapSQL = strconv.Itoa(ParentDepthCap)

var LegionManagedStatusSQL = legionWalkSQL(`select i.key, i.parent_key, i.labels, i.project_key, 0 as depth from issues i where i.key = $1`)

var legionManagedStatusOfRowSQL = legionWalkSQL(`select null::text as key, $1::text as parent_key, $2::text[] as labels, $3::text as project_key, 0 as depth`)

func issueChainSQL(start string) string {
	return `chain as (
		select s.key, s.parent_key, s.labels collate "C" as labels, s.project_key, s.depth from (
			` + start + `
		) s
		union
		select p.key, p.parent_key, p.labels collate "C", c.project_key, c.depth + 1
		from issues p join chain c on p.key = c.parent_key and p.project_key = c.project_key
		where c.depth < ` + ParentDepthCapSQL + `
	)`
}

func legionWalkSQL(start string) string {
	return `with recursive ` + issueChainSQL(start) + ` select ` + legionOnChainSQL
}

const legionOnChainSQL = `exists (
		select 1 from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
	)`

func legionManagedStatus(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	return LegionManagedStatusBy(ctx, tx, LegionManagedStatusSQL, key)
}

func LegionManagedStatusBy(ctx context.Context, tx pgx.Tx, walk, key string) (bool, error) {
	var managed bool
	if err := tx.QueryRow(ctx, walk, key).Scan(&managed); err != nil {
		return false, fmt.Errorf("resolve whether Legion manages the status of %s: %w", key, err)
	}
	return managed, nil
}

func legionManagedStatusOfRow(ctx context.Context, tx pgx.Tx, key, project string, parent *string, labels []string) (bool, error) {
	var managed bool
	if err := tx.QueryRow(ctx, legionManagedStatusOfRowSQL, parent, labels, project).Scan(&managed); err != nil {
		return false, fmt.Errorf("resolve whether Legion manages the status of %s: %w", key, err)
	}
	return managed, nil
}

func normalizeNeedsChange(add, remove *[]string, seenBlockers []string) (adds, removes []string, err error) {
	if add != nil {
		if adds, err = boundedIssueKeys(apicode.BlockedByInput, "needs_add", *add, seenBlockers); err != nil {
			return nil, nil, err
		}
	}
	if remove != nil {
		if removes, err = boundedIssueKeys(apicode.BlockedByInput, "needs_remove", *remove, seenBlockers); err != nil {
			return nil, nil, err
		}
	}
	for _, key := range adds {
		if _, both := slices.BinarySearch(removes, key); both {
			return nil, nil, Errorf(apicode.BlockedByInput, "%s is in both needs_add and needs_remove", key)
		}
	}
	return adds, removes, nil
}

func needsAddWaits(adds []string) IssueWaitsInput {
	return IssueWaitsInput{targets: adds, Provided: true, field: blockedByMember}
}

func LockProjectIssueDependencies(ctx context.Context, tx pgx.Tx, project string) error {
	if err := store.ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))
	`, project); err != nil {
		return fmt.Errorf("lock project issue dependencies: %w", err)
	}
	return nil
}

func LockDeploymentIssueDependencies(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)
	`); err != nil {
		return fmt.Errorf("lock deployment issue dependencies: %w", err)
	}
	return nil
}

func LockIssueDependencyWrite(ctx context.Context, tx pgx.Tx, project, caller string, waits IssueWaitsInput, parent string) error {
	foreign, err := foreignDependencyTargets(ctx, tx, project, caller, waits, parent)
	if err != nil {
		return err
	}
	projects := make([]string, 0, len(foreign)+1)
	projects = append(projects, project)
	for _, target := range foreign {
		projects = append(projects, target.project)
	}
	ordered, err := docs.ProjectsInLockOrder(ctx, tx, projects)
	if err != nil {
		return err
	}
	for _, p := range ordered {
		if err := LockProjectIssueDependencies(ctx, tx, p); err != nil {
			return err
		}
	}
	return LockDeploymentIssueDependencies(ctx, tx)
}

func foreignDependencyTargets(ctx context.Context, q store.Queryer, project, caller string, waits IssueWaitsInput, parent string) ([]dependencyKey, error) {
	keys := waits.targets
	if parent != "" {
		keys = append([]string{parent}, waits.targets...)
	}
	named, err := readDependencyKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	seen := dependencyTargetSeen(ctx, caller)
	namedTargets := named
	if parent != "" {
		namedTargets = named[1:]
		if !seen(named[0]) {
			return nil, parentNotFound(parent)
		}
	}
	for _, target := range namedTargets {
		if !seen(target) {
			return nil, waits.notFound(target.key)
		}
	}
	foreign := make([]dependencyKey, 0, len(named))
	for _, dependency := range named {
		if dependency.project != "" && dependency.project != project {
			foreign = append(foreign, dependency)
		}
	}
	return foreign, nil
}

func dependencyTargetSeen(ctx context.Context, caller string) func(dependencyKey) bool {
	seen := ReferenceSeen(ctx)
	credential := ListedCredential(ctx, caller)
	return func(dependency dependencyKey) bool {
		return (caller == "" || dependency.project != "" &&
			access.CredentialCovers(credential, dependency.project, dependency.private)) && seen(dependency.project)
	}
}

func visibleBlockers(ctx context.Context, q store.Queryer, caller string, keys []string) ([]string, error) {
	if len(keys) == 0 || (caller == "" && !ViewerHidesRows(ctx)) {
		return keys, nil
	}
	targets, err := readDependencyKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	seen := dependencyTargetSeen(ctx, caller)
	visible := make([]string, 0, len(keys))
	for _, target := range targets {
		if seen(target) {
			visible = append(visible, target.key)
		}
	}
	return visible, nil
}

type dependencyKey struct {
	key, project string
	private      bool
}

func readDependencyKeys(ctx context.Context, q store.Queryer, keys []string) ([]dependencyKey, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select named.key, coalesce(i.project_key, ''), coalesce(p.visibility = 'private', false)
		from unnest($1::text[]) with ordinality as named(key, position)
		left join issues i on i.key = named.key
		left join projects p on p.key = i.project_key
		order by named.position
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the parent and the targets: %w", err)
	}
	named, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dependencyKey, error) {
		var target dependencyKey
		return target, row.Scan(&target.key, &target.project, &target.private)
	})
	if err != nil {
		return nil, fmt.Errorf("read the projects of the parent and the targets: %w", err)
	}
	return named, nil
}

func IssuesVisibleTo(ctx context.Context, q Queryer, caller string, keys []string) (map[string]bool, error) {
	named, err := readDependencyKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	seen, credential := ReferenceSeen(ctx), ListedCredential(ctx, caller)
	visible := make(map[string]bool, len(named))
	for _, issue := range named {
		visible[issue.key] = issue.project != "" && seen(issue.project) &&
			(caller == "" || access.CredentialCovers(credential, issue.project, issue.private))
	}
	return visible, nil
}

func parentNotFound(parent string) error {
	return Errorf(apicode.ParentInput, "parent issue %s not found", parent)
}

func readPatchIssues(ctx context.Context, q Queryer, key, parent string) (bool, error) {
	var issueFound, parentFound bool
	if err := q.QueryRow(ctx, `select exists (select 1 from issues where key = $1), $2 = '' or exists (select 1 from issues where key = $2)`,
		key, parent).Scan(&issueFound, &parentFound); err != nil {
		return false, fmt.Errorf("read whether %s and its named parent exist: %w", key, err)
	}
	if !issueFound {
		return false, pgx.ErrNoRows
	}
	return !parentFound, nil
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
		if checkChain {
			err = store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(q store.Queryer) error {
				if authorityChain {
					return q.QueryRow(ctx, authorityLockChainRead, key).Scan(&parent, &closed, &chain)
				}
				return q.QueryRow(ctx, lockChainRead, key).Scan(&parent, &closed, &chain)
			})
		} else {
			err = tx.QueryRow(ctx, parentKeyRead, key).Scan(&parent)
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
			if err = LockIssueWriteOwners(ctx, attempt, append(rows, key)); err == nil {
				err = store.AsOwnerIn(ctx, attempt, store.OwnerWalksIssueTree, func(q store.Queryer) error {
					if authorityChain {
						return q.QueryRow(ctx, authorityLockChainRead, key).Scan(&lockedParent, &lockedClosed, &lockedChain)
					}
					return q.QueryRow(ctx, lockChainRead, key).Scan(&lockedParent, &lockedClosed, &lockedChain)
				})
			}
		} else {
			lockedParent, err = LockIssueOwners(ctx, attempt, key, rows...)
		}
		if err != nil {
			_ = attempt.Rollback(ctx)
			return nil, err
		}
		chainNeeded := authorityChain || lockedClosed
		chainHeld := !chainNeeded || (chainLocked && slices.Equal(chain, lockedChain))
		if StringPointersEqual(parent, lockedParent) && chainHeld {
			return lockedChain, attempt.Commit(ctx)
		}
		if err := attempt.Rollback(ctx); err != nil {
			return nil, err
		}
	}
	if !checkChain {
		return nil, Errorf(apicode.ParentContended,
			"%s's parent changed at each of %d attempts while this request waited to lock it, so nothing was applied: read the issue and retry", key, ParentLockAttempts)
	}
	return nil, Errorf(apicode.ParentContended,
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
	return `(with recursive ` + issueChainSQL(`
			select p.key, p.parent_key, p.labels, p.project_key, 1 as depth
			from issues p where p.key = `+parent+` and p.project_key = `+project+`
		`) + `
		select coalesce(array_agg(key order by depth), '{}') from chain)`
}

func validateIssueParent(ctx context.Context, q Queryer, key, caller, parent string) error {
	if parent == key {
		return Errorf(apicode.ParentInput, "an issue cannot be its own parent")
	}
	parentProject, parentPrivate, err := IssueProject(ctx, q, parent)
	if err != nil {
		return err
	}
	if parentProject == "" || (caller != "" && !access.CredentialCovers(ListedCredential(ctx, caller), parentProject, parentPrivate)) {
		return parentNotFound(parent)
	}
	above, err := refs.IssueAncestors(ctx, q, parent)
	if err != nil {
		return err
	}
	chain := append([]string{parent}, above...)
	for index, ancestor := range chain {
		if ancestor == key {
			pathKeys := slices.Clone(chain[:index+1])
			hidden, err := HiddenIssueKeys(ctx, q, slices.Clone(pathKeys))
			if err != nil {
				return err
			}
			pathKeys = slices.DeleteFunc(pathKeys, func(key string) bool { return hidden[key] })
			path := key + " → " + strings.Join(pathKeys, " → ")
			return Errorf(apicode.ParentCycle, "would create a cycle: %s", path)
		}
	}
	return refuseParentTooDeep(ctx, q, key, parent)
}

func refuseParentTooDeep(ctx context.Context, q Queryer, child, parent string) error {
	var above, below int
	if err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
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
	`, parent, child, ParentDepthCap).Scan(&above, &below)
	}); err != nil {
		return err
	}
	if above+below <= ParentDepthCap {
		return nil
	}
	depth := strconv.Itoa(above+below) + " links"
	if above > ParentDepthCap || below > ParentDepthCap || ViewerHidesRows(ctx) {
		depth = "more than " + ParentDepthCapSQL + " links"
	}
	if child == "" {
		return Errorf(apicode.ParentTooDeep,
			"an issue under %s would sit %s below its root; an issue sits at most %d links below its root", parent, depth, ParentDepthCap)
	}
	return Errorf(apicode.ParentTooDeep,
		"moving %s under %s would put the deepest issue under it %s below its root; an issue sits at most %d links below its root", child, parent, depth, ParentDepthCap)
}

type foreignChildOpen struct {
	Key     string `json:"key"`
	Project string `json:"project"`
	Status  string `json:"status"`
	private bool
}

// /api/v2/issues/{key} answer an acceptance write that refuseOpenForeignChildren refuses, naming
type ForeignChildOpenError struct {
	Code   string             `json:"code"`
	Error  string             `json:"error"`
	Issues []foreignChildOpen `json:"issues"`
}

// openForeignChildrenError is refuseOpenForeignChildren's refusal, which the route answers with
type openForeignChildrenError struct {
	issue    string
	children []foreignChildOpen
}

func (e openForeignChildrenError) Error() string {
	named := ""
	if len(e.children) > 0 {
		children := make([]string, len(e.children))
		for index, child := range e.children {
			children[index] = fmt.Sprintf("%s (%s, %s)", child.Key, child.Project, child.Status)
		}
		named = ": " + strings.Join(children, ", ")
	}
	return fmt.Sprintf("%s has an open child of another project%s; it is accepted only once each is done or in icebox, and closed only once each is done",
		e.issue, named)
}

func (e openForeignChildrenError) body(code string) ForeignChildOpenError {
	return ForeignChildOpenError{Code: code, Error: e.Error(), Issues: e.children}
}

// refuseOpenForeignChildren refuses the acceptance write of key, to retro or done, while a child of
// another project is open: a close to done waits for each such child to be done, and a sign-off to
// retro for each to be done or in icebox. The refusal lists the children the caller may see.
func refuseOpenForeignChildren(ctx context.Context, q Queryer, key, project, caller, status string) error {
	closed := []string{"done"}
	if status != "done" {
		closed = append(closed, "icebox")
	}
	var children []foreignChildOpen
	err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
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
		children, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (foreignChildOpen, error) {
			var child foreignChildOpen
			err := row.Scan(&child.Key, &child.Project, &child.Status, &child.private)
			return child, err
		})
		return err
	})
	if err != nil {
		return err
	}
	if len(children) == 0 {
		return nil
	}
	return openForeignChildrenError{issue: key, children: seenForeignChildren(ctx, children, caller)}
}

func seenForeignChildren(ctx context.Context, children []foreignChildOpen, caller string) []foreignChildOpen {
	projectOf := func(child foreignChildOpen) (string, bool) { return child.Project, child.private }
	return seenByViewer(ctx, seenBy(ctx, caller, children, projectOf), projectOf)
}

func assertParentLeavesNoDependencyCycle(ctx context.Context, tx pgx.Tx, child, parent string) error {
	if err := assertNoWaitPath(ctx, tx, []workflowstore.DependencyNode{
		{Issue: child, Milestone: workflowstore.IssueClose},
	}, workflowstore.DependencyNode{Issue: parent, Milestone: workflowstore.IssueClose}); err != nil {
		return err
	}
	return assertNoWaitPath(ctx, tx, []workflowstore.DependencyNode{
		{Issue: parent, Milestone: workflowstore.IssueStart},
	}, workflowstore.DependencyNode{Issue: child, Milestone: workflowstore.IssueStart})
}

func writeBlockedBy(ctx context.Context, tx pgx.Tx, issue, project, caller string, waits IssueWaitsInput) error {
	targets := waits.targets
	if err := refuseBlockedByTargets(ctx, tx, issue, project, caller, waits); err != nil {
		return err
	}
	if err := assertBlockersLeaveNoWaitPath(ctx, tx, issue, targets); err != nil {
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

func refuseBlockedByTargets(ctx context.Context, q Queryer, issue, project, caller string, waits IssueWaitsInput) error {
	targets := waits.targets
	if slices.Contains(targets, issue) {
		return waits.selfRefused(issue)
	}
	for _, target := range targets {
		targetProject, targetPrivate, err := IssueProject(ctx, q, target)
		if err != nil {
			return err
		}
		if targetProject == "" || waits.absent[target] {
			return waits.notFound(target)
		}
		if targetProject != project && caller != "" &&
			!access.CredentialCovers(ListedCredential(ctx, caller), targetProject, targetPrivate) {
			return waits.notFound(target)
		}
	}
	return nil
}

func assertBlockersLeaveNoWaitPath(ctx context.Context, q Queryer, issue string, targets []string) error {
	from := make([]workflowstore.DependencyNode, len(targets))
	for index, target := range targets {
		from[index] = workflowstore.DependencyNode{Issue: target, Milestone: workflowstore.IssueDelivery}
	}
	return assertNoWaitPath(ctx, q, from, workflowstore.DependencyNode{Issue: issue, Milestone: workflowstore.IssueStart})
}

type IssueNeedsChange struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

func (change IssueNeedsChange) moved() bool {
	return len(change.Added) > 0 || len(change.Removed) > 0
}

func blockerChangeOf(ctx context.Context, q store.Queryer, caller string, before model.Issue, read issueWriteRead) (IssueNeedsChange, error) {
	if !read.waits.Provided && !read.changesBlockers {
		return IssueNeedsChange{}, nil
	}
	seen, err := visibleBlockers(ctx, q, caller, before.BlockedBy)
	if err != nil {
		return IssueNeedsChange{}, err
	}
	removes := read.blockerRemoves
	if read.waits.Provided {
		removes = slices.DeleteFunc(slices.Clone(seen), func(key string) bool { return slices.Contains(read.waits.targets, key) })
	}
	return mergeNeeds(seen, read.targets, removes)
}

func mergeNeeds(seen []string, named IssueWaitsInput, removes []string) (IssueNeedsChange, error) {
	change := IssueNeedsChange{Added: []string{}, Removed: []string{}}
	for _, key := range named.targets {
		if !slices.Contains(seen, key) {
			change.Added = append(change.Added, key)
		}
	}
	for _, key := range removes {
		if slices.Contains(seen, key) {
			change.Removed = append(change.Removed, key)
		}
	}
	count := len(seen) + len(change.Added) - len(change.Removed)
	if len(change.Added) > 0 && count > contracts.MaxIssueBlockers {
		return IssueNeedsChange{}, apiform.CountExceeded(named.code(), named.field, count, contracts.MaxIssueBlockers)
	}
	return change, nil
}

func writeNeedsChange(ctx context.Context, tx pgx.Tx, issue, project, caller string, adds IssueWaitsInput, change IssueNeedsChange) error {
	if err := refuseBlockedByTargets(ctx, tx, issue, project, caller, adds); err != nil {
		return err
	}
	if err := assertBlockersLeaveNoWaitPath(ctx, tx, issue, change.Added); err != nil {
		return err
	}
	if err := removeBlockers(ctx, tx, issue, change.Removed); err != nil {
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

func removeBlockers(ctx context.Context, tx pgx.Tx, issue string, removed []string) error {
	if len(removed) == 0 {
		return nil
	}
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		store.QueueAsOwner(b, store.OwnerWalksIssueTree, func(b *store.WriteBatch) {
			b.Queue("", `
				delete from issue_links where issue_key = $1 and kind = 'blocked_by' and target_key = any($2::text[])
			`, issue, removed)
		})
		return nil
	})
}

func StringPointersEqual(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}
