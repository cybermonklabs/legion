// A dependency write never waits for the fleet gate. Beside a live or arriving
// earlier build, a write covered by the earlier protocol takes that protocol's
// project locks in lock-id order, then its deployment lock, before any tree lock.
// In a round it waits for tree locks in increasing lock-id order, and only tries new
// locks it finds while walking. It never upgrades a held lock, and a missed round
// releases all its tree locks before it can wait again. Neither protocol goes back
// to an earlier step, so the dependency locks cannot form a ring of waits.
package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type dependencyFault uint8

const (
	faultParentTreeShared     dependencyFault = 1
	faultNoAdvancesTreeLock   dependencyFault = 2
	faultMarkBesideEarlier    dependencyFault = 3
	faultNoRepoTreeLock       dependencyFault = 4
	faultNoComponentsTreeLock dependencyFault = 5
)

type treeLockMode uint8

const (
	treeShared treeLockMode = iota + 1
	treeExclusive
)

type dependencyStatementKind string

const (
	treeReadRoot dependencyStatementKind = "read root"
	treeWait     dependencyStatementKind = "wait"
	treeTry      dependencyStatementKind = "try"
	treeRollback dependencyStatementKind = "rollback"
)

type dependencyRoundStatement struct {
	kind        dependencyStatementKind
	round       int
	id          int32
	mode        treeLockMode
	issue, root string
	granted     bool
}

const (
	dependencyRoundLimit = 3
	dependencyTreeLimit  = 256
)

// dependencyChange names the fields whose dependency invariants a write must check.
// Its kinds select the union of the required tree locks and the walks over the
// parent and blocker edges the write will leave behind.
type dependencyChange struct {
	kinds     dependencyKind
	issue     string // Empty for a create, whose key is not allocated yet.
	newParent string
	blockers  []string
}

// dependencyVerdicts holds the cycle checks and the named keys found missing in a
// successful round. The caller returns each verdict after the refusals that take
// precedence over it. The tree locks hold the graph still through commit, and a
// key found absent cannot become a newly accepted edge without a lock on its tree.
// Later graph reads use these retained locks and acquire no new dependency lock.
type dependencyVerdicts struct {
	blockedBy    waitPathVerdict
	parent       error
	parentAbsent bool
	absent       map[string]bool
}

// lockDependencyWrite takes the locks for a dependency write and returns the verdicts
// of its cycle walks. Before any lock, foreignDependencyTargets checks each target
// and the proposed parent for a credential that names one project. The route's scope
// check sees the issue's project, not the projects of keys in the body. A missing
// key and a private key the caller cannot access must give the same answer before
// an unauthorized request can wait on a lock: parentNotFound for the parent,
// blockedByNotFound for the first target. readCreateParent, validateIssueParent and
// validateBlockedBy make the final checks under the write's locks.
//
// It then reads the fleet outside the rounds' savepoint so a rollback cannot release
// the arrival gate. Beside a live or arriving earlier process, a write that the
// earlier protocol locks takes its project locks in lock-id order and then its
// deployment lock before reading any root. An advances-only, repo-only or
// components-only write takes neither earlier lock: that protocol locks none of
// them. A combination that includes an earlier-protocol kind still takes both.
//
// After the tree rounds succeed, a write whose own fleet read found no earlier build
// calls markDependencyLocks for both stored projections. Beside an earlier build it
// sets no marker, so both recomputes take the projection key exclusively and see
// prior commits. Fleet and root reads are plain reads and these locks are advisory;
// this dependency-lock phase assigns no transaction ID. Its caller stays at
// READ COMMITTED and takes rank and owner locks only after the successful round.
func (s *server) lockDependencyWrite(ctx context.Context, tx pgx.Tx, project, caller string, change dependencyChange) (dependencyVerdicts, error) {
	foreign, err := foreignDependencyTargets(ctx, tx, project, caller, change.blockers, change.newParent)
	if err != nil {
		return dependencyVerdicts{}, err
	}
	earlier, err := store.EarlierDependencyLockFleet(ctx, tx)
	if err != nil {
		return dependencyVerdicts{}, err
	}
	noteDependencyLockMode(earlier)
	if earlier && change.kinds&^(dependencyAdvances|dependencyRepo|dependencyComponents) != 0 {
		if err := lockEarlierProtocolDependencies(ctx, tx, project, foreign); err != nil {
			return dependencyVerdicts{}, err
		}
	}
	verdicts, err := s.dependencyRounds(ctx, tx, change)
	if err != nil {
		return dependencyVerdicts{}, err
	}
	return verdicts, s.markDependencyLocks(ctx, tx, earlier)
}

