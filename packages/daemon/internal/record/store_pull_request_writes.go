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
	return putPullRequest(ctx, tx, pr, false)
}

// ErrTaskPullRequestOccupied means the binding did not acquire the pull request row.
var ErrTaskPullRequestOccupied = errors.New("task pull request row is already occupied")

// InsertTaskPullRequest writes a new row without replacing one that appeared after the
// project's holder check. The repository-and-number key can be shared by several projects.
func InsertTaskPullRequest(ctx context.Context, tx pgx.Tx, pr PullRequest) error {
	return putPullRequest(ctx, tx, pr, true)
}

func putPullRequest(ctx context.Context, tx pgx.Tx, pr PullRequest, insertOnly bool) error {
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
	var conflictRead, mergeForward, forwardRead, conflictNotice, reviewDecision, approval []byte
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
		read := *pr.ForwardRead
		if read.Head != pr.HeadSHA || read.BaseBranch != pr.Base {
			read.History = nil
		}
		if forwardRead, err = json.Marshal(read); err != nil {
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
	if pr.Approval != nil {
		if approval, err = json.Marshal(pr.Approval); err != nil {
			return fmt.Errorf("%s: encode the approval: %w", describe, err)
		}
	}
	var mergedAt *time.Time
	if !pr.MergedAt.IsZero() {
		mergedAt = &pr.MergedAt
	}
	// The row is the pull request of its repository and number (the key, and the unique index on
	// the lowered repository and the number, migration 20261204192929), so a write replaces the row
	// of that pull request in any spelling of its repository, and writes the spelling it carries,
	// which what the pull request remembers of its settled heads follows (on update cascade).
	// The row keeps its issue on an ordinary write; only TransferTaskPullRequest can transfer it.
	// No task and no link is written: a row's task is the task whose branch it is on and its link
	// the link its issue holds, each read at each read. A write that does not say merged, onto a row
	// that merged, writes nothing: GitHub merges a pull request once, so the write predates the
	// merge. A write that says merged, onto a row that merged, keeps where it merged
	// (merged_into_issue_base).
	var issue string
	err = tx.QueryRow(ctx, `insert into pull_requests (issue, repo, number, branch, base, base_moved, head_sha, head_updated_at,
		failing, cancelled, check_runs, generation, snapshot, statuses, pushes, head_moves,
		head_run, review_seen, review_seen_at, state, checked_head, mergeability, merge_state, reviews_requested, head_checks,
		null_mergeable_reads, null_mergeable_since, evidence_read_at, state_read_at, conflicting_head, merge_sha, conflict_read,
		merge_forward, forward_read, conflict_notice, merged_at, merged_into_issue_base, merged_as_own, review_decision, approval, fix_attempts, blocked_attempts, head_counted)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26,
		$27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, $38, $39, $40, 0, 0, '')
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
		review_decision = excluded.review_decision, approval = excluded.approval,
		stacked_check_base = case when excluded.state = 'merged' then pull_requests.stacked_check_base else '' end,
		stacked_check_after = case when excluded.state = 'merged' then pull_requests.stacked_check_after end
		where not $40 and (pull_requests.state <> 'merged' or excluded.state = 'merged')
		returning issue`,
		pr.Issue, pr.Repo, pr.Number, pr.Branch, pr.Base, pr.BaseMoved, pr.HeadSHA, pr.HeadUpdatedAt,
		failing, cancelled, checkRuns,
		pr.Generation, pr.Snapshot, statuses, pushes, moves, run,
		pr.ReviewSeen.ID, pr.ReviewSeen.SubmittedAt, pr.State, pr.CheckedHead,
		pr.Mergeability, pr.MergeState, pr.ReviewsRequested, pr.HeadChecks, pr.NullMergeableReads, pr.NullMergeableSince, pr.EvidenceReadAt,
<<<<<<< HEAD
		pr.StateReadAt,
		pr.ConflictingHead, pr.MergeSHA, conflictRead, mergeForward, forwardRead, conflictNotice, mergedAt, pr.MergedIntoIssueBase, pr.MergedAsOwn, reviewDecision,
		approval,
||||||| merged common ancestors
		pr.StateReadAt,
		pr.ConflictingHead, pr.MergeSHA, conflictRead, mergeForward, forwardRead, conflictNotice, mergedAt, pr.MergedIntoIssueBase, pr.MergedAsOwn, reviewDecision,
=======
		pr.StateReadAt, pr.ConflictingHead, pr.MergeSHA, conflictRead, mergeForward, forwardRead, conflictNotice, mergedAt, pr.MergedIntoIssueBase, pr.MergedAsOwn, reviewDecision,
		insertOnly,
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
	).Scan(&issue)
	if errors.Is(err, pgx.ErrNoRows) {
		if insertOnly {
			return ErrTaskPullRequestOccupied
		}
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

<<<<<<< HEAD
// Ranking can change between a worker reading its task and reporting. Keep reviews on the
// pull request they were given, or the one their completion already decided.
||||||| merged common ancestors
// nameRunsPullRequest names on each open run of issue's generation on branch the own pull request
// of issue on that branch (ownOnBranch), by its repository and its number (Run.PullRequest), where
// the run names another or none, and nothing where the branch holds no own pull request. An ended
// run keeps the pull request it named, which is the history of its run; so does a run of an
// earlier generation.
=======
// TransferTaskPullRequest moves a row only within the same project, keeping the evidence keyed
// by its repository and number. The caller has checked that no other task of this project holds
// it, under the same fact lock. A foreign project can have recorded its row in the meantime.
func TransferTaskPullRequest(ctx context.Context, tx pgx.Tx, project, issue string, pr *PullRequest) error {
	if pr.Issue == issue {
		return nil
	}
	tag, err := tx.Exec(ctx, `update pull_requests p set issue = new_owner.key from issues old_owner, issues new_owner
		where lower(p.repo) = lower($1) and p.number = $2 and p.issue = $3 and old_owner.key = p.issue
		and new_owner.key = $4 and old_owner.project = $5 and new_owner.project = $5`,
		pr.Repo, pr.Number, pr.Issue, issue, project)
	if err != nil {
		return fmt.Errorf("transfer pull request %s#%d to %s: %w", pr.Repo, pr.Number, issue, err)
	}
	if tag.RowsAffected() != 1 {
		return ErrTaskPullRequestOccupied
	}
	noteIssueWrite(ctx, pr.Issue)
	pr.Issue = issue
	return nil
}

func UpdateBoundTaskHead(ctx context.Context, tx pgx.Tx, pr PullRequest) error {
	tag, err := tx.Exec(ctx, `update plan_tasks t set passed_head = $4 from issues i
		where i.key = $1 and t.issue = i.key and t.generation = i.generation and t.work_number = $2
		and t.branch = $3 and lower(i.github_repo) = lower($5) and t.passed_head <> $4`,
		pr.Issue, pr.Number, pr.Branch, pr.HeadSHA, pr.Repo)
	if err != nil {
		return fmt.Errorf("update the head of bound pull request %s#%d: %w", pr.Repo, pr.Number, err)
	}
	if tag.RowsAffected() != 0 {
		noteRecordWrite(ctx)
	}
	return nil
}

// nameRunsPullRequest names on each open run of issue's generation on branch the own pull request
// of issue on that branch (ownOnBranch), by its repository and its number (Run.PullRequest), where
// the run names another or none, and nothing where the branch holds no own pull request. An ended
// run keeps the pull request it named, which is the history of its run; so does a run of an
// earlier generation.
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
func nameRunsPullRequest(ctx context.Context, tx pgx.Tx, issue, branch, describe string) error {
	own, err := ownOnBranch(ctx, tx, issue, branch, describe, "nameRunsPullRequest")
	if err != nil || own == nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update step_starts s set pr_repo = $3, pr_number = $4 from issues i
		where i.key = $1 and s.issue = $1 and s.branch = $2 and s.run = 'open' and s.generation = i.generation
<<<<<<< HEAD
			and (s.pr_repo, s.pr_number) is distinct from ($3::text, $4::integer)
			and not (s.kind = 'step' and s.given_pull_number > 0 and
				(s.role = 'reviewer' or coalesce(s.record->>'type', '') = 'review'))
			and not exists (
				select 1 from phases p
				where s.kind = 'step' and (p.issue, p.role, p.step_task, p.step_place, p.claim) =
					(s.issue, s.role, s.task, s.place, s.claim)
					and p.handoff_commit <> '' and p.decision->>'head' = p.handoff_commit
					and p.decision->'entry' = to_jsonb(s.entry)
					and coalesce(p.decision->>'review', '0') = '0'
					and coalesce(p.decision->>'person', 'false') = 'false'
					and (p.verdict, p.decision->>'state') in (('pass', 'approved'), ('fail', 'changes_requested'))
			)`, issue, branch, own.Repo, own.Number); err != nil {
||||||| merged common ancestors
			and (s.pr_repo, s.pr_number) is distinct from ($3::text, $4::integer)`, issue, branch, own.Repo, own.Number); err != nil {
=======
			and not exists (select 1 from plan_tasks t where t.issue = s.issue and t.generation = s.generation and t.task = s.task
				and t.work_number <> 0 and (t.work_number <> $4 or lower(t.work_repo) <> lower($3)))
			and (s.pr_repo, s.pr_number) is distinct from ($3::text, $4::integer)`, issue, branch, own.Repo, own.Number); err != nil {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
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
// without case. The run's stored selection and queued attestations follow the pull request's name
// in the same transaction. The write names the pull request's issue among the writes of ctx only
// where a row matched (fact_writes.go).
func (s *Postgres) MovePullRequest(ctx context.Context, tx pgx.Tx, repo string, number int, to string) error {
	var issue string
	err := tx.QueryRow(ctx, `update pull_requests set repo = $3 where lower(repo) = lower($1) and number = $2 returning issue`,
		repo, number, to).Scan(&issue)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("move pull request %s#%d to %s: %w", repo, number, to, err)
	}
	if _, _, err := renamePullReferences(ctx, tx, issue, repo, to, number); err != nil {
		return err
	}
	noteIssueWrite(ctx, issue)
	return nil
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
