package record

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func OwningArchitect(project string, tree map[string]Issue, issue Issue, fromParent bool, runs func(claim.Token) bool) (claim.Token, error) {
	return claim.NewToken(project, OwningIssue(project, tree, issue, fromParent, runs), claim.RoleArchitect)
}

func OwningAncestorArchitect(project string, tree map[string]Issue, issue Issue, runs func(claim.Token) bool) (claim.Token, error) {
	key := owningIssue(project, tree, issue, true, "", runs)
	if key == "" {
		return "", nil
	}
	return claim.NewToken(project, key, claim.RoleArchitect)
}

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

func NoticeStartsAtParent(kind NoticeKind, role claim.Role) bool {
	aboutItsArchitect := role == claim.RoleArchitect &&
		(kind == "worker-died" || kind == "worker-stalled" || kind == ProviderErrorsNotice || kind == ClaimWriteRefusedNotice)
	return aboutItsArchitect || kind == "child-closed" || kind == "child-status"
}

// ArchitectLaunchesFailing is the failure detail of the notice the daemon queues each time an architect's
// failed launches reach a multiple of the limit. It marks the notice in a field every released daemon decodes.
const ArchitectLaunchesFailing = "the architect's launches keep failing"

// LaunchesFailing reports whether notice is that notice. A child's goes to its parent alone, and it is
// dropped once the child runs again, since only the failing launches needed the parent's action.
func LaunchesFailing(notice Notice) bool {
	return notice.Kind == "worker-died" && notice.Role == claim.RoleArchitect && notice.Failure != nil &&
		notice.Failure.Detail == ArchitectLaunchesFailing
}

// ArchitectDiesWithWork is the failure detail of the notice the daemon queues each time an architect's deaths with
// work outstanding, which a turn that ends sets back to none, reach a multiple of the launch failure limit.
const ArchitectDiesWithWork = "the architect keeps dying with work outstanding"

// DiesWithWork reports whether notice is that notice. A child's goes to its parent alone, and it is dropped
// once a turn of the child ends, since only the repeated deaths needed the parent's action.
func DiesWithWork(notice Notice) bool {
	return notice.Kind == "worker-died" && notice.Role == claim.RoleArchitect && notice.Failure != nil &&
		notice.Failure.Detail == ArchitectDiesWithWork
}

func OwningIssue(project string, tree map[string]Issue, issue Issue, fromParent bool, runs func(claim.Token) bool) string {
	return owningIssue(project, tree, issue, fromParent, issue.Tree, runs)
}

func owningIssue(project string, tree map[string]Issue, issue Issue, fromParent bool, fallback string, runs func(claim.Token) bool) string {
	if !claim.IsIssueKey(issue.Key) {
		return fallback
	}
	current := issue
	seen := map[string]bool{}
	if fromParent {
		if issue.Parent == nil || claim.IsTreeRoot(issue.Key, issue.Tree) {
			return fallback
		}
		parent, ok := tree[*issue.Parent]
		if !ok {
			return fallback
		}
		seen[issue.Key] = true
		current = parent
	}
	for {
		if claim.IsTreeRoot(current.Key, current.Tree) {
			if current.Key == issue.Tree {
				return current.Key
			}
			return fallback
		}
		token, err := claim.NewToken(project, current.Key, claim.RoleArchitect)
		if err != nil || runs(token) {
			return current.Key
		}
		seen[current.Key] = true
		if current.Parent == nil || seen[*current.Parent] {
			return fallback
		}
		parent, ok := tree[*current.Parent]
		if !ok {
			return fallback
		}
		current = parent
	}
}

func TreeByKey(members []Issue) map[string]Issue {
	tree := make(map[string]Issue, len(members))
	for _, member := range members {
		if claim.IsIssueKey(member.Key) {
			tree[member.Key] = member
		}
	}
	return tree
}

