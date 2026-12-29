package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ShownIssueClaimsTx reads one issue's whole-state claim visibility and all of its claims' tree dependencies.
func (s *Store) ShownIssueClaimsTx(ctx context.Context, tx pgx.Tx, project, dispatchProject, issue string, now time.Time) ([]supervise.Claim, []string, error) {
	claims, err := s.IssueClaimsTx(ctx, tx, project, issue)
	if err != nil || len(claims) == 0 {
		return claims, nil, err
	}
	var allTrees, overTrees []string
	for _, c := range claims {
		if !slices.Contains(allTrees, c.Tree) {
			allTrees = append(allTrees, c.Tree)
		}
		if c.Over && !slices.Contains(overTrees, c.Tree) {
			overTrees = append(overTrees, c.Tree)
		}
	}
	if len(overTrees) != 0 {
		var shown bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from issues member where member.key = $4 and member.project = $2
			and member.tree in (`+storetext.ShownRoots+`))`, project, dispatchProject, now, issue).Scan(&shown); err != nil {
			return nil, nil, fmt.Errorf("read the visibility of %s's tree: %w", issue, err)
		}
		if !shown {
			rows, err := tx.Query(ctx, `select tree from tree_lifecycles where project = $1 and tree = any($2)
				and authority = 'operator' and cleanup_confirmed_at is null`, project, overTrees)
			if err != nil {
				return nil, nil, err
			}
			operator, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return nil, nil, err
			}
			claims = slices.DeleteFunc(claims, func(c supervise.Claim) bool { return c.Over && !slices.Contains(operator, c.Tree) })
		}
	}
	slices.SortFunc(claims, func(a, b supervise.Claim) int { return cmp.Compare(a.Token, b.Token) })
	return claims, allTrees, nil
}