// markDependencyLocks records set_config('dispatch.dependency_locks', 'tree', true)
// after the successful round's savepoint is released, at the level that retains its
// locks. Every create follows the same fleet rule, even a new root with no advances:
// its recomputes read only its own, still-unseen issue and need no existing tree lock.
// Other marked writes hold every tree their priority_members and issue_resolved
// recomputes read; advances, repo and component-row changes hold the subject tree
// exclusively. Unrelated trees can therefore recompute concurrently.
//
// Migration 20261209070044_priority_members_tree_lock_mode makes all three entry
// points, priority_members_lock, priority_members_lock_shared and
// priority_members_trigger_lock, read the tree marker first. Every caller in a
// marked transaction takes the projection key shared: both recomputes, stored
// fields, pair and delete triggers, and a session's title. Immediate exclusive-flag
// twins stay in place, but never upgrade a marked transaction's shared hold.
// Unmarked callers keep their usual rule: recomputes and fills are exclusive;
// field and title writers are shared unless a twin set the exclusive flag.
//
// The marker is transaction-local. Rollback to an earlier savepoint reverts it and
// a pooled connection passes none to the next transaction. The SQL entry points
// read current_setting(..., true); null and empty mean unmarked.
// Beside a live or arriving earlier build this function records nothing: that
// build takes no tree locks and can move an ancestor out of a held tree. Both
// recomputes then take the key exclusively and read prior commits. The shared
// dependency arrival gate keeps a protocol-0 publish from overtaking a marked write.
//
// In marked priority_members_recompute, target issues rows are taken FOR SHARE
// NOWAIT after target selection and before deleting membership. An in-flight
// target writer causes SQLSTATE 40001, mapped by priorityMembersWriteConflict.
// Exclusive recomputes take no target row lock; issue_resolved_recompute takes none.
func (s *server) markDependencyLocks(ctx context.Context, tx pgx.Tx, earlier bool) error {
	if earlier && s.dependencyFault != faultMarkBesideEarlier {
		return nil
	}
	_, err := tx.Exec(ctx, `select pg_catalog.set_config('dispatch.dependency_locks', 'tree', true)`)
	return err
}

var lastDependencyLockMode atomic.Uint32

// noteDependencyLockMode records whether a live or arriving earlier build was seen.
// It logs once when the process's observed mode changes, not once per write.
func noteDependencyLockMode(earlier bool) {
	const (
		treesOnly uint32 = iota + 1
		earlierAndTrees
	)
	mode := treesOnly
	if earlier {
		mode = earlierAndTrees
	}
	previous := lastDependencyLockMode.Load()
	if previous == mode || !lastDependencyLockMode.CompareAndSwap(previous, mode) {
		return
	}
	if earlier {
		slog.Info("an earlier dependency-lock build is live or arriving: the dependency writes it locks take its locks too, and priority_members recomputes take their key exclusively")
	} else {
		slog.Info("no earlier dependency-lock build is live or arriving: dependency writes take tree locks alone")
	}
}

