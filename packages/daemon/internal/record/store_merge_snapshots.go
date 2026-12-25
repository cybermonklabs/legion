package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Postgres) PutMergeSnapshot(ctx context.Context, tx pgx.Tx, issue string, merge Merge) (bool, error) {
	return s.putMergeSnapshot(ctx, tx, issue, merge, time.Time{})
}

func (s *Postgres) putMergeSnapshot(ctx context.Context, tx pgx.Tx, issue string, merge Merge, made time.Time) (bool, error) {
	if !merge.Merged() {
		return false, fmt.Errorf("record the merge of %s: a merge names the pull request that merged", issue)
	}
	if _, err := s.ConsumeNeverMergedConfirmation(ctx, tx, issue); err != nil {
		return false, fmt.Errorf("record the merge of %s: %w", issue, err)
	}
	var mergedAt, madeAt any
	if !merge.MergedAt.IsZero() {
		mergedAt = merge.MergedAt
	}
	if !made.IsZero() {
		madeAt = made
	}
	const samePull = `(merge_number is not distinct from $2 and lower(merge_repo) is not distinct from lower(nullif($6::text, '')))`
	const keepHead = `merge_head_confirmed and ` + samePull
	confirmed := merge.HeadConfirmed && merge.Head != "" && merge.Repo != ""
	tag, err := tx.Exec(ctx, `update issues set merge_number = $2,
		merge_head = case when `+keepHead+` then merge_head else nullif($3::text, '') end,
		merge_head_confirmed = (`+keepHead+`) or $9::boolean,
		merge_sha = case when `+samePull+` and (merge_head_confirmed or $9::boolean)
			then coalesce(nullif(merge_sha, ''), nullif($4::text, '')) else nullif($4::text, '') end,
		merge_base = nullif($5::text, ''), merge_repo = nullif($6::text, ''), merged_at = $7::timestamptz
		where key = $1 and (not `+samePull+` or not (merge_head_confirmed or $9::boolean)
			or ((nullif(merge_sha, '') is null or $4::text = '' or lower(merge_sha) = lower($4::text))
				and (not (merge_head_confirmed and $9::boolean) or lower(merge_head) = lower($3::text))))
			and (merge_number is null or ($7::timestamptz is not null and (merged_at is null or merged_at < $7::timestamptz))
			or ((merge_number is distinct from $2 or lower(merge_repo) is distinct from lower(nullif($6::text, '')))
				and ($8::timestamptz is null or merged_at is null or merged_at <= $8::timestamptz)
				and exists (select 1 from pull_requests p
				where p.issue = $1 and p.number = $2 and lower(p.repo) = lower($6::text) and p.state = 'merged')))`,
		issue, merge.Number, merge.Head, merge.SHA, merge.Base, merge.Repo, mergedAt, madeAt, confirmed)
	if err != nil {
		return false, fmt.Errorf("record the merge of %s: %w", issue, err)
	}
	if tag.RowsAffected() == 1 {
		noteIssueWrite(ctx, issue)
		return true, nil
	}
	if confirmed {
		_, written, err := s.completeMergeSnapshot(ctx, tx, issue, merge)
		if err != nil || written {
			return written, err
		}
	}
	var recorded bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, issue).Scan(&recorded); err != nil {
		return false, fmt.Errorf("record the merge of %s: %w", issue, err)
	}
	if !recorded {
		return false, fmt.Errorf("record the merge of %s: the issue has no record", issue)
	}
	return false, nil
}

