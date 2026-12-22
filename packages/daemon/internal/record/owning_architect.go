package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// OwningArchitect is the architect claim of the issue the owner walk from issue ends at
// (OwningIssue). It fails when that issue's key, or project, makes no claim token.
func OwningArchitect(project string, tree map[string]Issue, issue Issue, fromParent bool, runs func(claim.Token) bool) (claim.Token, error) {
	return claim.NewToken(project, OwningIssue(project, tree, issue, fromParent, runs), claim.RoleArchitect)
}

// OwnerClaim is the claim of the owner of issue's acceptance by rule: the architect of issue
// itself, whatever architect runs now. The start record of the acceptance names it, and the
// notice owner-step reaches it and no architect above it (the daemon's noticeArchitect), so a
// child's acceptance waits for the child's own architect while that claim does not hold its role.
// An architect above keeps sign_off and request_backward_move on the issue in accepting.
func OwnerClaim(issue Issue) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", fmt.Errorf("the owner of %s: %w", issue.Key, err)
	}
	token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return "", fmt.Errorf("the owner of %s: %w", issue.Key, err)
	}
	return token, nil
}

// NoticeStartsAtParent is whether the owner walk for a notice of kind, about role's claim, starts
// at its issue's parent (OwningIssue's fromParent) rather than at the issue itself.
// A child's close or status change is for the architect above it to act on: that architect
// decides what the rest of the tree does. A pr-merged-into-base also starts at the parent,
// because this merge does not close the issue and the architect above the child can end it.
// A worker-died, a worker-stalled, a provider-errors or a
// claim-write-refused about an issue's own architect (role is claim.RoleArchitect): the notice is
// about that architect, so the architect above it must hear it, and the tree root's own
// architect, which has none above it, hears its own worker-died and worker-stalled (the walk from
// the root ends at the root, OwningIssue); the daemon writes no architect row for the root
// architect's own provider-errors (daemon's providerErrorRunReached), since that wake would reach
// the session the provider keeps refusing, nor for its own claim-write-refused (workflow's
// claimWriteRefused), since that notice would reach the claim it is about, and the controller's
// copy reaches the role that files the defect.
//
// Any of these notices on a child with no parent goes to the tree root, never to the child's own
// architect: a failed claim is passed over by the walk anyway, but a stalled one still holds its
// role and would be told of its own stall, and the outbox can publish a child's close or status
// change while the child's own architect still holds its role, before the end of its session or
// its close lands. On a root each walk ends at the root, as every walk from the root does.
func NoticeStartsAtParent(kind NoticeKind, role claim.Role) bool {
	aboutItsArchitect := role == claim.RoleArchitect &&
		(kind == "worker-died" || kind == "worker-stalled" || kind == ProviderErrorsNotice || kind == ClaimWriteRefusedNotice)
	return aboutItsArchitect || kind == "child-closed" || kind == "child-status" || kind == PRMergedIntoBaseNotice
}

// OwningIssue is the key of the issue whose architect owns issue: the nearest issue at or above
// it, through its parents, whose architect claim holds its role (runs), else the tree root
// (issue.Tree), whose architect is the tree's own claim. The daemon starts a child's architect
// with the child's first phase, and starts a failed one again at the child's next phase start.
// While a child's architect does not hold its role for the walk (WalkHolds: it failed, or its
// session ended while no start that brings it work is queued), the child's notices go on up to the
// architect above it. A reader in a transaction weighs the claims the store records
// (ArchitectRuns); the daemon's outbox weighs its machines' live view by the same rule, which also
// passes over a claim a decision in flight is stopping.
// An issue whose key makes no claim token has no architect and owns nothing (TreeByKey), so a walk
// that starts at one ends at the tree root.
//
// fromParent starts the walk at the issue's parent instead, for a notice the architect above the
// issue must hear (NoticeStartsAtParent). Such a walk ends at the issue itself only when the issue
// is the tree root: one from an issue with no parent ends at the tree root, and so does one whose
// record's parents loop back to the issue.
//
// The walk stays inside the issue's tree: admission records a Dispatch re-parent as it comes and
// leaves the issue's tree as it was (admit's recordObservation), except a root that never ran,
// which joins its parent's live tree (workflow/adopt.go), so a parent that is not an issue of
// tree — not recorded, or recorded in another tree — ends the walk at the tree root.
//
// project is the claim project token (claim.ProjectToken), and tree is the tree's issues by key
// (TreeByKey). runs is the reader's own view of whether an architect's claim holds its role: the
// daemon's outbox reads the machine's live view, which also knows a stop in flight, and a reader
// in a transaction reads the claims the store records (ReadOwnerWalk). An issue the walk asks
// runs about ends the walk there when project makes no claim project token, since it has no claim
// to ask about; OwningArchitect then fails on it.
func OwningIssue(project string, tree map[string]Issue, issue Issue, fromParent bool, runs func(claim.Token) bool) string {
	if !claim.IsIssueKey(issue.Key) {
		return issue.Tree
	}
	current := issue
	seen := map[string]bool{}
	if fromParent {
		if issue.Parent == nil || claim.IsTreeRoot(issue.Key, issue.Tree) {
			return issue.Tree
		}
		parent, ok := tree[*issue.Parent]
		if !ok {
			return issue.Tree
		}
		seen[issue.Key] = true
		current = parent
	}
	for {
		if claim.IsTreeRoot(current.Key, current.Tree) {
			return issue.Tree
		}
		token, err := claim.NewToken(project, current.Key, claim.RoleArchitect)
		if err != nil || runs(token) {
			return current.Key
		}
		seen[current.Key] = true
		if current.Parent == nil || seen[*current.Parent] {
			return issue.Tree
		}
		parent, ok := tree[*current.Parent]
		if !ok {
			return issue.Tree
		}
		current = parent
	}
}

