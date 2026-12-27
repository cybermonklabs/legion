package api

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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func parseIssueParent(raw json.RawMessage) (parent *string, provided bool, err error) {
	return decodeTriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var key string
		if err := json.Unmarshal(raw, &key); err != nil {
			return nil, errorf(apicode.ParentInput, "parent must be an issue key or null")
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, errorf(apicode.ParentInput, "parent must not be blank")
		}
		return &key, nil
	})
}

// would put an issue deeper is refused (refuseParentTooDeep), so it bounds every recursive issue
const parentDepthCap = refs.IssueDepthCap

var parentDepthCapSQL = strconv.Itoa(parentDepthCap)

// that refuseParentTooDeep would have refused.
var legionManagedStatusSQL = legionWalkSQL(`select i.key, i.parent_key, i.labels, i.project_key, 0 as depth from issues i where i.key = $1`)

var legionManagedStatusOfRowSQL = legionWalkSQL(`select null::text as key, $1::text as parent_key, $2::text[] as labels, $3::text as project_key, 0 as depth`)

func issueChainSQL(start string) string {
	return `chain as (
		select s.key, s.parent_key, s.labels collate "C" as labels, s.project_key, s.depth from (
			` + start + `
		) s
		union
		select p.key, p.parent_key, p.labels collate "C", c.project_key, c.depth + 1
		from issues p join chain c on p.key = c.parent_key and p.project_key = c.project_key
		where c.depth < ` + parentDepthCapSQL + `
	)`
}

func legionWalkSQL(start string) string {
	return `with recursive ` + issueChainSQL(start) + ` select ` + legionOnChainSQL
}

const legionOnChainSQL = `exists (
		select 1 from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
	)`

func legionManagedStatus(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	return legionManagedStatusBy(ctx, tx, legionManagedStatusSQL, key)
}

func legionManagedStatusBy(ctx context.Context, tx pgx.Tx, walk, key string) (bool, error) {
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
			return nil, nil, errorf(apicode.BlockedByInput, "%s is in both needs_add and needs_remove", key)
		}
	}
	return adds, removes, nil
}

func needsAddWaits(adds []string) issueWaitsInput {
	return issueWaitsInput{targets: adds, provided: true, field: blockedByMember}
}

func lockProjectIssueDependencies(ctx context.Context, tx pgx.Tx, project string) error {
	if err := store.ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))
	`, project); err != nil {
		return fmt.Errorf("lock project issue dependencies: %w", err)
	}
	return nil
}

func lockDeploymentIssueDependencies(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)
	`); err != nil {
		return fmt.Errorf("lock deployment issue dependencies: %w", err)
	}
	return nil
}

func lockIssueDependencyWrite(ctx context.Context, tx pgx.Tx, project, caller string, waits issueWaitsInput, parent string) error {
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
		if err := lockProjectIssueDependencies(ctx, tx, p); err != nil {
			return err
		}
	}
	return lockDeploymentIssueDependencies(ctx, tx)
}

func foreignDependencyTargets(ctx context.Context, q store.Queryer, project, caller string, waits issueWaitsInput, parent string) ([]dependencyKey, error) {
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
	seen := referenceSeen(ctx)
	credential := listedCredential(ctx, caller)
	return func(dependency dependencyKey) bool {
		return (caller == "" || dependency.project != "" &&
			access.CredentialCovers(credential, dependency.project, dependency.private)) && seen(dependency.project)
	}
}

func visibleBlockers(ctx context.Context, q store.Queryer, caller string, keys []string) ([]string, error) {
	if len(keys) == 0 || (caller == "" && !viewerHidesRows(ctx)) {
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
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (dependencyKey, error) {
		var target dependencyKey
		return target, row.Scan(&target.key, &target.project, &target.private)
	})
}

func parentNotFound(parent string) error {
	return errorf(apicode.ParentInput, "parent issue %s not found", parent)
}

