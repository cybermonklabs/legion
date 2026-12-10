package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// PutPullRequest writes pr whole, what it remembers of its settled heads with it, as the row of
// its repository and number (Store.PutPullRequest).
func (s *Postgres) PutPullRequest(ctx context.Context, tx pgx.Tx, pr PullRequest) error {
	if pr.readBy != "" {
		return fmt.Errorf("put pull request %s#%d of %s: the record was read by %s, which loads none of what the pull request remembers of its settled heads; "+
			"only PullRequest, PullRequestOfTask, MergePullRequest, TaskPullRequests, PullRequestOnBranch, PullRequestByNumber and OpenPullRequestsOnBranch load the fence memory a write keeps",
			pr.Repo, pr.Number, pr.Issue, pr.readBy)
	}
	describe := fmt.Sprintf("put pull request %s#%d of %s", pr.Repo, pr.Number, pr.Issue)
	failing, err := json.Marshal(pr.Failing)
	if err != nil {
		return fmt.Errorf("%s: encode failing checks: %w", describe, err)
	}
	cancelled, err := json.Marshal(append([]string{}, pr.Cancelled...))
	if err != nil {
		return fmt.Errorf("%s: encode cancelled checks: %w", describe, err)
	}
	checkRuns, err := json.Marshal(pr.CheckRuns)
	if err != nil {
		return fmt.Errorf("%s: encode check runs: %w", describe, err)
	}
	statuses, err := json.Marshal(append([]CommitStatus{}, pr.Statuses...))
	if err != nil {
		return fmt.Errorf("%s: encode commit statuses: %w", describe, err)
	}
	pushes, err := json.Marshal(append([]ClassifiedPush{}, pr.Pushes...))
	if err != nil {
		return fmt.Errorf("%s: encode pushes: %w", describe, err)
	}
	moves, err := json.Marshal(append([]Move{}, pr.Moves...))
	if err != nil {
		return fmt.Errorf("%s: encode moves: %w", describe, err)
	}
	// No head run is null.
	var run []byte
	if pr.Run != nil {
		if run, err = json.Marshal(pr.Run); err != nil {
			return fmt.Errorf("%s: encode the head run: %w", describe, err)
		}
	}
	// No first conflicting read, no ask to merge forward, no conflict notice and no review decision
	// are null, as no head run is.
	var conflictRead, mergeForward, conflictNotice, reviewDecision []byte
	if pr.ConflictRead != nil {
		if conflictRead, err = json.Marshal(pr.ConflictRead); err != nil {
			return fmt.Errorf("%s: encode the first conflicting read: %w", describe, err)
		}
	}
	if pr.MergeForward != nil {
		if mergeForward, err = json.Marshal(pr.MergeForward); err != nil {
			return fmt.Errorf("%s: encode the ask to merge forward: %w", describe, err)
		}
	}
	if pr.ConflictNotice != nil {
		if conflictNotice, err = json.Marshal(pr.ConflictNotice); err != nil {
			return fmt.Errorf("%s: encode the conflict notice: %w", describe, err)
		}
	}
	if pr.ReviewDecision != nil {
		if reviewDecision, err = json.Marshal(pr.ReviewDecision); err != nil {
			return fmt.Errorf("%s: encode the review decision: %w", describe, err)
		}
	}
	var mergedAt *time.Time
	if !pr.MergedAt.IsZero() {
		mergedAt = &pr.MergedAt
	}
	// The row is the pull request of its repository and number (the key, and the unique index on
	// the lowered repository and the number, migration 20261204192929), so a write replaces the row
	// of that pull request in any spelling of its repository, and writes the spelling it carries,
	// which what the pull request remembers of its settled heads follows (on update cascade). The
	// row keeps the issue it was written for: a pull request belongs to one issue, and no write
	// moves it to another. No task and no link is written: a row's task is the task whose branch it
	// is on and its link the link its issue holds, each read at each read.
	var issue string
	err = tx.QueryRow(ctx, `insert into pull_requests (issue, repo, number, branch, base, base_moved, head_sha, head_updated_at,
		failing, cancelled, check_runs, generation, snapshot, statuses, pushes, head_moves,
		head_run, review_seen, review_seen_at, state, checked_head, mergeability, merge_state, reviews_requested, head_checks,
		null_mergeable_reads, null_mergeable_since, evidence_read_at, state_read_at, conflicting_head, merge_sha, conflict_read,
		merge_forward, conflict_notice, merged_at, merged_into_issue_base, merged_as_own, review_decision, fix_attempts, blocked_attempts, head_counted)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26,
		$27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, $38, 0, 0, '')
		on conflict ((lower(repo)), number) do update set repo = excluded.repo, branch = excluded.branch,
		base = excluded.base, base_moved = excluded.base_moved,
		head_sha = excluded.head_sha, head_updated_at = excluded.head_updated_at,
		failing = excluded.failing, cancelled = excluded.cancelled, check_runs = excluded.check_runs,
		generation = excluded.generation, snapshot = excluded.snapshot, statuses = excluded.statuses,
		pushes = excluded.pushes, head_moves = excluded.head_moves, head_run = excluded.head_run,
		review_seen = excluded.review_seen,
		review_seen_at = excluded.review_seen_at, state = excluded.state, checked_head = excluded.checked_head,
		mergeability = excluded.mergeability, merge_state = excluded.merge_state, reviews_requested = excluded.reviews_requested,
		head_checks = excluded.head_checks, null_mergeable_reads = excluded.null_mergeable_reads,
		null_mergeable_since = excluded.null_mergeable_since, evidence_read_at = excluded.evidence_read_at,
		state_read_at = excluded.state_read_at,
		conflicting_head = excluded.conflicting_head, merge_sha = excluded.merge_sha,
		conflict_read = excluded.conflict_read, merge_forward = excluded.merge_forward, conflict_notice = excluded.conflict_notice,
		merged_at = excluded.merged_at, merged_into_issue_base = excluded.merged_into_issue_base, merged_as_own = excluded.merged_as_own,
		review_decision = excluded.review_decision,
		stacked_check_base = case when excluded.state = 'merged' then pull_requests.stacked_check_base else '' end,
		stacked_check_after = case when excluded.state = 'merged' then pull_requests.stacked_check_after end
		returning issue`,
		pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.BaseMoved, pr.HeadSHA, pr.HeadUpdatedAt,
		failing, cancelled, checkRuns,
		pr.Generation, pr.Snapshot, statuses, pushes, moves, run,
		pr.ReviewSeen.ID, pr.ReviewSeen.SubmittedAt, pr.State, pr.CheckedHead,
		pr.Mergeability, pr.MergeState, pr.ReviewsRequested, pr.HeadChecks, pr.NullMergeableReads, pr.NullMergeableSince, pr.EvidenceReadAt,
		pr.StateReadAt,
		pr.ConflictingHead, pr.MergeSHA, conflictRead, mergeForward, conflictNotice, mergedAt, pr.MergedIntoIssueBase, pr.MergedAsOwn, reviewDecision,
	).Scan(&issue)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteIssueWrite(ctx, issue)
	if err := putSettledHeads(ctx, tx, pr); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	return nil
}

