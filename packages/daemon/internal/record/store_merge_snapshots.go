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
	tag, err := tx.Exec(ctx, `update issues set merge_number = $2, merge_head = nullif($3::text, ''), merge_sha = nullif($4::text, ''),
		merge_base = nullif($5::text, ''), merge_repo = nullif($6::text, ''), merged_at = $7::timestamptz,
		merge_repository_id = case
			when merge_number = $2 and (merge_repo is null or lower(merge_repo) = lower($6))
				then case when merge_repository_id = $9 then merge_repository_id end
			else nullif($9::bigint, 0)
		end, merge_repository_identity_write = case when $9::bigint > 0 then gen_random_uuid() end
		where key = $1 and (merge_number is null or ($7::timestamptz is not null and (merged_at is null or merged_at < $7::timestamptz))
			or ((merge_number is distinct from $2 or lower(merge_repo) is distinct from lower(nullif($6::text, '')))
				and ($8::timestamptz is null or merged_at is null or merged_at <= $8::timestamptz)
				and exists (select 1 from pull_requests p
				where p.issue = $1 and p.number = $2 and lower(p.repo) = lower($6::text) and p.state = 'merged')))`,
		issue, merge.Number, merge.Head, merge.SHA, merge.Base, merge.Repo, mergedAt, madeAt, max(merge.RepositoryID, 0))
	if err != nil {
		return false, fmt.Errorf("record the merge of %s: %w", issue, err)
	}
	if tag.RowsAffected() == 1 {
		noteIssueWrite(ctx, issue)
		return true, nil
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
	if merge.Number < 1 {
		return Merge{}, false, fmt.Errorf("complete the merge snapshot of %s: a merge names the pull request that merged", issue)
	}
	var mergedAt any
	if !merge.MergedAt.IsZero() {
		mergedAt = merge.MergedAt
	}
	var (
		stored   Merge
		storedAt *time.Time
	)
	err := tx.QueryRow(ctx, `update issues set merge_number = coalesce(merge_number, $2),
		merge_head = coalesce(merge_head, nullif($3::text, '')), merge_sha = coalesce(merge_sha, nullif($4::text, '')),
		merge_base = coalesce(merge_base, nullif($5::text, '')), merge_repo = coalesce(merge_repo, nullif($6::text, '')),
		merged_at = coalesce(merged_at, $7::timestamptz),
		merge_repository_id = case when merge_number is null then nullif($8::bigint, 0)
			when merge_repository_id = $8 then merge_repository_id end,
		merge_repository_identity_write = case when $8::bigint > 0 then gen_random_uuid() end
		where key = $1 and (merge_number is null or merge_number = $2)
			and (merge_number is null or (merge_head is null and $3::text <> '') or (merge_sha is null and $4::text <> '')
				or (merge_base is null and $5::text <> '') or (merge_repo is null and $6::text <> '')
				or (merged_at is null and $7::timestamptz is not null))
		returning coalesce(merge_number, 0), coalesce(merge_head, ''), coalesce(merge_sha, ''), coalesce(merge_base, ''),
			coalesce(merge_repo, ''), merged_at, coalesce(merge_repository_id, 0)`,
		issue, merge.Number, merge.Head, merge.SHA, merge.Base, merge.Repo, mergedAt, max(merge.RepositoryID, 0)).
		Scan(&stored.Number, &stored.Head, &stored.SHA, &stored.Base, &stored.Repo, &storedAt, &stored.RepositoryID)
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
