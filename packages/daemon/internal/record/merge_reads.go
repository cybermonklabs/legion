package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

type PendingMergeRead struct {
	ID   int64
	Read MergeRead
}

func (s *Postgres) PendingMergeRead(ctx context.Context, tx pgx.Tx, issue string) (*PendingMergeRead, error) {
	var id int64
	var payload []byte
	err := tx.QueryRow(ctx, `select id, payload from outbox where issue = $1 and kind = $2 order by id limit 1 for update`,
		issue, string(OutboxKindMergeRead)).Scan(&id, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the merge read of %s: %w", issue, err)
	}
	var read MergeRead
	if err := json.Unmarshal(payload, &read); err != nil {
		return nil, fmt.Errorf("decode the merge read of %s: %w", issue, err)
	}
	return &PendingMergeRead{ID: id, Read: read}, nil
}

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

func (s *Postgres) TakeOverMergeRead(ctx context.Context, tx pgx.Tx, issue string, requester claim.Role, request, person string) error {
	_, err := tx.Exec(ctx, `update outbox set payload = (payload - 'person') || jsonb_build_object('requester', $3::text, 'request', $4::text)
			|| case when $5::text = '' then '{}'::jsonb else jsonb_build_object('person', $5::text) end
		where issue = $1 and kind = $2`, issue, string(OutboxKindMergeRead), string(requester), request, person)
	if err != nil {
		return fmt.Errorf("write the later request of %s over its merge read: %w", issue, err)
	}
	return nil
}

func (s *Postgres) RefreshMergeRead(ctx context.Context, tx pgx.Tx, issue string, now time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{progress}', coalesce(payload->'progress', '{}'::jsonb)
			|| jsonb_build_object('refreshes', coalesce((payload->'progress'->>'refreshes')::int, 0) + 1)),
		next_at = least(next_at, $3) where issue = $1 and kind = $2`, issue, string(OutboxKindMergeRead), now)
	if err != nil {
		return false, fmt.Errorf("ask the merge read of %s to read its links again: %w", issue, err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *Postgres) CancelMergeRead(ctx context.Context, tx pgx.Tx, issue string) error {
	if _, err := tx.Exec(ctx, `delete from outbox where issue = $1 and kind = $2`, issue, string(OutboxKindMergeRead)); err != nil {
		return fmt.Errorf("cancel the merge read of %s: %w", issue, err)
	}
	return nil
}

func (s *Postgres) UnreadMergeReads(ctx context.Context, tx pgx.Tx, project string) ([]PendingMergeRead, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select id, payload from outbox where kind = $1 and project = $2
		and payload->'progress'->>'state' = any($3) order by issue, id`,
		string(OutboxKindMergeRead), project, []string{MergeReadStateUnread, MergeReadStateStopped})
	if err != nil {
		return nil, fmt.Errorf("read the unread merge reads of %s: %w", project, err)
	}
	defer rows.Close()
	var reads []PendingMergeRead
	for rows.Next() {
		var pending PendingMergeRead
		var payload []byte
		if err := rows.Scan(&pending.ID, &payload); err != nil {
			return nil, fmt.Errorf("read the unread merge reads of %s: %w", project, err)
		}
		if err := json.Unmarshal(payload, &pending.Read); err != nil {
			return nil, fmt.Errorf("decode merge read row %d: %w", pending.ID, err)
		}
		reads = append(reads, pending)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the unread merge reads of %s: %w", project, err)
	}
	return reads, nil
}

func (s *Postgres) MarkMergeUnreadTold(ctx context.Context, tx pgx.Tx, id int64, at time.Time) error {
	if _, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{toldAt}', to_jsonb($2::timestamptz)) where id = $1`, id, at.UTC()); err != nil {
		return fmt.Errorf("mark the controller told of merge read row %d: %w", id, err)
	}
	return nil
}