func ClaimEnded(state supervise.ClaimState) bool {
	return state == "" || supervise.IsGone(state)
}

func SessionEnded(state supervise.ClaimState, session string) bool {
	return supervise.RunsNothingState(state) && session != ""
}

func WalkHolds(holds bool, state supervise.ClaimState, session string, coming bool) bool {
	return holds && (!SessionEnded(state, session) || coming)
}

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

func ArchitectRuns(ctx context.Context, store Store, tx pgx.Tx, project string, tree map[string]Issue) (func(claim.Token) bool, error) {
	_, runs, err := heldArchitects(ctx, store, tx, project, tree)
	return runs, err
}

func heldArchitects(ctx context.Context, store Store, tx pgx.Tx, project string, tree map[string]Issue) (map[claim.Token]*RoleClaim, func(claim.Token) bool, error) {
	tokens := make([]claim.Token, 0, len(tree))
	for key := range tree {
		if token, err := claim.NewToken(project, key, claim.RoleArchitect); err == nil {
			tokens = append(tokens, token)
		}
	}
	held, err := store.RoleClaims(ctx, tx, tokens)
	if err != nil {
		return nil, nil, err
	}
	holds := func(token claim.Token) bool {
		c := held[token]
		return c != nil && supervise.HoldsRole(c.State)
	}
	coming, err := StartsComing(ctx, store, tx, project, tree, func(token claim.Token) bool {
		return holds(token) && SessionEnded(held[token].State, held[token].Session) && !held[token].ProjectReleased()
	})
	if err != nil {
		return nil, nil, err
	}
	return held, func(token claim.Token) bool {
		c := held[token]
		return c != nil && WalkHolds(holds(token), c.State, c.Session, coming[token] || c.ProjectReleased())
	}, nil
}

type OwnerWalk struct {
	project string
	tree    map[string]Issue
	held    map[claim.Token]*RoleClaim
	runs    func(claim.Token) bool
}

func ReadOwnerWalk(ctx context.Context, store Store, tx pgx.Tx, project, treeKey string) (OwnerWalk, error) {
	members, err := store.TreeIssues(ctx, tx, treeKey)
	if err != nil {
		return OwnerWalk{}, err
	}
	tree := TreeByKey(members)
	held, runs, err := heldArchitects(ctx, store, tx, project, tree)
	if err != nil {
		return OwnerWalk{}, err
	}
	return OwnerWalk{project: project, tree: tree, held: held, runs: runs}, nil
}

// PastStops is the walk that passes over an architect whose stop holds. Such an architect answers nobody, also while a
// start from before the stop is queued, which the stop refuses, and when it was stopped before it had a session.
func (w OwnerWalk) PastStops() OwnerWalk {
	runs := w.runs
	w.runs = func(token claim.Token) bool {
		c := w.held[token]
		return runs(token) && (c == nil || !c.StopHolds())
	}
	return w
}

func (w OwnerWalk) Owner(issue Issue, fromParent bool) string {
	return OwningIssue(w.project, w.tree, issue, fromParent, w.runs)
}

func (w OwnerWalk) Architect(issue Issue, fromParent bool) (claim.Token, error) {
	return OwningArchitect(w.project, w.tree, issue, fromParent, w.runs)
}

// AsksArchitectOf lists the issues whose workers ask the architect of issue while it runs: issue itself, and each issue
// beneath it with no running architect of its own or between the two.
func (w OwnerWalk) AsksArchitectOf(issue Issue) ([]string, error) {
	architect, err := claim.NewToken(w.project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return nil, fmt.Errorf("the issues that ask the architect of %s: %w", issue.Key, err)
	}
	runs := func(token claim.Token) bool { return token == architect || w.runs(token) }
	var issues []string
	for key, member := range w.tree {
		if OwningIssue(w.project, w.tree, member, false, runs) == issue.Key {
			issues = append(issues, key)
		}
	}
	slices.Sort(issues)
	return issues, nil
}
