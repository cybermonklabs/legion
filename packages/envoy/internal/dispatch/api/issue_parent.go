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

// parseIssueParent decodes the tri-state `parent` field of an issue PATCH. Absent →
// (nil, false): leave it alone. JSON null → (nil, true): clear it. A string → its trimmed
// issue key, which must be non-empty. Anything else → 400 PARENT_INPUT.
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

// parentDepthCap is the most links an issue may sit below its root: a create or reparent that
// would put an issue deeper is refused (refuseParentTooDeep), so it bounds every recursive issue
// walk — the ancestor walk (refs.IssueAncestors, the one issueAncestors and the cycle refusal
// below read), the children subtree walk, the components and repository walks that climb a
// whole read's chains together, the architecture tree's containment walks, and the legion-label
// walk below (legionManagedStatusSQL) — so the queries terminate even if a raced reparent ever
// commits a cycle. It is refs.IssueDepthCap, where the ancestor walk lives so that docs and refs
// can read it too: one bound for every issue walk in the server.
// parentDepthCapSQL is the same number spliced into the walks built as SQL text.
const parentDepthCap = refs.IssueDepthCap

var parentDepthCapSQL = strconv.Itoa(parentDepthCap)

// legionManagedStatusSQL answers whether the Legion daemon owns the status of the issue keyed by
// $1: whether that issue, or any issue of its own project on its parent chain, carries the legion
// label. The walk climbs only to a parent of the issue's project, so it ends at the first
// ancestor of another project as at a root: the label hands an issue to its own project's daemon,
// and a parent of another project passes on none. It lives here because it is one more
// parent-chain walk bounded by parentDepthCap, like the ones above.
// Labels keep the case they were typed in and are only de-duplicated where strings.EqualFold
// matches them (labelKey), so `Legion` is a real stored value and the match is on lower(label)
// in the collation "C". In "C", lower() changes only A-Z, which for the six ASCII letters of
// legion is exactly what strings.EqualFold matches, so the walk and the Legion daemon, which reads
// the label by strings.EqualFold (packages/daemon's CarriesLegionLabel), agree on
// every database. In a glibc collation such as en_US.UTF-8, lower() also changes U+0130 (İ) to
// i, and the walk would read LEGİON as legion. The walk starts at the issue itself, so one query
// answers both its own labels and its ancestors'. A chain deeper than the cap answers false. A
// claim never reaches that case - loadIssue refuses such a chain before this runs - but a write's
// advice does (computeWriteAdvice, write_advice.go), and there it means the issue is treated as
// one Legion does not run: the "still in triage" line prints. A chain that deep needs a reparent
// that refuseParentTooDeep would have refused.
var legionManagedStatusSQL = legionWalkSQL(`select i.key, i.parent_key, i.labels, i.project_key, 0 as depth from issues i where i.key = $1`)

// legionManagedStatusOfRowSQL is legionManagedStatusSQL walking from an issue row given rather
// than read - $1 its parent_key, $2 its labels, $3 its project - for a write that reads its
// advice before it writes that row (writeAdviceBefore). The walk above it, and the depth cap,
// are the same.
var legionManagedStatusOfRowSQL = legionWalkSQL(`select null::text as key, $1::text as parent_key, $2::text[] as labels, $3::text as project_key, 0 as depth`)

// issueChainSQL builds the chain the legion-label walk reads (legionWalkSQL).
// start selects the key, parent, labels, project and depth of the subject row. The chain stays
// in the subject's project and stops at parentDepthCap links. Set the same collation on both
// recursive terms: the seed can take labels from a parameter with a different collation.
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

// legionWalkSQL answers whether the row start selects or an ancestor carries the legion label.
func legionWalkSQL(start string) string {
	return `with recursive ` + issueChainSQL(start) + ` select ` + legionOnChainSQL
}

// legionOnChainSQL answers whether a row of issueChainSQL's chain carries the label legion, in any
// case it was typed in (legionManagedStatusSQL, legion.LabelSQL).
const legionOnChainSQL = `exists (
		select 1 from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
	)`

// legionManagedStatus runs legionManagedStatusSQL inside the caller's transaction. That keeps the
// issue's own row as the caller locked it, and nothing more: an ancestor's labels, and a reparent
// above the issue, are read as they stand. Claim and write advice use the answer as advice.
// No read here locks the ancestors' labels.
func legionManagedStatus(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	return legionManagedStatusBy(ctx, tx, legionManagedStatusSQL, key)
}

// legionManagedStatusBy is legionManagedStatus running walk, a statement that answers as
// legionManagedStatusSQL does, in its place: the claim's walk runs the one its server names, which
// only a test makes another (server.claimWalkStatement).
func legionManagedStatusBy(ctx context.Context, tx pgx.Tx, walk, key string) (bool, error) {
	var managed bool
	if err := tx.QueryRow(ctx, walk, key).Scan(&managed); err != nil {
		return false, fmt.Errorf("resolve whether Legion manages the status of %s: %w", key, err)
	}
	return managed, nil
}

// legionManagedStatusOfRow is legionManagedStatus for key's row with its parent, labels and
// project given rather than read (legionManagedStatusOfRowSQL): the row as a write leaves it,
// before the write writes it (writeAdviceBefore).
func legionManagedStatusOfRow(ctx context.Context, tx pgx.Tx, key, project string, parent *string, labels []string) (bool, error) {
	var managed bool
	if err := tx.QueryRow(ctx, legionManagedStatusOfRowSQL, parent, labels, project).Scan(&managed); err != nil {
		return false, fmt.Errorf("resolve whether Legion manages the status of %s: %w", key, err)
	}
	return managed, nil
}

// normalizeNeedsChange is the keys of a write's needs_add (add) and needs_remove (remove), each
// held and sorted as boundedIssueKeys holds a list, a refusal naming its member, and nil for a
// member the write leaves out. A key named in both is 400 BLOCKED_BY_INPUT, since such a write
// does not say whether the issue keeps that link.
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
			return nil, nil, errorf(apicode.BlockedByInput, "%s is in both needs_add and needs_remove", key)
		}
	}
	return adds, removes, nil
}

// needsAddWaits is the targets of a write's needs_add, checked under blocked_by's codes and
// words, as a replacement blocked_by write's targets are.
func needsAddWaits(adds []string) issueWaitsInput {
	return issueWaitsInput{targets: adds, provided: true, field: blockedByMember}
}