func lockIssueOwners(ctx context.Context, tx pgx.Tx, key string, others ...string) (*string, error) {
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

const parentLockAttempts = 2

func lockPatchOwners(ctx context.Context, tx pgx.Tx, key string, named ...string) error {
	_, err := lockIssueOwners(ctx, tx, key, named...)
	return err
}

func lockPatchOwnersAndParent(ctx context.Context, tx pgx.Tx, key string, chainOnReopen, authorityChain bool, named ...string) ([]string, error) {
	checkChain := chainOnReopen || authorityChain
	rows := make([]string, 0, len(named)+2)
	for range parentLockAttempts {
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
			if err = lockIssueWriteOwners(ctx, attempt, append(rows, key)); err == nil {
				err = store.AsOwnerIn(ctx, attempt, store.OwnerWalksIssueTree, func(q store.Queryer) error {
					if authorityChain {
						return q.QueryRow(ctx, authorityLockChainRead, key).Scan(&lockedParent, &lockedClosed, &lockedChain)
					}
					return q.QueryRow(ctx, lockChainRead, key).Scan(&lockedParent, &lockedClosed, &lockedChain)
				})
			}
		} else {
			lockedParent, err = lockIssueOwners(ctx, attempt, key, rows...)
		}
		if err != nil {
			_ = attempt.Rollback(ctx)
			return nil, err
		}
		chainNeeded := authorityChain || lockedClosed
		chainHeld := !chainNeeded || (chainLocked && slices.Equal(chain, lockedChain))
		if stringPointersEqual(parent, lockedParent) && chainHeld {
			return lockedChain, attempt.Commit(ctx)
		}
		if err := attempt.Rollback(ctx); err != nil {
			return nil, err
		}
	}
	if !checkChain {
		return nil, errorf(apicode.ParentContended,
			"%s's parent changed at each of %d attempts while this request waited to lock it, so nothing was applied: read the issue and retry", key, parentLockAttempts)
	}
	return nil, errorf(apicode.ParentContended,
		"%s's parent or the issues above it changed at each of %d attempts while this request waited to lock them, so nothing was applied: read the issue and retry",
		key, parentLockAttempts)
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

func validateIssueParent(ctx context.Context, tx pgx.Tx, key, caller, parent string) error {
	if parent == key {
		return errorf(apicode.ParentInput, "an issue cannot be its own parent")
	}
	parentProject, parentPrivate, found, err := issueProject(ctx, tx, parent)
	if err != nil {
		return err
	}
	if !found || (caller != "" && !access.CredentialCovers(listedCredential(ctx, caller), parentProject, parentPrivate)) {
		return parentNotFound(parent)
	}
	var above []string
	err = store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(owner store.Queryer) error {
		var err error
		above, err = refs.IssueAncestors(ctx, owner, parent)
		return err
	})
	if err != nil {
		return err
	}
	chain := append([]string{parent}, above...)
	for index, ancestor := range chain {
		if ancestor == key {
			pathKeys := slices.Clone(chain[:index+1])
			hidden, err := hiddenIssueKeys(ctx, tx, slices.Clone(pathKeys))
			if err != nil {
				return err
			}
			pathKeys = slices.DeleteFunc(pathKeys, func(key string) bool { return hidden[key] })
			path := key + " → " + strings.Join(pathKeys, " → ")
			return errorf(apicode.ParentCycle, "would create a cycle: %s", path)
		}
	}
	return refuseParentTooDeep(ctx, tx, key, parent)
}

func refuseParentTooDeep(ctx context.Context, tx pgx.Tx, child, parent string) error {
	var above, below int
<<<<<<< 05a4f6ee
	if err := store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(owner store.Queryer) error {
		return owner.QueryRow(ctx, `
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	if err := store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
=======
	var counted []string
	if err := store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
>>>>>>> origin/legion/i19-e812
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
		select coalesce((select max(depth) from up), 0), coalesce((select max(depth) from down), 0),
			array(select parent_key from up where parent_key is not null union all select key from down)
	`, parent, child, parentDepthCap).Scan(&above, &below, &counted)
	}); err != nil {
		return err
	}
	if above+below <= parentDepthCap {
		return nil
	}
	hidden, err := hiddenIssueKeys(ctx, tx, counted)
	if err != nil {
		return err
	}
	depth := strconv.Itoa(above+below) + " links"
	if above > parentDepthCap || below > parentDepthCap || len(hidden) > 0 {
		depth = "more than " + parentDepthCapSQL + " links"
	}
	if child == "" {
		return errorf(apicode.ParentTooDeep,
			"an issue under %s would sit %s below its root; an issue sits at most %d links below its root", parent, depth, parentDepthCap)
	}
	return errorf(apicode.ParentTooDeep,
		"moving %s under %s would put the deepest issue under it %s below its root; an issue sits at most %d links below its root", child, parent, depth, parentDepthCap)
}

type foreignChildOpen struct {
	Key     string `json:"key"`
	Project string `json:"project"`
	Status  string `json:"status"`
	private bool
}

// /api/v2/issues/{key} answer an acceptance write that refuseOpenForeignChildren refuses, naming
type foreignChildOpenError struct {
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
	return fmt.Sprintf("%s has an open child of another project%s; it is accepted or closed only once each is done or in icebox",
		e.issue, named)
}