// TreeByKey is the tree the owner walk reads (OwningIssue, ArchitectRuns): members, the issues of
// one tree, by key, but for an issue whose key makes no claim token. Such an issue has no
// architect and owns nothing, so a walk that starts at it or meets it ends at the tree root.
func TreeByKey(members []Issue) map[string]Issue {
	tree := make(map[string]Issue, len(members))
	for _, member := range members {
		if claim.IsIssueKey(member.Key) {
			tree[member.Key] = member
		}
	}
	return tree
}

// ClaimEnded is whether a claim in state will not hold its role again: the daemon does not
// supervise it (""), or it failed. A child's own architect that failed does start again,
// at its child's next phase start (workflow's reviveArchitect); a notice for an ended claim waits
// while a start that brings it work is queued (internal/daemon's architectComing). A queued claim
// has not ended: the workflow's next start of its role starts it again on its recorded session,
// which for a child's own architect is the child's next first phase start (workflow's
// StartFirstPhase), or, after its tree's linger, the re-admission's start of a child past admitted
// (admit's startMidPhaseMembers).
func ClaimEnded(state supervise.ClaimState) bool {
	return state == "" || state == supervise.StateFailed
}

// SessionEnded is whether a claim in state that records session has had its session ended: it runs
// nothing (supervise.RunsNothingState) and records a session. An end — the agent's own exit, a stop
// by the controller or a person, the daemon's end of the session — leaves the claim queued over the
// session it kept, while a claim that never launched records none.
func SessionEnded(state supervise.ClaimState, session string) bool {
	return supervise.RunsNothingState(state) && session != ""
}

// WalkHolds is the one rule for whether an architect's claim holds its role for the owner walk
// (OwningIssue), whoever reads it: holds, the reader's own reading of whether the claim holds its
// role (supervise.HoldsRole over the record, ArchitectRuns; the daemon's machine view, which also
// knows a stop in flight), unless its session has ended (SessionEnded) and no start that brings it
// work is coming (coming, StartsComing). Nothing starts such an architect before the next start of
// its role: a listener's wake starts only a tree root's architect, and neither the boot nor a
// project's resume starts one, but for the boot after a project release, which starts each claim
// the release stopped (RoleClaim.ProjectReleased), so a reader counts that start as coming. So
// whatever is addressed to any other such architect — a notice, a member's news, a worker's report
// or question, a CI result — would wait with no bound, or be lost with the session's topic: it goes
// on up to the architect above it, as it did when an end retired the claim. A root's architect
// stays the end of every walk of its tree, so a root's notices still wait for its next start.
func WalkHolds(holds bool, state supervise.ClaimState, session string, coming bool) bool {
	return holds && (!SessionEnded(state, session) || coming)
}

