package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
)

// TaskPullRequestsClose closes pull requests of a removed task, or checks selected sibling pull
// requests after a merge. For siblings, the runner proves and checks the exact head before it
// writes to GitHub. It keeps its close attempt here until it observes the result and reopens a
// pull request if its head moved during the write.
type TaskPullRequestsClose struct {
	// Generation is the issue generation the pull requests were recorded at. A row of an earlier
	// generation makes no new close; it can still finish the recovery of a close it checkpointed.
	Generation uint64 `json:"generation"`
	// Numbers is the number of each pull request the row closes, in the order it closes them.
	Numbers []int `json:"numbers,omitempty"`
	// Comment is the plan-removal comment or the comment for a confirmed sibling close.
	Comment      string          `json:"comment"`
	SiblingHeads []CloseTaskHead `json:"sibling_heads,omitempty"`
	ClosingHead  *CloseTaskHead  `json:"closing_head,omitempty"`
	// ConfirmedClosed is set before the one attempt of the comment, so a retry does not post it
	// again. CommentFailure keeps that attempt's refusal for the settlement to log once.
	ConfirmedClosed bool   `json:"confirmed_closed,omitempty"`
	CommentFailure  string `json:"comment_failure,omitempty"`
	// ClosedAt and ClosedHead identify the close GitHub reported for this attempt. They still
	// name that close if the pull request has since reopened or been closed again.
	ClosedAt      *time.Time `json:"closed_at,omitempty"`
	ClosedHead    string     `json:"closed_head,omitempty"`
	CloseRevision int64      `json:"close_revision,omitempty"`
	// RefRevision is the count of processed pushes of the default branch at which the closing
	// head was last proved on it (DefaultRefRevision); zero where no proof was recorded.
	RefRevision int64 `json:"ref_revision,omitempty"`
	// Reconcile says that the attempt at ClosingHead holds no close of Legion's, while a close or
	// reopen of it may still be unrecorded: a refused write during which a webhook was deferred, or
	// a close whose clock ties a reopen. The runner reads the pull request and records what GitHub
	// shows before the attempt ends, and writes nothing to it.
	Reconcile   bool `json:"reconcile,omitempty"`
	SiblingDone bool `json:"sibling_done,omitempty"`
}

func (TaskPullRequestsClose) OutboxKind() OutboxKind { return OutboxKindTaskPullRequestsClose }

// SiblingCloseBaseline binds an observation to the recorded pull request lifecycle before
// reading GitHub. The zero value denotes no recorded pull request.
type SiblingCloseBaseline struct {
	Issue, Repo, Head string
	State             PullRequestState
	UpdatedAt         time.Time
}

func SiblingCloseBaselineOf(pr *PullRequest) SiblingCloseBaseline {
	if pr == nil {
		return SiblingCloseBaseline{}
	}
	return SiblingCloseBaseline{Issue: pr.Issue, Repo: pr.Repo, Head: pr.HeadSHA,
		State: pr.State, UpdatedAt: pr.HeadUpdatedAt.UTC()}
}

var siblingCloseComment = regexp.MustCompile(`^Merged in #[0-9]+[.]$`)

func (p TaskPullRequestsClose) BlindSiblingClose() bool {
	return len(p.SiblingHeads) == 0 && siblingCloseComment.MatchString(p.Comment)
}

// SiblingCloseHeads includes queued candidates and leases on their own backoff. Observational
// ancestry for a queued candidate cannot finish the issue before the cleanup has settled.
func SiblingCloseHeads(ctx context.Context, tx pgx.Tx, issue Issue) ([]CloseTaskHead, error) {
	rows, err := tx.Query(ctx, `select payload->'sibling_heads' from outbox
		where issue = $1 and kind = 'task_pull_requests_close' and payload ? 'sibling_heads'
		and payload->'generation' = to_jsonb($2::bigint)`, issue.Key, int64(issue.Generation))
	if err != nil {
		return nil, fmt.Errorf("read the sibling cleanup candidates for %s: %w", issue.Key, err)
	}
	defer rows.Close()
	var heads []CloseTaskHead
	for rows.Next() {
		var next []CloseTaskHead
		if err := rows.Scan(&next); err != nil {
			return nil, err
		}
		heads = append(heads, next...)
	}
	return heads, rows.Err()
}

