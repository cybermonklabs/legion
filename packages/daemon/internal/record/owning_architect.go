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

// NoticeArchitect is the architect claim notice, of issue in tree, goes to. A catch-up goes to the
// architect of its own issue and to no other: it states what that architect owns
// (workflow.QueueCatchUp, which queues it on that issue), so a child's catch-up that walked up to
// the architect above it while the child's own architect was stopped would be read there as that
// architect's own state. It waits for its architect, and finishes undelivered once that claim
// will not hold its role again or, for a child's catch-up, once the child is out of the workflow
// by its status or its phase (the daemon's deliverNotice, InWorkflow), since a park leaves that
// claim suspended rather than ended. A root's catch-up gets no such check: besides the endings
// every notice has, the daemon's catchUpSuperseded, stoppedWithTree and architectEnded end it. An
// owner-step goes to the owner of its issue's acceptance by rule (OwnerClaim), the issue's own
// architect, whether its claim runs or not, since the acceptance is that owner's and no architect
// above it is told it: it waits for that claim, as a catch-up does. Every other notice goes to the
// architect that owns its issue (OwningArchitect), by runs, from the issue's parent for a notice
// the architect above it must hear (NoticeStartsAtParent). The daemon's publish (deliverNotice),
// its fence (earlierNoticeFor) and a ready's release (releaseWaiting) all ask this, and so does the
// silence sweep's read of the work a child's own architect is owed (workflow's
// readChildArchitectDebt), so each finds a notice the same architect. project is the tree's claim
// project token.
func NoticeArchitect(project string, tree map[string]Issue, issue Issue, notice Notice, runs func(claim.Token) bool) (claim.Token, error) {
	if notice.CatchUp != nil || notice.Kind == OwnerStepNotice {
		return claim.NewToken(project, issue.Key, claim.RoleArchitect)
	}
	return OwningArchitect(project, tree, issue, NoticeStartsAtParent(notice.Kind, notice.Role), runs)
}

// OwnerClaim is the claim of the owner of issue's acceptance by rule: the architect of issue
// itself, whatever architect runs now. The start record of the acceptance names it, and the
// notice owner-step reaches it and no architect above it (NoticeArchitect), so a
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
// A worker-died, a worker-stalled, a provider-errors, a claim-write-refused or a
// child-architect-silent about an issue's own architect (role is claim.RoleArchitect): the notice is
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
// change while the child's own architect still holds its role, before its suspension or close
// lands. On a root each walk ends at the root, as every walk from the root does.
func NoticeStartsAtParent(kind NoticeKind, role claim.Role) bool {
	aboutItsArchitect := role == claim.RoleArchitect &&
		(kind == "worker-died" || kind == "worker-stalled" || kind == ProviderErrorsNotice ||
			kind == ClaimWriteRefusedNotice || kind == ChildArchitectSilentNotice)
	return aboutItsArchitect || kind == "child-closed" || kind == "child-status" || kind == PRMergedIntoBaseNotice
}

// OwningIssue is the key of the issue whose architect owns issue: the nearest issue at or above
// it, through its parents, whose architect claim holds its role (runs), else the tree root
// (issue.Tree), whose architect is the tree's own claim. The daemon starts a child's architect
// with the child's first phase, and starts a failed one again at the child's next phase start.
// While a child's architect does not hold its role, which supervise.HoldsRole decides (and the
// daemon's holdsRole over the machine's live view), the child's notices go on up to the architect
// above it, and so do they while a silence report stands on that architect's claim
// (supervise.SilenceReportStands, which the daemon's routesToArchitect reads for a notice alone).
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
// supervise it (""), or it failed or retired. A child's own architect that failed does start again,
// at its child's next phase start (workflow's reviveArchitect); a notice for an ended claim waits
// while a start that brings it work is queued (internal/daemon's architectComing). A suspended
// claim has not ended: a resume starts its agent again — the operator's resume or deliver whoever
// suspended it (`legion claims resume`), and the controller's any suspension but the operator's
// (supervise.Claim.HeldAgainst) — and so does the workflow's
// next start of its role for a claim the workflow suspended, which for a child's own architect is
// the child's next first phase start (workflow's StartFirstPhase), or, after its tree's linger,
// the re-admission's start of a child past admitted (admit's startMidPhaseMembers). A tree root's
// architect its own exit suspended is started again by the next notice, role message or task for it
// (the outbox's wakeForDelivery, the workflow's listenerWakeExited, the outbox's start).
func ClaimEnded(state supervise.ClaimState) bool {
	return state == "" || supervise.FailedOrRetired(state)
}

// ArchitectClaims is the architect claims of one tree's issues as the store records them, by
// token (ReadArchitectClaims). A token it holds no claim for has none in the store, or is of an
// issue outside the tree the read covered.
type ArchitectClaims map[claim.Token]*RoleClaim

// ReadArchitectClaims reads in tx, in one statement (Store.RoleClaims), the architect claim of
// each of tree's issues. project is the claim project token (claim.ProjectToken); an issue whose
// key makes no claim token has no claim, so it is left out of the read.
func ReadArchitectClaims(ctx context.Context, store Store, tx pgx.Tx, project string, tree map[string]Issue) (ArchitectClaims, error) {
	tokens := make([]claim.Token, 0, len(tree))
	for key := range tree {
		if token, err := claim.NewToken(project, key, claim.RoleArchitect); err == nil {
			tokens = append(tokens, token)
		}
	}
	return store.RoleClaims(ctx, tx, tokens)
}

// Runs is the owner walk's runs over a: whether token's claim holds its role as the store records
// it (supervise.HoldsRole, the whole rule for a reader in a transaction). A token a holds no claim
// for holds no role.
func (a ArchitectClaims) Runs(token claim.Token) bool {
	c := a[token]
	return c != nil && supervise.HoldsRole(c.State, c.SuspendedBy)
}

// ArchitectRuns is the owner walk's runs for a reader in a transaction (ReadOwnerWalk): it reads
// in tx the architect claims of tree's issues (ReadArchitectClaims), and answers whether a token's
// claim holds its role as the store records it (ArchitectClaims.Runs). A token the store holds no
// claim for holds no role, and neither does one of an issue outside tree, which the read did not
// cover. project is the claim project token (claim.ProjectToken). The daemon's outbox reads the
// same rule over the machine's live view and also passes over a claim whose process a decision in
// flight is stopping (the daemon's holdsRole), which no record shows, and, as it routes a notice,
// over a child architect a silence report stands on (the daemon's routesToArchitect), which this
// walk does not.
func ArchitectRuns(ctx context.Context, store Store, tx pgx.Tx, project string, tree map[string]Issue) (func(claim.Token) bool, error) {
	held, err := ReadArchitectClaims(ctx, store, tx, project, tree)
	if err != nil {
		return nil, err
	}
	return held.Runs, nil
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
