package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
	var sourced bool
	read := func(reader pgx.Tx, hold bool) ([]goingrun.HistoryEntry, int, error) {
		return goingrun.History(ctx, reader, model.CanonicalLogin(actor.ID), query.Limit, query.Offset, func(id string) (bool, error) {
			sourced = true
			if !hold {
				return true, nil
			}
			err := checkGoingInputs(ctx, reader, actor, id, true)
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return err == nil, err
		})
	}
	items, total, err := read(tx, false)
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
	defer current.Rollback(ctx)
	if sourced {
		items, total, err = read(current, true)
	}
	if err == nil {
		err = s.holdGoingReader(ctx, current, grant)
	}
	if err != nil {
		s.writeGoingReadError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, query))
}
