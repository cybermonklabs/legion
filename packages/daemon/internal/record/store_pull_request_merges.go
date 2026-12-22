package record

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// PullRequestMerge is an observed GitHub merge, not a pull request of the current run.
// ClearChangeGeneration can delete the live row without removing this edge.
type PullRequestMerge struct {
	Merge
	Issue, Branch       string
	MergedIntoIssueBase bool
}

// PullRequest returns the archived merge in the form the stacked-merge path reads.
func (m PullRequestMerge) PullRequest() PullRequest {
	pr := WaitMerge(m.Merge).PullRequest()
	pr.Issue, pr.Branch, pr.MergedIntoIssueBase = m.Issue, m.Branch, m.MergedIntoIssueBase
	return pr
}

// keepPullRequestMerge reads the written row, so the archive uses its effective owner, not the
// caller's copy. The generation is set only when the issue takes this merge.
func keepPullRequestMerge(ctx context.Context, tx pgx.Tx, issue, repo string, number int, takenIn *uint64) error {
	count, err := writePullRequestMerges(ctx, tx, `with incoming as (
		select `+pullRequestMergeColumns+`, $3::bigint as taken_in from pull_requests
		where lower(repo) = lower($1) and number = $2 and state = 'merged' and issue = $4
	)`, repo, number, takenIn, issue)
	if err != nil {
		return fmt.Errorf("keep the merge of %s#%d: %w", repo, number, err)
	}
	if count != 1 {
		return fmt.Errorf("keep the merge of %s#%d: no recorded merged pull request of %s", repo, number, issue)
	}
	return nil
}

// rekeyPullRequestMerges moves observations onto a repository's new name. The bulk rename names
// an issue, and a move of one live pull request names a number regardless of who took the merge.
// A take keeps its owner. An observation alone follows the live or destination owner.
func rekeyPullRequestMerges(ctx context.Context, tx pgx.Tx, issue, from, to string, number int) (int, error) {
	if strings.EqualFold(from, to) {
		return 0, nil
	}
	return writePullRequestMerges(ctx, tx, `with moved as (
		delete from pull_request_merges where lower(repo) = lower($2)
			and ($1 = '' or issue = $1) and ($4 = 0 or number = $4)
		returning `+pullRequestMergeColumns+`, taken_in
	), incoming as (
		select $3::text as repo, moved.number,
			case when moved.taken_in is not null then moved.issue else coalesce(live.issue, dest.issue, moved.issue) end as issue,
			moved.branch, moved.base, moved.head_sha, moved.merge_sha, moved.merged_at, moved.merged_into_issue_base, moved.taken_in
		from moved
		left join pull_requests live on lower(live.repo) = lower($3) and live.number = moved.number
		left join pull_request_merges dest on lower(dest.repo) = lower($3) and dest.number = moved.number
	)`, issue, from, to, number)
}

// writePullRequestMerges is the common writer for observations, takes and repository rekeys.
// The observed fields describe the GitHub merge. A take belongs to the issue that took it, so
// another issue observing the same merge must not take or erase that generation.
// The source SQL must define incoming with pullRequestMergeColumns and taken_in.
// WHERE true separates SELECT's FROM clause from ON CONFLICT in PostgreSQL's parser.
func writePullRequestMerges(ctx context.Context, tx pgx.Tx, source string, args ...any) (int, error) {
	rows, err := tx.Query(ctx, source+`, written as (
		insert into pull_request_merges as prior (`+pullRequestMergeColumns+`, taken_in)
		select `+pullRequestMergeColumns+`, taken_in from incoming where true
		on conflict ((lower(repo)), number) do update set
			repo = excluded.repo,
			issue = case when prior.taken_in is not null then prior.issue else excluded.issue end,
			branch = coalesce(nullif(prior.branch, ''), excluded.branch),
			base = coalesce(nullif(prior.base, ''), excluded.base),
			head_sha = coalesce(nullif(prior.head_sha, ''), excluded.head_sha),
			merge_sha = coalesce(nullif(prior.merge_sha, ''), excluded.merge_sha),
			merged_at = coalesce(prior.merged_at, excluded.merged_at),
			merged_into_issue_base = case when prior.base = '' then excluded.merged_into_issue_base else prior.merged_into_issue_base end,
			taken_in = case
				when prior.issue = excluded.issue then greatest(prior.taken_in, excluded.taken_in)
				else coalesce(prior.taken_in, excluded.taken_in) end
		returning repo, number
	)
	select w.repo, w.number, prior.issue, i.issue
	from written w join incoming i on lower(i.repo) = lower(w.repo) and i.number = w.number
	left join pull_request_merges prior on lower(prior.repo) = lower(w.repo) and prior.number = w.number
		and prior.issue <> i.issue and prior.taken_in is not null and i.taken_in is not null`, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var repo, issue string
		var number int
		var other *string
		if err := rows.Scan(&repo, &number, &other, &issue); err != nil {
			return 0, err
		}
		if other != nil {
			pg.OnCommit(ctx, func() {
				slog.WarnContext(ctx, "record: two issues took the same pull request merge; the existing take stays",
					"repo", repo, "number", number, "keptIssue", *other, "otherIssue", issue)
			})
		}
		count++
	}
	return count, rows.Err()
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
