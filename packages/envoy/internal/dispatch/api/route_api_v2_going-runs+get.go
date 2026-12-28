package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const goingHistoryRevision = "Dispatch-History-Revision"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs", Caller: callerRule{Kind: callerRunHistory}, Versions: onlyV2,
		Sight:       sightOwn,
		Read:        readNoHistory,
		Description: "The signed-in person's command history, newest turn first. Every turn stays until its conversation has had no new turn for seven days. Each item names the run and conversation and previews the person's words. Read the run for its current plan and events. Limit 1 to 200 (default 50) and offset.",
		Handler:     s.listGoingRuns, Resource: "going-runs", Kind: kindCollection, Key: "{id}",
		Query:    pageQuery{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[goingrun.HistoryEntry]{}},
		Refusals: listRefusals(),
	}
})

func (s *server) listGoingRuns(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPersonWithCredential(w, r)
	if !ok {
		return
	}
	grant, err := grantedRun(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	ctx := r.Context()
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[pageQuery](r)
	login := model.CanonicalLogin(actor.ID)
	ids, err := goingrun.HistoryIDs(ctx, tx, login)
	if closeErr := tx.Rollback(ctx); err == nil {
		err = closeErr
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	current, err := s.deps.Store.Pool.Begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer finishGoingRead(r, current)
	visible, err := holdGoingHistory(ctx, current, actor, ids)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	revision := sha256.New()
	items, total, err := goingrun.History(ctx, current, login, query.Limit, query.Offset, func(id string) (bool, error) {
		if !visible[id] {
			return false, nil
		}
		revision.Write([]byte(id))
		return true, nil
	})
	if err == nil {
		err = s.releaseGoingReader(r, current, grant)
	}
	if err != nil {
		s.writeGoingReadError(w, r, err)
		return
	}
	w.Header().Set(goingHistoryRevision, hex.EncodeToString(revision.Sum(nil)))
	WriteJSON(w, http.StatusOK, newPage(items, total, query))
}

func holdGoingHistory(ctx context.Context, tx pgx.Tx, actor model.Actor, ids []string) (map[string]bool, error) {
	visible := make(map[string]bool, len(ids))
	if len(ids) == 0 {
		return visible, nil
	}
	if _, err := tx.Exec(ctx, `select id from going_runs where id = any($1::text[]::uuid[]) order by id for share`, ids); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select run_id::text, tool, path from going_run_sources where run_id = any($1::text[]::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byRun := map[string][]releasedWorkerSource{}
	counts := map[string]int{}
	for rows.Next() {
		var id string
		var src releasedWorkerSource
		if err := rows.Scan(&id, &src.tool, &src.path); err != nil {
			return nil, err
		}
		if src.tool != agentwire.ReadRoster {
			counts[id]++
		}
		byRun[id] = append(byRun[id], src)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var all goingTargets
	for _, id := range ids {
		if counts[id] > goingSourceLimit {
			continue
		}
		if err := all.add(byRun[id]); err != nil {
			continue
		}
		visible[id] = true
	}
	if len(byRun) > 0 {
		if err := all.hold(ctx, tx, model.CanonicalLogin(actor.ID)); err != nil {
			return nil, err
		}
	}
	for id, sources := range byRun {
		if !visible[id] {
			continue
		}
		err := checkWorkerSourceSet(ctx, tx, resolvedCaller{actor: actor}, sources, "", false)
		var denied *agentwire.Error
		if errors.As(err, &denied) && denied.Code == agentwire.CodeCallRefused {
			visible[id] = false
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	return visible, nil
}
