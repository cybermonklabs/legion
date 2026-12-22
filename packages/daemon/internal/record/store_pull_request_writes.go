package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// PutPullRequest writes pr whole, what it remembers of its settled heads with it, as the row of
// its repository and number (Store.PutPullRequest), but for a record that does not say merged,
// written onto a row that merged, which writes nothing: GitHub merges a pull request once, so it
// was read before the merge. A merged record written onto a row that merged keeps where the row
// merged (merged_into_issue_base). The same transaction names the own pull request of pr.Branch,
// by its repository and its number, on each open run of the issue's generation on that branch
// (nameRunsPullRequest, Run.PullRequest), so a run names the own pull request of its branch from
// the first write of it, and a write of a linked pull request, of one onto another base or of one
// of another repository never takes that place.
func (s *Postgres) PutPullRequest(ctx context.Context, tx pgx.Tx, pr PullRequest) error {
	if pr.readBy != "" {
		return fmt.Errorf("put pull request %s#%d of %s: the record was read by %s, which loads none of what the pull request remembers of its settled heads; "+
			"only PullRequestOfTask, PullRequestOfRun, PullRequestOfLatestRun, MergePullRequest, TaskPullRequests, PullRequestOnBranch, PullRequestByNumber and OpenPullRequestsOnBranch load the fence memory a write keeps",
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
	// No first conflicting read, ask to merge forward, forward read, conflict notice or review
	// decision are null, as no head run is.
	var conflictRead, mergeForward, forwardRead, conflictNotice, reviewDecision []byte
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
	if pr.ForwardRead != nil {
		if forwardRead, err = json.Marshal(pr.ForwardRead); err != nil {
			return fmt.Errorf("put pull request for %s: encode the forward-merge read: %w", pr.Issue, err)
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
	// is on and its link the link its issue holds, each read at each read. A write that does not say
	// merged, onto a row that merged, writes nothing: GitHub merges a pull request once, so every
	// column of such a write was read before the merge. A write that says merged, onto a row that
	// merged, keeps where it merged (merged_into_issue_base).
	var issue string
	err = tx.QueryRow(ctx, `insert into pull_requests (issue, repo, number, branch, base, base_moved, head_sha, head_updated_at,
		failing, cancelled, check_runs, generation, snapshot, statuses, pushes, head_moves,
		head_run, review_seen, review_seen_at, state, checked_head, mergeability, merge_state, reviews_requested, head_checks,
		null_mergeable_reads, null_mergeable_since, evidence_read_at, state_read_at, conflicting_head, merge_sha, conflict_read,
		merge_forward, forward_read, conflict_notice, merged_at, merged_into_issue_base, merged_as_own, review_decision, fix_attempts, blocked_attempts, head_counted)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26,
		$27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, $38, $39, 0, 0, '')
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
		conflict_read = excluded.conflict_read, merge_forward = excluded.merge_forward, forward_read = excluded.forward_read,
		conflict_notice = excluded.conflict_notice,
		merged_at = excluded.merged_at,
		merged_into_issue_base = case when pull_requests.state = 'merged' then pull_requests.merged_into_issue_base else excluded.merged_into_issue_base end,
		merged_as_own = excluded.merged_as_own,
		review_decision = excluded.review_decision,
		stacked_check_base = case when excluded.state = 'merged' then pull_requests.stacked_check_base else '' end,
		stacked_check_after = case when excluded.state = 'merged' then pull_requests.stacked_check_after end
		where pull_requests.state <> 'merged' or excluded.state = 'merged'
		returning issue`,
		pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.BaseMoved, pr.HeadSHA, pr.HeadUpdatedAt,
		failing, cancelled, checkRuns,
		pr.Generation, pr.Snapshot, statuses, pushes, moves, run,
		pr.ReviewSeen.ID, pr.ReviewSeen.SubmittedAt, pr.State, pr.CheckedHead,
		pr.Mergeability, pr.MergeState, pr.ReviewsRequested, pr.HeadChecks, pr.NullMergeableReads, pr.NullMergeableSince, pr.EvidenceReadAt,
		pr.StateReadAt,
		pr.ConflictingHead, pr.MergeSHA, conflictRead, mergeForward, forwardRead, conflictNotice, mergedAt, pr.MergedIntoIssueBase, pr.MergedAsOwn, reviewDecision,
	).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		// A write read before the merge of a merged row: nothing was written, so no issue write is
		// noted, and the settled heads and the runs' pull requests stay as they are.
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteIssueWrite(ctx, issue)
	if err := putSettledHeads(ctx, tx, pr); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	return nameRunsPullRequest(ctx, tx, issue, pr.Branch, describe)
}

func (s *Postgres) RememberBaseMergeWait(ctx context.Context, tx pgx.Tx, repo, partner string, number int, fromBase, toBase string) error {
	// Consume direct-notice markers at the base change so they cannot suppress a later
	// dependency on a reused branch. The prerequisite's own retarget or reopen may still be late.
	_, err := tx.Exec(ctx, `with notices as (
		delete from pull_request_base_merge_waits w using pull_requests prerequisite
		where w.dependent_repo = $1 and w.dependent_number = $2 and w.notified
		  and (prerequisite.repo, prerequisite.number) = (w.base_repo, w.base_number)
		returning prerequisite.branch, prerequisite.base
	)
	insert into pull_request_base_merge_waits (base_repo, base_number, dependent_repo, dependent_number)
	select repo, number, $1, $2 from pull_requests
	where lower(repo) in (lower($1), lower(nullif($4, ''))) and branch = $3 and state <> 'merged' and number <> $2
	  and not exists (select 1 from notices where branch = $3 and base = $5)
	on conflict do nothing`, repo, number, fromBase, partner, toBase)
	if err != nil {
		return fmt.Errorf("remember the base merge wait of %s#%d: %w", repo, number, err)
	}
	return nil
}

func (s *Postgres) TakeBaseMergedDependents(ctx context.Context, tx pgx.Tx, merged PullRequest, partner string) ([]PullRequest, error) {
	if merged.Branch == "" {
		return nil, nil
	}
	// A matching merge settles the retarget, not just one candidate from the old branch.
	// An unrelated merge can remove only its own candidate.
	rows, err := tx.Query(ctx, `with waits as materialized (
		select w.base_repo, w.base_number, w.dependent_repo, w.dependent_number, dependent.base = $5 as matches_target
		from pull_request_base_merge_waits w
		join pull_requests dependent on (dependent.repo, dependent.number) = (w.dependent_repo, w.dependent_number)
		where w.base_repo = (select repo from pull_requests where lower(repo) = lower($1) and number = $4)
		  and w.base_number = $4 and not w.notified
	), retired as (
		delete from pull_request_base_merge_waits w using waits
		where (w.dependent_repo, w.dependent_number) = (waits.dependent_repo, waits.dependent_number)
		  and not w.notified and (
		    (w.base_repo, w.base_number) = (waits.base_repo, waits.base_number)
		    or waits.matches_target and exists (
		      select 1 from pull_requests candidate
		      where (candidate.repo, candidate.number) = (w.base_repo, w.base_number)
		        and lower(candidate.repo) in (lower($1), lower(nullif($3, ''))) and candidate.branch = $2
		    )
		  )
	)
	`+openPullRequestsOnBaseSQL+`
	union all
	select `+pullRequestColumns+` from waits
	join pull_requests on repo = dependent_repo and number = dependent_number
	where waits.matches_target and base <> $2 and state = 'open'
	order by issue, branch, number`, merged.Repo, merged.Branch, partner, merged.Number, merged.Base)
	describe := fmt.Sprintf("take the dependents of merged pull request %s#%d", merged.Repo, merged.Number)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return collectPullRequests(rows, describe, "TakeBaseMergedDependents")
}

func (s *Postgres) MarkBaseMergedNotified(ctx context.Context, tx pgx.Tx, merged, dependent *PullRequest) error {
	_, err := tx.Exec(ctx, `insert into pull_request_base_merge_waits
		(base_repo, base_number, dependent_repo, dependent_number, notified)
		values ($1, $2, $3, $4, true) on conflict do nothing`, merged.Repo, merged.Number, dependent.Repo, dependent.Number)
	if err != nil {
		return fmt.Errorf("remember the base merge notice for %s#%d: %w", dependent.Repo, dependent.Number, err)
	}
	return nil
}

func (s *Postgres) ClearBaseMergeNoticeMarkers(ctx context.Context, tx pgx.Tx, repo, partner, branch string) error {
	_, err := tx.Exec(ctx, `delete from pull_request_base_merge_waits w using pull_requests pr
		where w.notified and (w.base_repo, w.base_number) = (pr.repo, pr.number)
		  and lower(pr.repo) in (lower($1), lower(nullif($2, ''))) and pr.branch = $3`, repo, partner, branch)
	if err != nil {
		return fmt.Errorf("clear base merge notice markers for %s on %s: %w", branch, repo, err)
	}
	return nil
}

// nameRunsPullRequest names on each open run of issue's generation on branch the own pull request
// of issue on that branch (ownOnBranch), by its repository and its number (Run.PullRequest), where
// the run names another or none, and nothing where the branch holds no own pull request. An ended
// run keeps the pull request it named, which is the history of its run; so does a run of an
// earlier generation.
func nameRunsPullRequest(ctx context.Context, tx pgx.Tx, issue, branch, describe string) error {
	own, err := ownOnBranch(ctx, tx, issue, branch, describe, "nameRunsPullRequest")
	if err != nil || own == nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update step_starts s set pr_repo = $3, pr_number = $4 from issues i
		where i.key = $1 and s.issue = $1 and s.branch = $2 and s.run = 'open' and s.generation = i.generation
			and (s.pr_repo, s.pr_number) is distinct from ($3::text, $4::integer)`, issue, branch, own.Repo, own.Number); err != nil {
		return fmt.Errorf("%s: name %s#%d on the open runs of %s: %w", describe, own.Repo, own.Number, branch, err)
	}
	return nil
}

func (s *Postgres) SetPullRequestDraft(ctx context.Context, tx pgx.Tx, repo string, number int, draft bool, at, recordedAt time.Time) (bool, error) {
	var observedAt *time.Time
	if !at.IsZero() {
		observedAt = &at
	}
	var issue string
	var changed bool
	err := tx.QueryRow(ctx, `with prior as (
			select repo, number, draft from pull_requests where lower(repo) = lower($1) and number = $2 for update)
		update pull_requests p set draft = $3, draft_at = coalesce($4::timestamptz, p.draft_at),
			draft_changed_at = case when prior.draft <> $3 then $5::timestamptz else p.draft_changed_at end
		from prior where p.repo = prior.repo and p.number = prior.number
			and ($4::timestamptz is null or p.draft_at is null or $4::timestamptz >= p.draft_at)
			and (p.draft, p.draft_at) is distinct from ($3::boolean, coalesce($4::timestamptz, p.draft_at))
		returning p.issue, prior.draft <> p.draft`, repo, number, draft, observedAt, recordedAt.UTC()).Scan(&issue, &changed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("record GitHub's draft flag of %s#%d: %w", repo, number, err)
	}
	noteIssueWrite(ctx, issue)
	return changed, nil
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

// SetPullRequestBaseMoved records that the base of the pull request number of repo moved to after,
// repo compared without case. It names the pull request's issue among the writes of ctx only where
// a row matched (fact_writes.go): a pull request the record holds no row of writes nothing, and
// keeps no mark.
func (s *Postgres) SetPullRequestBaseMoved(ctx context.Context, tx pgx.Tx, repo string, number int, after string) error {
	return writePullRequestOf(ctx, tx, fmt.Sprintf("record that the base of pull request %s#%d moved to %s", repo, number, after),
		`update pull_requests set base_moved = $3 where lower(repo) = lower($1) and number = $2 returning issue`, repo, number, after)
}

// MovePullRequest writes to as the repository of the pull request number of repo, repo compared
// without case, and as the repository each run of its issue names it by (Run.PullRequest), in the
// same statement, so a run names the pull request it named under its new name. It names the pull
// request's issue among the writes of ctx only where a row matched (fact_writes.go): a pull request
// the record holds no row of moves nothing, and keeps no mark.
func (s *Postgres) MovePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int, to string) error {
	return writePullRequestOf(ctx, tx, fmt.Sprintf("move pull request %s#%d to %s", repo, number, to),
		`with moved as (update pull_requests set repo = $3 where lower(repo) = lower($1) and number = $2 returning issue),
		named as (update step_starts s set pr_repo = $3 from moved
			where s.issue = moved.issue and lower(s.pr_repo) = lower($1) and s.pr_number = $2)
		select issue from moved`, repo, number, to)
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

// DeleteBranchPullRequests deletes every row of issue's pull requests on branch, whatever its
// state and repository, through the one writer of a clear's clocks (clearPullRequests): the merge
// task's merged row is saved as the issue's snapshot first (clearedMerge), and every deleted row's
// clock is kept, so a late opened of one of its pull requests brings no row back. It is the
// removal of the pull requests of a task a later version of the plan removed (workflow's
// closeRemovedPullRequests), where DeletePullRequest deletes one pull request and keeps no clock.
func (s *Postgres) DeleteBranchPullRequests(ctx context.Context, tx pgx.Tx, issue, branch string) error {
	noteIssueWrite(ctx, issue)
	return s.clearPullRequests(ctx, tx, "issue = $1 and branch = $2", fmt.Sprintf("delete the pull requests of %s on %s", issue, branch), "", 0, issue, branch)
}

// PutConflictNotice is Store.PutConflictNotice.
func (s *Postgres) PutConflictNotice(ctx context.Context, tx pgx.Tx, issue, repo string, number int, notice ConflictNoticeState) error {
	tag, err := tx.Exec(ctx, `update pull_requests set conflict_notice = $2 where issue = $1 and repo = $3 and number = $4 and head_sha = $5`,
		issue, notice, repo, number, notice.Head)
	if err != nil {
		return fmt.Errorf("put the conflict notice of %s's pull request %s#%d: %w", issue, repo, number, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("put the conflict notice of %s's pull request %s#%d: head %s is no longer recorded", issue, repo, number, notice.Head)
	}
	return nil
}

// MarkPullRequestEndedWhileLeft is Store.MarkPullRequestEndedWhileLeft: it marks the row of repo's
// pull request number as ended by a close or a merge the workflow wrote on the row alone while the
// row's issue worked on another repository.
func (s *Postgres) MarkPullRequestEndedWhileLeft(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	tag, err := tx.Exec(ctx, `update pull_requests set ended_while_left = true where lower(repo) = lower($1) and number = $2`, repo, number)
	if err != nil {
		return fmt.Errorf("mark pull request %s#%d as ended while its issue worked on another repository: %w", repo, number, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// ReopenPullRequestsEndedWhileLeft is Store.ReopenPullRequestsEndedWhileLeft: each row of issue's
// pull requests in repo that the issue does not link and that carries the mark
// (MarkPullRequestEndedWhileLeft) stands open again, its merge taken back and its mark cleared, and
// their numbers are answered in order (reopened), with the numbers of every row of issue's pull
// requests in repo that the issue does not link and that stands open after it (open).
func (s *Postgres) ReopenPullRequestsEndedWhileLeft(ctx context.Context, tx pgx.Tx, issue, repo string) (reopened, open []int, err error) {
	describe := fmt.Sprintf("set open again the pull requests of %s on %s that ended while it worked on another repository", issue, repo)
	rows, err := tx.Query(ctx, `update pull_requests set state = $3, merge_sha = '', merged_at = null, ended_while_left = false
		where issue = $1 and lower(repo) = lower($2) and ended_while_left and not `+pullRequestLinked+`
		returning number`, issue, repo, PullRequestOpen)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", describe, err)
	}
	if reopened, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", describe, err)
	}
	noteRowsWritten(ctx, rows.CommandTag())
	slices.Sort(reopened)
	rows, err = tx.Query(ctx, `select number from pull_requests
		where issue = $1 and lower(repo) = lower($2) and state = $3 and not `+pullRequestLinked+` order by number`, issue, repo, PullRequestOpen)
	if err != nil {
		return nil, nil, fmt.Errorf("read the open pull requests of %s on %s: %w", issue, repo, err)
	}
	if open, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		return nil, nil, fmt.Errorf("read the open pull requests of %s on %s: %w", issue, repo, err)
	}
	return reopened, open, nil
}

// ReopenPullRequestEndedWhileLeft is Store.ReopenPullRequestEndedWhileLeft: the row of repo's pull
// request number stands open again, its merge taken back and its mark cleared, where it carries the
// mark, and it answers whether it did. A reopen GitHub made at reopenedAt (not nil) reopens only a
// row whose clock is no later than reopenedAt, and moves the clock there: a reopen older than the
// close the row holds is a late redelivery. Its caller reopens only a closed row (workflow's
// reopenLeftRow), since GitHub never reopens a merge.
func (s *Postgres) ReopenPullRequestEndedWhileLeft(ctx context.Context, tx pgx.Tx, repo string, number int, reopenedAt *time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update pull_requests set state = $3, merge_sha = '', merged_at = null, ended_while_left = false,
		head_updated_at = greatest(head_updated_at, $4)
		where lower(repo) = lower($1) and number = $2 and ended_while_left
		and ($4::timestamptz is null or head_updated_at is null or head_updated_at <= $4)`,
		repo, number, PullRequestOpen, reopenedAt)
	if err != nil {
		return false, fmt.Errorf("set open again pull request %s#%d, which ended while its issue worked on another repository: %w", repo, number, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() > 0, nil
}