func (e openForeignChildrenError) body(code string) foreignChildOpenError {
	return foreignChildOpenError{Code: code, Error: e.Error(), Issues: e.children}
}

func refuseOpenForeignChildren(ctx context.Context, tx pgx.Tx, key, project, caller string) error {
	var children []foreignChildOpen
	err := store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `
		select i.key, i.project_key, i.status, p.visibility = 'private'
		from issues i
		join projects p on p.key = i.project_key
		where i.parent_key = $1 and i.project_key <> $2 and i.status not in ('done', 'icebox')
		order by i.key
	`, key, project)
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

type waitNode struct {
	key  string
	done bool
}

func assertParentLeavesNoDependencyCycle(ctx context.Context, tx pgx.Tx, child, parent string) error {
	if err := assertNoWaitPath(ctx, tx, []waitNode{{key: child, done: true}}, waitNode{key: parent, done: true}); err != nil {
		return err
	}
	return assertNoWaitPath(ctx, tx, []waitNode{{key: parent}}, waitNode{key: child})
}

func writeBlockedBy(ctx context.Context, tx pgx.Tx, issue, project, caller string, waits issueWaitsInput) error {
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

// refuseBlockedByTargets refuses waits' targets, keys a write links issue to, where one is issue
func refuseBlockedByTargets(ctx context.Context, tx pgx.Tx, issue, project, caller string, waits issueWaitsInput) error {
	targets := waits.targets
	if slices.Contains(targets, issue) {
		return waits.selfRefused(issue)
	}
	for _, target := range targets {
		targetProject, targetPrivate, found, err := issueProject(ctx, tx, target)
		if err != nil {
			return err
		}
		if !found {
			return waits.notFound(target)
		}
		if targetProject != project && caller != "" &&
			!access.CredentialCovers(listedCredential(ctx, caller), targetProject, targetPrivate) {
			return waits.notFound(target)
		}
	}
	return nil
}

func assertBlockersLeaveNoWaitPath(ctx context.Context, tx pgx.Tx, issue string, targets []string) error {
	from := make([]waitNode, len(targets))
	for index, target := range targets {
		from[index] = waitNode{key: target, done: true}
	}
	return assertNoWaitPath(ctx, tx, from, waitNode{key: issue})
}

type issueNeedsChange struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

func (change issueNeedsChange) moved() bool {
	return len(change.Added) > 0 || len(change.Removed) > 0
}

func mergeNeeds(seen []string, named issueWaitsInput, removes []string) (issueNeedsChange, error) {
	change := issueNeedsChange{Added: []string{}, Removed: []string{}}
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
		return issueNeedsChange{}, countExceededError(named.code(), named.field, count, contracts.MaxIssueBlockers)
	}
	return change, nil
}

// the keys adds names alone (refuseBlockedByTargets), not the links the issue already holds: such
func writeNeedsChange(ctx context.Context, tx pgx.Tx, issue, project, caller string, adds []string, change issueNeedsChange) error {
	if err := refuseBlockedByTargets(ctx, tx, issue, project, caller, needsAddWaits(adds)); err != nil {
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

func assertNoWaitPath(ctx context.Context, tx pgx.Tx, from []waitNode, goal waitNode) error {
	seen := map[waitNode]bool{}
	frontier := from
	for depth := 0; len(frontier) > 0; depth++ {
		if depth > parentDepthCap {
			return errorf(apicode.DependencyCycle, "the dependency graph is deeper than %d links", parentDepthCap)
		}
		var starts, dones []string
		for _, node := range frontier {
			halves := []waitNode{node, {key: node.key}}
			if !node.done {
				halves = halves[:1]
			}
			for _, half := range halves {
				if half == goal {
					return errorf(apicode.DependencyCycle, "%s would wait on itself through blocked_by and parent links", goal.key)
				}
				if seen[half] {
					continue
				}
				seen[half] = true
				if half.done {
					dones = append(dones, half.key)
				} else {
					starts = append(starts, half.key)
				}
			}
		}
		err := store.AsOwnerIn(ctx, tx, store.OwnerWalksIssueTree, func(q store.Queryer) error {
			rows, err := q.Query(ctx, `
			select parent_key, false from issues where key = any($1) and parent_key is not null
			union
			select target_key, true from issue_links where issue_key = any($1) and kind = 'blocked_by'
			union
			select key, true from issues where parent_key = any($2)
		`, starts, dones)
			if err != nil {
				return err
			}
			frontier, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (waitNode, error) {
				var node waitNode
				return node, row.Scan(&node.key, &node.done)
			})
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func stringPointersEqual(left, right *string) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}