// lockProjectIssueDependencies serializes blocker and parent changes before any owner, row or rank
// lock. The two-key namespace is separate from Dispatch's one-key rank, document and event locks.
// It is the one statement of a project's dependency lock: lockIssueDependencyWrite takes each
// project's lock through it, and its id is hashtext of the project key, so a caller holding
// several takes them in docs.ProjectsInLockOrder's order.
func lockProjectIssueDependencies(ctx context.Context, tx pgx.Tx, project string) error {
	key := store.ProjectDependenciesKey(project)
	if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
		return fmt.Errorf("lock project issue dependencies: %w", err)
	}
	return nil
}

// lockDeploymentIssueDependencies is the one dependency lock that is not a project's, and the
// last dependency lock every dependency write takes. Every writer of this build takes it
// exclusively, so no two dependency walks of this build ever run at once and no ring can be
// closed by two writes of this build that each walk a graph the other is changing — whatever
// projects their components touch, and with nothing read before a lock deciding it. What it
// costs is that dependency writes — a blocked_by write and a reparent — serialize across the
// deployment rather than per project; every other write takes neither this lock nor a project's.
//
// It serializes every dependency write only while one build serves: a server of the build
// before this one takes only its own project's dependency lock and never this one. The
// deployment this repository describes holds that, because gcp:Dispatch rolls the app
// Deployment with the Recreate strategy at one replica (infra/gcp/dispatch.go,
// dispatchStrategyFor, minDispatchReplicas), so the old pod stops before the new one starts. A
// deployment that serves two builds at once — a rolling update above one replica — must not
// serve a build before this one beside it, since such a writer shares no lock with a writer of
// this build across three projects.
//
// The project locks are kept for two reasons. Beside the exclusive deployment lock they decide
// nothing among writers of this build; what they still do is fence a writer of an earlier
// build, which holds only its project's lock, on every project this write names (its own and
// each target's), so even with two builds serving only a ring through a project this write does
// not name could close. And the test gates use them: a caller that holds a project's dependency
// lock fences that project's dependency writes
// (TestDependencyWaitDoesNotHoldIssueRankOrNumberLocks, issue_dependencies_test.go).
//
// The key is its own name rather than lockProjectIssueDependencies' namespace with a literal
// second key, so a project whose key happens to hash to that literal cannot collide with it.
func lockDeploymentIssueDependencies(ctx context.Context, tx pgx.Tx) error {
	key := store.DeploymentDependenciesKey()
	if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
		return fmt.Errorf("lock deployment issue dependencies: %w", err)
	}
	return nil
}

// lockIssueDependencyWrite takes the dependency locks a blocker or parent write needs, in the one
// order every such write takes them: the project lock of the issue's own project and of each
// project a target or the parent of this write belongs to, each through lockProjectIssueDependencies in
// docs.ProjectsInLockOrder's order (ascending lock id, then key), and then the deployment-wide
// dependency lock (lockDeploymentIssueDependencies). Every other lock of the write follows: its
// owner locks and its rank-allocation lock, and its row locks in its write phase. Its reads are
// plain and its locks are advisory transaction locks, so none of it assigns the transaction an id
// (INFRA-636): it is the first step of the write's read phase. project is the issue's own project,
// targets are its blocked_by targets, parent is the parent it names ("" for none), and caller is
// the one project the request's credential names, empty for a credential that names none.
//
// The project locks are taken in lock id order, not key order, because the lock id is what
// Postgres waits on: two key sets whose keys collide in hashtext would, in key order, take the
// same two ids in opposite orders. Two keys that collide take the same id twice in a row, which
// is harmless because an advisory lock is re-entrant within one session. That order never
// inverts, because every dependency write takes its project locks first, in id order, and the
// deployment lock last, so no two writes can hold what the other waits for.
//
// The reads it makes run with no lock held, and nothing they say decides which locks are taken:
// the projects they name are locked on top of the issue's own, and the deployment lock is taken
// exclusively whatever they said. Reading a target's or the parent's project unlocked is sound
// because no route moves an issue between projects (project_scope.go's file doc), and a key
// created between that read and the lock is still refused by the write's own read inside the
// transaction (writeBlockedBy's, validateIssueParent's and the create's read of its parent).
//
// A caller whose credential names one project links a target, and puts its issue under a parent,
// of every project that access.CredentialCovers covers. The one exception is a private project
// it does not name. This step asks about the parent and each target before any lock is taken
// (foreignDependencyTargets). The pre-handler check reads the project of the object the path
// names and no key of the body (project_scope.go), so this is the first point at which a target's
// or the parent's project is known, and a caller that may not write the link would otherwise take
// the deployment-wide lock first. A create asks the same earlier still, before its near-copy gate
// writes anything (createIssueFrom), and a PATCH before a close settles the issue's documents
// (writeIssue). For such a caller each step refuses a key that no issue holds and a key of a
// private project that the credential does not name with one answer, the answer of a key that
// does not exist (parentNotFound, issueWaitsInput.notFound). The write reads each key again under the
// locks, which is the final check: writeBlockedBy for a target, and validateIssueParent or the
// create's own read for the parent.
//
// held is the projects whose dependency locks the write's hold holds, in this order
// (dependencyLockProjects): where the transaction's own read names others - a key the write names
// that no issue held when the hold read it is an issue now - it answers errDependencyHoldMoved
// having taken no lock, so the write is held and begun again rather than waiting for that lock
// inside its transaction.
func lockIssueDependencyWrite(ctx context.Context, tx pgx.Tx, project, caller string, waits issueWaitsInput, parent string, held []string) error {
	foreign, err := foreignDependencyTargets(ctx, tx, project, caller, waits, parent)
	if err != nil {
		return err
	}
	ordered, err := dependencyProjectsInLockOrder(ctx, tx, project, foreign)
	if err != nil {
		return err
	}
	if !slices.Equal(ordered, held) {
		return fmt.Errorf("%w: the write takes the dependency locks of %v, and its hold holds those of %v", errDependencyHoldMoved, ordered, held)
	}
	for _, p := range ordered {
		if err := lockProjectIssueDependencies(ctx, tx, p); err != nil {
			return err
		}
	}
	return lockDeploymentIssueDependencies(ctx, tx)
}

// errDependencyHoldMoved is a write's transaction finding that the dependency locks its own read
// names are not those its hold holds (lockIssueDependencyWrite). It rolls back, and the write reads
// and takes its hold again, at most dependencyHoldAttempts times in all.
var errDependencyHoldMoved = fmt.Errorf("%w: the dependency locks of the write moved", store.ErrHoldStale)

// dependencyHoldAttempts is how many times a create or a PATCH reads and takes its hold before it
// answers the last attempt's errDependencyHoldMoved or store.ErrHoldIncomplete: each further
// attempt needs a key the write names to have become an issue, or an issue under the written one
// to have moved, since the attempt before.
const dependencyHoldAttempts = 3

