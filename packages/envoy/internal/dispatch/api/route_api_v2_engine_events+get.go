package api

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type engineEventsQuery struct {
	Project string `query:"project" required:"true"`
	After   int64  `query:"after" min:"0" default:"0"`
	Limit   int    `query:"limit"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/engine/events", Auth: authAny, Versions: onlyV2,
		Sight: sightUntilPrivate, Read: readNoHistory,
		Description: "Read the project's engine facts after a project event sequence, oldest first. Only that project's proven daemon can read them.",
		Handler:     s.getEngineEvents, Resource: "engine", Kind: kindReport,
		Query: engineEventsQuery{}, List: listBounds{Default: 500, Max: 500},
		Shape:    routeShape{Status: http.StatusOK, Response: engineevent.EngineEventsPage{}},
		Refusals: listRefusals(serviceCallerRefusal),
	}
})

func (s *server) getEngineEvents(w http.ResponseWriter, r *http.Request) {
	query := v2Query[engineEventsQuery](r)
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !writer.provesProjectDaemon(query.Project) {
		writeError(w, r, apicode.ServiceCallerRequired, "only the project's proven daemon can read its engine events")
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), `
		select event_seq, engine_payload from events
		where engine_project = $1 and event_seq > $2
		order by event_seq limit $3`, query.Project, query.After, query.Limit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer rows.Close()
	page := engineevent.EngineEventsPage{Events: []json.RawMessage{}, NextAfter: query.After}
	for rows.Next() {
		var payload json.RawMessage
		if err := rows.Scan(&page.NextAfter, &payload); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		page.Events = append(page.Events, payload)
	}
	if err := rows.Err(); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, page)
}
