package sessionlog

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type SessionCursor struct {
	At time.Time
	ID uuid.UUID
}

type SessionEntry struct {
	SessionCursor
	Dir   string
	Agent string
	Title string
	State State
}

const SessionPageSize = 50

// ListSessions returns one page of workspace roots visible to the actor. Filter before pagination
// so the cursor never reveals a hidden row, and read titles only for sessions in this page.
func (l *PG) ListSessions(ctx context.Context, actor event.Actor, dir string, before *SessionCursor) ([]SessionEntry, error) {
	if !actor.CanAct() {
		return nil, ErrForbidden
	}
	operator := access.Relate(uuid.Nil, event.Actor{}, nil, l.operators, actor) == access.Operator
	var beforeAt *time.Time
	var beforeID uuid.UUID
	if before != nil {
		beforeAt, beforeID = &before.At, before.ID
	}
	var entries []SessionEntry
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		entries = make([]SessionEntry, 0, SessionPageSize+1)
		rows, err := tx.Query(ctx, pg.Read(`
			with page as (
				select s.id, s.agent, s.state, s.workspace ->> 'dir' as dir, coalesce(e.at, s.created_at) as at
				from sessions s
				left join events e on e.session_id = s.id and e.seq = s.head_seq
				where s.parent_id is null and s.workspace ->> 'dir' like '/%'
				  and ($1 or s.owner = $2)
				  and ($3 = '' or s.workspace ->> 'dir' = $3)
				  and ($4::timestamptz is null or (coalesce(e.at, s.created_at), s.id) < ($4, $5::uuid))
				order by at desc, s.id desc
				limit $6
			)
			select page.id, page.at, page.dir, page.agent, page.state,
			       coalesce(left(regexp_replace(title.body #>> '{items,0,content,0,text}', '[[:space:]]+', ' ', 'g'), 80), '')
			from page
			left join lateral (
				select body from events where session_id = page.id and kind = 'input' order by seq limit 1
			) title on true
			order by page.at desc, page.id desc`, operator, actor.String(), dir, beforeAt, beforeID, SessionPageSize+1))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var e SessionEntry
			if err := rows.Scan(&e.ID, &e.At, &e.Dir, &e.Agent, &e.State, &e.Title); err != nil {
				return err
			}
			entries = append(entries, e)
		}
		return rows.Err()
	})
	return entries, err
}
