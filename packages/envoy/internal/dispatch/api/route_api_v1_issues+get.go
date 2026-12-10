package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues",
	Auth:        authAny,
	Description: fmt.Sprintf("List issues; filters project, status (repeatable: the issues standing in any of those statuses; a blank value names none, and a value is matched as written, so a status the lifecycle does not hold matches no issue: alone it answers none, and beside another status it adds nothing), parent, label, priority (repeatable: 0-3, or none; a value matches the priority each issue resolves to, its resolved_priority, so a child with no priority of its own under a P0 issue is listed under 0, and none lists the issues that resolve none), advances (repeatable: a priority id, none for the work that advances no live priority or any for the work that advances one, own or inherited; several are a union), own (true keeps, of the issues the advances values answer, those whose own row names a priority a value matches and no issue above them carries it, so a child that only inherits a priority or restates one an issue above it carries is left out and none keeps nothing; without an advances value it filters nothing; advances=any&own=true over backlog and icebox is the second fault of GET /api/v1/priorities), open, updated_since, closed_since and closed_before (RFC3339; the issues closed at or after closed_since and before closed_before, so an open issue matches neither), route_status (live, no_holder or unknown; open issues only); ?pinned=true needs the person scope, since the pins are one person's. A malformed updated_since, closed_since or closed_before is 400 INVALID_UPDATED_SINCE, INVALID_CLOSED_SINCE or INVALID_CLOSED_BEFORE, and a closed_before at or before closed_since 400 INVALID_CLOSED_WINDOW. Each issue carries project, the key of the project it belongs to; closed_at, when it was closed or null while it is open; and progress: {tasks, children}, its spec's task-list items and its direct children as {done, total}, each null when it has none. Each issue carries "+issuePriorityFields+", as GET /api/v1/issues/{key} answers them. ?moved=true adds moved_at and moved_by to each issue standing in backlog or icebox: when it was moved there and who moved it, read from its newest issue.updated event that set one of the two statuses, as the second fault of GET /api/v1/priorities reads them; an issue standing elsewhere, or whose events do not reach back to the move, carries neither, and a listing without moved=true carries neither on any issue. Pages with limit (1-%d) and offset (0 or more; alone it pages %d): a paged answer is {issues, total, limit, offset}, total counting every issue the filters match; without either it is every matching issue as an array. A page of one priority's issues and nothing else (one advances id, and no key but open, limit, offset and after) also carries next_after, the cursor of its last row, when more rows follow, but only once the server sends that page's own statement, which it does once it has read the fills of priority_members' membership, fields and order done. Until then such a page carries no next_after even where more rows follow, so a caller that gets none pages on by total, limit and offset; the last page carries none either way. after=<next_after> reads the page after that row, in place of an offset: a page read by after answers offset 0, and its issues are the limit rows after the cursor's row, not the rows at [offset, offset+limit). after on any other listing, beside an offset other than 0, on such a page before the server sends its own statement, or that is no cursor such a page answered is 400 INVALID_QUERY. cursor is 400 INVALID_QUERY.", contracts.MaxIssuePageLimit, contracts.DefaultIssuePageLimit),
	Handler:     (*server).listIssues,
	Successor:   successorIs(http.MethodGet, "/issues"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the issues that existed then, each as it stood, under the same filters and order as now, paged by limit and offset alone: after is 400 INVALID_QUERY at a cut, from as_of or from a token, and no page at a cut carries next_after. At a cut, from as_of or from a token, route_status and pinned are 400 " + contracts.DispatchAsOfNotServed + " whatever their value, because the route roster and a person's pins keep no history."},
	Shape: routeShape{
		Status: http.StatusOK, Response: []model.IssueSummary{}, Params: issueListQuery{},
		// A request naming limit or offset is answered the page wrapper instead
		// (issue_page.go).
		Also: []routeAnswer{{Status: http.StatusOK, Body: model.IssueSummaryPage{}}},
	},
})