// SiblingReadHeads is the head of each queued read of a task pull request's state
// (TaskPullRequestsClose.Reconcile) in the issue's generation.
func SiblingReadHeads(ctx context.Context, tx pgx.Tx, issue Issue) ([]CloseTaskHead, error) {
	rows, err := tx.Query(ctx, `select payload->'closing_head' from outbox
		where issue = $1 and kind = 'task_pull_requests_close' and coalesce((payload->>'reconcile')::boolean, false)
		and payload ? 'closing_head' and payload->'generation' = to_jsonb($2::bigint)`, issue.Key, int64(issue.Generation))
	if err != nil {
		return nil, fmt.Errorf("read the queued sibling reads of %s: %w", issue.Key, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[CloseTaskHead])
}

// DeferSiblingClose records that a close or reopen of head's pull request arrived while the
// executor still owns the state decision, and reports whether one does: an attempt at that pull
// request, or, for a webhook tied to the record's clock (tied), a read of it already queued. An
// observation that started before this delivery must be refreshed before it counts. A webhook
// newer than the record does not wait on a read: it changes the record, which sends the read back
// to GitHub.
func DeferSiblingClose(ctx context.Context, tx pgx.Tx, issue string, head CloseTaskHead, tied bool) (bool, error) {
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{close_revision}',
		to_jsonb(coalesce((payload->>'close_revision')::bigint, 0) + 1))
		where issue = $1 and kind = 'task_pull_requests_close'
		and payload->'closing_head'->>'repo' = $2 and payload->'closing_head'->'number' = to_jsonb($3::int)
		and ($4 or not coalesce((payload->>'reconcile')::boolean, false))`,
		issue, head.Repo, head.Number, tied)
	return tag.RowsAffected() != 0, err
}

func SiblingCloseRevision(ctx context.Context, tx pgx.Tx, id int64) (int64, error) {
	var rev int64
	err := tx.QueryRow(ctx, `select coalesce((payload->>'close_revision')::bigint, 0) from outbox where id = $1`, id).Scan(&rev)
	return rev, err
}

const UnconfirmedSiblingClose = "unconfirmed-sibling-pr-close"

func TaskHeadWaitKey(issue Issue, head CloseTaskHead) string {
	return fmt.Sprintf("%q/%d/%q/%q/%d/%q", issue.Key, issue.Generation, head.Task, head.Repo, head.Number, head.Head)
}

// UnattributedCloseKey holds the close while the pull request stays closed at head with the
// lifecycle clock at. Any later reopen or close changes that clock and ends the hold.
func UnattributedCloseKey(issue Issue, head CloseTaskHead, at time.Time) string {
	return TaskHeadWaitKey(issue, head) + "/closed/" + at.UTC().Format(time.RFC3339Nano)
}

// UnconfirmedSiblingCloses lists both kinds of hold marks: TaskHeadWaitKey for an open head and
// UnattributedCloseKey for a closed one.
func UnconfirmedSiblingCloses(ctx context.Context, tx pgx.Tx, issue Issue) ([]string, error) {
	return ProcessedUnder(ctx, tx, UnconfirmedSiblingClose, fmt.Sprintf("%q/%d/", issue.Key, issue.Generation))
}

func ReadSiblingClose(ctx context.Context, tx pgx.Tx, issue string, id int64, lease string) (TaskPullRequestsClose, bool, error) {
	var p TaskPullRequestsClose
	if lease == "" {
		return p, false, nil
	}
	var raw []byte
	err := tx.QueryRow(ctx, `select payload from outbox
		where id = $1 and issue = $2 and kind = 'task_pull_requests_close' and lease_token = $3 for update`, id, issue, lease).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, false, err
	}
	return p, true, nil
}

// WriteSiblingClose checkpoints a leased row which ReadSiblingClose locked in this transaction.
func WriteSiblingClose(ctx context.Context, tx pgx.Tx, id int64, p TaskPullRequestsClose) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `update outbox set payload = $2 where id = $1`, id, raw)
	return err
}

const CompensatedSiblingClose = "compensated-sibling-pr-close"

func SiblingCloseEvent(head CloseTaskHead, at time.Time) string {
	return fmt.Sprintf("%s#%d/%q/%s", head.Repo, head.Number, head.Head, at.UTC().Format(time.RFC3339Nano))
}

// VerifyingTaskHeadsOnBase names the verifying issues with an open-head wait or positive proof
// for this default branch. A push can change either, even when a task targets another branch.
func VerifyingTaskHeadsOnBase(ctx context.Context, tx pgx.Tx, repo, branch string, aliases []string) ([]string, error) {
	rows, err := tx.Query(ctx, `select i.key from issues i left join close_reads c on c.issue = i.key
		where i.phase = 'verifying' and i.default_branch = $1
		and (lower(i.repo) = any($2) or lower(i.github_repo) = any($2))
		and (i.close_wait ? 'unmergedTaskHeads' or c.answer ? 'task_heads_on_default')
		order by i.key`, branch, aliases)
	if err != nil {
		return nil, fmt.Errorf("read verifying task heads on %s's %s: %w", repo, branch, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func ForgetTaskHeadProofs(ctx context.Context, tx pgx.Tx, issue string) error {
	_, err := tx.Exec(ctx, `update close_reads set answer = answer - 'task_heads_on_default'
		where issue = $1 and answer ? 'task_heads_on_default'`, issue)
	return err
}