// dependencyProjectsInLockOrder is the projects whose dependency locks a write of an issue of
// project takes, foreign being the parent and the targets of other projects
// (foreignDependencyTargets): project and theirs, in lock order (docs.ProjectsInLockOrder).
func dependencyProjectsInLockOrder(ctx context.Context, q store.Queryer, project string, foreign []dependencyKey) ([]string, error) {
	projects := make([]string, 0, len(foreign)+1)
	projects = append(projects, project)
	for _, target := range foreign {
		projects = append(projects, target.project)
	}
	return docs.ProjectsInLockOrder(ctx, q, projects)
}

// dependencyLockProjects is the projects whose dependency locks lockIssueDependencyWrite takes for
// a write of an issue of project naming waits' targets and parent, in its order, read on the pool
// before the write's transaction begins so the write can wait for them outside it. An issue's
// project never changes (project_scope.go), so a key that names an issue now names the same project
// inside the transaction. A key that names no issue names no project here, as in the transaction's
// own read, which refuses it as it refuses it with no hold; one that became an issue by then sends
// the write back to hold again (errDependencyHoldMoved).
func dependencyLockProjects(ctx context.Context, pool *store.Pool, project string, waits issueWaitsInput, parent string) ([]string, error) {
	foreign, err := foreignDependencyTargets(ctx, pool, project, "", waits, parent)
	if err != nil {
		return nil, err
	}
	return dependencyProjectsInLockOrder(ctx, pool, project, foreign)
}

// dependencyKeysOf is the hold of the dependency locks of projects, in their order
// (dependencyLockProjects), then the deployment's.
func dependencyKeysOf(projects []string) store.HoldStep {
	keys := make([]store.AdvisoryKey, 0, len(projects)+1)
	for _, locked := range projects {
		keys = append(keys, store.ProjectDependenciesKey(locked))
	}
	return store.HoldKeys(append(keys, store.DeploymentDependenciesKey())...)
}

