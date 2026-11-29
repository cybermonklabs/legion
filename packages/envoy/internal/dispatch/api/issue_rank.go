package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/rank"
)

type rankInput struct {
	Before *string `json:"before"`
	After  *string `json:"after"`
}

func lockProjectRankAllocation(ctx context.Context, tx pgx.Tx, project string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, project); err != nil {
		return fmt.Errorf("lock project rank allocation: %w", err)
	}
	return nil
}

func (s *server) rankForInput(ctx context.Context, q queryer, project, issueKey string, input rankInput) (string, error) {
	var (
		previous string
		next     string
		err      error
	)
	if input.After != nil {
		previous, err = rankBoundary(ctx, q, project, issueKey, *input.After)
		if err != nil {
			return "", err
		}
	}
	if input.Before != nil {
		next, err = rankBoundary(ctx, q, project, issueKey, *input.Before)
		if err != nil {
			return "", err
		}
	}
	if previous != "" && next != "" && previous >= next {
		return "", errorf(http.StatusBadRequest, "RANK_INPUT", "rank neighbors are not ordered")
	}
	if previous != "" {
		next, err = nextProjectRank(ctx, q, project, issueKey, previous, next)
	} else if next != "" {
		previous, err = previousProjectRank(ctx, q, project, issueKey, next)
	} else {
		previous, err = lastProjectRank(ctx, q, project, issueKey)
	}
	if err != nil {
		return "", err
	}
	return rank.Between(previous, next), nil
}

func nextProjectRank(ctx context.Context, q queryer, project, issueKey, previous, next string) (string, error) {
	var rank string
	err := q.QueryRow(ctx, `
		select rank from issues
		where project_key = $1 and key != $2 and rank > $3 and ($4 = '' or rank < $4)
		order by rank
		limit 1
	`, project, issueKey, previous, next).Scan(&rank)
	if errors.Is(err, pgx.ErrNoRows) {
		return next, nil
	}
	return rank, err
}

func previousProjectRank(ctx context.Context, q queryer, project, issueKey, next string) (string, error) {
	var rank string
	err := q.QueryRow(ctx, `
		select rank from issues
		where project_key = $1 and key != $2 and rank < $3
		order by rank desc
		limit 1
	`, project, issueKey, next).Scan(&rank)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return rank, err
}

func lastProjectRank(ctx context.Context, q queryer, project, issueKey string) (string, error) {
	var rank string
	err := q.QueryRow(ctx, `
		select rank from issues
		where project_key = $1 and key != $2
		order by rank desc
		limit 1
	`, project, issueKey).Scan(&rank)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return rank, err
}

// newIssueRank is the rank a create gives its new issue in project: right after the lowest-ranked
// issue already under parent in project (anywhere in its subtree), or right below parent when
// none is, and above the issue that followed, since the board order is the delivery order and a
// child's work goes with its parent's, after the children made before it; or after the project's
// last issue when parent is empty. parent is an issue of project, and no write moves an issue to
// another project (project_scope.go). One statement reads both neighbours, because it runs in the
// create's xid window, whose statements TestXidWindowsUnderTheParentStatusRule counts; its walk
// takes `union`, so a parent chain that loops still ends. The create holds the project's rank
// allocation lock, which every rank write of the project takes, so neither neighbour moves before
// it commits.
func newIssueRank(ctx context.Context, q queryer, project, parent string) (string, error) {
	if parent == "" {
		last, err := lastProjectRank(ctx, q, project, "")
		if err != nil {
			return "", err
		}
		return rank.Between(last, ""), nil
	}
	var after, next string
	if err := q.QueryRow(ctx, `
		with recursive under (key) as (
			select key from issues where parent_key = $1
			union
			select i.key from issues i join under u on i.parent_key = u.key
		), anchor (rank) as (
			select coalesce((
				select i.rank from issues i join under u on u.key = i.key
				where i.project_key = $2
				order by i.rank desc
				limit 1
			), p.rank)
			from issues p
			where p.key = $1 and p.project_key = $2
		)
		select a.rank, coalesce((
			select n.rank from issues n
			where n.project_key = $2 and n.rank > a.rank
			order by n.rank
			limit 1
		), '')
		from anchor a
	`, parent, project).Scan(&after, &next); err != nil {
		return "", fmt.Errorf("read the rank under parent %s and of the issue after it: %w", parent, err)
	}
	return rank.Between(after, next), nil
}

// rankBoundary reads a rank neighbour the PATCH already locked under this same trimmed key
// (lockPatchOwners), so it takes no lock of its own.
func rankBoundary(ctx context.Context, q queryer, project, issueKey, key string) (string, error) {
	if key == "" || key == issueKey {
		return "", errorf(http.StatusBadRequest, "RANK_INPUT", "rank neighbor must name another issue")
	}
	var (
		neighborProject string
		neighborRank    string
	)
	if err := q.QueryRow(ctx, `select project_key, rank from issues where key = $1`, key).Scan(&neighborProject, &neighborRank); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", errorf(http.StatusBadRequest, "RANK_INPUT", "rank neighbor does not exist")
		}
		return "", err
	}
	if neighborProject != project {
		return "", errorf(http.StatusBadRequest, "RANK_INPUT", "rank neighbor must be in the same project")
	}
	return neighborRank, nil
}
