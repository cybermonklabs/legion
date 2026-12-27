package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/going-runs", Auth: authSignIn, Versions: onlyV2,
		Sight:       sightOwn,
		Read:        readNoHistory,
		Description: "The signed-in person's command history, newest turn first. Every turn stays until its conversation has had no new turn for seven days. Each item names the run and conversation and previews the person's words. Read the run for its current plan and events. Limit 1 to 200 (default 50) and offset.",
		Handler:     s.listGoingRuns, Resource: "going-runs", Kind: kindCollection, Key: "{id}",
		Query:       pageQuery{},
		Shape:       routeShape{Status: http.StatusOK, Response: page[goingrun.HistoryEntry]{}},
		OAuthScopes: v2PersonScope,
		Refusals:    listRefusals(),
	}
})

func (s *server) listGoingRuns(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	query := v2Query[pageQuery](r)
	items, total, err := goingrun.History(r.Context(), s.deps.Store.Pool, model.CanonicalLogin(actor.ID), query.Limit, query.Offset)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, query))
}
