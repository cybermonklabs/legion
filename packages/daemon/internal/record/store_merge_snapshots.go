package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// PutMergeSnapshot writes merge on issue's row where no snapshot stands or merge is the later one,
// in one statement that reads the stored snapshot under the row's lock: a known merged_at later
// than the stored one, or than a stored one nobody read, replaces it, and an older or an unknown
// one never replaces a snapshot that stands — save one case. A merge whose own pull request row is
// one of the issue's rows, in state merged, replaces a snapshot of another pull request whatever
// its time: every clear deletes the rows of the generation it leaves (clearPullRequests), so only
// the current generation's pull requests have such a row. The issue's own merge, whose report may
// name no merged_at, is written so at its report, and the merge of the issue's set that its checks
// read, a linked pull request's included, at the move of the issue's merge into verifying
// (workflow's keepMergeOfRun). Of a planned run's task pull requests,
// callers give only the merge task's merge (StoredPlan.MergingTask); a sibling task's externally
// merged pull request is no merge of the issue. A clear can delete several merged rows of
// an issue at once, each standing until the delete, so it saves the merge of one alone, by a rule
// that no read order changes (clearPullRequests), and its save is held to one more term
// (putMergeSnapshot): it replaces a snapshot of another pull request only where the stored
// merged_at is unknown or no later than the moment GitHub made the merge the clear keeps
// (MergeMadeAt), so a clear never moves the snapshot from a later merge back to an earlier one,
// whatever rows it deletes (a snapshot can name a merge whose row an earlier clear deleted). The
// row is matched by the issue, the repository and the number, the key of a pull request, the
// repository without case: one number names a pull request in each repository of the issue's set.
// Under a configured rename the merge names the
// repository as its report spells it, and where the row keeps the other spelling the row does not
// match, and the time alone decides. A snapshot of another pull request is one of another number or
// repository; a snapshot of that same pull request is kept unless the merge carries a known
// merged_at that fills a missing time or is later, so a clear's save of its merged row — which
// reads the row's merged_at, and saves no time when the row holds none — never erases the time the
// merge's own report gave. It answers whether it wrote the snapshot, and refuses an issue with no
// record: false is a snapshot the stored one refuses, which leaves the snapshot as it stands. The
// snapshot is a field of the
// issue's record (Issue.Merge), so a written one keeps the issue among those its transaction wrote
// (noteIssueWrite), as a write of the record does (PutStanding), and a refused one names no issue.
// Taking a standing never-merged confirmation is a write too, made whether or not the snapshot
// changes, so either sets the mark that runs the admission pass (RecordsWritten).
func (s *Postgres) PutMergeSnapshot(ctx context.Context, tx pgx.Tx, issue string, merge Merge) (bool, error) {
	return s.putMergeSnapshot(ctx, tx, issue, merge, time.Time{})
}