// lockTree waits for a shared or exclusive transaction advisory lock on the tree
// namespace and hashtext of root. The caller waits for each lock id once, in increasing
// hash order and in the strongest mode it needs, before the walk tries any other id.
func lockTree(ctx context.Context, tx pgx.Tx, root string, mode treeLockMode) error {
	lockMode := advisorystore.Shared
	if mode == treeExclusive {
		lockMode = advisorystore.Exclusive
	}
	if _, err := advisorystore.LockDependencyTree(root, lockMode).Exec(ctx, tx); err != nil {
		return fmt.Errorf("lock issue tree %s: %w", root, err)
	}
	return nil
}

// tryTree reports whether it took the tree's transaction advisory lock shared,
// without waiting. The caller never tries an id it already holds: PostgreSQL 16 can
// refuse that try when another transaction is already waiting for the id.
func tryTree(ctx context.Context, tx pgx.Tx, root string) (bool, error) {
	granted, err := advisorystore.LockDependencyTree(root, advisorystore.Tried).Try(ctx, tx)
	if err != nil {
		return false, fmt.Errorf("try to lock issue tree %s: %w", root, err)
	}
	return granted, nil
}

// dependencyRounds selects the tree locks from the union of the write's kinds and
// returns verdicts only from a round that holds every required lock. A tree consists
// of the issues with the same parent-chain root. Each round starts from the named
// subject, blocker targets and proposed parent, plus issues learned in prior rounds.
//
// A blocker, priority, acceptance, advances, repo or components PATCH takes the
// subject tree exclusively. A reparent also takes the proposed parent's tree
// exclusively. A create takes its parent's tree shared without blockers or
// exclusive with blockers; a root create, including one with blockers, needs no
// tree lock. Cycle-walk trees are shared unless another kind needs them exclusive.
//
// Each round holds one lock per hash ID at the strongest required mode, waits for
// known IDs in increasing order, then rechecks roots. Walks only try newly found
// IDs, shared and without waiting; they never retry a held ID or upgrade it.
// A moved root, failed try or insufficient held mode is a miss. Discovery then
// continues without more locks, and rollback releases the round before the next
// round waits. A successful round releases its savepoint and keeps locks to commit.
//
// Three misses answer 503 DEPENDENCY_CONTENDED with Retry-After: 1. Reading more
// than 256 distinct lock IDs answers 409 DEPENDENCY_CYCLE in v1 or ISSUE_CYCLE in v2:
// "the dependency graph reads more than 256 issue trees". Neither refusal applies
// anything in that transaction; earlier committed status-change steps stay committed.
func (s *server) dependencyRounds(ctx context.Context, tx pgx.Tx, change dependencyChange) (dependencyVerdicts, error) {
	if change.kinds == dependencyCreateWithBlockerOnly {
		// No existing issue can reach a new root, so none of its blockers can close a ring.
		return dependencyVerdicts{}, nil
	}
	needs := make(map[string]treeLockMode, len(change.blockers)+2)
	subjectKinds := change.kinds & (dependencyBlockedBy | dependencyReparentKind | dependencyPriority | dependencyAcceptance | dependencyAdvances | dependencyRepo | dependencyComponents)
	switch s.dependencyFault {
	case faultNoAdvancesTreeLock:
		subjectKinds &^= dependencyAdvances
	case faultNoRepoTreeLock:
		subjectKinds &^= dependencyRepo
	case faultNoComponentsTreeLock:
		subjectKinds &^= dependencyComponents
	}
	if subjectKinds != 0 {
		needs[change.issue] = treeExclusive
	}
	if change.kinds&(dependencyBlockedBy|dependencyCreateUnderParentWithBlocker) != 0 {
		for _, blocker := range change.blockers {
			needs[blocker] = max(needs[blocker], treeShared)
		}
	}
	switch {
	case change.kinds&dependencyReparentKind != 0 && change.newParent != "":
		mode := treeExclusive
		if s.dependencyFault == faultParentTreeShared {
			mode = treeShared
		}
		needs[change.newParent] = max(needs[change.newParent], mode)
	case change.kinds&dependencyCreateUnderParentWithBlocker != 0:
		needs[change.newParent] = treeExclusive
	case change.kinds&dependencyCreateUnderParent != 0:
		needs[change.newParent] = treeShared
	}
	seen := make(map[int32]bool, len(needs))
	for n := 1; n <= dependencyRoundLimit; n++ {
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return dependencyVerdicts{}, err
		}
		round := dependencyRound{
			tx: attempt, number: n, record: s.recordDependencyStatement,
			needs: needs, seen: seen, held: make(map[int32]treeLockMode, len(needs)),
			checked: make(map[string]dependencyRoot, len(needs)),
		}
		var verdicts dependencyVerdicts
		err = round.waitForKnownTrees(ctx, change)
		if err == nil {
			verdicts, err = round.walks(ctx, change)
		}
		if err == nil && !round.missed {
			return verdicts, attempt.Commit(ctx)
		}
		rollbackErr := attempt.Rollback(ctx)
		round.note(dependencyRoundStatement{kind: treeRollback})
		if err != nil {
			return dependencyVerdicts{}, err
		}
		if rollbackErr != nil {
			return dependencyVerdicts{}, rollbackErr
		}
	}
	return dependencyVerdicts{}, &apiError{
		code: apicode.DependencyContended, retryAfter: 1,
		message: "the dependency graph changed while this write was locking it; nothing was applied",
	}
}

