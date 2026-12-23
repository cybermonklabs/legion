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
	return aboutItsArchitect || kind == "child-closed" || kind == "child-status" || kind == PRMergedIntoBaseNotice
}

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
	return architectRuns(ctx, store, tx, project, tree, false)
}

func architectRuns(ctx context.Context, store Store, tx pgx.Tx, project string, tree map[string]Issue, lock bool) (func(claim.Token) bool, error) {
	tokens := make([]claim.Token, 0, len(tree))
	for key := range tree {
		if token, err := claim.NewToken(project, key, claim.RoleArchitect); err == nil {
			tokens = append(tokens, token)
		}
	}
	if lock {
		names := make([]string, len(tokens))
		for i, token := range tokens {
			names[i] = string(token)
		}
		if _, err := tx.Exec(ctx, `select token from claims where token = any($1::text[]) order by token for share`, names); err != nil {
			return nil, fmt.Errorf("lock the tree's architect claims: %w", err)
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
	return readOwnerWalk(ctx, store, tx, project, treeKey, false)
}

func readOwnerWalk(ctx context.Context, store Store, tx pgx.Tx, project, treeKey string, lock bool) (OwnerWalk, error) {
	members, err := store.TreeIssues(ctx, tx, treeKey)
	if err != nil {
		return OwnerWalk{}, err
	}
	tree := TreeByKey(members)
	runs, err := architectRuns(ctx, store, tx, project, tree, lock)
	if err != nil {
		return OwnerWalk{}, err
	}
	return OwnerWalk{project: project, tree: tree, runs: runs}, nil
}

func IssueArchitect(ctx context.Context, records Store, tx pgx.Tx, project, issue string) (recorded bool, owner claim.Token, err error) {
	return issueArchitect(ctx, records, tx, project, issue, false)
}

func issueArchitect(ctx context.Context, records Store, tx pgx.Tx, project, issue string, lock bool) (bool, claim.Token, error) {
	read, err := records.Issue(ctx, tx, issue)
	if err != nil || read == nil {
		return false, "", err
	}
	walk, err := readOwnerWalk(ctx, records, tx, project, read.Tree, lock)
	if err != nil {
		return true, "", err
	}
	owner, err := walk.Architect(*read, false)
	return true, owner, err
}

type ArchitectActRefused struct {
	Recorded bool
	Owner    claim.Token
	Cause    error
}

func (e *ArchitectActRefused) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("read the architect that owns the issue: %v", e.Cause)
	}
	if !e.Recorded {
		return "the issue has no record"
	}
	return fmt.Sprintf("the issue is owned by %s", e.Owner)
}

func (e *ArchitectActRefused) Unwrap() error { return e.Cause }

func RequireOwningArchitect(ctx context.Context, records Store, tx pgx.Tx, project, issue string, architect claim.Token) error {
	recorded, owner, err := issueArchitect(ctx, records, tx, project, issue, true)
	if err != nil || !recorded || owner != architect {
		return &ArchitectActRefused{Recorded: recorded, Owner: owner, Cause: err}
	}
	return nil
}

func (w OwnerWalk) Owner(issue Issue, fromParent bool) string {
	return OwningIssue(w.project, w.tree, issue, fromParent, w.runs)
}

func (w OwnerWalk) Architect(issue Issue, fromParent bool) (claim.Token, error) {
	return OwningArchitect(w.project, w.tree, issue, fromParent, w.runs)
}