// putMergeSnapshot is PutMergeSnapshot, its one case held, where made is not zero, to a stored
// snapshot whose merged_at is unknown or no later than made: a clear's save (clearPullRequests),
// made being the moment GitHub made the merge it keeps (MergeMadeAt). Zero holds nothing more, as
// every other writer's merge, whose report may name no time, replaces a snapshot of another pull
// request whatever its time.
func (s *Postgres) putMergeSnapshot(ctx context.Context, tx pgx.Tx, issue string, merge Merge, made time.Time) (bool, error) {
	if !merge.Merged() {
		return false, fmt.Errorf("record the merge of %s: a merge names the pull request that merged", issue)
	}
	// A merge is positive evidence, and positive evidence wins over a person's confirmation that
	// the work never merged: the confirmation goes, whether or not this merge replaces the stored
	// one.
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
		merge_base = nullif($5::text, ''), merge_repo = nullif($6::text, ''), merged_at = $7::timestamptz
		where key = $1 and (merge_number is null or ($7::timestamptz is not null and (merged_at is null or merged_at < $7::timestamptz))
			or ((merge_number is distinct from $2 or lower(merge_repo) is distinct from lower(nullif($6::text, '')))
				and ($8::timestamptz is null or merged_at is null or merged_at <= $8::timestamptz)
				and exists (select 1 from pull_requests p
				where p.issue = $1 and p.number = $2 and lower(p.repo) = lower($6::text) and p.state = 'merged')))`,
		issue, merge.Number, merge.Head, merge.SHA, merge.Base, merge.Repo, mergedAt, madeAt)
	if err != nil {
		return false, fmt.Errorf("record the merge of %s: %w", issue, err)
	}
	if tag.RowsAffected() == 1 {
		noteIssueWrite(ctx, issue)
		noteIssueRecords(ctx, issue)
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

// PutNextChangeStart sets the merge issue's next change starts its branch from
// (next_change_start_number, _base and _head) to start on issue's row, in one statement, whole: a
// start whose number is 0 names no merge and writes null into all three columns, and an empty base
// or head writes null into its own, as PutStanding's insert writes them. It is the one writer that
// replaces them on a recorded issue (workflow's StartNextChange): PutStanding's update names none of
// them, so a copy of the issue read before this write, or before FillNextChangeStartHead filled the
// head, never writes them back. No other column moves. It refuses an issue with no record. The
// columns are no observed columns (observedIssueColumns), so the write queues no state change, and
// a written start merge keeps the issue among those its transaction wrote (noteIssueWrite), as a
// write of the record does (PutStanding).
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
	noteIssueRecords(ctx, issue)
	return nil
}

// FillNextChangeStartHead sets next_change_start_head to head on issue's row, in one statement,
// only where the merge the row's next change starts its branch from names pull request number
// (next_change_start_number) and no head (next_change_start_head is null), and answers whether it
// wrote. head is what a read of that pull request answered, so it is the head of that pull request
// alone: a start merge whose number changed since the read is of another pull request, whose head
// it is not, and a start merge that names a head holds what its merge gave, which a read made later
// does not replace. The statement takes the row's lock and tests the guard on the row as it stands
// then, so a start written after the read (PutNextChangeStart), or a fill that ran first, wins over
// it. No other column moves. The fill runs on the supervise lane (internal/daemon's
// startMergedHead), outside the lock a fact's PutStanding holds, and PutStanding's update names none of
// the start merge's columns, so a copy of the issue a fact read before the fill never writes the
// head away. An empty head or a number below 1 names no head of a merge, and is refused before
// anything is written. A written head keeps the issue among those its transaction wrote
// (noteIssueWrite); false, which an issue with no start merge or no record answers as well, names
// no issue.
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
	noteIssueRecords(ctx, issue)
	return true, nil
}

// CompleteMergeSnapshot fills, on issue's row and in one statement, each snapshot column that is
// null with merge's value of it (an empty string or a zero time is no value), and leaves each
// column that holds a value as it stands, and answers the snapshot as the row holds it after the
// write and whether it wrote. merge is one pull request's merge, read from its merged row or from
// GitHub, so it writes only where the row's snapshot names no pull request (merge_number is
// null), which it then names merge's, or names merge's number: a snapshot of another pull request
// is of another merge, whose fields merge's are not. It compares no repository: the caller holds
// merge to the snapshot's pull request by its repository under the configured renames (workflow's
// snapshotNames), which no comparison of two names here sees, since the snapshot keeps the
// spelling the merge's report or GitHub's read gave and the row its own. The statement takes the
// row's lock and tests both guards on the row as it stands then, so a merge written since the
// caller's read, or a fill that ran first, wins over it, and it matches no row where no column
// would gain a value, so a statement that would change nothing writes nothing. It always names
// merge_number when it writes, so the table's CHECK (issues_merge_snapshot_check) holds. A number
// below 1 names no pull request, and is refused before anything is written. A write is positive
// evidence of a merge, as PutMergeSnapshot's is, so it takes a standing never-merged confirmation
// (ConsumeNeverMergedConfirmation) and keeps the issue among those its transaction wrote
// (noteIssueWrite); false, which an issue with no record answers as well, answers the zero Merge,
// names no issue and takes nothing.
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
		merged_at = coalesce(merged_at, $7::timestamptz)
		where key = $1 and (merge_number is null or merge_number = $2)
			and (merge_number is null or (merge_head is null and $3::text <> '') or (merge_sha is null and $4::text <> '')
				or (merge_base is null and $5::text <> '') or (merge_repo is null and $6::text <> '')
				or (merged_at is null and $7::timestamptz is not null))
		returning coalesce(merge_number, 0), coalesce(merge_head, ''), coalesce(merge_sha, ''), coalesce(merge_base, ''),
			coalesce(merge_repo, ''), merged_at`,
		issue, merge.Number, merge.Head, merge.SHA, merge.Base, merge.Repo, mergedAt).
		Scan(&stored.Number, &stored.Head, &stored.SHA, &stored.Base, &stored.Repo, &storedAt)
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
	noteIssueRecords(ctx, issue)
	return stored, true, nil
}

// ConfirmNeverMerged records, on issue key's row, that a person confirmed its work never merged
// (issues.never_merged_confirmed), and refuses a key the record holds no issue of.
func (s *Postgres) ConfirmNeverMerged(ctx context.Context, tx pgx.Tx, key string) error {
	tag, err := tx.Exec(ctx, `update issues set never_merged_confirmed = true where key = $1`, key)
	if err != nil {
		return fmt.Errorf("confirm that the work of %s never merged: %w", key, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("confirm that the work of %s never merged: the issue has no record", key)
	}
	noteIssueRecordRowsWritten(ctx, tag, key)
	return nil
}

// ConsumeNeverMergedConfirmation takes issue key's confirmation that its work never merged, in one
// statement, and answers whether one stood: the statement that finds it true sets it false, so a
// confirmation set once is taken once. PutMergeSnapshot, a CompleteMergeSnapshot that writes and
// every clear of a generation take it as well, and PutStanding keeps it.
func (s *Postgres) ConsumeNeverMergedConfirmation(ctx context.Context, tx pgx.Tx, key string) (bool, error) {
	tag, err := tx.Exec(ctx, `update issues set never_merged_confirmed = false where key = $1 and never_merged_confirmed`, key)
	if err != nil {
		return false, fmt.Errorf("take the never-merged confirmation of %s: %w", key, err)
	}
	noteIssueRecordRowsWritten(ctx, tag, key)
	return tag.RowsAffected() == 1, nil
}
