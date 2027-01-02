package core

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EventsQuery is what a page of GET /api/v2/events is asked for, beside whose events it holds. After
// and Before are ids of events, and AfterSeq is a place among the events of one owner.
type EventsQuery struct {
	After, Before, AfterSeq *int64
	IDs                     []int64
	Types, ExcludeTypes     []string
	Sort                    routing.QuerySort
	Limit, Offset           int
}

// EventListIDs refuses an ids that names more events than one request may.
func EventListIDs(ids []int64) error {
	if len(ids) > MaxEventIDs {
		return Errorf(apicode.CapExceeded, "ids names %d events; it names at most %d", len(ids), MaxEventIDs)
	}
	return nil
}

// EventListTypes reads parts, the items of parameter, as types of events.
func EventListTypes(parameter string, parts []string) ([]string, error) {
	if len(parts) > maxEventTypes {
		return nil, Errorf(apicode.CapExceeded, "%s names %d types; it names at most %d", parameter, len(parts), maxEventTypes)
	}
	kinds, fault := eventTypesNamed(parts)
	if fault != "" {
		return nil, Errorf(apicode.InvalidInput, "%s %s", parameter, fault)
	}
	return kinds, nil
}

// OwnerSelection is the part of a statement over events e that follows its from, and its arguments,
// the key of owner first. It selects one event past the page. An id becomes the seq of its event, or of
// the owner's newest event before it, since the index of an owner's events is by seq.
func (query EventsQuery) OwnerSelection(ctx context.Context, owner Owner) (string, []any, error) {
	var column string
	var arguments []any
	switch {
	case owner.IssueKey != nil:
		column, arguments = "issue_key", []any{*owner.IssueKey}
	case owner.ArtifactID != nil:
		column, arguments = "artifact_id", []any{*owner.ArtifactID}
	default:
		return "", nil, Errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	argument := func(value any) string {
		arguments = append(arguments, value)
		return "$" + strconv.Itoa(len(arguments))
	}
	ofOwner := "p." + column + " = $1"
	conditions := []string{"e." + column + " = $1"}
	if query.After != nil {
		id := argument(*query.After)
		conditions = append(conditions, `e.seq > coalesce((select p.seq from events p where p.id = `+id+` and `+ofOwner+`),
			(select max(p.seq) from events p where `+ofOwner+` and p.id < `+id+`), 0)`)
	}
	if query.Before != nil {
		id := argument(*query.Before)
		conditions = append(conditions, `e.seq < coalesce((select p.seq from events p where p.id = `+id+` and `+ofOwner+`),
			(select max(p.seq) + 1 from events p where `+ofOwner+` and p.id < `+id+`), 0)`)
	}
	if query.AfterSeq != nil {
		conditions = append(conditions, "e.seq > "+argument(*query.AfterSeq))
	}
	if len(query.IDs) > 0 {
		conditions = append(conditions, "e.id = any("+argument(query.IDs)+")")
	}
	if len(query.Types) > 0 {
		var named string
		named, arguments = typesSQL(ctx, query.Types, arguments)
		conditions = append(conditions, named)
	}
	if len(query.ExcludeTypes) > 0 {
		var kept string
		kept, arguments = keptTypesSQL(ctx, query.ExcludeTypes, arguments)
		conditions = append(conditions, kept)
	}
	return ` where ` + strings.Join(conditions, " and ") + ` order by e.seq ` + SqlDirection(query.Sort) + ` limit ` + argument(query.Limit+1), arguments, nil
}

// EventRows are the events of a page as they are stored, one past the page where the log holds more.
type EventRows struct {
	events     []model.Event
	planViewer *model.Viewer
}

// ReadOwnerEventRows reads from q the events of owner that query asks for. ctx has to hold what the
// caller sees in the snapshot of q (SnapshotViewerOf).
func (s *Server) ReadOwnerEventRows(ctx context.Context, q store.Queryer, owner Owner, query EventsQuery) (EventRows, error) {
	selection, arguments, err := query.OwnerSelection(ctx, owner)
	if err != nil {
		return EventRows{}, err
	}
	return readEventRows(ctx, q, scopedEventRows, "", eventScopedSelect, selection, arguments)
}

// ReadEventLogRows is ReadOwnerEventRows for the events that selection picks from the events e of the
// whole log. prefix begins the statement with the query record_visibility.
func (s *Server) ReadEventLogRows(ctx context.Context, q store.Queryer, prefix, selection string, arguments ...any) (EventRows, error) {
	return readEventRows(ctx, q, scopedEventLogRows, prefix, eventScopedLogSelect, selection, arguments)
}

func readEventRows(ctx context.Context, q store.Queryer, kind eventRows, prefix string, columns *wirekit.ReaderSQL, selection string, arguments []any) (EventRows, error) {
	caller, _, _ := AdmittedCallerIn(ctx)
	arguments = append(arguments, refs.VisibilityArg(caller))
	var rows EventRows
	var err error
	rows.events, rows.planViewer, err = readStoredEvents(ctx, q, kind, nil, prefix+columns.At(len(arguments))+selection, arguments...)
	return rows, err
}

// EventPageOf is the page of at most limit events that rows holds, as the caller of ctx reads it. last
// is its last event where the log holds more, and nil where it holds no more.
func (s *Server) EventPageOf(ctx context.Context, rows EventRows, limit int) (page []model.Event, last *model.Event, err error) {
	return s.eventPageOf(ctx, s.eventReads(), rows, limit)
}

// EventPageIn is EventPageOf in the snapshot of tx.
func (s *Server) EventPageIn(ctx context.Context, tx pgx.Tx, rows EventRows, limit int) (page []model.Event, last *model.Event, err error) {
	return s.eventPageOf(ctx, s.eventReadsIn(tx), rows, limit)
}

func (s *Server) eventPageOf(ctx context.Context, reads eventReads, rows EventRows, limit int) (page []model.Event, last *model.Event, err error) {
	caller, _, _ := AdmittedCallerIn(ctx)
	events, err := AnswerEvents(rows.events, s.fillEventPage(ctx, reads, caller, rows.events, rows.planViewer))
	if err != nil {
		return nil, nil, err
	}
	if len(events) > limit {
		events = events[:limit]
		last = &events[limit-1]
	}
	return events, last, EventPageAtTheCut(ctx, events, "/items")
}

// ScopedEventsOf is page as an answer gives it, with the display trees of its texts where trees asks for them.
func (s *Server) ScopedEventsOf(ctx context.Context, page []model.Event, trees bool) []ScopedEvent {
	reader := s.ReadDisplayTrees(ctx, trees)
	AttachEventTrees(page, reader)
	reader.Resolve()
	return ScopedEvents(page)
}
