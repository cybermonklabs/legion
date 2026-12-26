package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	return state == "" || supervise.FailedOrRetired(state)
}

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

type OwnerWalk struct {
	project string
	tree    map[string]Issue
	runs    func(claim.Token) bool
}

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

func (w OwnerWalk) Owner(issue Issue, fromParent bool) string {
	return OwningIssue(w.project, w.tree, issue, fromParent, w.runs)
}

func (w OwnerWalk) Architect(issue Issue, fromParent bool) (claim.Token, error) {
	return OwningArchitect(w.project, w.tree, issue, fromParent, w.runs)
}