// foreignDependencyTargets is the parent ("" for none) and every blocked_by target of targets
// that belongs to a project other than project, the issue's own, read with no lock held, in one
// statement (readDependencyKeys). caller is the one project the request's credential names, empty
// for a credential that names none. Such a caller names a parent, and links a target, of every
// project access.CredentialCovers covers, before anything else is read. It is refused the first
// key that no issue holds or that is of a private project the credential does not name, with the
// answer of a key that does not exist, in the order that the reads under the locks ask: the
// parent first (parentNotFound), then the targets in key order (issueWaitsInput.notFound). So such a
// caller gets one answer, at one step, for a key that no issue holds and for a private key. A
// viewer that does not see every row (referenceSeen, the viewer the sight gate carried on ctx)
// is refused the same way a key that no issue holds or whose project it does not see. A caller
// that names no project and sees every row is refused nothing here: the write's own read refuses a
// key that no issue holds, inside the transaction. The lock step, a create's check before its
// near-copy gate and a PATCH's check before a close's settlement all run it, so each refuses the
// same key in the same words.
func foreignDependencyTargets(ctx context.Context, q queryer, project, caller string, waits issueWaitsInput, parent string) ([]dependencyKey, error) {
	keys := waits.targets
	if parent != "" {
		keys = append([]string{parent}, waits.targets...)
	}
	named, err := readDependencyKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	seen := referenceSeen(ctx)
	credential := listedCredential(ctx, caller)
	unseen := func(dependency dependencyKey) bool {
		if caller != "" && (dependency.project == "" ||
			!access.CredentialCovers(credential, dependency.project, dependency.private)) {
			return true
		}
		return !seen(dependency.project)
	}
	namedTargets := named
	if parent != "" {
		namedTargets = named[1:]
		if unseen(named[0]) {
			return nil, parentNotFound(parent)
		}
	}
	for _, target := range namedTargets {
		if unseen(target) {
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

// dependencyKey is a blocked_by target or a parent as a write names it, the project of the issue
// that holds it ("" for a key that no issue holds), and whether that project is private.
type dependencyKey struct {
	key, project string
	private      bool
}

// readDependencyKeys reads each key of keys, in the order of keys, with the project of the issue
// that holds it and whether that project is private, in one statement: a key that no issue holds
// reads with no project. A dependency list is in key order (resolveIssueWaits), which is the
// order writeBlockedBy reads its targets in.
func readDependencyKeys(ctx context.Context, q queryer, keys []string) ([]dependencyKey, error) {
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

// parentNotFound is the 400 PARENT_INPUT of a parent that does not exist. A credential that names
// one project gets it too for a parent of a private project that it does not name, at each step
// that asks about a parent (foreignDependencyTargets, validateIssueParent and the create's read of
// its parent), so the two answers cannot drift.
func parentNotFound(parent string) error {
	return errorf(apicode.ParentInput, "parent issue %s not found", parent)
}

// lockIssueOwners takes the owner locks of key and of the issues in others in one statement, in the
// lock-key order LockOwners takes event owners in (store.LockOwners), and then answers key's parent
// as it stands under them. A PATCH locks every issue it names through one call, so two writes
// naming the same issues queue one behind the other instead of each holding one while waiting for
// the other. A key with no row costs a lock nobody else takes; the caller's own read of that key
// refuses it. The parent is read in the statement after the locks, never in the same one, so it
// is the parent the lock's previous holder committed (store.LockOwnersAndRead): every writer of
// parent_key holds the issue's lock.
func lockIssueOwners(ctx context.Context, tx pgx.Tx, key string, others ...string) (*string, error) {
	var parent *string
	err := lockIssueOwnersAndRead(ctx, tx, key, others, parentKeyRead, &parent)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return parent, nil
}

// parentKeyRead is the parent of the issue $1.
const parentKeyRead = `select parent_key from issues where key = $1`

// lockIssueOwnersAndRead takes the owner locks of key and of the issues in others, as
// lockIssueOwners does, and scans into dest the one row of read, run with key in the statement
// after the locks (store.LockOwnersAndRead).
func lockIssueOwnersAndRead(ctx context.Context, tx pgx.Tx, key string, others []string, read string, dest ...any) error {
	owners := make([]store.Owner, 0, len(others)+1)
	owners = append(owners, store.IssueOwner(key))
	for _, other := range others {
		owners = append(owners, store.IssueOwner(other))
	}
	return store.LockOwnersAndRead(ctx, tx, owners, read, []any{key}, dest...)
}

// parentLockAttempts bounds how many times lockPatchOwnersAndParent reads the issue's parent and
// locks it: the first, and one redo for a parent a concurrent reparent changed in between.
const parentLockAttempts = 2

// lockPatchOwners takes the owner locks of the issue and of the issues in named (a proposed parent,
// rank neighbours) in one lock order, for a PATCH that appends no event to the issue's current
// parent.
func lockPatchOwners(ctx context.Context, tx pgx.Tx, key string, named ...string) error {
	_, err := lockIssueOwners(ctx, tx, key, named...)
	return err
}

// Lock the current parent when this write can append its child event. Lock the issues above it in
// its own project when they decide its status authority (authorityChain), and every issue above it
// when it is closed and reopening can change an ancestor.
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
		read := lockChainRead
		if authorityChain {
			read = authorityLockChainRead
		}
		if checkChain {
			err = tx.QueryRow(ctx, read, key).Scan(&parent, &closed, &chain)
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
			err = lockIssueOwnersAndRead(ctx, attempt, key, rows, read, &lockedParent, &lockedClosed, &lockedChain)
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
		// Give back the obsolete lock set before retrying, so the next attempt takes its locks in order.
		if err := attempt.Rollback(ctx); err != nil {
			return nil, err
		}
	}
	if !checkChain {
		return nil, parentContended(key)
	}
	return nil, errorf(apicode.ParentContended,
		"%s's parent or the issues above it changed at each of %d attempts while this request waited to lock them, so nothing was applied: read the issue and retry",
		key, parentLockAttempts)
}

// parentContended is the 409 PARENT_CONTENDED of a PATCH of key whose parent moved at each of its
// parentLockAttempts reads before it could lock it, so nothing was applied.
func parentContended(key string) error {
	return errorf(apicode.ParentContended,
		"%s's parent changed at each of %d attempts while this request waited to lock it, so nothing was applied: read the issue and retry", key, parentLockAttempts)
}

// lockChainRead is the issue $1's parent, whether it is closed, and, when it is, every issue above
// it, parent first, in one statement (refs.IssueAncestorsTerm); null for an open issue. An issue
// no row has is pgx.ErrNoRows.
var lockChainRead = `select i.parent_key, i.closed_at is not null,
	case when i.closed_at is not null then ` + refs.IssueAncestorsTerm("i.parent_key") + ` end
	from issues i where i.key = $1`

// authorityLockChainRead is lockChainRead for a write whose status authority rests on the chain:
// for an open issue it answers the issues above it in its own project (sameProjectAncestorsTerm).
var authorityLockChainRead = `select i.parent_key, i.closed_at is not null,
	case when i.closed_at is not null then ` + refs.IssueAncestorsTerm("i.parent_key") + `
		else ` + sameProjectAncestorsTerm("i.parent_key", "i.project_key") + ` end
	from issues i where i.key = $1`

// parentChainRead is the issues above the issue $1 in the project $2, $1 first, which a move under
// the rule reads before its transaction and again under its hold (sameProjectAncestorsTerm).
var parentChainRead = `select ` + sameProjectAncestorsTerm("$1", "$2")

// readLockChain is the read of lockChainRead on q, or of authorityLockChainRead where the write's
// status authority rests on the chain: the issue key's parent, whether it is closed, and the
// issues above it that the read answers.
func readLockChain(ctx context.Context, q store.Queryer, key string, authority bool) (parent *string, closed bool, chain []string, err error) {
	if authority {
		err = q.QueryRow(ctx, authorityLockChainRead, key).Scan(&parent, &closed, &chain)
	} else {
		err = q.QueryRow(ctx, lockChainRead, key).Scan(&parent, &closed, &chain)
	}
	return parent, closed, chain, err
}

// sameProjectAncestorsTerm is the chain above the issue whose parent's key is parent, parent first,
// cut where it leaves project, as an array: issueChainSQL's walk, which decides a child's status
// authority, seeded at the parent.
func sameProjectAncestorsTerm(parent, project string) string {
	return `(with recursive ` + issueChainSQL(`
			select p.key, p.parent_key, p.labels, p.project_key, 1 as depth
			from issues p where p.key = `+parent+` and p.project_key = `+project+`
		`) + `
		select coalesce(array_agg(key order by depth), '{}') from chain)`
}

// createHold is the first locks a create of an issue in project takes, held before its
// transaction begins: the dependency locks of a create with blockers or a parent, read as
// lockIssueDependencyWrite will take them (dependencyLockProjects), and then the project's owner.
// It answers the projects whose dependency locks it holds, which lockIssueDependencyWrite checks
// its own read against. A read it is made from that fails answers its error, and no transaction
// begins.
func (s *server) createHold(ctx context.Context, project string, waits issueWaitsInput, parent string) ([]store.HoldStep, []string, error) {
	owner := projectOwner(project).hold()
	if len(waits.targets) == 0 && parent == "" {
		return []store.HoldStep{owner}, nil, nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return nil, nil, err
	}
	projects, err := dependencyLockProjects(ctx, pool, project, waits, parent)
	if err != nil {
		return nil, nil, fmt.Errorf("read the dependency locks of a create in %s: %w", project, err)
	}
	return []store.HoldStep{dependencyKeysOf(projects), owner}, projects, nil
}

// createBeginning owns a create's transaction after its dependency and project-owner locks,
// together with the parent and project reads made in that original order.
type createBeginning struct {
	tx             pgx.Tx
	parentProject  string
	parentAssignee *string
	number         int
	artifactID     string
}

// beginCreate takes the create's hold, dependency locks, parent read and project-owner lock in
// their original order, before any write or response. Parent/blocker refusals retain their normal
// errors.
func (s *server) beginCreate(ctx context.Context, project, caller string, waits issueWaitsInput, parent string) (createBeginning, error) {
	for attempt := 1; ; {
		steps, held, err := s.createHold(ctx, project, waits, parent)
		if err != nil {
			return createBeginning{}, err
		}
		tx, err := s.beginHolding(ctx, steps...)
		if err != nil {
			return createBeginning{}, err
		}
		begun := createBeginning{tx: tx}
		if len(waits.targets) > 0 || parent != "" {
			err = lockIssueDependencyWrite(ctx, tx, project, caller, waits, parent, held)
		}
		if err == nil && parent != "" {
			begun.parentProject, begun.parentAssignee, err = readCreateParent(ctx, tx, caller, parent)
		}
		if err == nil {
			err = store.LockOwnerAndRead(ctx, tx, store.ProjectOwner(project), `
				select next_number, gen_random_uuid()::text from projects where key = $1
			`, []any{project}, &begun.number, &begun.artifactID)
		}
		if err == nil {
			return begun, nil
		}
		_ = rollbackOnItsOwnContext(ctx, tx)
		if attempt == dependencyHoldAttempts || !errors.Is(err, errDependencyHoldMoved) {
			return createBeginning{}, err
		}
		attempt++
	}
}

// patchHolding is the hold of one attempt of writeIssue's transaction (patchHold): its steps, the
// reservations of the writer slots of the documents a close or a reopen writes, nil for none, the
// projects whose dependency locks it holds, in their lock order (dependencyLockProjects), and
// whether it holds the moved issue's project's board rank key (rankKey).
type patchHolding struct {
	steps        []store.HoldStep
	reserved     *docs.LiveWriteReservations
	dependencies []string
	rankKey      bool
}

// errPatchParentMoved is the check of a PATCH's hold finding that the issue's parent moved since
// the hold read it: writeIssue reads and holds it again, at most parentLockAttempts times in all,
// as lockPatchOwnersAndParent reads it again inside a transaction.
var errPatchParentMoved = fmt.Errorf("%w: the parent of the issue moved", store.ErrHoldStale)

// issueClosedRead reads whether an issue is closed.
const issueClosedRead = `select closed_at is not null from issues where key = $1`

// readPatchHoldIssue reads what patchHold builds its hold from in issue key's row through q: its
// parent, and for a status write (status) whether it is closed, in the same statement.
func readPatchHoldIssue(ctx context.Context, q store.Queryer, key string, status bool) (parent *string, closed bool, err error) {
	if !status {
		err = q.QueryRow(ctx, `select parent_key from issues where key = $1`, key).Scan(&parent)
		return parent, false, err
	}
	err = q.QueryRow(ctx, `select parent_key, closed_at is not null from issues where key = $1`, key).Scan(&parent, &closed)
	return parent, closed, err
}

// patchHold is the first locks writeIssue's transaction takes for call, in the order it takes
// them, held before it begins so that it waits for none of them inside:
//
//   - a dependency write's dependency locks (dependencyLockProjects), a close under the
//     parent-status rule's among them, then the rank lock of a move whose plan, read on the pool
//     (holdPlanOfMove), is ordinary; a move between equal neighbours only tries its rank keys, in
//     its transaction after its owners;
//   - the project's owner: an outage close's, and shared for a write that may read the project's
//     controller (mayReadController);
//   - the owners of the transaction's first owner call (lockPatchOwners, lockPatchOwnersAndParent):
//     the issue, the parent the write names, the rank neighbours and the issues the move's plan
//     adds (boardrank.Plan.Owners: the run of a move between equal neighbours, the issue on a lone
//     named neighbour's other side), the issue a fenced step names, the issues under it that take
//     their priority from it where the write moves what it passes down (inheritingBelow), for a
//     status change or a reparent its current parent, for a status write under the rule or a
//     reopen while the rule holds somewhere the issues above it that lockPatchOwnersAndParent
//     locks, and for a move under the rule the issues above the new parent in its project;
//   - for a close or a reopen, each of the issue's documents' flush and writer slot, in the order
//     the write writes them, then all their room locks in one step (askStatesHold);
//   - for a reparent, the lock of the list of terms the move joins (SpecForm.specTermsHoldOfMove),
//     whose inputs the deployment dependency lock and the issue's owner pin.
//
// Once the owners are held the hold reads again the issue's parent (errPatchParentMoved where it
// moved), its closed state and its documents (store.ErrHoldStale), each of which only a writer
// holding the issue's owner changes. The issues under it are read on the pool, and the transaction
// reads them again under the deployment dependency lock: one it names that the hold does not hold
// is refused before it waits (store.ErrHoldIncomplete), and the write is held again
// (writeIssueAgainOnStale). So is an owner the transaction's own plan of a move adds that the hold
// does not hold; a move the transaction plans as ordinary whose hold took no rank key is refused
// before any lock (boardrank.ErrPlanChanged), and writeIssue plans it again. A read the hold is
// made from that fails answers its error, and no transaction begins. An issue no row holds holds
// nothing, and the transaction's own read refuses it before it takes any lock.
func (s *server) patchHold(ctx context.Context, pool *store.Pool, call issueWriteCall, waits issueWaitsInput, parentKey string, p0 p0Write, dependencyWrite bool) (patchHolding, error) {
	input, key := call.fields, call.key
	var hold patchHolding
	var rankOwners []string
	closes := input.Status != nil && strings.TrimSpace(*input.Status) == "done"
	ruleStatus := input.Status != nil && s.deps.ParentStatusRule.On()
	controller := mayReadController(call, p0)
	var project string
	var checkStatusRights bool
	if dependencyWrite || ruleStatus || controller || input.Rank != nil {
		switch err := pool.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); {
		case errors.Is(err, pgx.ErrNoRows):
			return patchHolding{}, pgx.ErrNoRows
		case err != nil:
			return patchHolding{}, fmt.Errorf("read the project of %s before its transaction: %w", key, err)
		}
		checkStatusRights = ruleStatus && s.deps.ParentStatusRule.holds(project)
		dependencyWrite = dependencyWrite || (closes && checkStatusRights)
		if dependencyWrite {
			projects, err := dependencyLockProjects(ctx, pool, project, waits, parentKey)
			if err != nil {
				return patchHolding{}, fmt.Errorf("read the dependency locks of %s before its transaction: %w", key, err)
			}
			hold.dependencies = projects
			hold.steps = append(hold.steps, dependencyKeysOf(projects))
		}
		if input.Rank != nil {
			plan, planned, err := holdPlanOfMove(ctx, pool, call)
			if err != nil {
				return patchHolding{}, fmt.Errorf("plan the move of %s before its transaction: %w", key, err)
			}
			rankOwners = plan.Owners
			if planned && !plan.Equal {
				hold.steps = append(hold.steps, store.HoldKeys(store.IssueRankKey(project)))
				hold.rankKey = true
			}
		}
	}
	// The project's owner comes after the dependency and rank locks and before any issue's, as a
	// create takes it: an outage close's, which its close locks (outageEndWrite.prepare), and
	// shared for a write that may read the project's controller under its row lock, so no
	// publication of the controller, which holds that owner across its transaction
	// (storeProjectController), is inside its transaction when that read runs.
	switch {
	case call.outageEnd != nil:
		hold.steps = append(hold.steps, store.HoldOwners(store.ProjectOwner(call.outageEnd.project)))
	case controller:
		hold.steps = append(hold.steps, store.HoldOwnersShared(store.ProjectOwner(project)))
	}
	owners := []string{key}
	if parentKey != "" {
		owners = append(owners, parentKey)
	}
	if input.Rank != nil {
		for _, neighbour := range []*string{input.Rank.After, input.Rank.Before} {
			if neighbour != nil {
				owners = append(owners, strings.TrimSpace(*neighbour))
			}
		}
		owners = append(owners, rankOwners...)
	}
	if call.step != nil && call.step.fence != nil {
		owners = append(owners, call.step.named)
	}
	if p0.namesPriority || p0.namesParent {
		below, err := inheritingBelow(ctx, pool, key, p0)
		if err != nil {
			return patchHolding{}, fmt.Errorf("read the issues under %s before its transaction: %w", key, err)
		}
		owners = append(owners, below...)
	}
	// A move under the rule locks the issues above its new parent in the issue's project, whose
	// labels and roles decide its status authority (sameProjectAncestorsTerm).
	var parentChain []string
	readsParentChain := checkStatusRights && p0.namesParent && parentKey != ""
	if readsParentChain {
		if err := pool.QueryRow(ctx, parentChainRead, parentKey, project).Scan(&parentChain); err != nil {
			return patchHolding{}, fmt.Errorf("read the issues above the new parent of %s before its transaction: %w", key, err)
		}
		owners = append(owners, parentChain...)
	}
	readsParent := input.Status != nil || p0.namesParent
	// A reopen while the rule holds in some project, and a status write under the rule, lock the
	// issues above the issue that lockPatchOwnersAndParent reads (lockChainRead,
	// authorityLockChainRead).
	checkChain := (ruleStatus && !closes) || checkStatusRights
	var current *string
	var closed, writesDocuments bool
	var documents, chain []string
	if readsParent {
		var err error
		if checkChain {
			current, closed, chain, err = readLockChain(ctx, pool, key, checkStatusRights)
		} else {
			current, closed, err = readPatchHoldIssue(ctx, pool, key, input.Status != nil)
		}
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return patchHolding{}, pgx.ErrNoRows
		case err != nil:
			return patchHolding{}, fmt.Errorf("read the parent of %s before its transaction: %w", key, err)
		}
		if s.beforePatchHold != nil {
			s.beforePatchHold(ctx, key)
		}
		if current != nil {
			owners = append(owners, *current)
		}
		owners = append(owners, chain...)
	}
	if input.Status != nil {
		// A close of an open issue and a reopen of a closed one write its documents (closing,
		// reopening).
		writesDocuments = (strings.TrimSpace(*input.Status) == "done") != closed
		if writesDocuments {
			var err error
			if documents, err = docs.IssueDocuments(ctx, pool, key); err != nil {
				return patchHolding{}, fmt.Errorf("read the documents of %s before its transaction: %w", key, err)
			}
		}
	}
	ownerStep := holdIssueOwners(owners...)
	if readsParent || readsParentChain {
		ownerStep = ownerStep.Then(func(ctx context.Context, q store.Queryer) error {
			if readsParentChain {
				var held []string
				if err := q.QueryRow(ctx, parentChainRead, parentKey, project).Scan(&held); err != nil {
					return err
				}
				if !slices.Equal(held, parentChain) {
					return fmt.Errorf("%w: the issues above %s's new parent are %v, and were %v", store.ErrHoldStale, key, held, parentChain)
				}
			}
			if !readsParent {
				return nil
			}
			var heldParent *string
			var heldClosed bool
			var heldChain []string
			var err error
			if checkChain {
				heldParent, heldClosed, heldChain, err = readLockChain(ctx, q, key, checkStatusRights)
			} else {
				heldParent, heldClosed, err = readPatchHoldIssue(ctx, q, key, input.Status != nil)
			}
			if err != nil {
				return err
			}
			if !stringPointersEqual(current, heldParent) {
				return errPatchParentMoved
			}
			if heldClosed != closed {
				return fmt.Errorf("%w: %s's closed state is %t, and was %t", store.ErrHoldStale, key, heldClosed, closed)
			}
			if !slices.Equal(heldChain, chain) {
				return fmt.Errorf("%w: the issues above %s are %v, and were %v", store.ErrHoldStale, key, heldChain, chain)
			}
			if writesDocuments {
				held, err := docs.IssueDocuments(ctx, q, key)
				if err != nil {
					return err
				}
				if !slices.Equal(held, documents) {
					return fmt.Errorf("%w: the documents of %s are %v, and were %v", store.ErrHoldStale, key, held, documents)
				}
			}
			return nil
		})
	}
	hold.steps = append(hold.steps, ownerStep)
	if writesDocuments {
		hold.reserved = s.deps.Docs.ReserveLiveWrites(documents)
		live, err := hold.reserved.Steps(ctx)
		if err != nil {
			hold.reserved.Release()
			return patchHolding{}, err
		}
		hold.steps = append(hold.steps, live...)
	}
	if p0.namesParent {
		root, err := s.deps.SpecForm.specTermsRootOfMove(ctx, pool, current, p0.parent)
		if err != nil {
			hold.reserved.Release()
			return patchHolding{}, fmt.Errorf("read the list of terms the move of %s joins before its transaction: %w", key, err)
		}
		hold.steps = append(hold.steps, s.deps.SpecForm.specTermsHoldOfMove(root, current, p0.parent))
	}
	return hold, nil
}

// mayReadController is whether call's write may read its project's controller under that row's
// lock (lockProjectStatusControllerMatch, lockProjectP0ControllerMatch): only a proven session
// can hold a controller's role (projectControllerMatches, controllerP0Role), and only a write of a
// status, of labels or of what a p0 check judges reads it.
func mayReadController(call issueWriteCall, p0 p0Write) bool {
	input := call.fields
	return call.writer.actor.Proven && credentialProvesSession(call.writer.actor) &&
		(input.Status != nil || input.Labels != nil || input.LabelsAdd != nil || p0.namesPriority || p0.namesParent)
}

// inheritingBelow is the keys of the issues under key that take their priority from it, where the
// write p0 moves what key passes down (readPriorityMove, refs.IssueInheritingDescendantRows): the
// owners writeIssue names beside the issue's, none where the write moves nothing.
func inheritingBelow(ctx context.Context, pool *store.Pool, key string, p0 p0Write) ([]string, error) {
	move, err := readPriorityMove(ctx, pool, key, p0)
	if err != nil || len(move.changed) == 0 {
		return nil, err
	}
	rows, err := refs.IssueInheritingDescendantRows(ctx, pool, key)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(rows))
	for index, row := range rows {
		keys[index] = row.Key
	}
	return keys, nil
}