func (s *Postgres) SetStackedCheckWait(ctx context.Context, tx pgx.Tx, issue, branch, base string, after time.Time) error {
	var mergedAt *time.Time
	if base != "" {
		mergedAt = &after
	}
	noteIssueWrite(ctx, issue)
	_, err := tx.Exec(ctx, `update pull_requests set stacked_check_base = $3, stacked_check_after = $4
		where issue = $1 and branch = $2 and (state = 'merged' or $3 = '')
		and (stacked_check_base, stacked_check_after) is distinct from ($3, $4)`, issue, branch, base, mergedAt)
	if err != nil {
		return fmt.Errorf("set the stacked check wait of %s's pull request on %s: %w", issue, branch, err)
	}
	return nil
}

func (s *Postgres) ClearStackedCheckWaits(ctx context.Context, tx pgx.Tx, issue string) error {
	noteIssueWrite(ctx, issue)
	if _, err := tx.Exec(ctx, `update pull_requests set stacked_check_base = '', stacked_check_after = null
		where issue = $1 and stacked_check_base <> ''`, issue); err != nil {
		return fmt.Errorf("clear the stacked check waits of %s: %w", issue, err)
	}
	return nil
}

func (s *Postgres) StackedCheckWaits(ctx context.Context, tx pgx.Tx, project, repo, branch string) ([]StackedCheckWait, error) {
	rows, err := tx.Query(ctx, `select pr.issue, pr.branch, pr.stacked_check_after from pull_requests pr
		join issues i on i.key = pr.issue
		where i.project = $1 and lower(pr.repo) = lower($2) and pr.stacked_check_base = $3 and pr.stacked_check_base <> ''
		order by pr.issue, pr.branch`, project, repo, branch)
	if err != nil {
		return nil, fmt.Errorf("read stacked check waits on %s %s: %w", repo, branch, err)
	}
	waits, err := pgx.CollectRows(rows, pgx.RowToStructByPos[StackedCheckWait])
	if err != nil {
		return nil, fmt.Errorf("read stacked check waits on %s %s: %w", repo, branch, err)
	}
	return waits, nil
}

