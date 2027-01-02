package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

const (
	overClaimShown = `(` + ofShownRoot + `
	or exists (` + operatorTreeOfClaim + `))`

	overClaimShownPerClaim = `(` + ofShownRoot + `
	or exists (` + operatorTreeOfClaim + ` offset 0))`

	ofShownRoot         = `exists (select 1 from issues i where i.key = c.issue and i.project = $2 and i.tree in (select key from roots))`
	operatorTreeOfClaim = `select 1 from tree_lifecycles l where l.project = $1 and l.tree = c.tree
		and l.authority = 'operator' and l.cleanup_confirmed_at is null`
)

// ShownIssue is an issue's claims split by whether the whole state shows them, each part in token order, and the trees that they name.
type ShownIssue struct {
	Claims []*supervise.Claim
	Hidden []*supervise.Claim
	Trees  []string
}

// EveryShownIssueTx reads each issue that a claim of the project names, as the whole state shows its claims at an instant.
func (s *Store) EveryShownIssueTx(ctx context.Context, tx pgx.Tx, project, dispatchProject string, at time.Time) (map[string]ShownIssue, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	claims, err := readClaims(ctx, tx, " where c.project = $1", project)
	if err != nil {
		return nil, err
	}
	return shownIssues(ctx, tx, project, dispatchProject, claims, at)
}

// ShownIssuesTx reads the issues that a claim of the project names, as the whole state shows their claims at an instant.
func (s *Store) ShownIssuesTx(ctx context.Context, tx pgx.Tx, project, dispatchProject string, issues []string, at time.Time) (map[string]ShownIssue, error) {
	claims, err := s.IssuesClaimsTx(ctx, tx, project, issues)
	if err != nil {
		return nil, err
	}
	return shownIssues(ctx, tx, project, dispatchProject, claims, at)
}

func shownIssues(ctx context.Context, tx pgx.Tx, project, dispatchProject string, claims []supervise.Claim, at time.Time) (map[string]ShownIssue, error) {
	type place struct{ issue, tree string }
	overShown := map[place]bool{}
	var issues, trees []string
	for i := range claims {
		of := place{claims[i].Issue, claims[i].Tree}
		if _, asked := overShown[of]; claims[i].Over && !asked {
			overShown[of] = false
			issues, trees = append(issues, of.issue), append(trees, of.tree)
		}
	}
	if len(issues) != 0 {
		if err := treelock.ProjectRead(ctx); err != nil {
			return nil, err
		}
		rows, err := tx.Query(ctx, `with roots as materialized (select distinct key from (`+storetext.ShownRoots+`) shown_roots)
			select c.issue, c.tree from unnest($4::text[], $5::text[]) as c(issue, tree) where `+overClaimShown,
			project, dispatchProject, at, issues, trees)
		if err != nil {
			return nil, fmt.Errorf("read which over claims of %s are shown: %w", project, err)
		}
		var of place
		if _, err := pgx.ForEachRow(rows, []any{&of.issue, &of.tree}, func() error {
			overShown[of] = true
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read which over claims of %s are shown: %w", project, err)
		}
	}
	shown := map[string]ShownIssue{}
	for i := range claims {
		c := &claims[i]
		issue := shown[c.Issue]
		if !slices.Contains(issue.Trees, c.Tree) {
			issue.Trees = append(issue.Trees, c.Tree)
		}
		if !c.Over || overShown[place{c.Issue, c.Tree}] {
			issue.Claims = append(issue.Claims, c)
		} else {
			issue.Hidden = append(issue.Hidden, c)
		}
		shown[c.Issue] = issue
	}
	byToken := func(a, b *supervise.Claim) int { return cmp.Compare(a.Token, b.Token) }
	for _, issue := range shown {
		slices.Sort(issue.Trees)
		slices.SortFunc(issue.Claims, byToken)
		slices.SortFunc(issue.Hidden, byToken)
	}
	return shown, nil
}
