package core

import (
	"context"

	"fmt"
	"net/http"

	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var (
	UndeclaredKeyRefusal = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
	LimitRefusal         = apicode.Refusal{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}
	OffsetRefusal        = apicode.Refusal{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset}
	PositionRefusal      = apicode.Refusal{Condition: apicode.PositionMalformed, Code: apicode.PositionInvalid}
)

var (
	EventIDsPastCapRefusal   = apicode.Refusal{Condition: apicode.OwnerEventIDsPastCap, Code: apicode.InvalidQuery}
	EventTypesInvalidRefusal = apicode.Refusal{Condition: apicode.OwnerEventTypesInvalid, Code: apicode.InvalidQuery}
)

func ListRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{UndeclaredKeyRefusal, LimitRefusal, OffsetRefusal}, more...)
}

var (
	SeqPosition = routing.PositionField{Field: "seq", Type: routing.PositionInteger}
)

const OwnerLogText = "Position: seq, each event's place in its owner's log. after=<seq> keeps the events above it and " +
	"before=<seq> those below it, both together a window; ids=<id>,<id>... (event ids, at most 50) keeps those events alone. " +
	"exclude_types=<type>,<type>... (event types, at most 50) leaves out the events of those types before limit and total " +
	"count; a blank exclude_types leaves out none, and an unknown type or an empty item in the list is 400 INVALID_QUERY. " +
	"sort=seq (the default, oldest first) or -seq; with no sort, a before alone reads down from it, newest first, so a before " +
	"past the last seq answers the newest page. limit 1 to 200 (default 200) and offset; total " +
	"the exact count of the events the filters keep. An after above the log's last seq, or an after or a before that is no " +
	"integer from 0 to 2147483647 (the largest seq the store holds), is 400 POSITION_INVALID naming the parameter and " +
	"seq; more than 50 ids or more than 50 types is 400 INVALID_QUERY."

type OwnerEventsV2Query struct {
	PageQuery    `dispatch:"private"`
	After        *string           `query:"after"`
	Before       *string           `query:"before"`
	IDs          []int64           `query:"ids,comma" min:"1"`
	ExcludeTypes []string          `query:"exclude_types,comma"`
	Sort         routing.QuerySort `query:"sort" enum:"seq" default:"seq"`
}

const MaxEventIDs = 50

type logPositions struct {
	After, Before *int64 `json:"-" dispatch:"private"`
}

// IntegerPositions reads after and before as positions in a log whose field is an integer. It refuses an
// after above the position that last gives.
func IntegerPositions(after, before *string, field string, last func() (int64, error)) (logPositions, error) {
	var positions logPositions
	for _, position := range []struct {
		name string
		raw  *string
		into **int64
	}{{"after", after, &positions.After}, {"before", before, &positions.Before}} {
		if position.raw == nil {
			continue
		}
		value, err := IntegerPosition(position.name, *position.raw, field)
		if err != nil {
			return logPositions{}, err
		}
		*position.into = &value
	}
	if positions.After == nil {
		return positions, nil
	}
	highest, err := last()
	if err != nil {
		return logPositions{}, err
	}
	return positions, AfterWithin(*positions.After, highest, field)
}

// AfterWithin refuses after where it is above highest, the last position of a log whose field is an integer.
func AfterWithin(after, highest int64, field string) error {
	if after <= highest {
		return nil
	}
	return Errorf(apicode.PositionInvalid,
		"after is %d, above this log's last %s, %d: no %s above it has been written", after, field, highest, field)
}

// IntegerPosition reads raw, the value of the parameter name, as a position in a log whose field is an
// integer.
func IntegerPosition(name, raw, field string) (int64, error) {
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, Errorf(apicode.PositionInvalid, "%s reads this log's %s, an integer of 0 or more; %q is none", name, field, raw)
	}
	return value, nil
}

// SeqWithin refuses value, the seq that the parameter name gives, where it is above each seq that the store
// can hold.
func SeqWithin(name string, value int64) error {
	if FitsIntegerColumn(value) {
		return nil
	}
	return Errorf(apicode.PositionInvalid,
		"%s reads this log's %s, an integer from 0 to %d; %d is none", name, SeqPosition.Field, MaxIntegerColumn, value)
}

func knownPosition(last int64) func() (int64, error) {
	return func() (int64, error) { return last, nil }
}

func (s *Server) HighestEventID(ctx context.Context) func() (int64, error) {
	return func() (int64, error) { return events.HighestID(ctx, s.Deps.Store.Pool) }
}

func LogOrder(r *http.Request, sort routing.QuerySort, field string, positions logPositions) routing.QuerySort {
	if decoded, ok := DecodedV2(r); ok {
		if _, named := decoded.Values["sort"]; named {
			return sort
		}
	}
	switch {
	case positions.After != nil:
		return routing.QuerySort{Field: field}
	case positions.Before != nil:
		return routing.QuerySort{Field: field, Descending: true}
	}
	return sort
}