const priorityMembersRowLockMessage = "priority_members_recompute: a target issue's row is held by a write in flight"

// priorityMembersWriteConflict maps only the recompute's refusal of an in-flight target row
// to 503 WRITE_CONFLICT with Retry-After: 1. The PostgreSQL cause has SQLSTATE 40001 and
// message "priority_members_recompute: a target issue's row is held by a write in flight".
// apiError.Unwrap preserves it for errors.As and conflict classification, and the handler's
// WARN line (logHandlerError) records its SQLSTATE, not its message; callers receive the coded
// refusal rather than an uncoded 500.
func priorityMembersWriteConflict(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "40001" && pgErr.Message == priorityMembersRowLockMessage {
		return &apiError{
			code: apicode.WriteConflict, retryAfter: 1,
			message: "a target issue is being updated by another write; nothing was applied",
			cause:   err,
		}
	}
	return nil
}

type dependencyRoot struct {
	issue, root, parent string
	id                  int32
	truncated           bool
}

// dependencyRound keeps the locks and checked roots of one savepoint, and the issues
// and lock ids the write has learned across all its rounds. A miss ends lock acquisition,
// but the walks read on without acquiring locks, only to learn trees for the next round.
type dependencyRound struct {
	tx      pgx.Tx
	number  int
	record  func(dependencyRoundStatement)
	needs   map[string]treeLockMode // Issues known from the request or a walk in this or an earlier round.
	seen    map[int32]bool          // Every lock id read by the write, including discovery after a miss.
	held    map[int32]treeLockMode
	checked map[string]dependencyRoot // Roots read under their lock, or keys read as absent.
	missed  bool
}

func (r *dependencyRound) note(stmt dependencyRoundStatement) {
	if r.record != nil {
		stmt.round = r.number
		r.record(stmt)
	}
}

