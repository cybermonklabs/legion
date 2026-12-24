package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type engineSnapshotQuery struct {
	Project string `query:"project" required:"true"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/engine/snapshot", Auth: authAny, Versions: onlyV2,
		Sight: sightUntilPrivate, Read: readNoHistory, Resource: "engine", Kind: kindReport,
		Description: "Read a project's engine state and committed replay watermark. Only that project's proven daemon can read it.",
		Handler:     s.getEngineSnapshot,
		Query:       engineSnapshotQuery{}, Shape: routeShape{Status: http.StatusOK, Response: engineevent.EngineSnapshot{}},
		Refusals: listRefusals(serviceCallerRefusal),
	}
})

func (s *server) getEngineSnapshot(w http.ResponseWriter, r *http.Request) {
	project := v2Query[engineSnapshotQuery](r).Project
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !writer.provesProjectDaemon(project) {
		writeError(w, r, apicode.ServiceCallerRequired, "only the project's proven daemon can read its engine snapshot")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var snapshot engineevent.EngineSnapshot
	for range 3 {
		snapshot, err = readEngineSnapshot(r.Context(), pool, project)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "40001" {
			break
		}
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	WriteJSON(w, http.StatusOK, snapshot)
}

func readEngineSnapshot(ctx context.Context, pool *store.Pool, project string) (engineevent.EngineSnapshot, error) {
	result := engineevent.EngineSnapshot{Project: project, Plans: []engineevent.EngineSnapshotPlan{}}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return result, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, `select coalesce((select last from project_event_seq where project = $1 for share), 0),
		coalesce((select rank_revision from project_engine_rank where project_key=$1),`+store.ProjectRankRevisionOf("$1")+`),
		coalesce((select ordered_keys from project_engine_rank where project_key=$1),
			array(select key from issues where project_key=$1 order by rank collate "C", key))`, project).
		Scan(&result.Watermark, &result.Rank.RankRevision, &result.Rank.OrderedKeys); err != nil {
		return result, err
	}
	if err := readEngineSnapshotIssues(ctx, tx, &result); err != nil {
		return result, err
	}
	if err := readEngineSnapshotObligations(ctx, tx, &result); err != nil {
		return result, err
	}
	if err := readEngineSnapshotWork(ctx, tx, &result); err != nil {
		return result, err
	}
	return result, tx.Commit(ctx)
}
