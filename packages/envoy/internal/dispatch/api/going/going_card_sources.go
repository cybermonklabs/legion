package going

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) canReplayShortCard(ctx context.Context, id string, reader model.Actor, askPolicies bool) (bool, error) {
	ctx, err := s.CallerAfterWait(ctx)
	if err != nil {
		return false, err
	}
	viewer, _ := core.ViewerFrom(ctx)
	pool := s.StoreOf(ctx).Pool
	if !access.SeesEveryRow(viewer) {
		// A project can turn private, or a limited member can leave it, while the answer streams.
		if _, err := s.ReadGoingRequest(ctx, id, reader, viewer); err != nil {
			return false, err
		}
	}
	askPolicies = askPolicies && pool.IsRequest() && !access.SeesEveryRow(viewer)
	var readable bool
	var evidence []cardSource
	if err := store.AsOwnerIn(ctx, pool, store.OwnerReadsGoingReplayEvidence, func(run store.Queryer) (err error) {
		if readable, err = refs.ShortCardSourcesReadable(ctx, run, viewer, id); err != nil || !readable || !askPolicies {
			return err
		}
		evidence, err = readCardSources(ctx, run, id)
		return err
	}); err != nil || !readable || !askPolicies {
		return readable, err
	}
	return requestReads(ctx, pool, evidence)
}

type cardSource struct{ Kind, ID string }

const cardSourcesSQL = `
	select kind, item_id from going_request_sources where request_id = $1::uuid and kind not in ('session', 'project')
	union all
	select 'comment', comment_id::text from going_request_posts where request_id = $1::uuid and comment_id is not null
	union all
	select 'message', message_id::text from going_request_posts where request_id = $1::uuid and message_id is not null
	union all
	select 'project', p.key from projects p where p.key in (
		select project from going_request_facts where id = $1::uuid::text
		union all
		select item_id from going_request_sources where request_id = $1::uuid and kind = 'project'
		union all
		select claimant.project_key from going_request_sources source join agent_sessions claimant on claimant.id = source.item_id
		where source.request_id = $1::uuid and source.kind = 'session')`

func readCardSources(ctx context.Context, q store.Queryer, id string) ([]cardSource, error) {
	rows, err := q.Query(ctx, cardSourcesSQL, id)
	if err != nil {
		return nil, fmt.Errorf("read what the answer of run %s was made from: %w", id, err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[cardSource])
}

var requestReadsSQL = `
	select not exists (
		select from (
			select listed.kind, listed.id, ` + store.CastableUUID("listed.id") + ` as item
			from unnest($1::text[], $2::text[]) as listed (kind, id) offset 0
		) source
		where (case source.kind
			when 'issue' then exists (select from issues i where i.key = source.id offset 0)
			when 'document' then exists (select from artifacts a where a.id = source.item offset 0)
			when 'ask' then exists (select from asks a where a.id = source.item offset 0)
			when 'comment' then exists (select from comments c where c.id = source.item offset 0)
			when 'message' then exists (select from messages m where m.id = source.item offset 0)
			when 'project' then exists (select from projects p where p.key = source.id offset 0)
			end) is not true)`

func requestReads(ctx context.Context, q store.Queryer, sources []cardSource) (readable bool, err error) {
	kinds, ids := make([]string, len(sources)), make([]string, len(sources))
	for index, source := range sources {
		kinds[index], ids[index] = source.Kind, source.ID
	}
	if err := q.QueryRow(ctx, requestReadsSQL, kinds, ids).Scan(&readable); err != nil {
		return false, fmt.Errorf("read the sources of an answer as its reader: %w", err)
	}
	return readable, nil
}