// readRoots returns each issue's root and its hashtext lock id, or marks the issue
// absent. It uses one snapshot and walks up at most parentDepthCap links. No route
// can create a chain past that cap. If one already exists, lock the topmost issue
// the scan reached and let the parent-depth check or the bounded cycle walk give
// its usual refusal. The immediate parent is also returned for a reparent's
// recheck. The scan refuses a write that reads more than 256 distinct lock ids.
func (r *dependencyRound) readRoots(ctx context.Context, keys []string) ([]dependencyRoot, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := r.tx.Query(ctx, `
		with recursive chain(issue, key, immediate, parent, depth) as (
			select key, key, parent_key, parent_key, 0 from issues where key = any($1)
			union all
			select c.issue, p.key, c.immediate, p.parent_key, c.depth + 1
			from chain c join issues p on p.key = c.parent where c.depth < $2
		), ends as (
			select distinct on (issue) issue, key, immediate, parent
			from chain order by issue, depth desc
		)
		select named.key, coalesce(e.key, ''), coalesce(e.immediate, ''),
		       coalesce(pg_catalog.hashtext(e.key), 0), e.parent is not null
		from unnest($1::text[]) with ordinality named(key, ord)
		left join ends e on e.issue = named.key order by named.ord
	`, keys, parentDepthCap)
	if err != nil {
		return nil, err
	}
	roots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (dependencyRoot, error) {
		var root dependencyRoot
		err := row.Scan(&root.issue, &root.root, &root.parent, &root.id, &root.truncated)
		return root, err
	})
	if err != nil {
		return nil, err
	}
	for _, root := range roots {
		r.note(dependencyRoundStatement{kind: treeReadRoot, id: root.id, mode: r.needs[root.issue], issue: root.issue, root: root.root})
		if root.root != "" && !r.seen[root.id] {
			if len(r.seen) == dependencyTreeLimit {
				return nil, errorf(apicode.DependencyCycle, "the dependency graph reads more than %d issue trees", dependencyTreeLimit)
			}
			r.seen[root.id] = true
		}
	}
	return roots, nil
}

type dependencyTreeGroup struct {
	mode  treeLockMode
	roots []dependencyRoot
}

func addDependencyRoot(groups map[int32]dependencyTreeGroup, root dependencyRoot, mode treeLockMode) {
	group := groups[root.id]
	group.mode = max(group.mode, mode)
	group.roots = append(group.roots, root)
	groups[root.id] = group
}

// waitForKnownTrees reads the roots of the issues named by the write or learned by
// an earlier round, including the subject's current parent for a reparent. It groups
// colliding roots by lock id and waits for each id once in increasing order, taking
// the strongest mode in that group. After each grant it rechecks all roots in the
// group. A moved root marks a miss and ends the waits for this round.
func (r *dependencyRound) waitForKnownTrees(ctx context.Context, change dependencyChange) error {
	roots, err := r.readRoots(ctx, slices.Sorted(maps.Keys(r.needs)))
	if err != nil {
		return err
	}
	trees := make(map[int32]dependencyTreeGroup, len(roots))
	for _, root := range roots {
		if root.root == "" {
			r.checked[root.issue] = root
			continue
		}
		if change.kinds&dependencyReparentKind != 0 && root.issue == change.issue && root.parent != "" && r.needs[root.parent] == 0 {
			oldParent := dependencyRoot{issue: root.parent, root: root.root, id: root.id}
			if root.truncated {
				// A bounded scan from the parent can reach one issue higher.
				parents, err := r.readRoots(ctx, []string{root.parent})
				if err != nil {
					return err
				}
				oldParent = parents[0]
			}
			// Recheck both issues after taking their locks: either may have moved.
			addDependencyRoot(trees, oldParent, treeExclusive)
		}
		addDependencyRoot(trees, root, r.needs[root.issue])
	}
	for _, id := range slices.Sorted(maps.Keys(trees)) {
		tree := trees[id]
		root := tree.roots[0].root
		r.note(dependencyRoundStatement{kind: treeWait, id: id, mode: tree.mode, root: root})
		if err := lockTree(ctx, r.tx, root, tree.mode); err != nil {
			return err
		}
		r.held[id] = tree.mode
		if err := r.recheck(ctx, tree.roots); err != nil {
			return err
		}
		if r.missed {
			break
		}
	}
	return nil
}

