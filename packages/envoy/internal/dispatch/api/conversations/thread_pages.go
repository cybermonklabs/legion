package conversations

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type messageThreadRow struct {
	messageRead
	LastActivityAt string `json:"last_activity_at"`
}

type messageThreadPage struct {
	Threads   []messageThreadRow `json:"threads"`
	Before    *string            `json:"before"`
	Remaining int                `json:"remaining"`
}

var messageThreadPageQuery = `
 with recursive roots as (
  select id, author, created_at, target
  from messages
  where issue_key = $1 and in_reply_to is null
   and ($9 = '' or not (author->>'kind' = 'session' and author->>'id' = $10))
 ), entries as (
  select id as root_id, id, author, created_at from roots
  union all
  select e.root_id, m.id, m.author, m.created_at
  from entries e join messages m on m.in_reply_to = e.id
 ), activity as (
  select root_id as id, max(created_at) as last_activity_at, bool_or(author->>'kind' = 'user') as has_person
  from entries group by root_id
  having $2 = '' or bool_or(` + threadpage.AuthorMatches("author") + `)
 ), threads as (
  select a.id, a.last_activity_at from activity a join roots r on r.id = a.id
  where $9 = ''
   or ($9 = 'in' and (a.has_person or r.target is null))
   or ($9 = 'none' and not a.has_person and r.target is not null)
 )` + threadpage.Select

func (s *Server) readMessageThreadPage(ctx context.Context, who model.Actor, key string, page threadpage.Page, trees bool) (messageThreadPage, error) {
	answer, _, err := texttrees.PrepareDisplayResponse(ctx, func(ctx context.Context, _ pmdoc.Schema) (messageThreadPage, error) {
		return s.readMessageThreadPageUnder(ctx, who, key, page, trees)
	})
	return answer, err
}

func (s *Server) readMessageThreadPageUnder(ctx context.Context, who model.Actor, key string, page threadpage.Page, trees bool) (messageThreadPage, error) {
	pool := s.Deps.Store.Pool
	selected, err := s.selectMessageThreads(ctx, pool, key, page)
	if err != nil {
		return messageThreadPage{}, err
	}
	rows, err := s.readSelectedMessageThreads(ctx, pool, who, selected)
	if err != nil {
		return messageThreadPage{}, err
	}
	reads := s.shapeMessageThreads(ctx, rows, trees)
	result := messageThreadPage{Threads: make([]messageThreadRow, len(reads))}
	result.Before, result.Remaining = selected.Older()
	for i, read := range reads {
		result.Threads[i] = messageThreadRow{messageRead: read, LastActivityAt: selected.Positions[i].Activity()}
	}
	return result, nil
}

func (s *Server) selectMessageThreads(ctx context.Context, q core.Queryer, key string, page threadpage.Page) (threadpage.Selected, error) {
	return threadpage.Read(ctx, q, messageThreadPageQuery, append(page.Args(key), page.Person, core.LegionDaemonSessionOf(key))...)
}

func (s *Server) readSelectedMessageThreads(ctx context.Context, q core.Queryer, who model.Actor, selected threadpage.Selected) (messageThreadRows, error) {
	if len(selected.Positions) == 0 {
		return messageThreadRows{}, nil
	}
	rows, err := q.Query(ctx, `select `+core.MessageColumns+`
  from unnest($1::uuid[]) with ordinality picked(thread_id, pos)
  join messages on id = picked.thread_id order by picked.pos`, selected.IDs())
	if err != nil {
		return messageThreadRows{}, err
	}
	roots, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Message, error) { return core.ScanMessage(row) })
	if err != nil {
		return messageThreadRows{}, err
	}
	return s.readMessageThreadRows(ctx, q, who, roots)
}
