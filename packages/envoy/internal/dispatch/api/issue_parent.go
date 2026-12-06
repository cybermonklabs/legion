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
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// parseIssueParent decodes the tri-state `parent` field of an issue PATCH. Absent →
// (nil, false): leave it alone. JSON null → (nil, true): clear it. A string → its trimmed
// issue key, which must be non-empty. Anything else → 400 PARENT_INPUT.
func parseIssueParent(raw json.RawMessage) (parent *string, provided bool, err error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return nil, true, nil
	}
	var key string
	if err := json.Unmarshal(raw, &key); err != nil {
		return nil, true, errorf(apicode.ParentInput, "parent must be an issue key or null")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return nil, true, errorf(apicode.ParentInput, "parent must not be blank")
	}
	return &key, true, nil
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
// legion is exactly what strings.EqualFold matches, so the walk and holdsLegionLabel agree on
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

// legionManagedStatusWithLabelsSQL is legionManagedStatusSQL that answers the stored labels and
// project of the issue keyed by $1 too, in the same statement: its labels, its project, then
// whether it is a Legion issue. R26's refusal reads all three from the row as it is stored under
// the caller's owner locks (legion_status_scope.go).
var legionManagedStatusWithLabelsSQL = `select i.labels, i.project_key, (` + legionManagedStatusSQL + `) from issues i where i.key = $1`

// issueChainSQL builds the chain used by the label, status-writer and document-writer checks.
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
// The status guard checks the stored row and the proposed row (legion_status_scope.go).
// The document-writer guard also checks whether a write takes the issue out of Legion
// (spec_writer.go). Neither check locks the ancestors' labels.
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
// before the write writes it (writeAdviceBefore), or the row after a call that R26's refusal
// judges (legion_status_scope.go).
func legionManagedStatusOfRow(ctx context.Context, tx pgx.Tx, key, project string, parent *string, labels []string) (bool, error) {
	var managed bool
	if err := tx.QueryRow(ctx, legionManagedStatusOfRowSQL, parent, labels, project).Scan(&managed); err != nil {
		return false, fmt.Errorf("resolve whether Legion manages the status of %s: %w", key, err)
	}
	return managed, nil
}

// issueLinks is the issue_links a write names, by kind: blocked_by, the issues whose completion
// the issue's start waits for, and merge_after, the issues whose merge its merge waits for. A nil
// list is a kind the write leaves as it stands; an empty one clears that kind alone. Each list is
// normalized (normalizeIssueLinks), so it is sorted and holds each key once.
type issueLinks struct {
	blockedBy  []string
	mergeAfter []string
}

// keys is every key of both lists, blocked_by's first, each in key order, as the dependency
// lock step and its reads take them (foreignDependencyTargets).
func (links issueLinks) keys() []string {
	return append(slices.Clone(links.blockedBy), links.mergeAfter...)
}

// empty is whether the write names no key in either list.
func (links issueLinks) empty() bool {
	return len(links.blockedBy) == 0 && len(links.mergeAfter) == 0
}

// issueLinkKind is one kind of issue_links: its name, the code its input refusals answer, and the
// two phases of the wait graph its link joins (assertNoWaitPath): the dependent's phase that
// waits, and the phase of each target it waits for.
type issueLinkKind struct {
	name   string
	input  apicode.Code
	waiter waitPhase
	target waitPhase
	cap    int
}

// blockedByLink is a start prerequisite: the dependent starts once each target is done.
var blockedByLink = issueLinkKind{name: "blocked_by", input: apicode.BlockedByInput, waiter: waitStart, target: waitDone, cap: contracts.MaxIssueBlockers}

// mergeAfterLink is a merge order: the dependent's merge waits for each target's merge, and its
// start waits for nothing of the target's.
var mergeAfterLink = issueLinkKind{name: "merge_after", input: apicode.MergeAfterInput, waiter: waitMerge, target: waitMerge, cap: contracts.MaxIssueMergeAfter}

// normalizeIssueLinks sorts targets and keeps each key once, refusing more than the kind's cap
// before duplicates are removed, as the tool schemas bound the input.
func normalizeIssueLinks(kind issueLinkKind, targets []string) ([]string, error) {
	if len(targets) > kind.cap {
		return nil, countExceededError(kind.input, kind.name, len(targets), kind.cap)
	}
	slices.Sort(targets)
	return slices.Compact(targets), nil
}

