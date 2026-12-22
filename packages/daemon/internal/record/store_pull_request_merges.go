package record

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// PullRequestMerge is an observed GitHub merge, not a pull request of the current run.
// ClearChangeGeneration can delete the live row without removing this edge.
type PullRequestMerge struct {
	Merge
	Issue, Branch       string
	MergedIntoIssueBase bool
}

// keepPullRequestMerge is the only writer of observed edges and actual takes. Both read the
// written row, so they use its owner and its recorded base classification, not the incoming copy.
func keepPullRequestMerge(ctx context.Context, tx pgx.Tx, issue, repo string, number int, takenIn *uint64) error {
	tag, err := tx.Exec(ctx, `insert into pull_request_merges as prior
		(repo, number, issue, branch, base, head_sha, merge_sha, merged_at, merged_into_issue_base, taken_in)
		select repo, number, issue, branch, base, head_sha, merge_sha, merged_at, merged_into_issue_base, $3
		from pull_requests where lower(repo) = lower($1) and number = $2 and state = 'merged' and issue = $4
		on conflict ((lower(repo)), number) do update set
			branch = coalesce(nullif(prior.branch, ''), excluded.branch),
			base = coalesce(nullif(prior.base, ''), excluded.base),
			head_sha = coalesce(nullif(prior.head_sha, ''), excluded.head_sha),
			merge_sha = coalesce(nullif(prior.merge_sha, ''), excluded.merge_sha),
			merged_at = coalesce(prior.merged_at, excluded.merged_at),
			merged_into_issue_base = case when prior.base = '' then excluded.merged_into_issue_base else prior.merged_into_issue_base end,
			taken_in = greatest(prior.taken_in, excluded.taken_in)
		where prior.issue = excluded.issue`, repo, number, takenIn, issue)
	if err != nil {
		return fmt.Errorf("keep the merge of %s#%d: %w", repo, number, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("keep the merge of %s#%d: no recorded merged pull request of %s", repo, number, issue)
	}
	return nil
}

func (s *Postgres) KeepOwnMerge(ctx context.Context, tx pgx.Tx, issue, repo string, number int, generation uint64) error {
	return keepPullRequestMerge(ctx, tx, issue, repo, number, &generation)
}

const pullRequestMergeColumns = `repo, number, issue, branch, base, head_sha, merge_sha, merged_at, merged_into_issue_base`

const pullRequestMergesFromSQL = `select ` + pullRequestMergeColumns + ` from pull_request_merges
	where lower(repo) = any($1) and branch = $2 order by merged_at desc nulls last, number, repo`

const stackedMergesIntoSQL = `select ` + pullRequestMergeColumns + ` from pull_request_merges
	where lower(repo) = any($1) and base = $2 and merged_into_issue_base order by merged_at desc nulls last, number, repo`

func scanPullRequestMerge(row pgx.Row, merge *PullRequestMerge) error {
	var at *time.Time
	if err := row.Scan(&merge.Repo, &merge.Number, &merge.Issue, &merge.Branch, &merge.Base, &merge.Head, &merge.SHA,
		&at, &merge.MergedIntoIssueBase); err != nil {
		return err
	}
	if at != nil {
		merge.MergedAt = at.UTC()
	}
	return nil
}

func (s *Postgres) LatestOwnMerge(ctx context.Context, tx pgx.Tx, issue string) (*PullRequestMerge, error) {
	var merge PullRequestMerge
	err := scanPullRequestMerge(tx.QueryRow(ctx, `select `+pullRequestMergeColumns+` from pull_request_merges
		where issue = $1 and taken_in is not null order by taken_in desc, merged_at desc nulls last, number desc, repo limit 1`, issue), &merge)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the most recent own merge of %s: %w", issue, err)
	}
	return &merge, nil
}

func (s *Postgres) PullRequestMergesFrom(ctx context.Context, tx pgx.Tx, repos []string, branch string) ([]PullRequestMerge, error) {
	return pullRequestMergesOn(ctx, tx, repos, branch, pullRequestMergesFromSQL)
}

func (s *Postgres) StackedMergesInto(ctx context.Context, tx pgx.Tx, repos []string, base string) ([]PullRequestMerge, error) {
	return pullRequestMergesOn(ctx, tx, repos, base, stackedMergesIntoSQL)
}

func pullRequestMergesOn(ctx context.Context, tx pgx.Tx, repos []string, branch, query string) ([]PullRequestMerge, error) {
	if len(repos) == 0 || branch == "" {
		return nil, nil
	}
	lower := make([]string, len(repos))
	for i, repo := range repos {
		lower[i] = strings.ToLower(repo)
	}
	rows, err := tx.Query(ctx, query, lower, branch)
	if err != nil {
		return nil, fmt.Errorf("read recorded merges on %s in %v: %w", branch, repos, err)
	}
	merges, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (merge PullRequestMerge, err error) {
		err = scanPullRequestMerge(row, &merge)
		return
	})
	if err != nil {
		return nil, fmt.Errorf("read recorded merges on %s in %v: %w", branch, repos, err)
	}
	return merges, nil
}
