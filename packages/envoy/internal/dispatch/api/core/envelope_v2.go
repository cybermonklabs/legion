package core

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type Page[T any] = dispatchwire.Page[T]

type LogPage[T any] struct {
	Items  []T  `json:"items"`
	Total  *int `json:"total"`
	Limit  int  `json:"limit"`
	Offset int  `json:"offset"`
}

func NewPage[T any](items []T, total int, query PageQuery) Page[T] {
	return routing.NewPage(items, total, query)
}

func PageOf[T any](items []T, query PageQuery) Page[T] {
	return routing.PageOf(items, query)
}

var SessionPositionRefusal = apicode.Refusal{Condition: apicode.SessionPositionOutsideItsOrder, Code: apicode.InvalidQuery}

const SessionOrderText = "sort=-last_seen (the default) lists the newest heartbeat first, then by session_id; " +
	"sort=session_id lists by session_id in byte order; sort=last_seen and sort=-session_id reverse every term of " +
	"those. A heartbeat moves a session in the order of last_seen, so a reader of several pages in that order can " +
	"miss a session. Such a reader sends sort=session_id, and for each next page after=<the last session_id it was " +
	"answered>. after keeps the sessions whose session_id is above it in byte order; it may name a session that has " +
	"left or never was, and the page then starts at the first session_id above it. total is the number of sessions in " +
	"the list, also with after, so the last page is the one with fewer items than its limit, and after a full last " +
	"page the next one is empty. A reader sends either after or offset: after with an offset above 0, with no sort " +
	"or with another one, sort=-session_id included, is 400 INVALID_QUERY. "

type SessionListQuery struct {
	PageQuery `dispatch:"private"`
	Sort      routing.QuerySort `query:"sort" enum:"last_seen,session_id" default:"-last_seen"`
	After     *string   `query:"after"`
}

func (query SessionListQuery) CheckPosition() error {
	if query.After == nil {
		return nil
	}
	if query.Sort != (routing.QuerySort{Field: "session_id"}) {
		return Errorf(apicode.InvalidQuery, "after reads the order of sort=session_id alone: send sort=session_id beside it")
	}
	if query.Offset > 0 {
		return Errorf(apicode.InvalidQuery, "after and offset each say where the page starts: send one of them")
	}
	return nil
}

func SessionPage[T any](newestFirst []T, query SessionListQuery, sessionID func(T) string) Page[T] {
	rows, byID := newestFirst, query.Sort.Field == "session_id"
	if byID {
		slices.SortFunc(rows, func(left, right T) int { return strings.Compare(sessionID(left), sessionID(right)) })
	}
	if query.Sort.Descending == byID {
		slices.Reverse(rows)
	}
	total := len(rows)
	if query.After != nil {
		rows = slices.DeleteFunc(rows, func(row T) bool { return sessionID(row) <= *query.After })
	}
	page := PageOf(rows, query.PageQuery)
	page.Total = total
	return page
}

const IncludedPageMax = 20

func IncludedPageLimitText(bounds routing.ListBounds, query any) string {
	schema, err := CompileV2Query(query)
	if err != nil {
		panic(fmt.Sprintf("includedPageLimitText(%T): %v", query, err))
	}
	if schema.Rendering == nil {
		panic(fmt.Sprintf("includedPageLimitText(%T): its query names no include member that renders each listed row (renders)", query))
	}
	least, fallback, most := bounds.Limits()
	return fmt.Sprintf("limit %d to %d (default %d), and %s, and offset;", least, most, fallback,
		routing.IncludedPageText(bounds, schema.Rendering.Renders))
}
