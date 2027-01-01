package access

import (
	"fmt"
	"math"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type eventLogV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	core.PageQuery `dispatch:"private"`
	After          *string           `query:"after"`
	Before         *string           `query:"before"`
	IDs            []int64           `query:"ids,comma" min:"1"`
	Sort           routing.QuerySort `query:"sort" enum:"id" default:"id"`
}

// EventLogEntry is the case of GET /api/v2/events for the whole log.
func EventLogEntry(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/events", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/events/log"),
			"At a cut the route pages only the events written at or before the cut, and no page reaches past the largest id among them. "+core.AsOfEventLogAtACut),
		AbsentFields: asof.EventLogFields("/items/*"),
		Description: "The whole log holds every event, whatever owns it (an issue, a document, a project or none), up to the " +
			"log's safe horizon: an event whose write is still open holds back each event with a higher id until that write ends. " +
			"ids=<id>,<id>... (at most 50) keeps those events alone, and a request with ids does not stop before an open write: it gives each " +
			"event that ids names whose own write has ended. One whose own write is still open is left out as an unknown id is, so ask for that " +
			"id again. An id of an event that the caller may not see, or outside after, before or as_of, is left out too. More than 50 ids are " +
			"400 CAP_EXCEEDED. " +
			"limit is 1 to 1000 (default 1000), and this list alone takes offset. Where a project is hidden from the caller, the page leaves out its " +
			"events, each event that names an issue of it as its second issue (a child event, result.recorded and result.retracted), each event of a direct " +
			"conversation whose message the caller may not read, and each mark on an agent that the caller may not see, unless " +
			"the caller made it and reads at their own sign-in. An event it keeps names no issue, document or check result of that " +
			"project. An agent of the project stays named by its session id as an event's author and in a delivery; as a follower, " +
			"a holder of a role or the session of a step its id is blank or gone. An answer in a direct conversation leaves out the " +
			"words of the message that it answers where the caller may not read that message. " + directConversationEventsText + controllerFeedEventsText,
		Handler:  (&Server{Server: s}).listEventLogV2,
		Resource: "events", Kind: routing.KindLog, Position: core.EventIDPosition,
		Query:  eventLogV2Query{},
		List:   routing.ListBounds{Default: core.MaxEventReplay, Max: core.MaxEventReplay},
		Orders: core.EventListOrders, OwnPage: core.EventListOwnPage,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.EventList{}},
		Refusals:    core.ListRefusals(core.PositionRefusal, core.ValuePastBoundRefusal),
		RefusalForm: routing.RefusalProblem,
	}
}

func (s *Server) listEventLogV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[eventLogV2Query](r)
	positions, err := core.IntegerPositions(query.After, query.Before, core.EventIDPosition.Field, nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.CheckEventIDs(query.IDs); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	through := int64(math.MaxInt64)
	if len(query.IDs) == 0 {
		if through, err = s.eventLogEnd(r.Context()); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	after := int64(0)
	if positions.After != nil {
		after = *positions.After
	}
	arguments := []any{after, through}
	selection := ` where e.id > $1 and e.id <= $2`
	if positions.Before != nil {
		arguments = append(arguments, *positions.Before)
		selection += ` and e.id < $3`
	}
	if len(query.IDs) > 0 {
		arguments = append(arguments, query.IDs)
		selection += fmt.Sprintf(` and e.id = any($%d)`, len(arguments))
	}
	order := core.LogOrder(r, query.Sort, core.EventIDPosition.Field, positions)
	var rows core.EventRows
	err = s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		r = r.WithContext(ctx)
		prefix, visible, arguments, err := eventLogRecordVisibility(ctx, s.RequestReader(r), arguments)
		if err != nil {
			return err
		}
		arguments = append(arguments, query.Limit+1, query.Offset)
		rows, err = s.ReadEventLogRows(r, tx, query.PageQuery, order, prefix, fmt.Sprintf(`%s%s order by e.id %s limit $%d offset $%d`,
			selection, visible, core.SqlDirection(order), len(arguments)-1, len(arguments)), arguments...)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page, err := s.EventListOf(r, rows, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteTreesJSON(w, r, page)
}
