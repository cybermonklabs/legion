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

// OwnerClaim names the issue's own architect. Acceptance uses ReadOwnerClaim instead while a
// takeover is still moving the workers' environment; the retro's handoff reads the grant's issue.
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
// change while the child's own architect still holds its role, before its suspension or close
// lands. On a root each walk ends at the root, as every walk from the root does.
func NoticeStartsAtParent(kind NoticeKind, role claim.Role) bool {
	aboutItsArchitect := role == claim.RoleArchitect &&
		(kind == "worker-died" || kind == "worker-stalled" || kind == ProviderErrorsNotice || kind == ClaimWriteRefusedNotice)
	return aboutItsArchitect || kind == "child-closed" || kind == "child-status" || kind == PRMergedIntoBaseNotice
}

// OwningIssue returns the nearest eligible issue at or above issue whose architect claim
// holds its role. This lets an architect receive a child's notices while the child's architect
// waits for its first start or for the next phase to restart it. fromParent starts at the parent
// so a notice about an architect reaches the architect above it (NoticeStartsAtParent).
//
// A Dispatch reparent alone does not move a running issue's environment. The walk may cross
// a taken-over parent in another environment, but that parent's architect is not eligible.
// A missing parent, a parent managed by another tree, or a cycle ends the walk at the
// managing root. An issue key that TreeByKey excludes also sends the walk to that fallback.
// If the walk reaches an otherwise eligible issue but cannot form its claim token, it stops
// there so OwningArchitect returns the token error instead of silently routing elsewhere.
//
// An outbox caller supplies its live view of claims to account for stops in flight that the
// stored claims cannot show. If the root no longer manages its own issue, there is no root
// architect to fall back to, and OwningIssue returns "".
func OwningIssue(project string, tree map[string]Issue, issue Issue, fromParent bool, runs func(claim.Token) bool) string {
	root := issue.ManagingTree()
	var owner string
	if claim.IsIssueKey(issue.Key) {
		holdsRole := func(candidate Issue) bool {
			if !isManagingArchitect(candidate, root) || candidate.Key == root {
				return false
			}
			token, err := claim.NewToken(project, candidate.Key, claim.RoleArchitect)
			if err != nil || runs(token) {
				owner = candidate.Key
				return true
			}
			return false
		}
		if (!fromParent && holdsRole(issue)) || walkManagingParents(tree, issue, root, holdsRole) {
			return owner
		}
	}
	if member, ok := tree[root]; !ok || isManagingArchitect(member, root) {
		return root
	}
	return ""
}

func walkManagingParents(tree map[string]Issue, issue Issue, root string, visit func(Issue) bool) bool {
	seen := map[string]bool{issue.Key: true}
	for issue.Parent != nil && issue.Key != root && !seen[*issue.Parent] {
		parent, ok := tree[*issue.Parent]
		if !ok || parent.ManagingTree() != root {
			return false
		}
		if visit(parent) {
			return true
		}
		seen[parent.Key] = true
		issue = parent
	}
	return false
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
// the re-admission's start of a child past admitted (admit's startMidPhaseMembers).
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

// OwnerWalk lets a caller reuse one managing tree's records for several issues.
type OwnerWalk struct {
	project string
	tree    map[string]Issue
	runs    func(claim.Token) bool
}

// ReadOwnerWalk uses the managing tree rather than the workers' tree so a running worker
// can keep its environment after its owner has changed.
// It reads managing-tree members (Store.ReadManagement) and their stored architect claims
// (ArchitectRuns) once in tx, then reuses those reads for each issue the caller asks about.
// project is the claim project token (claim.ProjectToken).
func ReadOwnerWalk(ctx context.Context, store Store, tx pgx.Tx, project string, issue Issue) (OwnerWalk, error) {
	return ReadOwnerWalkOfTree(ctx, store, tx, project, issue.ManagingTree())
}

func ReadOwnerWalkOfTree(ctx context.Context, store Store, tx pgx.Tx, project, root string) (OwnerWalk, error) {
	return readOwnerWalkOfTree(ctx, store, tx, project, root, nil)
}

func readOwnerWalkOfTree(ctx context.Context, store Store, tx pgx.Tx, project, root string, runs func(claim.Token) bool) (OwnerWalk, error) {
	members, err := store.ReadManagement(ctx, tx, root)
	if err != nil {
		return OwnerWalk{}, err
	}
	tree := TreeByKey(members)
	if runs == nil {
		runs, err = ArchitectRuns(ctx, store, tx, project, tree)
		if err != nil {
			return OwnerWalk{}, err
		}
	}
	return OwnerWalk{project: project, tree: tree, runs: runs}, nil
}

// Owner names the issue whose architect can receive work from this issue's owner walk.
func (w OwnerWalk) Owner(issue Issue, fromParent bool) string {
	return OwningIssue(w.project, w.tree, issue, fromParent, w.runs)
}

// Architect names the claim rather than its issue so callers can act on the selected role.
func (w OwnerWalk) Architect(issue Issue, fromParent bool) (claim.Token, error) {
	return OwningArchitect(w.project, w.tree, issue, fromParent, w.runs)
}

func OwnerStepArchitect(project string, tree map[string]Issue, issue Issue, runs func(claim.Token) bool) (claim.Token, error) {
	if issue.ManagingTree() != issue.Tree {
		return OwningArchitect(project, tree, issue, true, runs)
	}
	return claim.NewToken(project, issue.Key, claim.RoleArchitect)
}

func (w OwnerWalk) StepOwner(issue Issue) (claim.Token, error) {
	return OwnerStepArchitect(w.project, w.tree, issue, w.runs)
}

func ReadOwnerClaim(ctx context.Context, store Store, tx pgx.Tx, issue Issue) (claim.Token, error) {
	own, err := OwnerClaim(issue)
	if err != nil {
		return "", err
	}
	if issue.ManagingTree() == issue.Tree {
		return own, nil
	}
	project, _ := own.Project()
	walk, err := ReadOwnerWalk(ctx, store, tx, project, issue)
	if err != nil {
		return "", err
	}
	return walk.StepOwner(issue)
}

func isManagingArchitect(issue Issue, tree string) bool {
	return issue.Tree == tree && issue.ManagingTree() == tree
}
