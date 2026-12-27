package record

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// DispatchPull is one pull request of an issue as Dispatch's workflow snapshot records it.
type DispatchPull struct {
	Repo      string
	Number    int
	Head      string
	Merge     string
	State     PullRequestState
	Base      string
	Protected bool
}

// PutDispatchPullRequests writes the pull requests Dispatch records for issue as Dispatch reads them
// now and returns the rows whose state, head, base, merge commit or protection changed. A row of
// another issue and a pull request with no head or an unknown state keep what they hold.
func PutDispatchPullRequests(ctx context.Context, tx pgx.Tx, issue string, pulls []DispatchPull, at time.Time) ([]PullRequest, error) {
	var changed []PullRequest
	for _, pull := range pulls {
		describe := fmt.Sprintf("write Dispatch's pull request %s#%d of %s", pull.Repo, pull.Number, issue)
		if pull.Repo == "" || pull.Number < 1 || strings.TrimSpace(pull.Head) == "" ||
			pull.State != PullRequestOpen && pull.State != PullRequestMerged && pull.State != PullRequestClosed {
			continue
		}
		var written string
		err := tx.QueryRow(ctx, `insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at, state, merge_sha,
			merged_at, dispatch_protected, failing, fix_attempts, blocked_attempts, check_runs, generation, snapshot, head_counted)
			values ($1, $2, $3, '', $4, $5, $6, $7, $8, case when $7::text = 'merged' then $6::timestamptz end, $9,
				'[]', 0, 0, '[]', 0, '', '')
			on conflict ((lower(repo)), number) do update set base = excluded.base, head_sha = excluded.head_sha,
				head_confirmed = pull_requests.head_confirmed and lower(pull_requests.head_sha) = lower(excluded.head_sha),
				head_updated_at = case when lower(pull_requests.head_sha) = lower(excluded.head_sha)
					then pull_requests.head_updated_at else excluded.head_updated_at end,
				state = excluded.state, merge_sha = excluded.merge_sha,
				merged_at = case when excluded.state = 'merged' then coalesce(pull_requests.merged_at, excluded.merged_at) end,
				dispatch_protected = excluded.dispatch_protected
			where pull_requests.issue = excluded.issue
				and (pull_requests.base, lower(pull_requests.head_sha), pull_requests.state, pull_requests.merge_sha, pull_requests.dispatch_protected)
					is distinct from (excluded.base, lower(excluded.head_sha), excluded.state, excluded.merge_sha, excluded.dispatch_protected)
			returning issue`,
			issue, pull.Repo, pull.Number, pull.Base, pull.Head, at, pull.State, pull.Merge, pull.Protected).Scan(&written)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		noteIssueWrite(ctx, written)
		row, err := queryPullRequestRow(ctx, tx, "PutDispatchPullRequests", pullRequestByNumber, pull.Repo, pull.Number)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		if row != nil {
			changed = append(changed, *row)
		}
	}
	return changed, nil
}

// DispatchPullRequestRows reads the rows of issue's pull requests that Dispatch answered for.
func DispatchPullRequestRows(ctx context.Context, tx pgx.Tx, issue string) ([]PullRequest, error) {
	describe := fmt.Sprintf("read the pull requests Dispatch records for %s", issue)
	rows, err := tx.Query(ctx, "select "+pullRequestColumns+` from pull_requests where issue = $1 and dispatch_protected is not null
		order by lower(repo), number`, issue)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return collectPullRequests(rows, describe, "DispatchPullRequestRows")
}
