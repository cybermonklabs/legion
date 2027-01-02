package access

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

var (
	eventIDPosition = routing.PositionField{Field: "id", Type: routing.PositionInteger}
)

type eventLogV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
	After          *string           `query:"after"`
	Before         *string           `query:"before"`
	Sort           routing.QuerySort `query:"sort" enum:"id" default:"id"`
}

type eventLogRead = func(ctx context.Context, who model.Actor, query string, arguments ...any) ([]model.Event, error)

func (s *Server) listEventLogV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[eventLogV2Query](r)
	_, atCut := asof.CutFrom(r.Context())
	last := s.HighestEventID(r.Context())
	if atCut {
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
	page := func(ctx context.Context, read eventLogRead) ([]model.Event, error) {
		prefix, visible, arguments, err := eventLogRecordVisibility(ctx, caller, arguments)
		if err != nil {
			return nil, err
		}
		arguments = append(arguments, query.Limit, query.Offset)
		return core.AnswerEvents(read(ctx, caller, fmt.Sprintf(`%s%s%s order by e.id %s limit $%d offset $%d`,
			prefix, statement, visible, core.SqlDirection(order), len(arguments)-1, len(arguments)), arguments...))
	}
	var events []model.Event
	if atCut {
		err = asof.InSnapshot(r.Context(), s.Deps.Store.Pool, func(tx pgx.Tx) error {
			ctx, _, err := core.SnapshotViewerOf(r.Context(), tx)
			if err != nil {
				return err
			}
			r = r.WithContext(ctx)
			events, err = page(ctx, func(ctx context.Context, who model.Actor, query string, arguments ...any) ([]model.Event, error) {
				return s.ReadEventLogIn(ctx, tx, who, query, arguments...)
			})
			if err != nil {
				return err
			}
			return core.EventPageAtTheCut(ctx, events, "/items")
		})
	} else {
		events, err = page(r.Context(), s.ReadEventLog)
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
