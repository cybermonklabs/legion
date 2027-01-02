package access

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	eventIDPosition = routing.PositionField{Field: "id", Type: routing.PositionInteger}
)

type eventLogV2Query struct {
	core.PageQuery `dispatch:"private"`
	After          *string           `query:"after"`
	Before         *string           `query:"before"`
	Sort           routing.QuerySort `query:"sort" enum:"id" default:"id"`
	Include        []string          `query:"include,comma" enum:"criteria"`
}

func (s *Server) listEventLogV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[eventLogV2Query](r)
	positions, err := core.IntegerPositions(query.After, query.Before, eventIDPosition.Field, s.HighestEventID(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	through, _, err := s.SinceHorizon(r.Context(), core.ReferencesSinceWait)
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
	criteria := slices.Contains(query.Include, core.EventIncludeCriteria)
	if !criteria {
		statement += ` and ` + core.NoCriterionOnlyNodeChangeSQL
	}
	arguments = append(arguments, query.Limit, query.Offset)
	statement += fmt.Sprintf(` order by e.id %s limit $%d offset $%d`, core.SqlDirection(order), len(arguments)-1, len(arguments))
	events, err := core.AnswerEvents(s.ReadEventLog(r.Context(), caller, prefix+statement, arguments...))
	if err == nil && !criteria {
		err = core.WithoutCriteria(events)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	core.WriteTreesJSON(w, r, core.LogPage[model.Event]{Items: events, Total: nil, Limit: query.Limit, Offset: query.Offset})
}
