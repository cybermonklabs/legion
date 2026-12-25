package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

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
	var run []byte
	if pr.Run != nil {
		if run, err = json.Marshal(pr.Run); err != nil {
			return fmt.Errorf("%s: encode the head run: %w", describe, err)
		}
	}
	var conflictRead, forwardRead, conflictNotice, reviewDecision, directReview, reviewFences []byte
	if pr.ConflictRead != nil {
		if conflictRead, err = json.Marshal(pr.ConflictRead); err != nil {
			return fmt.Errorf("%s: encode the first conflicting read: %w", describe, err)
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
	if pr.DirectReview != nil {
		if directReview, err = json.Marshal(pr.DirectReview); err != nil {
			return fmt.Errorf("%s: encode the direct review: %w", describe, err)
		}
	}
	if len(pr.ReviewFences) > 0 {
		if reviewFences, err = json.Marshal(pr.ReviewFences); err != nil {
			return fmt.Errorf("%s: encode the review fences: %w", describe, err)
		}
	}
	var mergedAt *time.Time
	if !pr.MergedAt.IsZero() {
		mergedAt = &pr.MergedAt
	}
	var issue string
	err = tx.QueryRow(ctx, `insert into pull_requests (issue, repo, number, branch, base, base_moved, head_sha, head_updated_at,
		failing, cancelled, check_runs, generation, snapshot, statuses, pushes, head_moves,
		head_run, review_seen, review_seen_at, state, checked_head, mergeability, merge_state, reviews_requested, head_checks,
		null_mergeable_reads, null_mergeable_since, evidence_read_at, state_read_at, conflicting_head, merge_sha, conflict_read,
		forward_read, conflict_notice, merged_at, merged_as_own,
		review_decision, dismissed_review_ids, review_applied, review_applied_at, review_applied_head, direct_review, review_fences, fix_attempts, blocked_attempts, head_counted, head_confirmed)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26,
		$27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, coalesce($38::bigint[], '{}'), $39, $40, $41, $42, $43, 0, 0, '', $44)
		on conflict ((lower(repo)), number) do update set repo = excluded.repo, branch = excluded.branch,
		base = excluded.base, base_moved = excluded.base_moved,
		head_sha = case when pull_requests.head_confirmed then pull_requests.head_sha else excluded.head_sha end,
		head_confirmed = pull_requests.head_confirmed or excluded.head_confirmed,
		head_updated_at = excluded.head_updated_at,
		failing = excluded.failing, cancelled = excluded.cancelled, check_runs = excluded.check_runs,
		generation = excluded.generation, snapshot = excluded.snapshot, statuses = excluded.statuses,
		pushes = excluded.pushes, head_moves = excluded.head_moves, head_run = excluded.head_run,
		review_seen = excluded.review_seen,
		review_seen_at = excluded.review_seen_at, state = excluded.state, checked_head = excluded.checked_head,
		mergeability = excluded.mergeability, merge_state = excluded.merge_state, reviews_requested = excluded.reviews_requested,
		head_checks = excluded.head_checks, null_mergeable_reads = excluded.null_mergeable_reads,
		null_mergeable_since = excluded.null_mergeable_since, evidence_read_at = excluded.evidence_read_at,
		state_read_at = excluded.state_read_at,
		conflicting_head = excluded.conflicting_head,
		merge_sha = case when pull_requests.state = 'merged' and (pull_requests.head_confirmed or excluded.head_confirmed)
			then coalesce(nullif(pull_requests.merge_sha, ''), excluded.merge_sha) else excluded.merge_sha end,
		conflict_read = excluded.conflict_read, forward_read = excluded.forward_read,
		conflict_notice = excluded.conflict_notice,
		merged_at = excluded.merged_at,
		merged_as_own = excluded.merged_as_own,
		review_decision = excluded.review_decision,
		dismissed_review_ids = excluded.dismissed_review_ids,
		review_applied = excluded.review_applied, review_applied_at = excluded.review_applied_at,
		review_applied_head = excluded.review_applied_head, direct_review = excluded.direct_review, review_fences = excluded.review_fences
		where (pull_requests.state <> 'merged' or excluded.state = 'merged')
			and (not (pull_requests.head_confirmed or excluded.head_confirmed) or pull_requests.issue = excluded.issue)
			and (pull_requests.state <> 'merged' or not (pull_requests.head_confirmed or excluded.head_confirmed)
				or pull_requests.merge_sha = '' or excluded.merge_sha = '' or lower(pull_requests.merge_sha) = lower(excluded.merge_sha))
			and (not pull_requests.head_confirmed or lower(pull_requests.head_sha) = lower(excluded.head_sha))
		returning issue`,
		pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.BaseMoved, pr.HeadSHA, pr.HeadUpdatedAt,
		failing, cancelled, checkRuns,
		pr.Generation, pr.Snapshot, statuses, pushes, moves, run,
		pr.ReviewSeen.ID, pr.ReviewSeen.SubmittedAt, pr.State, pr.CheckedHead,
		pr.Mergeability, pr.MergeState, pr.ReviewsRequested, pr.HeadChecks, pr.NullMergeableReads, pr.NullMergeableSince, pr.EvidenceReadAt,
		pr.StateReadAt,
		pr.ConflictingHead, pr.MergeSHA, conflictRead, forwardRead, conflictNotice, mergedAt, pr.MergedAsOwn, reviewDecision,
		pr.DismissedReviewIDs, pr.ReviewApplied.ID, pr.ReviewApplied.SubmittedAt, pr.ReviewAppliedHead, directReview, reviewFences,
		pr.State == PullRequestMerged && pr.HeadConfirmed && pr.HeadSHA != "" && pr.Repo != "",
	).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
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

func (s *Postgres) CompletePullRequestMerge(ctx context.Context, tx pgx.Tx, issue string, generation uint64, merge Merge) error {
	describe := fmt.Sprintf("complete the merge of %s#%d for %s", merge.Repo, merge.Number, issue)
	confirmed := merge.HeadConfirmed && merge.Head != ""
	if merge.Number < 1 || merge.Repo == "" || (merge.SHA == "" && !confirmed) {
		return fmt.Errorf("%s: expected a pull request and its merge commit or confirmed head", describe)
	}
	var current int64
	err := tx.QueryRow(ctx, `select generation from issues where key = $1 for no key update`, issue).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && uint64(current) != generation) {
		return fmt.Errorf("%s: the issue is no longer at generation %d", describe, generation)
	}
	if err != nil {
		return fmt.Errorf("%s: read the issue generation: %w", describe, err)
	}
	const mergedPull = `issue = $1 and lower(repo) = lower($2) and number = $3 and state = 'merged'`
	var head, sha string
	var headConfirmed bool
	err = tx.QueryRow(ctx, `select head_sha, head_confirmed, merge_sha from pull_requests where `+mergedPull+` for update`,
		issue, merge.Repo, merge.Number).Scan(&head, &headConfirmed, &sha)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s: the merged pull request no longer matches GitHub's answer", describe)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if sha != "" && merge.SHA != "" && !strings.EqualFold(sha, merge.SHA) {
		return fmt.Errorf("%s: GitHub's merge commit conflicts with the recorded merge commit", describe)
	}
	if headConfirmed && confirmed && !strings.EqualFold(head, merge.Head) {
		return fmt.Errorf("%s: GitHub's final head conflicts with the recorded final head", describe)
	}
	fillCommit := sha == "" && merge.SHA != ""
	fillHead := confirmed && !headConfirmed
	if !fillCommit && !fillHead {
		return nil
	}
	if fillCommit {
		sha = merge.SHA
	}
	if fillHead {
		head, headConfirmed = merge.Head, true
	}
	if _, err := tx.Exec(ctx, `update pull_requests set merge_sha = $4, head_sha = $5, head_confirmed = $6,
		head_run = case when lower(head_sha) = lower($5) then head_run end where `+mergedPull,
		issue, merge.Repo, merge.Number, sha, head, headConfirmed); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	noteIssueWrite(ctx, issue)
	return nil
}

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