func (r *dependencyRound) recheck(ctx context.Context, before []dependencyRoot) error {
	keys := make([]string, len(before))
	for i, root := range before {
		keys[i] = root.issue
	}
	after, err := r.readRoots(ctx, keys)
	if err != nil {
		return err
	}
	for i, root := range after {
		if root.root != before[i].root {
			r.missed = true
		} else {
			r.checked[root.issue] = root
		}
	}
	return nil
}

// holdWalkTrees checks the tree locks needed before reading the frontier's outgoing
// edges. A root read after a grant can confirm that another issue is in a held tree
// without trying its lock again. It only tries new ids, and only shared. A needed
// exclusive grant, a held lock that is too weak, a failed try, or a moved root marks
// a miss. After a miss it reads roots only to learn trees; it takes no further lock.
func (r *dependencyRound) holdWalkTrees(ctx context.Context, starts, dones []string) error {
	var keys []string
	for _, issues := range [2][]string{starts, dones} {
		for _, issue := range issues {
			if _, checked := r.checked[issue]; !checked {
				keys = append(keys, issue)
				r.needs[issue] = max(r.needs[issue], treeShared)
			}
		}
	}
	if len(keys) == 0 {
		return nil
	}
	// Both halves of an issue can enter a frontier together.
	slices.Sort(keys)
	roots, err := r.readRoots(ctx, slices.Compact(keys))
	if err != nil {
		return err
	}
	trees := make(map[int32]dependencyTreeGroup)
	for _, root := range roots {
		if root.root == "" {
			r.checked[root.issue] = root
			continue
		}
		need := r.needs[root.issue]
		switch held := r.held[root.id]; {
		case held >= need:
			r.checked[root.issue] = root
		case held != 0 || need == treeExclusive:
			r.missed = true
		default:
			addDependencyRoot(trees, root, need)
		}
	}
	if !r.missed {
		for id, tree := range trees {
			root := tree.roots[0].root
			granted, err := tryTree(ctx, r.tx, root)
			if err != nil {
				return err
			}
			r.note(dependencyRoundStatement{kind: treeTry, id: id, mode: treeShared, root: root, granted: granted})
			if !granted {
				r.missed = true
				break
			}
			r.held[id] = treeShared
			if err := r.recheck(ctx, tree.roots); err != nil {
				return err
			}
			if r.missed {
				break
			}
		}
	}
	return nil
}

type waitOverlay struct {
	issue, newParent          string
	reparent, replaceBlockers bool
	blockers                  []string
}

// walks checks for a wait cycle on the graph as the write would leave it, counting
// new edges and omitting removed edges. A create under a parent asks whether a
// blocker's done reaches the parent's done, the only way a new issue can close
// a ring. A missed round may learn more trees from these walks but cannot return
// their verdicts to the caller as a decision.
// It needs no allocated key for that new issue.
func (r *dependencyRound) walks(ctx context.Context, change dependencyChange) (dependencyVerdicts, error) {
	verdicts := dependencyVerdicts{parentAbsent: change.newParent != "" && r.checked[change.newParent].root == ""}
	overlay := waitOverlay{
		issue: change.issue, newParent: change.newParent, blockers: change.blockers,
		reparent: change.kinds&dependencyReparentKind != 0, replaceBlockers: change.kinds&dependencyBlockedBy != 0,
	}
	if change.kinds&(dependencyBlockedBy|dependencyCreateUnderParentWithBlocker) != 0 {
		from := make([]waitNode, 0, len(change.blockers))
		for _, blocker := range change.blockers {
			if root, checked := r.checked[blocker]; checked && root.root == "" {
				if verdicts.absent == nil {
					verdicts.absent = make(map[string]bool)
				}
				verdicts.absent[blocker] = true
			} else {
				from = append(from, waitNode{key: blocker, done: true})
			}
		}
		goal := waitNode{key: change.issue}
		if change.kinds&dependencyCreateUnderParentWithBlocker != 0 {
			// A new issue's only incoming edge is from its parent's done. Check whether
			// its blockers can wait on that half of the parent without inventing a key.
			goal = waitNode{key: change.newParent, done: true}
		}
		cycle, err := assertNoWaitPath(ctx, r, from, goal, overlay)
		if err != nil {
			return verdicts, err
		}
		verdicts.blockedBy = cycle
	}
	if overlay.reparent && change.newParent != "" && (!verdicts.parentAbsent || r.missed) {
		for _, path := range [2][2]waitNode{
			{{key: change.issue, done: true}, {key: change.newParent, done: true}},
			{{key: change.newParent}, {key: change.issue}},
		} {
			cycle, err := assertNoWaitPath(ctx, r, path[:1], path[1], overlay)
			if err != nil {
				return verdicts, err
			}
			if verdicts.parent == nil {
				verdicts.parent = cycle.err(path[1].key)
			}
			if verdicts.parent != nil && !r.missed {
				break
			}
		}
	}
	return verdicts, nil
}

