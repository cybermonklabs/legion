package sightkit

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var SessionPositionRefusal = apicode.Refusal{Condition: apicode.SessionPositionConflict, Code: apicode.InvalidQuery}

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
	wirekit.PageQuery `dispatch:"private"`
	Sort              routing.QuerySort `query:"sort" enum:"last_seen,session_id" default:"-last_seen"`
	After             *string           `query:"after"`
}

// SessionPosition is the order and the page of a list of sessions, checked by SessionListQuery.Position.
type SessionPosition struct {
	query SessionListQuery
}

// Position refuses a read whose after does not go with its order or its offset.
func (query SessionListQuery) Position() (SessionPosition, error) {
	if query.After != nil && query.Sort != (routing.QuerySort{Field: "session_id"}) {
		return SessionPosition{}, wirekit.InputErrorf("after", SessionPositionRefusal.Code, "after reads the order of sort=session_id alone: send sort=session_id beside it")
	}
	if query.After != nil && query.Offset > 0 {
		return SessionPosition{}, wirekit.InputErrorf("after", SessionPositionRefusal.Code, "after and offset each say where the page starts: send one of them")
	}
	return SessionPosition{query}, nil
}

// SessionPage orders the rows in place and answers the page at the position.
func SessionPage[T any](newestFirst []T, position SessionPosition, sessionID func(T) string) wirekit.Page[T] {
	rows := newestFirst
	byID := func(left, right T) int { return strings.Compare(sessionID(left), sessionID(right)) }
	switch position.query.Sort {
	case routing.QuerySort{Field: "session_id"}:
		slices.SortFunc(rows, byID)
	case routing.QuerySort{Field: "session_id", Descending: true}:
		slices.SortFunc(rows, func(left, right T) int { return byID(right, left) })
	case routing.QuerySort{Field: "last_seen"}:
		slices.Reverse(rows)
	}
	return OrderedSessionPage(rows, position, sessionID)
}

// OrderedSessionPage answers the page at the position of rows that are in its order. It drops rows in place.
func OrderedSessionPage[T any](rows []T, position SessionPosition, sessionID func(T) string) wirekit.Page[T] {
	query, total := position.query, len(rows)
	if query.After != nil {
		rows = slices.DeleteFunc(rows, func(row T) bool { return sessionID(row) <= *query.After })
	}
	page := wirekit.PageOf(rows, query.PageQuery)
	page.Total = total
	return page
}
