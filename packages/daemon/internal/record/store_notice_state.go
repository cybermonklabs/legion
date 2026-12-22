package record

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store/raises"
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

// ReadNoticeState is the project's notice state as tx reads it, without its lock, and nil where the
// project has none: a read that decides nothing the core does, as the daemon's drain at its stop
// reads which raises still owe the core an effect.
func ReadNoticeState(ctx context.Context, tx pgx.Tx, project string) ([]byte, error) {
	var body []byte
	err := tx.QueryRow(ctx, `select state from core_obligation_tables where core = $1 and project = $2`,
		noticeCoreName, project).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the notice state of %s: %w", project, err)
	}
	return body, nil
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

// lockNoticeDrops takes the share lock before a drop checks which notice raises have been raised.
// Initialize the state even if the first raise has not committed, so the first drop cannot miss it.
func lockNoticeDrops(ctx context.Context, tx pgx.Tx, issue string, ids []int64) error {
	const projects = `select distinct project from message_raises where
		id = any($1) or ($2 <> '' and issue = $2 and kind = 'notice' and sub_kind = 'catch-up')`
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

// notRaisedNotice is the predicate, over a row of table (outbox or message_raises), that the notice
// core has not raised the notice of the row's id.
func notRaisedNotice(table string) string {
	return `not exists (select 1 from core_obligation_tables core
	where core.core = '` + noticeCoreName + `' and core.project = ` + table + `.project
	and ` + raisedNoticeIDs + ` ? ('` + noticeIDPrefix + `' || ` + table + `.id))`
}

// NoticeOutboxRows returns the raises of ids still standing, with the fields used to make them due:
// NextAt is the moment the carrier holds each due at, zero for one it holds no words of.
func NoticeOutboxRows(ctx context.Context, tx pgx.Tx, ids []int64) (map[int64]OutboxRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select id, kind, issue, created_at from message_raises where id = any($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the raises of the notices the core holds: %w", err)
	}
	defer rows.Close()
	held := make(map[int64]OutboxRow, len(ids))
	for rows.Next() {
		var row OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.CreatedAt); err != nil {
			return nil, fmt.Errorf("read a raise the notice core holds: %w", err)
		}
		if entry, ok := raises.Held(tx, row.ID); ok {
			row.NextAt = entry.NextAt
		}
		held[row.ID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the raises of the notices the core holds: %w", err)
	}
	return held, nil
}