type waitPathVerdict uint8

const (
	waitPathClear waitPathVerdict = iota
	waitPathCycle
	waitPathTooDeep
)

func (verdict waitPathVerdict) err(goal string) error {
	switch verdict {
	case waitPathCycle:
		return errorf(apicode.DependencyCycle, "%s would wait on itself through blocked_by and parent links", goal)
	case waitPathTooDeep:
		return errorf(apicode.DependencyCycle, "the dependency graph is deeper than %d links", parentDepthCap)
	default:
		return nil
	}
}

// assertNoWaitPath checks whether a new edge's head reaches its tail, on the graph left by
// the write. Only a round with all the locks may use the verdict. A missed round keeps
// reading to learn which trees the next round needs, but it stops at the same depth bound.
func assertNoWaitPath(ctx context.Context, round *dependencyRound, from []waitNode, goal waitNode, overlay waitOverlay) (waitPathVerdict, error) {
	var verdict waitPathVerdict
	var child, newParent, replaceBlockers string
	if overlay.reparent {
		child, newParent = overlay.issue, overlay.newParent
	}
	if overlay.replaceBlockers {
		replaceBlockers = overlay.issue
	}
	seen := map[waitNode]bool{}
	frontier := from
	for depth := 0; len(frontier) > 0; depth++ {
		if depth > parentDepthCap {
			if verdict == waitPathClear {
				verdict = waitPathTooDeep
			}
			break
		}
		var starts, dones []string
		for _, node := range frontier {
			halves := [2]waitNode{node, {key: node.key}}
			n := 1
			if node.done {
				n++
			}
			for _, half := range halves[:n] {
				if half == goal {
					verdict = waitPathCycle
					if !round.missed {
						return verdict, nil
					}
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
		if len(starts)+len(dones) == 0 {
			break
		}
		if err := round.holdWalkTrees(ctx, starts, dones); err != nil {
			return waitPathClear, err
		}
		absent := func(key string) bool {
			root, checked := round.checked[key]
			return checked && root.root == ""
		}
		starts = slices.DeleteFunc(starts, absent)
		dones = slices.DeleteFunc(dones, absent)
		rows, err := round.tx.Query(ctx, `
			select parent_key, false from issues where key = any($1) and parent_key is not null and key <> $3
			union
			select target_key, true from issue_links where issue_key = any($1) and kind = 'blocked_by' and issue_key <> $5
			union
			select key, true from issues where parent_key = any($2) and key <> $3
			union
			select $4::text, false where $4 <> '' and $3 = any($1)
			union
			select $3::text, true where $4 <> '' and $4 = any($2)
			union
			select unnest($6::text[]), true where $5 <> '' and $5 = any($1)
		`, starts, dones, child, newParent, replaceBlockers, overlay.blockers)
		if err != nil {
			return waitPathClear, err
		}
		frontier, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (waitNode, error) {
			var node waitNode
			return node, row.Scan(&node.key, &node.done)
		})
		if err != nil {
			return waitPathClear, err
		}
	}
	return verdict, nil
}