// lockProjectIssueDependencies serializes blocker and parent changes before any owner, row or rank
// lock. The two-key namespace is separate from Dispatch's one-key rank, document and event locks.
// It is the one statement of a project's dependency lock: lockIssueDependencyWrite takes each
// project's lock through it, and its id is hashtext of the project key, so a caller holding
// several takes them in docs.ProjectsInLockOrder's order.
func lockProjectIssueDependencies(ctx context.Context, tx pgx.Tx, project string) error {
	if _, err := tx.Exec(ctx, `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))
	`, project); err != nil {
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
	if _, err := tx.Exec(ctx, `
		select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)
	`); err != nil {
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
// transaction (writeIssueLinks's, validateIssueParent's and the create's read of its parent).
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
// does not exist (parentNotFound, linkTargetNotFound). The write reads each key again under the
// locks, which is the final check: writeIssueLinks for a target, and validateIssueParent or the
// create's own read for the parent.
func lockIssueDependencyWrite(ctx context.Context, tx pgx.Tx, project, caller string, links issueLinks, parent string) error {
	foreign, err := foreignDependencyTargets(ctx, tx, project, caller, links, parent)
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

// foreignDependencyTargets is the parent ("" for none) and every blocked_by and merge_after target
// of links that belongs to a project other than project, the issue's own, read with no lock held,
// in one statement (readDependencyKeys). caller is the one project the request's credential
// names, empty for a credential that names none. Such a caller names a parent, and links a
// target, of every project access.CredentialCovers covers, before anything else is read. It is
// refused the first key that no issue holds or that is of a private project the credential does
// not name, with the answer of a key that does not exist, in the order that the reads under the
// locks ask: the parent first (parentNotFound), then the blocked_by targets and then the
// merge_after targets, each in key order (linkTargetNotFound). So such a caller gets one answer,
// at one step, for a key that no issue holds and for a private key. A caller that names no
// project is refused nothing here: the write's own read refuses a key that no issue holds, inside
// the transaction. The lock step, a create's check before its near-copy gate and a PATCH's check
// before a close's settlement all run it, so each refuses the same key in the same words.
func foreignDependencyTargets(ctx context.Context, q queryer, project, caller string, links issueLinks, parent string) ([]dependencyKey, error) {
	keys := links.keys()
	if parent != "" {
		keys = append([]string{parent}, keys...)
	}
	named, err := readDependencyKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	namedTargets := named
	if parent != "" {
		namedParent := named[0]
		namedTargets = named[1:]
		if caller != "" && (namedParent.project == "" || !access.CredentialCovers(access.Credential{Listed: []string{caller}}, namedParent.project, namedParent.private)) {
			return nil, parentNotFound(parent)
		}
	}
	if caller != "" {
		for index, target := range namedTargets {
			kind := blockedByLink
			if index >= len(links.blockedBy) {
				kind = mergeAfterLink
			}
			if target.project == "" || !access.CredentialCovers(access.Credential{Listed: []string{caller}}, target.project, target.private) {
				return nil, linkTargetNotFound(kind, target.key)
			}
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

// dependencyKey is a blocked_by or merge_after target or a parent as a write names it, the project
// of the issue that holds it ("" for a key that no issue holds), and whether that project is
// private.
type dependencyKey struct {
	key, project string
	private      bool
}

// readDependencyKeys reads each key of keys, in the order of keys, with the project of the issue
// that holds it and whether that project is private, in one statement: a key that no issue holds
// reads with no project. Each link list is in key order (normalizeIssueLinks), which is the order
// writeIssueLinks reads its targets in.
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

// linkTargetNotFound is the 400 of a blocked_by or merge_after target that does not exist, under
// the kind's own code (BLOCKED_BY_INPUT, MERGE_AFTER_INPUT). A credential that names one project
// gets it too for a target of a private project that it does not name, at each step that asks
// about a target (foreignDependencyTargets and writeIssueLinks), so the two answers cannot drift.
func linkTargetNotFound(kind issueLinkKind, target string) error {
	return errorf(kind.input, "%s issue %s not found", kind.name, target)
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
	owners := make([]store.Owner, 0, len(others)+1)
	owners = append(owners, store.IssueOwner(key))
	for _, other := range others {
		owners = append(owners, store.IssueOwner(other))
	}
	var parent *string
	err := store.LockOwnersAndRead(ctx, tx, owners, `select parent_key from issues where key = $1`, []any{key}, &parent)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return parent, nil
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

// lockPatchOwnersAndParent is lockPatchOwners for a PATCH that appends an event to the issue's
// current parent (a status change, a reparent), which it locks in the same lock order. The parent
// can only be read before the lock, and a concurrent reparent of the issue, which holds the
// issue's lock, can change it in between, so the lock reads it again. A parent that moved releases
// every lock the attempt took (a savepoint, whose rollback gives back the advisory locks taken
// under it) and the attempt starts over with the parent that stands, so no lock is ever taken out
// of order. A parent that moves at every attempt is 409 PARENT_CONTENDED, with nothing applied.
//
// It does not use resolveThenLock, whose resolve half runs with nothing held and whose write half
// owns its own transaction: both halves here run inside the PATCH's transaction, after its
// advisory locks, so the locks they take commit with the PATCH's writes.
func lockPatchOwnersAndParent(ctx context.Context, tx pgx.Tx, key string, named ...string) error {
	rows := make([]string, 0, len(named)+1)
	for range parentLockAttempts {
		var parent *string
		if err := tx.QueryRow(ctx, `select parent_key from issues where key = $1`, key).Scan(&parent); err != nil {
			return err
		}
		rows = append(rows[:0], named...)
		if parent != nil {
			rows = append(rows, *parent)
		}
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		locked, err := lockIssueOwners(ctx, attempt, key, rows...)
		if err != nil {
			_ = attempt.Rollback(ctx)
			return err
		}
		if stringPointersEqual(parent, locked) {
			return attempt.Commit(ctx)
		}
		if err := attempt.Rollback(ctx); err != nil {
			return err
		}
	}
	return errorf(apicode.ParentContended,
		"%s's parent changed at each of %d attempts while this request waited to lock it, so nothing was applied: read the issue and retry", key, parentLockAttempts)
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
	if parentProject == "" || (caller != "" && !access.CredentialCovers(access.Credential{Listed: []string{caller}}, parentProject, parentPrivate)) {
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
	return openForeignChildrenError{issue: key, children: seenForeignChildren(children, caller)}
}

// seenForeignChildren is children without each child of a private project that caller, the one
// project the request's credential names, does not name (seenBy), as seenConflictIssues leaves
// such an issue out of a 409 PARENT_STATUS_CONFLICT. A caller whose credential names no project
// sees each child. The children are read already, so the write is refused whatever this leaves,
// and the list can be empty.
func seenForeignChildren(children []foreignChildOpen, caller string) []foreignChildOpen {
	if caller == "" {
		return children
	}
	return seenBy(caller, children, func(child foreignChildOpen) (string, bool) { return child.Project, child.private })
}

// waitPhase is one of the three phases of an issue in the dependency graph, in the order each
// waits on the one before: its start, its merge and its completion.
type waitPhase int

const (
	waitStart waitPhase = iota
	waitMerge
	waitDone
)

// waitNode is one phase of an issue in the dependency graph, whose edges run from a waiter to what
// it waits for. An issue's start waits for its parent's start and for each blocked_by target's
// completion. Its merge waits for its own start, for each merge_after target's merge and for each
// child's completion, which is the daemon's awaiting_children: a parent reaches its merge only
// once no child is open. Its completion waits for its merge. Splitting the three phases lets
// sibling dependencies and parent-child start order stand while still refusing a child that
// waits on its parent's completion or merges after an ancestor, a parent that waits on its
// descendant, and a merge order that a start prerequisite closes into a ring.
type waitNode struct {
	key   string
	phase waitPhase
}

// assertParentLeavesNoDependencyCycle checks a parent link already written in tx. The link adds
// two waits: the parent's merge waits on the child's completion, and the child's start waits on
// the parent's start.
func assertParentLeavesNoDependencyCycle(ctx context.Context, tx pgx.Tx, child, parent string) error {
	if err := assertNoWaitPath(ctx, tx, []waitNode{{key: child, phase: waitDone}}, waitNode{key: parent, phase: waitMerge}, parent); err != nil {
		return err
	}
	return assertNoWaitPath(ctx, tx, []waitNode{{key: parent, phase: waitStart}}, waitNode{key: child, phase: waitStart}, child)
}

// writeIssueLinks validates and replaces the issue's normalized target list of one kind, leaving
// the other kind's as it stands. A target may be an issue of another project: an issue that waits
// on work tracked elsewhere has to be able to record that wait, and the walk below is what refuses
// a ring, between projects as inside one.
//
// caller is the one project the request's credential names, empty for a credential that names
// none (callerProject). A credential that names one project links a target of every project
// that access.CredentialCovers covers. The one exception is a private project it does not name:
// such a target answers as a target that does not exist (linkTargetNotFound). writeIssueLinks
// asks about each target of another project here, under the locks, and this is the final check.
// lockIssueDependencyWrite asks the same before any lock is taken, and refuses in the same words.
func writeIssueLinks(ctx context.Context, tx pgx.Tx, kind issueLinkKind, issue, project, caller string, targets []string) error {
	return writeIssueLinksNaming(ctx, tx, kind, issue, issue, project, caller, targets)
}

// writeIssueLinksNaming is writeIssueLinks, whose refusals name the issue as name: its key, or
// newIssueName for the issue a create files, whose key a refused create never makes.
func writeIssueLinksNaming(ctx context.Context, tx pgx.Tx, kind issueLinkKind, issue, name, project, caller string, targets []string) error {
	if slices.Contains(targets, issue) {
		return errorf(kind.input, "%s cannot name itself in %s", name, kind.name)
	}
	for _, target := range targets {
		targetProject, targetPrivate, err := issueProject(ctx, tx, target)
		if err != nil {
			return err
		}
		if targetProject == "" {
			return linkTargetNotFound(kind, target)
		}
		if targetProject != project && caller != "" &&
			!access.CredentialCovers(access.Credential{Listed: []string{caller}}, targetProject, targetPrivate) {
			return linkTargetNotFound(kind, target)
		}
	}
	from := make([]waitNode, len(targets))
	for index, target := range targets {
		from[index] = waitNode{key: target, phase: kind.target}
	}
	if err := assertNoWaitPath(ctx, tx, from, waitNode{key: issue, phase: kind.waiter}, name); err != nil {
		return err
	}
	// A link the write keeps keeps its row, so its created_at stays the time it was first added: a
	// link's generation, which a removal and a later re-add renews (the merge window's attention
	// outbox keys a notice on it). Only the links the write drops are deleted, and only the ones it
	// adds are inserted.
	deleted, err := tx.Exec(ctx, `
		delete from issue_links where issue_key = $1 and kind = $2 and target_key <> all($3::text[])
	`, issue, kind.name, targets)
	if err != nil {
		return err
	}
	changed := deleted.RowsAffected()
	if len(targets) > 0 {
		inserted, err := tx.Exec(ctx, `
			insert into issue_links (issue_key, kind, target_key)
			select $1, $2, target_key from unnest($3::text[]) as target_key
			on conflict (issue_key, kind, target_key) do nothing
		`, issue, kind.name, targets)
		if err != nil {
			return err
		}
		changed += inserted.RowsAffected()
	}
	// A merge order the write changes wakes the merge window's evaluator at its commit, naming the
	// issue (mergewindow.MergeWindowChannel): the order is what the window holds the issue's pull
	// request for, so it is judged again at once.
	if kind.name == mergeAfterLink.name && changed > 0 {
		if _, err := tx.Exec(ctx, `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, issue); err != nil {
			return err
		}
	}
	return nil
}

// assertNoWaitPath refuses a wait whose head reaches its tail, stopping at parentDepthCap. The
// refusal names the goal's issue as name. The caller serializes link and parent changes, so
// traversal needs only plain reads. A phase reached also reaches every earlier phase of the same
// issue, which it waits on.
func assertNoWaitPath(ctx context.Context, tx pgx.Tx, from []waitNode, goal waitNode, name string) error {
	seen := map[waitNode]bool{}
	frontier := from
	for depth := 0; len(frontier) > 0; depth++ {
		if depth > parentDepthCap {
			return errorf(apicode.DependencyCycle, "the dependency graph is deeper than %d links", parentDepthCap)
		}
		var starts, merges []string
		for _, node := range frontier {
			for phase := node.phase; phase >= waitStart; phase-- {
				reached := waitNode{key: node.key, phase: phase}
				if reached == goal {
					return errorf(apicode.DependencyCycle, "%s would wait on itself through blocked_by, merge_after and parent links", name)
				}
				if seen[reached] {
					continue
				}
				seen[reached] = true
				switch phase {
				case waitStart:
					starts = append(starts, reached.key)
				case waitMerge:
					merges = append(merges, reached.key)
				}
			}
		}
		// Each arm is one edge of waitNode's graph, answering the phase it waits for: a start
		// waits on its parent's start and on each blocked_by target's phase (blockedByLink), and a
		// merge on each merge_after target's phase (mergeAfterLink) and on each child's completion.
		rows, err := tx.Query(ctx, `
			select parent_key, $3::int from issues where key = any($1) and parent_key is not null
			union
			select target_key, $5::int from issue_links where issue_key = any($1) and kind = $4
			union
			select target_key, $7::int from issue_links where issue_key = any($2) and kind = $6
			union
			select key, $8::int from issues where parent_key = any($2)
		`, starts, merges, int(waitStart), blockedByLink.name, int(blockedByLink.target),
			mergeAfterLink.name, int(mergeAfterLink.target), int(waitDone))
		if err != nil {
			return err
		}
		frontier, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (waitNode, error) {
			var node waitNode
			var phase int
			err := row.Scan(&node.key, &phase)
			node.phase = waitPhase(phase)
			return node, err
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
