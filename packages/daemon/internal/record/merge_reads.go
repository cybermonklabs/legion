package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/outboxread"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// PendingMergeRead is a request for new work that waits for its merge read: the standing
// merge_read row of its issue (MergeRead) with the row's outbox id. Unreadable is why this build
// cannot read the row, and nil where it reads it; Read is then zero, and the row still stands.
type PendingMergeRead struct {
	ID         int64
	Read       MergeRead
	Unreadable *Unreadable
}

// PendingMergeRead is issue's standing merge_read row, locked until the transaction ends, and nil
// where none stands. One stands for an issue at a time (QueueMergeRead). A row this build cannot
// read stands all the same, with its verdict (PendingMergeRead.Unreadable), so no second row is
// queued beside it.
func (s *Postgres) PendingMergeRead(ctx context.Context, tx pgx.Tx, issue string) (*PendingMergeRead, error) {
	row := OutboxRow{Kind: OutboxKindMergeRead, Issue: issue}
	var payload []byte
	err := tx.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = $2 order by id limit 1 for update`,
		issue, string(OutboxKindMergeRead)).Scan(&row.ID, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the merge read of %s: %w", issue, err)
	}
	row.Payload = payload
	decoded, unreadable := DecodeOutboxPayload(row)
	if unreadable != nil {
		return &PendingMergeRead{ID: row.ID, Unreadable: unreadable}, nil
	}
	return &PendingMergeRead{ID: row.ID, Read: decoded.(MergeRead)}, nil
}

// QueueMergeRead queues read as its issue's one merge_read row, due at now, where none stands, and
// answers whether it queued one. A row that stands is left as it is: a later request reaches it
// through TakeOverMergeRead alone.
func (s *Postgres) QueueMergeRead(ctx context.Context, tx pgx.Tx, read MergeRead, now time.Time) (bool, error) {
	pending, err := s.PendingMergeRead(ctx, tx, read.Issue)
	if err != nil || pending != nil {
		return false, err
	}
	row, err := NewOutboxRow(read.Issue, read, now)
	if err != nil {
		return false, fmt.Errorf("queue the merge read of %s: %w", read.Issue, err)
	}
	if err := s.Enqueue(ctx, tx, row); err != nil {
		return false, err
	}
	return true, nil
}

const mergeReadOfIssue = `issue = $1 and kind = $2`

var takeOverMergeReadSQL builtSQL = `update outbox set payload = (payload - 'person') || jsonb_build_object('requester', $3::text, 'request', $4::text)
			|| case when $5::text = '' then '{}'::jsonb else jsonb_build_object('person', $5::text) end
		where ` + mergeReadOfIssue + ` and outbox.id = any($6) and ` + outboxReadable

// TakeOverMergeRead writes requester, request and person over the asker, the text and the person
// of issue's standing merge_read row, so a later request takes over the one that waits. An empty
// person takes the row's person off, as the payload names none then (MergeRead.Person). It writes
// those fields alone, so the executor's saved progress stays as the executor left it, and the
// apply of the read's fact reads who asked from the row as it stands then. Its caller has read that
// the row stands, and judges whose request may take it over. A row this build cannot read
// (outboxread.LockReadable) is left as it is.
func (s *Postgres) TakeOverMergeRead(ctx context.Context, tx pgx.Tx, issue string, requester claim.Role, request, person string) error {
	locked, err := outboxread.LockReadable(ctx, tx, mergeReadOfIssue, issue, string(OutboxKindMergeRead))
	if err != nil {
		return fmt.Errorf("write the later request of %s over its merge read: %w", issue, err)
	}
	_, err = tx.Exec(ctx, string(takeOverMergeReadSQL),
		issue, string(OutboxKindMergeRead), string(requester), request, person, locked.IDs)
	if err != nil {
		return fmt.Errorf("write the later request of %s over its merge read: %w", issue, err)
	}
	return nil
}

var refreshMergeReadSQL builtSQL = `update outbox set payload = jsonb_set(payload, '{progress}', coalesce(payload->'progress', '{}'::jsonb)
			|| jsonb_build_object('refreshes', case
				when payload->'progress'->>'refreshes' is null then 1
				when pg_input_is_valid(payload->'progress'->>'refreshes', 'bigint')
					then (payload->'progress'->>'refreshes')::bigint + 1
			end)),
		next_at = least(next_at, $3) where ` + mergeReadOfIssue + ` and outbox.id = any($4) and ` + outboxReadable

// RefreshMergeRead asks issue's standing merge_read row for one more read of the issue's links
// (MergeReadProgress.Refreshes, counted up by one) and makes it due at now, and answers whether one
// stood. A new observation of the issue is what asks it: a link may have come with it. Each ask is
// counted, so one made while a links read runs outlives that read's save. A row this build cannot
// read (outboxread.LockReadable) is left as it is, and answers false.
func (s *Postgres) RefreshMergeRead(ctx context.Context, tx pgx.Tx, issue string, now time.Time) (bool, error) {
	locked, err := outboxread.LockReadable(ctx, tx, mergeReadOfIssue, issue, string(OutboxKindMergeRead))
	if err != nil {
		return false, fmt.Errorf("ask the merge read of %s to read its links again: %w", issue, err)
	}
	tag, err := tx.Exec(ctx, string(refreshMergeReadSQL),
		issue, string(OutboxKindMergeRead), now, locked.IDs)
	if err != nil {
		return false, fmt.Errorf("ask the merge read of %s to read its links again: %w", issue, err)
	}
	return tag.RowsAffected() > 0, nil
}

var cancelMergeReadSQL builtSQL = `delete from outbox where ` + mergeReadOfIssue + ` and outbox.id = any($3) and ` + outboxReadable

// CancelMergeRead deletes issue's standing merge_read row, where one stands: the request it waited
// for is over. A row this build cannot read (outboxread.LockReadable) is left as it is.
func (s *Postgres) CancelMergeRead(ctx context.Context, tx pgx.Tx, issue string) error {
	locked, err := outboxread.LockReadable(ctx, tx, mergeReadOfIssue, issue, string(OutboxKindMergeRead))
	if err != nil {
		return fmt.Errorf("cancel the merge read of %s: %w", issue, err)
	}
	if _, err := tx.Exec(ctx, string(cancelMergeReadSQL),
		issue, string(OutboxKindMergeRead), locked.IDs); err != nil {
		return fmt.Errorf("cancel the merge read of %s: %w", issue, err)
	}
	return nil
}

// UnreadMergeReads is each standing merge_read row of project whose read ended with no answering
// candidate or stopped after its third failed attempt (MergeReadStateUnread, MergeReadStateStopped),
// by issue. A row this build cannot read is left out: its controller is told of no read it cannot
// state, and the row stays as it stands.
func (s *Postgres) UnreadMergeReads(ctx context.Context, tx pgx.Tx, project string) ([]PendingMergeRead, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select id, issue, payload from outbox where kind = $1 and project = $2
		and payload->'progress'->>'state' = any($3) order by issue, id`,
		string(OutboxKindMergeRead), project, []string{MergeReadStateUnread, MergeReadStateStopped})
	if err != nil {
		return nil, fmt.Errorf("read the unread merge reads of %s: %w", project, err)
	}
	defer rows.Close()
	var reads []PendingMergeRead
	for rows.Next() {
		row := OutboxRow{Kind: OutboxKindMergeRead}
		var payload []byte
		if err := rows.Scan(&row.ID, &row.Issue, &payload); err != nil {
			return nil, fmt.Errorf("read the unread merge reads of %s: %w", project, err)
		}
		row.Payload = payload
		decoded, unreadable := DecodeOutboxPayload(row)
		if unreadable != nil {
			continue
		}
		reads = append(reads, PendingMergeRead{ID: row.ID, Read: decoded.(MergeRead)})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the unread merge reads of %s: %w", project, err)
	}
	return reads, nil
}

var markMergeUnreadToldSQL builtSQL = `update outbox set payload = jsonb_set(payload, '{toldAt}', to_jsonb($2::timestamptz))
		where id = $1 and outbox.id = any($3) and ` + outboxReadable

// MarkMergeUnreadTold records at as the moment the controller was last told of merge_read row
// id's empty read (MergeRead.ToldAt), writing that one field. A row this build cannot read
// (outboxread.LockReadable) is left as it is.
func (s *Postgres) MarkMergeUnreadTold(ctx context.Context, tx pgx.Tx, id int64, at time.Time) error {
	locked, err := outboxread.LockReadable(ctx, tx, `id = $1`, id)
	if err != nil {
		return fmt.Errorf("mark the controller told of merge read row %d: %w", id, err)
	}
	if _, err := tx.Exec(ctx, string(markMergeUnreadToldSQL), id, at.UTC(), locked.IDs); err != nil {
		return fmt.Errorf("mark the controller told of merge read row %d: %w", id, err)
	}
	return nil
}