// validateIssueParent reads the ancestor chain while the dependency locks are held, and refuses a
// parent that would make key its own ancestor or put key's subtree past parentDepthCap. The
// parent may be an issue of any project, and the chain it reads runs through every project it
// crosses. caller is the one project the request's credential names, empty for a credential that
// names none: a parent of a private project that the credential does not name answers as a parent
// that does not exist (parentNotFound). This read under the locks is the final check of a parent
// that lockIssueDependencyWrite asked about before its locks.
func validateIssueParent(ctx context.Context, tx pgx.Tx, key, caller, parent string) error {
	if parent == key {
		return errorf(apicode.ParentInput, "an issue cannot be its own parent")
	}
	parentProject, parentPrivate, err := issueProject(ctx, tx, parent)
	if err != nil {
		return err
	}
	if parentProject == "" || (caller != "" && !access.CredentialCovers(listedCredential(ctx, caller), parentProject, parentPrivate)) {
		return parentNotFound(parent)
	}
	// parent and the issues above it, parent first: the server's one ancestor walk
	// (refs.IssueAncestors) with parent itself at its head, since a parent key already stands
	// above would make a cycle, as parent being key would.
	above, err := refs.IssueAncestors(ctx, tx, parent)
	if err != nil {
		return err
	}
	chain := append([]string{parent}, above...)
	for index, ancestor := range chain {
		if ancestor == key {
			path := key + " → " + strings.Join(chain[:index+1], " → ")
			return errorf(apicode.ParentCycle, "would create a cycle: %s", path)
		}
	}
	return refuseParentTooDeep(ctx, tx, key, parent)
}