func (s *Postgres) SetPullRequestBaseMoved(ctx context.Context, tx pgx.Tx, repo string, number int, after string, at time.Time) error {
	return writePullRequestOf(ctx, tx, fmt.Sprintf("record that the base of pull request %s#%d moved to %s", repo, number, after),
		`update pull_requests set base_moved = $3, merge_read_fence = greatest(merge_read_fence, $4)
			where lower(repo) = lower($1) and number = $2 returning issue`, repo, number, after, at)
}

const unreadMergeState = `merge_state = '', mergeability = '', reviews_requested = default,
	head_checks = default, null_mergeable_reads = default, null_mergeable_since = default, evidence_read_at = default,
	merge_read_fence = greatest(merge_read_fence, state_read_at, $1), state_read_at = default`

func (s *Postgres) MarkPullRequestMergeStateUnread(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return writePullRequestOf(ctx, tx, fmt.Sprintf("mark the merge state of pull request %s#%d unread", repo, number),
		`update pull_requests set `+unreadMergeState+` where lower(repo) = lower($2) and number = $3 and state = $4 returning issue`,
		time.Now().UTC(), repo, number, PullRequestOpen)
}

func (s *Postgres) MarkProjectPullRequestMergeStatesUnread(ctx context.Context, tx pgx.Tx, project string) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `update pull_requests set `+unreadMergeState+`
		where state = $2 and issue in (select key from issues where project = $3)`, time.Now().UTC(), PullRequestOpen, project)
	if err != nil {
		return fmt.Errorf("mark %s's open pull requests unread after a GitHub consumer gap: %w", project, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) MovePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int, to string) error {
	return writePullRequestOf(ctx, tx, fmt.Sprintf("move pull request %s#%d to %s", repo, number, to),
		`with moved as (update pull_requests set repo = $3 where lower(repo) = lower($1) and number = $2 returning issue),
		named as (update step_starts s set pr_repo = $3 from moved
			where s.issue = moved.issue and lower(s.pr_repo) = lower($1) and s.pr_number = $2)
		select issue from moved`, repo, number, to)
}

