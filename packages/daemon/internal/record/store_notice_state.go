package record

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

const (
	noticeCoreName    = "notice"
	noticeIDPrefix    = "outbox/"
	raisedNoticeIDs   = `core.state->'raised'`
	insertNoticeState = `insert into core_obligation_tables(core, project, state) `
	keepNoticeState   = ` on conflict (core, project) do nothing`
)

// NoticeRaises is the part of the persisted notice runner state that outbox drops read.
type NoticeRaises struct {
	Raised []string `json:"raised,omitempty"`
}

// NoticeID names the notice carried by row in the core's persisted state.
func NoticeID(row int64) string { return noticeIDPrefix + strconv.FormatInt(row, 10) }

// NoticeOutboxRow returns the carrier row named by a notice core ID.
func NoticeOutboxRow(id string) (int64, bool) {
	text, ok := strings.CutPrefix(id, noticeIDPrefix)
	if !ok {
		return 0, false
	}
	row, err := strconv.ParseInt(text, 10, 64)
	return row, err == nil
}

// LockNoticeState initializes and locks the project state until tx ends. A drop takes a
// share lock on the same row before it decides whether an outbox row has been raised.
func LockNoticeState(ctx context.Context, tx pgx.Tx, project string) ([]byte, error) {
	if _, err := tx.Exec(ctx, insertNoticeState+`values ($1, $2, '{}'::jsonb)`+keepNoticeState, noticeCoreName, project); err != nil {
		return nil, fmt.Errorf("create the notice state of %s: %w", project, err)
	}
	var body []byte
	if err := tx.QueryRow(ctx, `select state from core_obligation_tables where core = $1 and project = $2 for update`,
		noticeCoreName, project).Scan(&body); err != nil {
		return nil, fmt.Errorf("lock the notice state of %s: %w", project, err)
	}
	return body, nil
}

// SaveNoticeState writes the state protected by this transaction's LockNoticeState.
func SaveNoticeState(ctx context.Context, tx pgx.Tx, project string, body []byte, now int64) error {
	if _, err := tx.Exec(ctx, `update core_obligation_tables set state = $3, now = $4 where core = $1 and project = $2`,
		noticeCoreName, project, body, now); err != nil {
		return fmt.Errorf("save the notice state of %s: %w", project, err)
	}
	return nil
}

// NoticeRaised reports whether the project state has raised this carrier row.
func NoticeRaised(ctx context.Context, tx pgx.Tx, project string, row int64) (bool, error) {
	var raised bool
	err := tx.QueryRow(ctx, `select exists (select 1 from core_obligation_tables core
		where core.core = $1 and core.project = $2 and `+raisedNoticeIDs+` ? $3)`, noticeCoreName, project, NoticeID(row)).Scan(&raised)
	if err != nil {
		return false, fmt.Errorf("read whether the notice of row %d was raised: %w", row, err)
	}
	return raised, nil
}

// lockNoticeDrops takes the share lock before a drop checks which notice rows have been raised.
// Initialize the state even if the first raise has not committed, so the first drop cannot miss it.
func lockNoticeDrops(ctx context.Context, tx pgx.Tx, issue string, ids []int64) error {
	const projects = `select distinct project from outbox where
		(id = any($1) or ($2 <> '' and issue = $2 and kind = 'notice' and payload->>'kind' = 'catch-up'))
		and kind in ('notice','controller_notice','role_message','phase_ended','hook_prompt','cap_prompt','update_ask','merge_forward','merge_queue_removal')`
	if _, err := tx.Exec(ctx, insertNoticeState+`select $3, project, '{}'::jsonb from (`+projects+`) p order by project`+keepNoticeState,
		ids, issue, noticeCoreName); err != nil {
		return fmt.Errorf("initialize notice state before dropping rows: %w", err)
	}
	if _, err := tx.Exec(ctx, `select 1 from core_obligation_tables where core = $3
		and project in (`+projects+`) order by project for share`, ids, issue, noticeCoreName); err != nil {
		return fmt.Errorf("lock notice raises before dropping rows: %w", err)
	}
	return nil
}

const notNoticeRaised = `not exists (select 1 from core_obligation_tables core
	where core.core = '` + noticeCoreName + `' and core.project = outbox.project
	and ` + raisedNoticeIDs + ` ? ('` + noticeIDPrefix + `' || outbox.id))`

// NoticeOutboxRows returns the extant carriers of ids, with the fields used to make them due.
func NoticeOutboxRows(ctx context.Context, tx pgx.Tx, ids []int64) (map[int64]OutboxRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select id, kind, issue, next_at from outbox where id = any($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the rows of the notices the core holds: %w", err)
	}
	defer rows.Close()
	held := make(map[int64]OutboxRow, len(ids))
	for rows.Next() {
		var row OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.NextAt); err != nil {
			return nil, fmt.Errorf("read a row the notice core holds: %w", err)
		}
		held[row.ID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the rows of the notices the core holds: %w", err)
	}
	return held, nil
}