func SqlDirection(sort routing.QuerySort) string {
	if sort.Descending {
		return "desc"
	}
	return "asc"
}

type OwnerEventsRead struct {
	logPositions
	Ids          []int64           `json:"-" dispatch:"private"`
	ExcludeTypes []string          `json:"-" dispatch:"private"`
	Sort         routing.QuerySort `json:"-" dispatch:"private"`
	Page         PageQuery         `json:"-" dispatch:"private"`
}

func OwnerEventsReadOf(r *http.Request, query OwnerEventsV2Query, last int64) (OwnerEventsRead, error) {
	positions, err := IntegerPositions(query.After, query.Before, SeqPosition.Field, knownPosition(last))
	if err != nil {
		return OwnerEventsRead{}, err
	}
	for _, position := range []struct {
		name  string
		value *int64
	}{{"after", positions.After}, {"before", positions.Before}} {
		if position.value == nil {
			continue
		}
		if err := SeqWithin(position.name, *position.value); err != nil {
			return OwnerEventsRead{}, err
		}
	}
	if len(query.IDs) > MaxEventIDs {
		return OwnerEventsRead{}, Errorf(apicode.InvalidQuery, "ids names %d events; it names at most %d", len(query.IDs), MaxEventIDs)
	}
	excludeTypes, err := parseEventExcludeTypes(query.ExcludeTypes)
	if err != nil {
		return OwnerEventsRead{}, err
	}
	return OwnerEventsRead{
		logPositions: positions, Ids: query.IDs, ExcludeTypes: excludeTypes,
		Sort: LogOrder(r, query.Sort, SeqPosition.Field, positions), Page: query.PageQuery,
	}, nil
}

func OwnerEventsPage(ctx context.Context, owner Owner, read OwnerEventsRead) (page, where string, pageArguments, whereArguments []any, err error) {
	var arguments []any
	argument := func(value any) string {
		arguments = append(arguments, value)
		return "$" + strconv.Itoa(len(arguments))
	}
	var conditions []string
	switch {
	case owner.IssueKey != nil:
		conditions = append(conditions, "e.issue_key = "+argument(*owner.IssueKey))
	case owner.ArtifactID != nil:
		conditions = append(conditions, "e.artifact_id = "+argument(*owner.ArtifactID))
	default:
		return "", "", nil, nil, Errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	if read.After != nil {
		conditions = append(conditions, "e.seq > "+argument(*read.After))
	}
	if read.Before != nil {
		conditions = append(conditions, "e.seq < "+argument(*read.Before))
	}
	if len(read.Ids) > 0 {
		conditions = append(conditions, "e.id = any("+argument(read.Ids)+")")
	}
	if len(read.ExcludeTypes) > 0 {
		var kept string
		kept, arguments = keptTypesSQL(ctx, read.ExcludeTypes, arguments)
		conditions = append(conditions, kept)
	}
	where = ` where ` + strings.Join(conditions, " and ")
	whereArguments = arguments[:len(arguments):len(arguments)]
	page = where + ` order by e.seq ` + SqlDirection(read.Sort) +
		` limit ` + argument(read.Page.Limit) + ` offset ` + argument(read.Page.Offset)
	return page, where, arguments, whereArguments, nil
}

func (s *Server) ReadOwnerEventsV2(ctx context.Context, who model.Actor, owner Owner, read OwnerEventsRead) (Page[model.Event], error) {
	return s.readOwnerEventsV2(ctx, s.eventReads(), who, owner, read)
}

// ReadOwnerEventsV2In is ReadOwnerEventsV2 in the snapshot of tx.
func (s *Server) ReadOwnerEventsV2In(ctx context.Context, tx pgx.Tx, who model.Actor, owner Owner, read OwnerEventsRead) (Page[model.Event], error) {
	return s.readOwnerEventsV2(ctx, s.eventReadsIn(tx), who, owner, read)
}

func (s *Server) readOwnerEventsV2(ctx context.Context, reads eventReads, who model.Actor, owner Owner, read OwnerEventsRead) (Page[model.Event], error) {
	selection, where, arguments, counted, err := OwnerEventsPage(ctx, owner, read)
	if err != nil {
		return Page[model.Event]{}, err
	}
	var total int
	if err := reads.rows.QueryRow(ctx, `select count(*) from events e`+where, counted...).Scan(&total); err != nil {
		return Page[model.Event]{}, fmt.Errorf("count the owner's events: %w", err)
	}
	arguments = append(arguments, refs.VisibilityArg(who))
	events, err := AnswerEvents(s.readEventPage(ctx, reads, who, scopedEventRows, eventScopedSelect.At(len(arguments))+selection, arguments...))
	if err != nil {
		return Page[model.Event]{}, err
	}
	return NewPage(events, total, read.Page), nil
}

func BoolOrder(left, right bool) int {
	switch {
	case left == right:
		return 0
	case left:
		return 1
	}
	return -1
}
