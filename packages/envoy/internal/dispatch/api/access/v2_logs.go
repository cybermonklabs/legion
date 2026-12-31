package access

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	eventIDPosition = core.PositionFieldForAPI{Field: "id", Type: core.PositionInteger}
)

type eventLogV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
	After          *string        `query:"after"`
	Before         *string        `query:"before"`
	Sort           core.QuerySort `query:"sort" enum:"id" default:"id"`
}

func (s *Server) listEventLogV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[eventLogV2Query](r)
	last := s.HighestEventID(r.Context())
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		last = nil
	}
	positions, err := core.IntegerPositions(query.After, query.Before, eventIDPosition.Field, last)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	through, err := s.eventLogEnd(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	order := core.LogOrder(r, query.Sort, eventIDPosition.Field, positions)
	after := int64(0)
	if positions.After != nil {
		after = *positions.After
	}
	arguments := []any{after, through}
	statement := core.EventLogSelect + ` where e.id > $1 and e.id <= $2`
	if positions.Before != nil {
		arguments = append(arguments, *positions.Before)
		statement += ` and e.id < $3`
	}
	caller := s.RequestReader(r)
	prefix, visible, arguments, err := eventLogRecordVisibility(r.Context(), caller, arguments)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	statement += visible
	arguments = append(arguments, query.Limit, query.Offset)
	statement += fmt.Sprintf(` order by e.id %s limit $%d offset $%d`, core.SqlDirection(order), len(arguments)-1, len(arguments))
	events, err := core.AnswerEvents(s.ReadEventLog(r.Context(), caller, prefix+statement, arguments...))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.EventPageAtTheCut(r.Context(), events, "/items"); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, core.LogPage[model.Event]{Items: events, Total: nil, Limit: query.Limit, Offset: query.Offset})
}