// StartsComing reads in tx, for each issue of tree, the issues of one tree by key, whose architect
// claim ended answers true for, whether a start that brings that architect work is queued
// (RoleRun.StartQueued), by the architect's token, in one read of their runs (Store.RoleRuns). A
// token it was not asked about is absent, which reads as no start coming. project is the tree's
// claim project token.
func StartsComing(ctx context.Context, store Store, tx pgx.Tx, project string, tree map[string]Issue,
	ended func(claim.Token) bool) (map[claim.Token]bool, error) {
	var keys []RoleRunKey
	for _, issue := range tree {
		token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
		if err != nil || !ended(token) {
			continue
		}
		keys = append(keys, RunKey(token, issue, claim.RoleArchitect))
	}
	if len(keys) == 0 {
		return nil, nil
	}
	runs, err := store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return nil, fmt.Errorf("read the queued starts of %d architects whose sessions ended: %w", len(keys), err)
	}
	coming := make(map[claim.Token]bool, len(keys))
	for _, key := range keys {
		coming[key.Token()] = runs[key.Token()].StartQueued()
	}
	return coming, nil
}

// ArchitectRuns is the owner walk's runs for a reader in a transaction (ReadOwnerWalk, and the
// news holders' default, NewsClaims): it reads in tx the architect claims of tree's issues in one
// statement (Store.RoleClaims), and the queued starts of those whose sessions ended in one more
// (StartsComing), and answers whether a token's claim holds its role for the walk as the store
// records it (WalkHolds over supervise.HoldsRole). A claim the project release stopped has the
// boot's start coming (RoleClaim.ProjectReleased), so its queued starts are not read. A token the
// store holds no claim for holds no role, and neither does one of an issue outside tree, which the
// read did not cover. project is the claim project token (claim.ProjectToken); an issue whose key
// makes no claim token has no claim, so it is left out of the read. The daemon's outbox weighs its
// machines' live view by the same rule (its ownerRuns and liveOwnerRuns), which also passes over a
// claim whose process a decision in flight is stopping, which no record shows.
func ArchitectRuns(ctx context.Context, store Store, tx pgx.Tx, project string, tree map[string]Issue) (func(claim.Token) bool, error) {
	tokens := make([]claim.Token, 0, len(tree))
	for key := range tree {
		if token, err := claim.NewToken(project, key, claim.RoleArchitect); err == nil {
			tokens = append(tokens, token)
		}
	}
	held, err := store.RoleClaims(ctx, tx, tokens)
	if err != nil {
		return nil, err
	}
	holds := func(token claim.Token) bool {
		c := held[token]
		return c != nil && supervise.HoldsRole(c.State)
	}
	coming, err := StartsComing(ctx, store, tx, project, tree, func(token claim.Token) bool {
		return holds(token) && SessionEnded(held[token].State, held[token].Session) && !held[token].ProjectReleased()
	})
	if err != nil {
		return nil, err
	}
	return func(token claim.Token) bool {
		c := held[token]
		return c != nil && WalkHolds(holds(token), c.State, c.Session, coming[token] || c.ProjectReleased())
	}, nil
}

// OwnerWalk is the owner walk over one tree as a transaction reads it (ReadOwnerWalk), for as
// many of the tree's issues as its reader asks about.
type OwnerWalk struct {
	project string
	tree    map[string]Issue
	runs    func(claim.Token) bool
}

// ReadOwnerWalk reads in tx, once, what the owner walk over treeKey's tree weighs: the tree's
// issues (Store.TreeIssues, as TreeByKey keeps them) and their architect claims as the store
// records them (ArchitectRuns). project is the claim project token (claim.ProjectToken).
func ReadOwnerWalk(ctx context.Context, store Store, tx pgx.Tx, project, treeKey string) (OwnerWalk, error) {
	members, err := store.TreeIssues(ctx, tx, treeKey)
	if err != nil {
		return OwnerWalk{}, err
	}
	tree := TreeByKey(members)
	runs, err := ArchitectRuns(ctx, store, tx, project, tree)
	if err != nil {
		return OwnerWalk{}, err
	}
	return OwnerWalk{project: project, tree: tree, runs: runs}, nil
}

// Owner is the key of the issue whose architect owns issue, an issue of the walk's tree
// (OwningIssue).
func (w OwnerWalk) Owner(issue Issue, fromParent bool) string {
	return OwningIssue(w.project, w.tree, issue, fromParent, w.runs)
}

// Architect is the architect claim that owns issue, an issue of the walk's tree (OwningArchitect).
func (w OwnerWalk) Architect(issue Issue, fromParent bool) (claim.Token, error) {
	return OwningArchitect(w.project, w.tree, issue, fromParent, w.runs)
}
