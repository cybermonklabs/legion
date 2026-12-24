package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func projectAdmissionRank(ctx context.Context, tx pgx.Tx, project string) (engineevent.EngineSnapshotRank, error) {
	var rank engineevent.EngineSnapshotRank
	var keys []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(i.key order by i.created_at,i.key),'{}'),
		coalesce(max(`+store.IssueRankRevisionOf("i.key")+`),0)
		from issues i where i.project_key=$1 and i.status <> 'done'
		and exists(select from unnest(i.labels) label where `+legion.LabelSQL+`)`, project).Scan(&keys, &rank.RankRevision); err != nil {
		return rank, err
	}
	if len(keys) == 0 {
		rank.OrderedKeys = []string{}
		return rank, nil
	}
	keys, unread, err := deliveryrank.ProjectCommittedOrder(ctx, tx, keys, project)
	if err != nil {
		return rank, err
	}
	if unread != nil {
		return rank, fmt.Errorf("read committed rank of %s: %s", project, unread.Reason)
	}
	rank.OrderedKeys = keys
	return rank, nil
}

func (s *server) queueCommittedRank(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, project string, before engineevent.EngineSnapshotRank, actor model.Actor) (*model.Event, error) {
	rank, err := projectAdmissionRank(ctx, tx, project)
	if err != nil || slices.Equal(before.OrderedKeys, rank.OrderedKeys) {
		return nil, err
	}
	var revision int64
	if err := tx.QueryRow(ctx, `insert into project_engine_rank as r(project_key,rank_revision,ordered_keys)
		values($1,greatest($2,`+store.ProjectRankRevisionOf("$1")+`+1),$3) on conflict(project_key) do update
		set rank_revision=greatest(r.rank_revision+1,excluded.rank_revision),ordered_keys=excluded.ordered_keys
		returning rank_revision`, project, rank.RankRevision, rank.OrderedKeys).Scan(&revision); err != nil {
		return nil, err
	}
	engine := engineevent.RankCommittedEngine{Mode: "a1"}
	engine.Payload.RankRevision, engine.Payload.OrderedKeys = revision, rank.OrderedKeys
	architect := engineevent.RankCommittedArchitect{Mode: "a1"}
	architect.Payload.RankRevision, architect.Payload.OrderedKeys = revision, rank.OrderedKeys
	row := projectOwner(project).event(engineevent.EngineEventRankCommitted, actor, nil)
	row.Notify = false
	return s.queueEvent(ledger, events.EngineWorkEvent(row, architect, engine))
}
