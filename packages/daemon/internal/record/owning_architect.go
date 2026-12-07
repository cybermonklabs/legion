package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// OwningArchitect is the architect claim of the issue the owner walk from issue ends at
// (OwningIssue). It fails when that issue's key, or project, makes no claim token.
func OwningArchitect(project string, tree map[string]Issue, issue Issue, fromParent bool, runs func(claim.Token) bool) (claim.Token, error) {
	return claim.NewToken(project, OwningIssue(project, tree, issue, fromParent, runs), claim.RoleArchitect)
}

// OwnerClaim is the claim of the owner of task by rule, and the role that claim holds: the one
// answer to who owns a task, which each reader of the owner's claim reads through (RunOwnerClaim
// among them) and branches on the role it answers, never on the spelling of the token. run is the
// plan of issue's run at its generation, nil where the run has no plan rows, and task is the task of
// run the reader acts for, "" for a reader that acts for no one task.
//
// The owner of a task of the top level, of the run of an issue with no plan rows, which walks the
// default steps, and of "" is the architect of issue itself, whatever architect runs now, and its
// role is claim.RoleArchitect. The start record of the acceptance names it, and the notice
// owner-step reaches it and no architect above it (the daemon's noticeRecipient), so a child's
// acceptance waits for the child's own architect while that claim does not hold its role. An
// architect above keeps sign_off and request_backward_move on the issue in accepting.
//
// The owner of a part of task P is the sub-owner of P, the agent of its own that P's `owner` names
// (plan.SubOwnerAgent): its claim on issue, in issue's project, and its role is
// claim.RoleSubOwner. A part of a part is a part of the part it stands under (plan.Places), so its
// owner is that part's sub-owner. A task that run does not hold is an error naming it, and so is a
// project or key that spells no claim. A reader passes the error on, so the write or the read that
// asked fails rather than tell the architect what is the sub-owner's; the one that drops it is the
// workflow's AcceptanceOwners, which answers no owner, so the daemon arms no backstop and tells no
// one.
func OwnerClaim(issue Issue, run *StoredPlan, task string) (claim.Token, claim.Role, error) {
	var partOf string
	if run != nil && task != "" {
		held, ok := run.TaskOf(task)
		if !ok {
			return "", "", fmt.Errorf("the owner of task %s of %s at generation %d: the plan holds no such task", task, issue.Key, run.Version.Generation)
		}
		partOf = held.PartOf
	}
	project, err := claim.ProjectToken(issue.Project)
	if err == nil {
		var owner claim.Token
		var role claim.Role
		if owner, role, err = ownerOfTask(project, issue.Key, partOf); err == nil {
			return owner, role, nil
		}
	}
	if partOf != "" {
		return "", "", fmt.Errorf("the owner of the part %s of task %s of %s: %w", task, partOf, issue.Key, err)
	}
	return "", "", fmt.Errorf("the owner of %s: %w", issue.Key, err)
}

// ownerOfTask is the one statement of the owner of a task of issue, in project (a
// claim.ProjectToken), and the role its claim holds: the claim of the sub-owner of partOf, the task
// the task is a part of (plan.SubOwnerAgent), where partOf is not "", and the issue's own architect
// otherwise. OwnerClaim reads it over a stored plan's PartOf, and the step-worker rule over the
// PartOf a running step or a walk carries (StepWorkerOfRunning, PlaceClaim). A project or key that
// spells no claim is an error.
func ownerOfTask(project, issue, partOf string) (claim.Token, claim.Role, error) {
	if partOf != "" {
		owner, err := claim.AgentToken(project, issue, plan.SubOwnerAgent(partOf))
		if err != nil {
			return "", "", err
		}
		return owner, claim.RoleSubOwner, nil
	}
	owner, err := claim.NewToken(project, issue, claim.RoleArchitect)
	if err != nil {
		return "", "", err
	}
	return owner, claim.RoleArchitect, nil
}

// RunOwnerClaim is OwnerClaim of task, the task of issue's run its reader acts for, over the plan
// of issue at its generation, read in tx: the owner of a task for a reader that holds no plan of
// its own. For "", a reader that acts for no one task, it reads no plan. Where the role is
// claim.RoleSubOwner, the owner is the sub-owner of the part's task, whose claim the reader names.
// Otherwise it is issue's own architect by rule, and the reader takes the architect its own way:
// the daemon's launch addressing walks from issue (OwnerWalk.Architect), which reaches the
// architect above it while that claim does not hold its role (internal/daemon's
// workflowRuntime.owningClaim), and a writer of a notice names no claim (Notice.To), so the notice
// goes by the delivery-time owner walk (the workflow's noticeOwner). A task the plan does not hold
// is an error naming it, which the reader passes on.
func RunOwnerClaim(ctx context.Context, store Store, tx pgx.Tx, issue Issue, task string) (claim.Token, claim.Role, error) {
	var run *StoredPlan
	if task != "" {
		var err error
		if run, err = store.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
			return "", "", err
		}
	}
	return OwnerClaim(issue, run, task)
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
// change while the child's own architect still holds its role, before its suspension or close
// lands. On a root each walk ends at the root, as every walk from the root does.
func NoticeStartsAtParent(kind NoticeKind, role claim.Role) bool {
	aboutItsArchitect := role == claim.RoleArchitect &&
		(kind == "worker-died" || kind == "worker-stalled" || kind == ProviderErrorsNotice || kind == ClaimWriteRefusedNotice)
	return aboutItsArchitect || kind == "child-closed" || kind == "child-status" || kind == PRMergedIntoBaseNotice
}

// OwningIssue is the key of the issue whose architect owns issue: the nearest issue at or above
// it, through its parents, whose architect claim holds its role (runs), else the tree root
// (issue.Tree), whose architect is the tree's own claim. The daemon starts a child's architect
// with the child's first phase, and starts a failed one again at the child's next phase start.
// While a child's architect does not hold its role, which supervise.HoldsRole decides (and the
// daemon's holdsRole over the machine's live view), the child's notices go on up to the architect
// above it.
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
// at its child's next phase start (workflow's reviveArchitect); a notice for an ended claim, an
// architect's or a task's sub-owner's, waits while a start that brings it work is queued
// (internal/daemon's ownerComing). A suspended claim has not ended: a resume starts its agent
// again — the operator's resume or deliver whoever suspended it (`legion claims resume`), and the
// controller's any suspension but the operator's (supervise.Claim.HeldAgainst) — and so does the
// workflow's next start of its role for a claim the workflow suspended, which for a child's own
// architect is the child's next first phase start (workflow's StartFirstPhase), or, after its
// tree's linger, the re-admission's start of a child past admitted (admit's startMidPhaseMembers).
func ClaimEnded(state supervise.ClaimState) bool {
	return state == "" || supervise.FailedOrRetired(state)
}

// ArchitectRuns is the owner walk's runs for a reader in a transaction (ReadOwnerWalk): it reads
// in tx the architect claims of tree's issues in one statement (Store.RoleClaims), and answers
// whether a token's claim holds its role as the store records it (supervise.HoldsRole, the whole
// rule for such a reader). A token the store holds no claim for holds no role, and neither does
// one of an issue outside tree, which the read did not cover. project is the claim project token
// (claim.ProjectToken); an issue whose key makes no claim token has no claim, so it is left out of
// the read. The daemon's outbox reads the same rule over the machine's live view and also passes
// over a claim whose process a decision in flight is stopping (the daemon's holdsRole), which no
// record shows.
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
	return func(token claim.Token) bool {
		c := held[token]
		return c != nil && supervise.HoldsRole(c.State, c.SuspendedBy)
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