func (s *Postgres) PutNextChangeStart(ctx context.Context, tx pgx.Tx, issue string, start Merge) error {
	tag, err := tx.Exec(ctx, `update issues set next_change_start_number = nullif($2::integer, 0),
		next_change_start_base = case when $2::integer > 0 then nullif($3::text, '') end,
		next_change_start_head = case when $2::integer > 0 then nullif($4::text, '') end
		where key = $1`, issue, start.Number, start.Base, start.Head)
	if err != nil {
		return fmt.Errorf("record the merge %s's next change starts from: %w", issue, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("record the merge %s's next change starts from: the issue has no record", issue)
	}
	noteIssueWrite(ctx, issue)
	return nil
}

func (s *Postgres) FillNextChangeStartHead(ctx context.Context, tx pgx.Tx, issue string, number int, head string) (bool, error) {
	if head == "" || number < 1 {
		return false, fmt.Errorf("record the merged head of %s's pull request #%d: a head is the final head of a pull request that merged", issue, number)
	}
	tag, err := tx.Exec(ctx, `update issues set next_change_start_head = $3 where key = $1 and next_change_start_number = $2 and next_change_start_head is null`,
		issue, number, head)
	if err != nil {
		return false, fmt.Errorf("record the merged head of %s's pull request #%d: %w", issue, number, err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	noteIssueWrite(ctx, issue)
	return true, nil
}

func (s *Postgres) CompleteMergeSnapshot(ctx context.Context, tx pgx.Tx, issue string, merge Merge) (Merge, bool, error) {
	return s.completeMergeSnapshot(ctx, tx, issue, merge)
}

func (s *Postgres) CompleteMergeSnapshotFromGitHub(ctx context.Context, tx pgx.Tx, issue string, merge Merge) (Merge, bool, error) {
	return s.completeMergeSnapshot(ctx, tx, issue, merge)
}

func (s *Postgres) completeMergeSnapshot(ctx context.Context, tx pgx.Tx, issue string, merge Merge) (Merge, bool, error) {
	if merge.Number < 1 {
		return Merge{}, false, fmt.Errorf("complete the merge snapshot of %s: a merge names the pull request that merged", issue)
	}
	var mergedAt any
	if !merge.MergedAt.IsZero() {
		mergedAt = merge.MergedAt
	}
	confirmed := merge.HeadConfirmed && merge.Head != "" && merge.Repo != ""
	var (
		stored   Merge
		storedAt *time.Time
	)
	err := tx.QueryRow(ctx, `update issues set merge_number = coalesce(merge_number, $2),
		merge_head = case when $8::boolean and not merge_head_confirmed then $3::text
			else coalesce(nullif(merge_head, ''), nullif($3::text, '')) end,
		merge_head_confirmed = merge_head_confirmed or $8::boolean,
		merge_sha = coalesce(nullif(merge_sha, ''), nullif($4::text, '')),
		merge_base = coalesce(nullif(merge_base, ''), nullif($5::text, '')), merge_repo = coalesce(nullif(merge_repo, ''), nullif($6::text, '')),
		merged_at = coalesce(merged_at, $7::timestamptz)
		where key = $1 and (merge_number is null or (merge_number = $2
			and ($6::text <> '' and lower($6::text) = lower(coalesce(nullif(merge_repo, ''), nullif(github_repo, ''), nullif(repo, ''), $6::text)))
			and (nullif(merge_sha, '') is null or $4::text = '' or lower(merge_sha) = lower($4::text))
			and (not (merge_head_confirmed and $8::boolean) or lower(merge_head) = lower($3::text))))
			and (merge_number is null or ($8::boolean and not merge_head_confirmed)
				or (nullif(merge_head, '') is null and $3::text <> '') or (nullif(merge_sha, '') is null and $4::text <> '')
				or (nullif(merge_base, '') is null and $5::text <> '') or (nullif(merge_repo, '') is null and $6::text <> '')
				or (merged_at is null and $7::timestamptz is not null))
		returning coalesce(merge_number, 0), coalesce(merge_head, ''), merge_head_confirmed, coalesce(merge_sha, ''),
			coalesce(merge_base, ''), coalesce(merge_repo, ''), merged_at`,
		issue, merge.Number, merge.Head, merge.SHA, merge.Base, merge.Repo, mergedAt, confirmed).
		Scan(&stored.Number, &stored.Head, &stored.HeadConfirmed, &stored.SHA, &stored.Base, &stored.Repo, &storedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Merge{}, false, nil
	}
	if err != nil {
		return Merge{}, false, fmt.Errorf("complete the merge snapshot of %s from pull request #%d: %w", issue, merge.Number, err)
	}
	stored.MergedAt = utcOrZero(storedAt)
	if _, err := s.ConsumeNeverMergedConfirmation(ctx, tx, issue); err != nil {
		return Merge{}, false, fmt.Errorf("complete the merge snapshot of %s from pull request #%d: %w", issue, merge.Number, err)
	}
	noteIssueWrite(ctx, issue)
	return stored, true, nil
}

func (s *Postgres) ConfirmNeverMerged(ctx context.Context, tx pgx.Tx, key string) error {
	tag, err := tx.Exec(ctx, `update issues set never_merged_confirmed = true where key = $1`, key)
	if err != nil {
		return fmt.Errorf("confirm that the work of %s never merged: %w", key, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("confirm that the work of %s never merged: the issue has no record", key)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) ConsumeNeverMergedConfirmation(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	tag, err := tx.Exec(ctx, `update issues set never_merged_confirmed = false where key = $1 and never_merged_confirmed`, key)
	if err != nil {
		return false, fmt.Errorf("take the never-merged confirmation of %s: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() == 1, nil
}
