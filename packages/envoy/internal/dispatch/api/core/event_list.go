package core

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EventIDPosition is the position of every case of GET /api/v2/events.
var EventIDPosition = PositionFieldForAPI{Field: "id", Type: PositionInteger}

// EventListOrders are the orders of every case of GET /api/v2/events.
var EventListOrders = []keyset.Order{{Name: EventIDPosition.Field, Fixed: true, Columns: []keyset.Column{{SQL: "e.id", Type: keyset.Integer}}}}

// EventListOwnPage says that every case of GET /api/v2/events reads its own page: a reader keeps the
// position in after, before or after_seq, and comes back to the log with it.
func EventListOwnPage(url.Values) bool { return true }

// OwnerEventListRefusals are the refusals of the events of one owner, and then more.
func OwnerEventListRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{
		UndeclaredKeyRefusal, LimitRefusal, PositionRefusal, ValuePastBoundRefusal,
		{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
	}, more...)
}

// OwnerEventListText describes the query of the events of one owner.
const OwnerEventListText = "limit is 1 to 200 (default 200). after_seq=<seq> keeps the events above that seq, an event's place among the events of its issue or document. " +
	"It is what the lists GET /api/v2/issues/{key}/events and GET /api/v2/artifacts/{id}/events call after, and a request cannot send it with after. " +
	"ids=<id>,<id>... (at most 50) keeps those events alone. types=<type>,<type>... (at most 50) keeps the events of those types, and " +
	"exclude_types=<type>,<type>... (at most 50) leaves them out. A blank types or exclude_types keeps every event, and an unknown type or an " +
	"empty item in either is 400 INVALID_INPUT, as after with after_seq is. More than 50 items in ids, types or exclude_types is 400 CAP_EXCEEDED. Each names the parameter. "

// EventList is one page of GET /api/v2/events.
type EventList struct {
	LogPage[ScopedEvent] `dispatch:"private"`

	Next *string `json:"next" description:"The address of the next page, to be sent as it stands, or null on the last page."`
}

// OwnerEventListQuery is the query of the events of one owner.
type OwnerEventListQuery struct {
	AsOfQuery    `dispatch:"private"`
	Limit        int       `query:"limit"`
	After        *string   `query:"after"`
	AfterSeq     *string   `query:"after_seq"`
	Before       *string   `query:"before"`
	IDs          []int64   `query:"ids,comma" min:"1"`
	Types        []string  `query:"types,comma"`
	ExcludeTypes []string  `query:"exclude_types,comma"`
	Sort         QuerySort `query:"sort" enum:"id" default:"id"`
}

// OwnerEventListRead is an OwnerEventListQuery that the list takes.
type OwnerEventListRead struct {
	positions    logPositions
	afterSeq     *int64
	ids          []int64
	types        []string
	excludeTypes []string
	sort         QuerySort
	limit        int
}

// CheckEventIDs refuses an ids of GET /api/v2/events that names more than MaxEventIDs events.
func CheckEventIDs(ids []int64) error {
	if len(ids) > MaxEventIDs {
		return Errorf(apicode.CapExceeded, "ids names %d events; it names at most %d", len(ids), MaxEventIDs)
	}
	return nil
}

func eventListTypes(parameter string, parts []string) ([]string, error) {
	if len(parts) > maxEventTypes {
		return nil, Errorf(apicode.CapExceeded, "%s names %d types; it names at most %d", parameter, len(parts), maxEventTypes)
	}
	kinds, fault := eventTypesNamed(parts)
	if fault != "" {
		return nil, Errorf(apicode.InvalidInput, "%s %s", parameter, fault)
	}
	return kinds, nil
}

// OwnerEventListReadOf reads the query of the events of one owner.
func OwnerEventListReadOf(r *http.Request) (OwnerEventListRead, error) {
	query := V2Query[OwnerEventListQuery](r)
	read := OwnerEventListRead{ids: query.IDs, limit: query.Limit}
	if !SentQuery(r).Has("limit") {
		read.limit = MaxEventPage
	}
	if read.limit > MaxEventPage {
		return OwnerEventListRead{}, Errorf(apicode.InvalidLimit, "limit must be one integer from 1 to %d", MaxEventPage)
	}
	if query.After != nil && query.AfterSeq != nil {
		return OwnerEventListRead{}, Errorf(apicode.InvalidInput, "after cannot be combined with after_seq")
	}
	var err error
	if read.positions, err = IntegerPositions(query.After, query.Before, EventIDPosition.Field, nil); err != nil {
		return OwnerEventListRead{}, err
	}
	if read.afterSeq, err = integerPosition("after_seq", query.AfterSeq, SeqPosition.Field); err != nil {
		return OwnerEventListRead{}, err
	}
	if err := CheckEventIDs(query.IDs); err != nil {
		return OwnerEventListRead{}, err
	}
	if read.types, err = eventListTypes("types", query.Types); err != nil {
		return OwnerEventListRead{}, err
	}
	if read.excludeTypes, err = eventListTypes("exclude_types", query.ExcludeTypes); err != nil {
		return OwnerEventListRead{}, err
	}
	placed := read.positions
	if read.afterSeq != nil {
		placed.After = read.afterSeq
	}
	read.sort = LogOrder(r, query.Sort, EventIDPosition.Field, placed)
	return read, nil
}