// refuseParentTooDeep refuses a parent link that would put an issue, or the deepest issue under
// it, more than parentDepthCap links below its root: 409 PARENT_INPUT under /api/v1, and
// PARENT_TOO_DEEP under /api/v2, which tells it from a parent loop (apicode.ParentTooDeep). child
// is the issue being moved, or "" for one being created, which has nothing under it. The chain may
// cross projects, and the cap counts every link of it. The caller holds the dependency locks
// (lockIssueDependencyWrite), which every create with a parent and every reparent takes, and the
// deployment-wide one among them orders every such write whatever projects it names, so two
// writes cannot each pass alone and together pass the cap. Both walks stop one link past the
// cap, so a chain that loops or is already too deep ends them.
func refuseParentTooDeep(ctx context.Context, tx pgx.Tx, child, parent string) error {
	var above, below int
	if err := tx.QueryRow(ctx, `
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
	`, parent, child, parentDepthCap).Scan(&above, &below); err != nil {
		return err
	}
	if above+below <= parentDepthCap {
		return nil
	}
	depth := strconv.Itoa(above+below) + " links"
	if above > parentDepthCap || below > parentDepthCap {
		// A walk stopped at its bound, so the chain is deeper than it read.
		depth = "more than " + parentDepthCapSQL + " links"
	}
	if child == "" {
		return errorf(apicode.ParentTooDeep,
			"an issue under %s would sit %s below its root; an issue sits at most %d links below its root", parent, depth, parentDepthCap)
	}
	return errorf(apicode.ParentTooDeep,
		"moving %s under %s would put the deepest issue under it %s below its root; an issue sits at most %d links below its root", child, parent, depth, parentDepthCap)
}

