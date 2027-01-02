package lists

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightFiltered,

	OnRequestPool: true,
	OwnerRules:    []ownerrule.Rule{store.OwnerReadsIssueInheritance},
	Description: fmt.Sprintf("List issues; filters project, status (repeatable: the issues standing in any of those statuses; a blank value names none, and a value is matched as written, so a status the lifecycle does not hold matches no issue: alone it answers none, and beside another status it adds nothing), parent, label, priority (repeatable: 0-3, or none; a value matches the priority each issue resolves to, its resolved_priority, so a child with no priority of its own under a P0 issue is listed under 0, and none lists the issues that resolve none), advances (repeatable: a priority id, none for the work that advances no live priority or any for the work that advances one, own or inherited; several are a union), own (true keeps, of the issues the advances values answer, those whose own row names a priority a value matches and no issue above them carries it, so a child that only inherits a priority or restates one an issue above it carries is left out and none keeps nothing; without an advances value it filters nothing; advances=any&own=true over backlog and icebox is the second fault of GET /api/v1/priorities), open, updated_since, closed_since and closed_before (RFC3339; the issues closed at or after closed_since and before closed_before, so an open issue matches neither), route_status (open issues only); ?pinned=true needs the person scope, since the pins are one person's. A malformed updated_since, closed_since or closed_before is 400 INVALID_UPDATED_SINCE, INVALID_CLOSED_SINCE or INVALID_CLOSED_BEFORE, and a closed_before at or before closed_since 400 INVALID_CLOSED_WINDOW. Each issue carries closed_at, when it was closed or null while it is open, and progress: {tasks, children}, its spec's task-list items and its direct children that the caller can see as {done, total}, each null when it has none. Each issue carries "+issuekit.IssuePriorityFields+", as GET /api/v1/issues/{key} answers them. ?moved=true adds moved_at and moved_by to each issue standing in backlog or icebox: when it was moved there and who moved it, read from its newest issue.updated event that set one of the two statuses, as the second fault of GET /api/v1/priorities reads them; an issue standing elsewhere, or whose events do not reach back to the move, carries neither, and a listing without moved=true carries neither on any issue. Pages with limit (1-%d) and offset (0 or more; alone it pages %d): a paged answer is {issues, total, limit, offset}, total counting every issue the filters match; without either it is every matching issue as an array. A page of one priority's issues and nothing else (one advances id, and no key but open, limit, offset and after) also carries next_after, the cursor of its last row, when more rows follow; the last page carries none. after=<next_after> reads the page after that row, in place of an offset, so a row that enters or leaves the list before the cursor shifts no row of the pages after it: a page read by after answers offset 0, and its issues are the limit rows after the cursor's row, not the rows at [offset, offset+limit). after on any other listing, beside an offset other than 0, or that is no cursor such a page answered is 400 INVALID_QUERY. No other page carries next_after, and a release before this one ignores after and answers the first page. cursor is 400 INVALID_QUERY."+
		" If status is absent or every status value is blank, the filter accepts issues of every status. "+
		"Repeat project to keep issues of any named project. Absent or blank-only project selects every project. "+
		"A repeated, blank, non-integer, or out-of-range limit or offset returns 400 INVALID_QUERY and names "+
		"the parameter. Any cursor also returns 400 INVALID_QUERY and names cursor. With no order, or "+
		"order=status, results sort by status, rank, creation time, then key. order=rank sorts them in the one "+
		"board order across every project: rank in byte order, then creation time, then key in byte order; any "+
		"other order returns 400 INVALID_QUERY. If a match or its order changes between offset pages, a reader can "+
		"see a row twice or miss it. Read the unpaged array to get every match in one response. The unpaged "+
		"array of the present streams from one repeatable read, read only snapshot. An array of fewer than "+
		"%d rows is written once all its rows are read. A longer one has %d rows in its first write and up to %d "+
		"in each block after it. The array of one priority, with one advances value and no other query key but "+
		"open, has up to %d rows in its first block too while it holds fewer than %d. "+
		"Each holds the bytes the whole read writes, within the server's "+
		"DISPATCH_ISSUE_STREAM_BOUND (%d seconds unless set). A failure before its first write "+
		"answers as the whole read does. A failure after it, the bound, or a client close ends the body "+
		"early and drops the connection, so the client reads an array cut before its end. All filters "+
		"are optional. updated_since is an inclusive RFC3339 time. It matches changes to the issue and later "+
		"issue events. Repeat priority to match any listed value. Each value must be 0, 1, 2, 3, or none. Any "+
		"other value returns 400 INVALID_PRIORITY. route_status accepts live, holder_unresponsive, no_holder, "+
		"or unknown. Other nonempty values return 400 INVALID_ROUTE_STATUS. This filter keeps open issues in "+
		"the given route state, regardless of priority. If matching issues have routes, a live, holder_unresponsive, or "+
		"no_holder filter requires a listener list. A refilling list returns 503 ENVOY_REFILLING with "+
		"Retry-After. No listener answer returns 503 ENVOY_UNAVAILABLE. Repeat advances for a union of "+
		"matches. A live priority ID matches issues that advance it on their own or through any ancestor, "+
		"including parents in another project. An unknown or non-live priority ID matches nothing. none "+
		"matches issues with no live priority relation. any matches the rest. A blank advances value returns "+
		"400 INVALID_ADVANCES. GET /api/v1/priorities reports two shortened fault lists. Use advances=none "+
		"with statuses in_progress, testing, needs_review, and retro for the full first list. Use "+
		"advances=any and own=true with backlog and icebox for the full second list. An issue has no moved_at "+
		"or moved_by outside backlog or icebox, or if no recorded event shows the move. Without moved=true, "+
		"the listing does not read events for moved_at or moved_by. A summary includes key, title, status, "+
		"priority, resolved_priority, priority_from, parent, assignee, route, route_status, route_holder, "+
		"route_status_reason, updated_at, closed_at, last_seq, and open_asks. closed_at is null while the "+
		"issue is open. The issue list, pinned list, and issue read resolve route_status from the shared copy "+
		"of the listener's GET /v1/sessions. The database stores it in route_roster. A successful answer "+
		"serves for up to %d seconds. Concurrent reads on one process share a fetch. The listener has %d "+
		"seconds to answer. A failed fetch serves unknown for %d seconds before another fetch, unless the "+
		"caller requests a filter that needs a listener answer. The status is live when a live session "+
		"receives the route. route_holder names the session for live or holder_unresponsive. route_status is "+
		"holder_unresponsive when the session that receives the route missed its heartbeats. It is no_holder "+
		"when the route has no listed holder or one that the "+
		"reader may not see, or is a role of a project that the reader may not see. It is unknown if the listener gave no list, and null if the "+
		"issue has no route. route_status_reason is refilling when the listener cannot yet provide its list. "+
		"It is unreachable when the listener is not configured, times out, or otherwise fails. The reason is "+
		"null unless route_status is unknown. A refilling list never means no_holder. The issue list and "+
		"pinned list, the single-issue read, create and PATCH responses, and issue.created, issue.updated, "+
		"and issue.closed events all carry priority, resolved_priority, and priority_from. priority is the "+
		"issue's own priority, from 0 to 3, or null. resolved_priority is its own priority or the nearest "+
		"ancestor's priority, across projects, within %d parent links. priority_from identifies that ancestor "+
		"or is null for an own or unset priority. Both resolved fields are always present. If no priority "+
		"exists within the parent-link limit, resolved_priority is null and the read succeeds. An absent "+
		"resolved_priority tells the Legion daemon that Dispatch does not resolve priorities. Consumers use "+
		"resolved_priority to show, filter, sort, and count by priority. These include issue filtering, Inbox "+
		"rows and Mark all read, open ask sorting, the Legion board, the architecture tree, and delivery "+
		"views. A limited member gets only the issues of the projects that name them. To them advances is "+
		"empty and advances_revision 0 on every row, so advances=none keeps every issue and any other "+
		"advances value none.",
		contracts.MaxIssuePageLimit, contracts.DefaultIssuePageLimit, defaultIssueStreamBlockCap, defaultIssueStreamBlockSize, defaultIssueStreamBlockCap,
		defaultIssueStreamBlockCap, priorityStreamFirstBlocks*defaultIssueStreamBlockCap,
		core.WholeDurationUnits(apiissues.DefaultIssueStreamBound, time.Second),
		core.WholeDurationUnits(core.RouteRosterTTL, time.Second), core.WholeDurationUnits(core.RouteRosterTimeout, time.Second),
		core.WholeDurationUnits(core.RouteRosterSilenceTTL, time.Second), refs.IssueDepthCap,
	),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listIssues(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/issues"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route lists the issues that existed then, each as it stood, under the same filters and order as now, paged by limit and offset alone: after is 400 INVALID_QUERY at a cut, from as_of or from a token, and no page at a cut carries next_after. At a cut, from as_of or from a token, route_status and pinned are 400 " + contracts.DispatchAsOfNotServed + " whatever their value, because the route roster and a person's pins keep no history."},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: []displaymodel.IssueSummary{}, Params: issueListQuery{},
		Also: []routing.StatusBody{{Status: http.StatusOK, Body: displaymodel.IssueSummaryPage{}}},
	},
	AbsentFields: slices.Concat(asof.IssueListingFields("/*"), asof.IssueListingFields("/issues/*")),
})