// Selection is the part of a statement over events e that follows its from, and its arguments, the
// key of owner first. It selects one event past the page. An id becomes the seq of its event, or of
// the owner's newest event before it, since the index of an owner's events is by seq.
func (read OwnerEventListRead) Selection(ctx context.Context, owner Owner) (string, []any, error) {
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
	if read.positions.After != nil {
		id := argument(*read.positions.After)
		conditions = append(conditions, `e.seq > coalesce((select p.seq from events p where p.id = `+id+` and `+ofOwner+`),
			(select max(p.seq) from events p where `+ofOwner+` and p.id < `+id+`), 0)`)
	}
	if read.positions.Before != nil {
		id := argument(*read.positions.Before)
		conditions = append(conditions, `e.seq < coalesce((select p.seq from events p where p.id = `+id+` and `+ofOwner+`),
			(select max(p.seq) + 1 from events p where `+ofOwner+` and p.id < `+id+`), 0)`)
	}
	if read.afterSeq != nil {
		conditions = append(conditions, "e.seq > "+argument(*read.afterSeq)+"::bigint")
	}
	if len(read.ids) > 0 {
		conditions = append(conditions, "e.id = any("+argument(read.ids)+")")
	}
	if len(read.types) > 0 {
		var named string
		named, arguments = typesSQL(ctx, read.types, arguments)
		conditions = append(conditions, named)
	}
	if len(read.excludeTypes) > 0 {
		var kept string
		kept, arguments = keptTypesSQL(ctx, read.excludeTypes, arguments)
		conditions = append(conditions, kept)
	}
	return ` where ` + strings.Join(conditions, " and ") + ` order by e.seq ` + SqlDirection(read.sort) + ` limit ` + argument(read.limit+1), arguments, nil
}

// EventRows are the events of a page as they are stored, in the order of sort and one past the page
// where the log holds more.
type EventRows struct {
	page       PageQuery
	sort       QuerySort
	events     []model.Event
	planViewer *model.Viewer
}

// ReadOwnerEventRows reads from q the events of owner that read asks for. What the caller may see
// comes from r, which has to hold what q shows of it (SnapshotViewerOf).
func (s *Server) ReadOwnerEventRows(r *http.Request, q store.Queryer, owner Owner, read OwnerEventListRead) (EventRows, error) {
	selection, arguments, err := read.Selection(r.Context(), owner)
	if err != nil {
		return EventRows{}, err
	}
	arguments = append(arguments, refs.VisibilityArg(s.RequestReader(r)))
	rows := EventRows{page: PageQuery{Limit: read.limit}, sort: read.sort}
	rows.events, rows.planViewer, err = readStoredEvents(r.Context(), q, scopedEventRows, nil, eventScopedSelect.At(len(arguments))+selection, arguments...)
	return rows, err
}

// ReadEventLogRows is ReadOwnerEventRows for the events that selection picks from the events e of the
// whole log. prefix begins the statement with the query record_visibility.
func (s *Server) ReadEventLogRows(r *http.Request, q store.Queryer, page PageQuery, sort QuerySort, prefix, selection string, arguments ...any) (EventRows, error) {
	arguments = append(arguments, refs.VisibilityArg(s.RequestReader(r)))
	rows := EventRows{page: page, sort: sort}
	var err error
	rows.events, rows.planViewer, err = readStoredEvents(r.Context(), q, scopedEventLogRows, nil, prefix+eventScopedLogSelect.At(len(arguments))+selection, arguments...)
	return rows, err
}

// EventListOf is the page of rows as the caller of r reads it.
func (s *Server) EventListOf(r *http.Request, rows EventRows, trees bool) (EventList, error) {
	page, sort := rows.page, rows.sort
	events, err := AnswerEvents(rows.events, s.fillEventPage(r.Context(), s.eventReads(), s.RequestReader(r), rows.events, rows.planViewer))
	if err != nil {
		return EventList{}, err
	}
	var next *string
	if len(events) > page.Limit {
		events = events[:page.Limit]
		address := nextEventList(r, events[page.Limit-1], sort)
		next = &address
	}
	if err := EventPageAtTheCut(r.Context(), events, "/items"); err != nil {
		return EventList{}, err
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	AttachEventTrees(events, reader)
	reader.Resolve()
	return EventList{LogPage: LogPage[ScopedEvent]{Items: ScopedEvents(events), Limit: page.Limit, Offset: page.Offset}, Next: next}, nil
}

func nextEventList(r *http.Request, last model.Event, sort QuerySort) string {
	sent := SentQuery(r)
	key, place := "after", last.ID
	switch {
	case sort.Descending:
		key = "before"
	case sent.Has("after_seq"):
		key, place = "after_seq", int64(last.Seq)
	}
	return continuation.CursorTarget(r.URL.EscapedPath(), sent, key, strconv.FormatInt(place, 10))
}