// foreignChildOpen is one child of another project that holds an acceptance write back: its key,
// its project and its status, and whether that project is private, which decides whether the
// answer names the child to the caller (seenForeignChildren).
type foreignChildOpen struct {
	Key     string `json:"key"`
	Project string `json:"project"`
	Status  string `json:"status"`
	private bool
}

// foreignChildOpenError is the 409 FOREIGN_CHILD_OPEN body PATCH /api/v1/issues/{key} and PATCH
// /api/v2/issues/{key} answer an acceptance write that refuseOpenForeignChildren refuses, naming
// each open child of another project in key order that the caller sees.
type foreignChildOpenError struct {
	Code   string             `json:"code"`
	Error  string             `json:"error"`
	Issues []foreignChildOpen `json:"issues"`
}

// openForeignChildrenError is refuseOpenForeignChildren's refusal, which the route answers with
// the body it carries (foreignChildOpenError) rather than the plain error body. children is the
// open children that the caller sees, which can be none.
type openForeignChildrenError struct {
	issue    string
	children []foreignChildOpen
}

// Error names each open child that the caller sees, and none where it sees none.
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

// body is the refusal's body under code, the name the request's version gives FOREIGN_CHILD_OPEN
// (refusalPair).
func (e openForeignChildrenError) body(code string) foreignChildOpenError {
	return foreignChildOpenError{Code: code, Error: e.Error(), Issues: e.children}
}

// refuseOpenForeignChildren refuses an acceptance write - a status of retro or done that carries
// refuse_open_foreign_children, which the Legion daemon's sign_off and close_root send - while key
// has an open child of another project than project, key's own. Open is what the daemon's
// record.ChildOpen says of a child its records do not hold, which a child of another project
// always is: any status but done and icebox. A child of key's own project is its own daemon's to
// judge, from the children it records, so it is not read here. caller is the one project the
// request's credential names, empty for one that names none: the refusal names only the children
// that caller sees (seenForeignChildren), and it refuses the write while any child is open.
//
// The caller holds the deployment dependency lock (lockIssueDependencyWrite), which every create
// with a parent and every reparent takes, so no child is filed under key, or moved under it,
// between this read and the status the write sets.
func refuseOpenForeignChildren(ctx context.Context, tx pgx.Tx, key, project, caller string) error {
	rows, err := tx.Query(ctx, `
		select i.key, i.project_key, i.status, p.visibility = 'private'
		from issues i
		join projects p on p.key = i.project_key
		where i.parent_key = $1 and i.project_key <> $2 and i.status not in ('done', 'icebox')
		order by i.key
	`, key, project)
	if err != nil {
		return err
	}
	children, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (foreignChildOpen, error) {
		var child foreignChildOpen
		err := row.Scan(&child.Key, &child.Project, &child.Status, &child.private)
		return child, err
	})
	if err != nil {
		return err
	}
	if len(children) == 0 {
		return nil
	}
	return openForeignChildrenError{issue: key, children: seenForeignChildren(ctx, children, caller)}
}

// seenForeignChildren is children without each child of a project that caller, the one project
// the request's credential names, does not cover (seenBy), and without each child of a project the
// request's viewer does not see (seenByViewer), as seenConflictIssues leaves such an issue out of a
// 409 PARENT_STATUS_CONFLICT. A caller whose credential names no project is held by its viewer
// alone. The children are read already, so the write is refused whatever this leaves, and the
// list can be empty.
func seenForeignChildren(ctx context.Context, children []foreignChildOpen, caller string) []foreignChildOpen {
	projectOf := func(child foreignChildOpen) (string, bool) { return child.Project, child.private }
	return seenByViewer(ctx, seenBy(ctx, caller, children, projectOf), projectOf)
}