// SetPullRequestBaseMoved records that the base of the pull request number of repo moved to after,
// repo compared without case. It names the pull request's issue among the writes of ctx only where
// a row matched (fact_writes.go): a pull request the record holds no row of writes nothing, and
// keeps no mark.
func (s *Postgres) SetPullRequestBaseMoved(ctx context.Context, tx pgx.Tx, repo string, number int, after string) error {
	return writePullRequestOf(ctx, tx, fmt.Sprintf("record that the base of pull request %s#%d moved to %s", repo, number, after),
		`update pull_requests set base_moved = $3 where lower(repo) = lower($1) and number = $2 returning issue`, repo, number, after)
}

// MovePullRequest writes to as the repository of the pull request number of repo, repo compared
// without case. It names the pull request's issue among the writes of ctx only where a row matched
// (fact_writes.go): a pull request the record holds no row of moves nothing, and keeps no mark.
func (s *Postgres) MovePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int, to string) error {
	return writePullRequestOf(ctx, tx, fmt.Sprintf("move pull request %s#%d to %s", repo, number, to),
		`update pull_requests set repo = $3 where lower(repo) = lower($1) and number = $2 returning issue`, repo, number, to)
}

// DeletePullRequest deletes the pull request number of repo, repo compared without case. It names
// the pull request's issue among the writes of ctx only where it deleted a row (fact_writes.go): a
// pull request the record holds no row of deletes nothing, and keeps no mark.
func (s *Postgres) DeletePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return writePullRequestOf(ctx, tx, fmt.Sprintf("delete pull request %s#%d", repo, number),
		`delete from pull_requests where lower(repo) = lower($1) and number = $2 returning issue`, repo, number)
}

// writePullRequestOf runs statement, a write of one pull request's row that returns its issue,
// and names that issue among the writes of ctx where it matched a row (noteIssueWrite).
func writePullRequestOf(ctx context.Context, tx pgx.Tx, describe, statement string, args ...any) error {
	var issue string
	err := tx.QueryRow(ctx, statement, args...).Scan(&issue)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteIssueWrite(ctx, issue)
	return nil
}

// PutConflictNotice is Store.PutConflictNotice.
func (s *Postgres) PutConflictNotice(ctx context.Context, tx pgx.Tx, issue string, number int, notice ConflictNoticeState) error {
	tag, err := tx.Exec(ctx, `update pull_requests set conflict_notice = $2 where issue = $1 and number = $3 and head_sha = $4`,
		issue, notice, number, notice.Head)
	if err != nil {
		return fmt.Errorf("put the conflict notice of %s's pull request #%d: %w", issue, number, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("put the conflict notice of %s's pull request #%d: head %s is no longer recorded", issue, number, notice.Head)
	}
	return nil
}