func (s *Postgres) DeletePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	return writePullRequestOf(ctx, tx, fmt.Sprintf("delete pull request %s#%d", repo, number),
		`delete from pull_requests where lower(repo) = lower($1) and number = $2 returning issue`, repo, number)
}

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

func (s *Postgres) MarkPullRequestEndedWhileLeft(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	tag, err := tx.Exec(ctx, `update pull_requests set ended_while_left = true where lower(repo) = lower($1) and number = $2`, repo, number)
	if err != nil {
		return fmt.Errorf("mark pull request %s#%d as ended while its issue worked on another repository: %w", repo, number, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) ReopenPullRequestsEndedWhileLeft(ctx context.Context, tx pgx.Tx, issue, repo string) (reopened, open []int, err error) {
	describe := fmt.Sprintf("set open again the pull requests of %s on %s that ended while it worked on another repository", issue, repo)
	rows, err := tx.Query(ctx, `update pull_requests set state = $3, merge_sha = '', merged_at = null, ended_while_left = false, head_confirmed = false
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
	rows, err = tx.Query(ctx, `update pull_requests set `+unreadMergeState+`
		where issue = $2 and lower(repo) = lower($3) and state = $4 and not `+pullRequestLinked+` returning number`, time.Now().UTC(), issue, repo, PullRequestOpen)
	if err != nil {
		return nil, nil, fmt.Errorf("read the open pull requests of %s on %s: %w", issue, repo, err)
	}
	if open, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		return nil, nil, fmt.Errorf("read the open pull requests of %s on %s: %w", issue, repo, err)
	}
	noteRowsWritten(ctx, rows.CommandTag())
	slices.Sort(open)
	return reopened, open, nil
}

func (s *Postgres) ReopenPullRequestEndedWhileLeft(ctx context.Context, tx pgx.Tx, repo string, number int, reopenedAt *time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update pull_requests set state = $3, merge_sha = '', merged_at = null, ended_while_left = false, head_confirmed = false,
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