// waitNode is one half of an issue in the dependency graph. An issue starts after its blocked_by
// targets are done and after its parent starts; it is done after it starts and after its children
// are done. Splitting the two halves lets sibling dependencies stand while still refusing a child
// that waits on its parent, or a parent that waits on its descendant.
type waitNode struct {
	key  string
	done bool
}

// assertParentLeavesNoDependencyCycle checks a parent link already written in tx. The link adds
// two waits: the parent's done waits on the child's done, and the child's start waits on the
// parent's start.
func assertParentLeavesNoDependencyCycle(ctx context.Context, tx pgx.Tx, child, parent string) error {
	if err := assertNoWaitPath(ctx, tx, []waitNode{{key: child, done: true}}, waitNode{key: parent, done: true}); err != nil {
		return err
	}
	return assertNoWaitPath(ctx, tx, []waitNode{{key: parent}}, waitNode{key: child})
}

// writeBlockedBy validates and replaces the normalized target list. A target may be an issue of
// another project: an issue that waits on work tracked elsewhere has to be able to record that
// wait, and the walk below is what refuses a ring, between projects as inside one.
//
// caller is the one project the request's credential names, empty for a credential that names
// none (callerProject). A credential that names one project links a target of every project
// that access.CredentialCovers covers. The one exception is a private project it does not name:
// such a target answers as a target that does not exist (issueWaitsInput.notFound). writeBlockedBy asks
// about each target of another project here, under the locks, and this is the final check.
// lockIssueDependencyWrite asks the same before any lock is taken, and refuses in the same words.
func writeBlockedBy(ctx context.Context, tx pgx.Tx, issue, project, caller string, waits issueWaitsInput) error {
	targets := waits.targets
	if err := refuseBlockedByTargets(ctx, tx, issue, project, caller, waits); err != nil {
		return err
	}
	if err := assertBlockersLeaveNoWaitPath(ctx, tx, issue, targets); err != nil {
		return err
	}
	// Only changed edges are written, so an unchanged set does not advance the rank revision.
	if _, err := tx.Exec(ctx, `
		delete from issue_links where issue_key = $1 and kind = 'blocked_by' and target_key <> all($2::text[])
	`, issue, targets); err != nil {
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
// itself, no issue holds it, or it is of another project than project, issue's own, that caller,
// the one project the request's credential names, does not cover (issueWaitsInput.notFound). A
// caller that names no project covers every project. The reads run under the dependency locks,
// and are the final check of each target.
func refuseBlockedByTargets(ctx context.Context, tx pgx.Tx, issue, project, caller string, waits issueWaitsInput) error {
	targets := waits.targets
	if slices.Contains(targets, issue) {
		return waits.selfRefused(issue)
	}
	for _, target := range targets {
		targetProject, targetPrivate, err := issueProject(ctx, tx, target)
		if err != nil {
			return err
		}
		if targetProject == "" {
			return waits.notFound(target)
		}
		if targetProject != project && caller != "" &&
			!access.CredentialCovers(listedCredential(ctx, caller), targetProject, targetPrivate) {
			return waits.notFound(target)
		}
	}
	return nil
}

// assertBlockersLeaveNoWaitPath refuses links from issue to targets that would make issue wait on
// itself: issue's start waits on each target's done, so a target's done must not reach issue's
// start (assertNoWaitPath).
func assertBlockersLeaveNoWaitPath(ctx context.Context, tx pgx.Tx, issue string, targets []string) error {
	from := make([]waitNode, len(targets))
	for index, target := range targets {
		from[index] = waitNode{key: target, done: true}
	}
	return assertNoWaitPath(ctx, tx, from, waitNode{key: issue})
}

// issueNeedsChange is what a write of needs_add and needs_remove did to an issue's blocked-by
// links, which the write's answer carries as needs_change (issuePatchAnswer): the keys it added,
// which the issue did not hold before, and the keys it removed, which it did, each sorted, and []
// where the write changed none.
type issueNeedsChange struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

// moved reports whether the write changed a link.
func (change issueNeedsChange) moved() bool {
	return len(change.Added) > 0 || len(change.Removed) > 0
}

// mergeNeeds merges adds and removes, a write's needs_add and needs_remove as
// normalizeNeedsChange answers them, into held, the issue's blocked-by links as the write reads
// them under its locks: the links after the write are held and adds, less removes. It answers the
// keys the merge adds and removes, and refuses a merge that leaves the issue more than
// contracts.MaxIssueBlockers links with 400 BLOCKED_BY_INPUT, naming the count after the merge. A
// key of adds that held names, and a key of removes it does not, changes nothing.
func mergeNeeds(held, adds, removes []string) (issueNeedsChange, error) {
	change := issueNeedsChange{Added: []string{}, Removed: []string{}}
	for _, key := range adds {
		if !slices.Contains(held, key) {
			change.Added = append(change.Added, key)
		}
	}
	for _, key := range removes {
		if slices.Contains(held, key) {
			change.Removed = append(change.Removed, key)
		}
	}
	if count := len(held) + len(change.Added) - len(change.Removed); count > contracts.MaxIssueBlockers {
		return issueNeedsChange{}, countExceededError(apicode.BlockedByInput, "blocked_by", count, contracts.MaxIssueBlockers)
	}
	return change, nil
}

// writeNeedsChange writes change, the merge of a write's needs_add (adds) and needs_remove into
// issue's blocked-by links (mergeNeeds), to issue_links: it deletes the rows of the keys the merge
// removes, inserts those of the keys it adds, and leaves every other link as it stands. It checks
// the keys adds names alone (refuseBlockedByTargets), not the links the issue already holds: such
// a link is no part of what the caller asked, and a check of it could refuse a write over a link
// the caller did not name. A key the merge adds must not make the issue wait on itself
// (assertBlockersLeaveNoWaitPath); a removed key gets no check, since dropping a wait closes no
// ring. caller is the one project the request's credential names, as writeBlockedBy takes it.
func writeNeedsChange(ctx context.Context, tx pgx.Tx, issue, project, caller string, adds []string, change issueNeedsChange) error {
	if err := refuseBlockedByTargets(ctx, tx, issue, project, caller, needsAddWaits(adds)); err != nil {
		return err
	}
	if err := assertBlockersLeaveNoWaitPath(ctx, tx, issue, change.Added); err != nil {
		return err
	}
	if len(change.Removed) > 0 {
		if _, err := tx.Exec(ctx, `
			delete from issue_links where issue_key = $1 and kind = 'blocked_by' and target_key = any($2::text[])
		`, issue, change.Removed); err != nil {
			return err
		}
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

// assertNoWaitPath refuses a wait whose head reaches its tail, stopping at parentDepthCap.
// The caller serializes blocker and parent changes, so traversal needs only plain reads.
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
		rows, err := tx.Query(ctx, `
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
