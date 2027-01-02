package access

import (
	"context"
	"fmt"
	"net/http"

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
}

// HighestPublicEventID reads the highest event id that the event log shows, which leaves out
// controller feed events.
func (s *Server) HighestPublicEventID(ctx context.Context) func() (int64, error) {
	return func() (int64, error) {
		var highest int64
		if err := s.Deps.Store.Pool.QueryRow(ctx, lastPublicEventIDSQL).Scan(&highest); err != nil {
			return 0, fmt.Errorf("read the highest public event id: %w", err)
		}
		return highest, nil
	}
}

func (s *Server) listEventLogV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[eventLogV2Query](r)
	positions, err := core.IntegerPositions(query.After, query.Before, eventIDPosition.Field, s.HighestPublicEventID(r.Context()))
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
	statement := core.EventLogSelect + ` where e.id > $1 and e.id <= $2` + publicEventCondition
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
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	core.WriteTreesJSON(w, r, core.LogPage[model.Event]{Items: events, Total: nil, Limit: query.Limit, Offset: query.Offset})
}
