package inbox

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type inboxMarkBatch struct {
	events    []model.Event
	dismissed map[int][]string
}

func (marks *inboxMarkBatch) addDismissal(event model.Event, threads []string, restore bool) {
	if !restore && len(threads) > 0 {
		if marks.dismissed == nil {
			marks.dismissed = make(map[int][]string)
		}
		marks.dismissed[len(marks.events)] = threads
	}
	marks.events = append(marks.events, event)
}

const linkInboxDismissalEvents = `
	with reply_links as (
		update user_threads t set dismissal_event_id = link.event
		from unnest($2::uuid[], $3::bigint[]) link(thread, event)
		where t.login = $1 and t.thread_id = link.thread and t.dismissed_at is not null
	)
	update user_agent_thread_dismissed t set dismissal_event_id = link.event
	from unnest($4::uuid[], $5::bigint[]) link(thread, event)
	where t.login = $1 and t.message_id = link.thread`

func (s *Server) appendInboxMarkEvents(ctx context.Context, tx pgx.Tx, login string, marks inboxMarkBatch) ([]model.Event, error) {
	if len(marks.events) == 0 {
		return nil, nil
	}
	if err := s.Deps.Events.LockOwners(ctx, tx, marks.events...); err != nil {
		return nil, fmt.Errorf("lock the changed marks' projects: %w", err)
	}
	appended := make([]model.Event, 0, len(marks.events))
	var replies, agents []string
	var replyEvents, agentEvents []int64
	for index, event := range marks.events {
		written, err := s.AppendEvent(ctx, tx, event)
		if err != nil {
			return nil, err
		}
		appended = append(appended, written)
		for _, thread := range marks.dismissed[index] {
			if event.Type == "user_agent_state.updated" {
				agents, agentEvents = append(agents, thread), append(agentEvents, written.ID)
			} else {
				replies, replyEvents = append(replies, thread), append(replyEvents, written.ID)
			}
		}
	}
	if len(replies)+len(agents) > 0 {
		if _, err := tx.Exec(ctx, linkInboxDismissalEvents, login, replies, replyEvents, agents, agentEvents); err != nil {
			return nil, fmt.Errorf("link the dismissed threads to their events: %w", err)
		}
	}
	return appended, nil
}

var inboxDismissalHistoryQuery = `
	with linked as (
		select thread_id as id, false as agent, dismissal_event_id, kind, issue_key, artifact_id
		from user_threads
		where login = $1 and thread_id = any($2::uuid[]) and dismissed_at is not null
		union all
		select message_id, true, dismissal_event_id, null, null, null
		from user_agent_thread_dismissed
		where login = $1 and message_id = any($3::uuid[])
	)
	select t.id::text, t.agent, e.id, e.actor->'act'
	` + core.EventOwnersSQL + `
	join linked t on t.dismissal_event_id = e.id
	where ((` + core.EventProjectSQL + ` is null and ar.session_id is null and ` + access.OpenClause("$4") + `)
	  or ` + access.OwnedRowClause(core.EventProjectSQL, "ar.session_id", "$4") + `)
	  and e.actor->>'kind' = 'user' and e.actor->'proven' = 'true'::jsonb
	  and user_threads_login(e.actor->>'id') = $1
	  and (
	    (e.type = case when t.agent then 'user_agent_state.updated' else 'user_thread_state.updated' end
	      and e.payload->>'login' = $1)
	    or (
	      not t.agent and t.kind = 'ask' and e.payload->>'id' = t.id::text
	      and e.issue_key is not distinct from t.issue_key
	      and e.artifact_id is not distinct from t.artifact_id
	      and e.actor->>'act' is null
	      and (
	        (e.type = 'ask.answered' and e.payload->'restored' is distinct from 'true'::jsonb
	          and user_threads_login(e.payload#>>'{answer,user}') = $1)
	        or (e.type = 'ask.resolved' and e.payload#>>'{resolution,kind}' = 'declined')
	      )
	    )
	  )`

func queueInboxDismissalHistory(batch *pgx.Batch, login string, page []displaymodel.MyReplyRow, visibility string) {
	if len(page) == 0 {
		return
	}
	type threadKey struct {
		id    string
		agent bool
	}
	byThread := make(map[threadKey]*displaymodel.MyReplyRow, len(page))
	var replies, agents []string
	for index := range page {
		row := &page[index]
		agent := row.Kind == myReplyKindAgent
		byThread[threadKey{row.ThreadID, agent}] = row
		if agent {
			agents = append(agents, row.ThreadID)
		} else {
			replies = append(replies, row.ThreadID)
		}
	}
	batch.Queue(inboxDismissalHistoryQuery, login, replies, agents, visibility).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			var key threadKey
			dismissal := new(displaymodel.MyReplyDismissal)
			if err := rows.Scan(&key.id, &key.agent, &dismissal.EventID, &dismissal.Act); err != nil {
				return fmt.Errorf("scan a thread's dismissal event: %w", err)
			}
			byThread[key].Dismissal = dismissal
		}
		return rows.Err()
	})
}
