package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

const SessionPageSize = 50

const titleLength = 80

type SessionCursor struct {
	At time.Time
	ID uuid.UUID
}

type SessionEntry struct {
	SessionCursor
	Dir   string
	Agent string
	State State
	Title string
}

type SessionPage struct {
	Entries []SessionEntry
	Next    *SessionCursor
}

type rootRow struct {
	SessionEntry
	owner     string
	ancestors []uuid.UUID
}

func (l *PG) ListSessions(ctx context.Context, actor event.Actor, dir string, before *SessionCursor) (SessionPage, error) {
	if dir != "" {
		canonical, err := canonicalDirectory(dir)
		if err != nil {
			return SessionPage{}, fmt.Errorf("sessionlog: list sessions: %w", err)
		}
		dir = canonical
	}
	var page SessionPage
	err := l.pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		page = SessionPage{}
		entries, err := l.readableRoots(ctx, tx, actor, dir, before)
		if err != nil {
			return err
		}
		if len(entries) > SessionPageSize {
			entries = entries[:SessionPageSize]
			page.Next = &entries[len(entries)-1].SessionCursor
		}
		page.Entries = entries
		return titleEntries(ctx, tx, page.Entries)
	})
	if err != nil {
		return SessionPage{}, fmt.Errorf("sessionlog: list sessions: %w", err)
	}
	return page, nil
}

func (l *PG) readableRoots(ctx context.Context, tx pg.Tx, actor event.Actor, dir string, before *SessionCursor) ([]SessionEntry, error) {
	var entries []SessionEntry
	for {
		rows, err := rootsBefore(ctx, tx, dir, before)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			err := l.permit(row.ID, row.owner, row.ancestors, actor, access.Read)
			if errors.Is(err, ErrForbidden) {
				continue
			}
			if err != nil {
				return nil, err
			}
			entries = append(entries, row.SessionEntry)
			if len(entries) > SessionPageSize {
				return entries, nil
			}
		}
		if len(rows) <= SessionPageSize {
			return entries, nil
		}
		before = &rows[len(rows)-1].SessionCursor
	}
}

func rootsBefore(ctx context.Context, tx pg.Tx, dir string, before *SessionCursor) ([]rootRow, error) {
	var beforeAt *time.Time
	var beforeID uuid.UUID
	if before != nil {
		beforeAt, beforeID = &before.At, before.ID
	}
	rows, err := tx.Query(ctx, pg.Read(`
		select s.id, s.owner, s.ancestors, s.agent, s.state, s.workspace ->> 'dir', coalesce(e.at, s.created_at) as updated_at
		from sessions s
		left join events e on e.session_id = s.id and e.seq = s.head_seq
		where s.parent_id is null and s.workspace ->> 'dir' is not null
		  and ($1::text = '' or s.workspace ->> 'dir' = $1::text)
		  and ($2::timestamptz is null or (coalesce(e.at, s.created_at), s.id) < ($2::timestamptz, $3::uuid))
		order by updated_at desc, s.id desc
		limit $4`, dir, beforeAt, beforeID, SessionPageSize+1))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rootRow
	for rows.Next() {
		var row rootRow
		var state string
		if err := rows.Scan(&row.ID, &row.owner, &row.ancestors, &row.Agent, &state, &row.Dir, &row.At); err != nil {
			return nil, err
		}
		row.State = State(state)
		out = append(out, row)
	}
	return out, rows.Err()
}

func titleEntries(ctx context.Context, tx pg.Tx, entries []SessionEntry) error {
	if len(entries) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, len(entries))
	for i, e := range entries {
		ids[i] = e.ID
	}
	rows, err := tx.Query(ctx, pg.Read(`
		select p.id, coalesce(left(btrim(regexp_replace(
			(select string_agg(part #>> '{}', ' ')
			 from jsonb_path_query(opening.body, '$.items[*].content[*] ? (@.type == "input_text").text') as part),
			'[[:space:]]+', ' ', 'g')), $2), '')
		from unnest($1::uuid[]) as p(id)
		left join lateral (
			select body from events where session_id = p.id and kind = 'input' order by seq limit 1
		) opening on true`, ids, titleLength))
	if err != nil {
		return err
	}
	defer rows.Close()
	titles := make(map[uuid.UUID]string, len(entries))
	for rows.Next() {
		var id uuid.UUID
		var title string
		if err := rows.Scan(&id, &title); err != nil {
			return err
		}
		titles[id] = title
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range entries {
		entries[i].Title = titles[entries[i].ID]
	}
	return nil
}
