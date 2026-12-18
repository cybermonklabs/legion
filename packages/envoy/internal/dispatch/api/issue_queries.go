package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueStatusOrderSQL is the case over subject, an issue's status, that orders it by Dispatch's
// canonical lifecycle: model.IssueStatuses in order from 1.
func issueStatusOrderSQL(subject string) string {
	var order strings.Builder
	order.WriteString("case " + subject)
	for index, status := range model.IssueStatuses {
		fmt.Fprintf(&order, "\n\t\twhen '%s' then %d", status, index+1)
	}
	order.WriteString("\n\t\tend")
	return order.String()
}

var issueStatusCase = issueStatusOrderSQL("i.status")

// The listing has four statement texts: unpaged and paged, each of them pinned or not
// (issueSummaryQuery writes them). A request that names a page and no route_status filter runs
// the paged text, which cuts the page in SQL and answers `total` beside it; a route_status
// request keeps the unpaged text and listIssues' own page cut, because that filter runs in Go
// after the Envoy roster enrichment and total must count what is left after it. pgx caches a
// plan for each text, so neither shape replans the other's. A listing at a cut (asof) runs the
// unpaged or the paged text written for a cut, which reads the priorities live at the cut and no
// component member (listingAtCut); a pinned listing at a cut is refused
// (refuseListingFilterAtCut), so it has no such text.
var (
	listIssuesQuery           = issueSummaryQuery(false, false, true, listingWalk)
	listPinnedIssuesQuery     = issueSummaryQuery(true, false, true, listingWalk)
	listIssuesPageQuery       = issueSummaryQuery(false, true, true, listingWalk)
	listPinnedIssuesPageQuery = issueSummaryQuery(true, true, true, listingWalk)
	listIssuesQueryAtCut      = issueSummaryQuery(false, false, true, listingAtCut)
	listIssuesPageQueryAtCut  = issueSummaryQuery(false, true, true, listingAtCut)
)

// The walking texts of GET /api/v2/issues and GET /api/v2/projects/{key}/issues, as
// listIssuesQuery and the three beside it are /api/v1's, over the filters of /api/v2
// (issueListFiltersV2): the same joins, order and page cut, so the two versions answer the same
// rows for the same filters, and the two paged texts that read the page after a position of the
// order, which GET /api/v2/issues alone takes (positionSeeks). /api/v2 answers no listing at a cut
// (v2AsOf), so it has no text for one.
var (
	listIssuesV2Query            = issueListingQuery(listingForm{readAdvances: true}, listingWalk, issueListOrdering{}, "", listingRowsV2)
	listPinnedIssuesV2Query      = issueListingQuery(listingForm{pinned: true, readAdvances: true}, listingWalk, issueListOrdering{}, "", listingRowsV2)
	listIssuesV2PageQuery        = issueListingQuery(listingForm{paged: true, readAdvances: true}, listingWalk, issueListOrdering{}, "", listingRowsV2)
	listPinnedIssuesV2PageQuery  = issueListingQuery(listingForm{pinned: true, paged: true, readAdvances: true}, listingWalk, issueListOrdering{}, "", listingRowsV2)
	listIssuesV2AfterQuery       = issueListingQuery(listingForm{paged: true, after: true, readAdvances: true}, listingWalk, issueListOrdering{}, "", listingRowsV2)
	listPinnedIssuesV2AfterQuery = issueListingQuery(listingForm{pinned: true, paged: true, after: true, readAdvances: true}, listingWalk, issueListOrdering{}, "", listingRowsV2)
)

// listingShapes are the texts of one source a listing of the present picks from (pick): the
// unpaged and the paged text, each of them pinned or not, and for a /api/v2 order the paged text
// that reads the page after a position of the order (positionSeeks), pinned or not, empty on
// /api/v1, which reads no position.
type listingShapes struct {
	unpaged, pinned, paged, pinnedPaged string
	after, pinnedAfter                  string
}

// pick is the text of the shape a listing of the present sends: the paged one where SQL cuts the
// page, and the pinned one where the request lists the reader's pinned issues alone.
func (shapes listingShapes) pick(pinned, paged bool) string {
	switch {
	case pinned && paged:
		return shapes.pinnedPaged
	case pinned:
		return shapes.pinned
	case paged:
		return shapes.paged
	}
	return shapes.unpaged
}

// pickAfter is the paged text a listing of the present sends to read the page after a position:
// the pinned one where the request lists the reader's pinned issues alone.
func (shapes listingShapes) pickAfter(pinned bool) string {
	if pinned {
		return shapes.pinnedAfter
	}
	return shapes.after
}

// listingShapesV1 are the four texts of source that /api/v1's listing sends (issueSummaryQuery),
// and listingShapesV2 the six of /api/v2's, over its filters (issueListFiltersV2), as
// listIssuesV2Query and the five beside it are written. An ungrouped creation page read after a
// position reads issues_created_order from the position as an indexed page does, its filters
// fenced per candidate (fencedPageFilters), so a generic plan seeks the index rather than sorting
// what the inlined filters let through; the page with no position keeps its own text
// (issueListFilteredForOrder).
func listingShapesV1(source issueListingSource) listingShapes {
	return listingShapesOf(func(pinned, paged, _ bool) string { return issueSummaryQuery(pinned, paged, true, source) }, false)
}

func listingShapesV2(source issueListingSource, order issueListOrdering) listingShapes {
	return listingShapesOf(func(pinned, paged, after bool) string {
		pageProject := ""
		if after && order.ungroupedCreation() {
			pageProject = issueListProjectFilterV2
		}
		return issueListingQuery(listingForm{pinned: pinned, paged: paged, after: after, readAdvances: true}, source, order, pageProject, listingRowsV2)
	}, true)
}

// fencedPageFilters is the where clause of a page read from an index held in its order
// (issueListingQuery's pageProject), over filters whose project arm is project: the project arm
// stays visible to the index scan, and the other filters are tested per candidate behind OFFSET 0.
// Without that boundary, a generic plan multiplies their unknown selectivities down to one row and
// sorts the whole table instead of reading the ordered index into the page limit.
func fencedPageFilters(filters, project string) string {
	return "where " + project + " and exists (select 1 " + strings.Replace(filters, "where "+project, "where true", 1) + " offset 0)"
}

// listingShapesOf are the four texts write writes for pinned and paged, and where after holds,
// the two paged texts it writes that read the page after a position, pinned and not.
func listingShapesOf(write func(pinned, paged, after bool) string, after bool) listingShapes {
	shapes := listingShapes{unpaged: write(false, false, false), pinned: write(true, false, false), paged: write(false, true, false), pinnedPaged: write(true, true, false)}
	if after {
		shapes.after, shapes.pinnedAfter = write(false, true, true), write(true, true, true)
	}
	return shapes
}

// listingTexts are the texts one version's listing of the present picks from (selectText,
// selectAfterText): the shapes walking, stored and resolved.
//
// Once the fill of priority_members has recorded itself done (server.priorityMembersFilled), a
// listing of the present whose request names an `advances` key takes the filter's members and
// each row's `advances` from that table, in the stored texts (server.listingSource). Until then,
// at a cut, and for a request that names no `advances` key, it sends the walking texts, which walk
// issues.parent_key. Once the fill of issue_resolved has recorded itself done too
// (server.issueResolvedFilled), the listing that would send a stored text sends the resolved one
// instead, which takes each row's repository, priority and component owner from issue_resolved
// rather than from the walk up its chain (listingResolved). All three answer the same bytes:
// TestAPriorityListAnswersAsTheMergeBaseAnswers holds the resolved texts to main's,
// TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheResolvedFill the stored ones, and
// TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheFill the walking ones.
type listingTexts struct {
	walk, stored, resolved listingShapes
}

// listingTextsV1 are the texts listIssues picks from for a listing of the present, and
// listingTextsV2 the texts answerIssueListV2 picks from. Each version's walking texts are the ones
// the package names (listIssuesQuery and the three beside it, listIssuesV2Query and the five
// beside it).
var (
	listingTextsV1 = listingTexts{
		walk:     listingShapes{unpaged: listIssuesQuery, pinned: listPinnedIssuesQuery, paged: listIssuesPageQuery, pinnedPaged: listPinnedIssuesPageQuery},
		stored:   listingShapesV1(listingStored),
		resolved: listingShapesV1(listingResolved),
	}
	listingTextsV2 = listingTexts{
		walk: listingShapes{
			unpaged: listIssuesV2Query, pinned: listPinnedIssuesV2Query, paged: listIssuesV2PageQuery, pinnedPaged: listPinnedIssuesV2PageQuery,
			after: listIssuesV2AfterQuery, pinnedAfter: listPinnedIssuesV2AfterQuery,
		},
		stored:   listingShapesV2(listingStored, issueListOrdering{}),
		resolved: listingShapesV2(listingResolved, issueListOrdering{}),
	}
)

// issueListOrdering describes one v2 order. Group directions never follow the sort direction.
// storedPriority is set only after the committed issue_resolved fill is read-ready.
type issueListOrdering struct {
	sort           querySort
	group          string
	storedPriority bool
}

func (order issueListOrdering) needsPriority() bool {
	return order.sort.Field == "priority" || order.group == "priority"
}

// ungrouped reports whether order groups by nothing: group=none, or the zero order the package's
// default texts are built with (listIssuesV2Query and the five beside it).
func (order issueListOrdering) ungrouped() bool {
	return order.group == "" || order.group == "none"
}

// ungroupedCreation reports whether order is a creation order that groups by nothing, whose page
// reads issues_created_order (issueListFilteredForOrder, and listingShapesV2 after a position).
func (order issueListOrdering) ungroupedCreation() bool {
	return order.sort.Field == "created" && order.ungrouped()
}

// issueOrderField is one field of a /api/v2 listing order (issueListOrdering.fields): its name in
// the order's position (issueListPositions, issuePositionValues), the expression the order sorts
// by over the issue aliased i, whether it descends, where a null sorts, empty for a field that is
// never null, and compareAs, a format of one %s that the position's bound value
// (issuePositionValue.bound) is compared with the expression as, empty for the value itself: a
// walk that sorts by an expression of its own over a field's value states it there
// (resolvedWalkFields).
type issueOrderField struct {
	name, expression string
	descending       bool
	nulls            string
	compareAs        string
}

// term is the field's term of an order over expression, the field's own or a column that holds
// it: expression, then the field's direction and where its null sorts.
func (field issueOrderField) term(expression string) string {
	direction := " asc"
	if field.descending {
		direction = " desc"
	}
	return expression + direction + field.nulls
}

// fields are the fields order sorts by, in its order, priority the expression of the priority
// each issue resolves to: the group's field first, always ascending, then the sort's, each tie
// broken by the next, the key last. sql writes them, and the order's position names them
// (issueListPositions), so a page read after a position compares the very expressions it sorts
// by (positionSeeks). The board rank's three fields are issueRankOrder's, or issueRankOrderDesc's
// for a descending sort (rankOrderFields), the declarations the board order's inventory reads
// (rankorder's TestEveryBoardOrderIsTheOneOrder), so every order that breaks a tie by rank breaks
// its last by the key in the database's collation; a creation or update order breaks it by the
// key in byte order (issueKeyByteOrder), as the project group orders project keys, and as
// issues_created_order, the two grouped creation indexes and both indexes of issue_last_event hold
// it. An update order sorts by the id of the issue's newest event, 0 for an issue with none
// (issueLastEventOrder), so newest first is sort=-updated and an issue with no event is its last.
// fields runs as the texts are built, never per read.
func (order issueListOrdering) fields(priority string) []issueOrderField {
	descending := order.sort.Descending
	field := func(name, expression string) issueOrderField {
		return issueOrderField{name: name, expression: expression, descending: descending}
	}
	rank := rankOrderFields(issueRankOrder)
	if descending {
		rank = rankOrderFields(issueRankOrderDesc)
	}
	var fields []issueOrderField
	switch order.group {
	case "project":
		fields = append(fields, issueOrderField{name: "project", expression: `i.project_key collate "C"`})
	case "status":
		fields = append(fields, issueOrderField{name: "status", expression: issueStatusCase})
	case "priority":
		fields = append(fields, issueOrderField{name: "priority", expression: priority, nulls: " nulls last"})
	}
	switch order.sort.Field {
	case "rank":
		return append(fields, rank...)
	case "priority":
		sorted := field("priority", priority)
		sorted.nulls = " nulls last"
		if descending {
			sorted.nulls = " nulls first"
		}
		return append(append(fields, sorted), rank...)
	case "updated":
		return append(fields, field("last_event_id", issueLastEventOrder), field("key", issueKeyByteOrder))
	case "created":
		return append(fields, field("created_at", "i.created_at"), field("key", issueKeyByteOrder))
	}
	return append(append(fields, field("status", issueStatusCase)), rank...)
}

// issueKeyByteOrder is the key of the issue aliased i in byte order, the last field of a /api/v2
// creation or update order (issueListOrdering.fields), whatever the database's collation.
const issueKeyByteOrder = `i.key collate "C"`

// issueLastEventID is the id of the newest event of the issue aliased i, null where it has none,
// the last_event_id every row of the /api/v2 lists answers: its row of issue_last_event, read by
// key. A process of this build serves only after its boot filled the table
// (store.FillIssueLastEventIDs, which exits the boot where it fails), and the triggers of
// 20261203094525 and the append (events.Broker) keep each row at the issue's newest event id from
// then on, so every issue with an event has its row and an issue with none has no row.
const issueLastEventID = `(select l.last_event_id from issue_last_event l where l.key = i.key)`

// issueLastEventOrder is what an update order sorts the issue aliased i by (issueListOrdering's
// field last_event_id): issueLastEventID, and 0 for an issue with no event, which no event id is,
// so the field is never null and a position past it is one row comparison an index can seek.
const issueLastEventOrder = `coalesce(` + issueLastEventID + `, 0)`

// issueLastEventTailEnd is an upper bound of the project keys of a grouped last-update page's
// tail (lastEventPageRows) that no project key reaches: U+10FFFF in byte order, above every key
// projectKeyPattern admits.
const issueLastEventTailEnd = `chr(1114111) collate "C"`

// orderColumns are fields as an indexed page's leaf selects them, each as seek_<n>, and as the
// leaf orders by them, each with its direction and its nulls (issueOrderField.term).
func orderColumns(fields []issueOrderField) (selected, ordered string) {
	selects, orders := make([]string, len(fields)), make([]string, len(fields))
	for index, field := range fields {
		selects[index] = fmt.Sprintf("%s as seek_%d", field.expression, index+1)
		orders[index] = field.term(field.expression)
	}
	return strings.Join(selects, ", "), strings.Join(orders, ", ")
}

// seekOrder is the order of rows, aliased alias, that select fields as orderColumns does, each as
// its seek_<n>: the order of a union of leaves (alias seek), and of a walked page's rows as listed
// carries them (issueListingQuery). A field that repeats an earlier one, as group=priority
// sort=priority's walk repeats the priority (resolvedWalkFields), adds nothing to the order and is
// left out of it: the planner cannot know two columns of a union equal, so it would sort rows a
// leaf's index already holds in the order.
func seekOrder(fields []issueOrderField, alias string) string {
	terms := make([]string, 0, len(fields))
	for index, field := range fields {
		if slices.Contains(fields[:index], field) {
			continue
		}
		terms = append(terms, field.term(fmt.Sprintf("%s.seek_%d", alias, index+1)))
	}
	return strings.Join(terms, ", ")
}

// anyOfSeeks is the condition of the filtered rows past a position, the union of seeks
// (positionSeeks), appended to a where clause; none where there is no position.
func anyOfSeeks(seeks []string) string {
	if len(seeks) == 0 {
		return ""
	}
	return "\n\t\t\t  and ((" + strings.Join(seeks, ")\n\t\t\t   or (") + "))"
}

// lastEventPageRows writes a last-update page of every project, of one or of several, or of every
// project grouped by project (updatedIssueListsV2, groupedIssueListsV2), over filters, whose
// project arm is pageProject, as issueListingQuery's indexed page reads it: terms, the WITH members
// its page reads, each followed by a comma, the page, which selects each row's key and its seek
// columns (orderColumns) in the order and cuts the limit and the offset itself, and the answer's
// order over those columns as listed carries them. The rows come from two parts:
//
//   - The walk of issue_last_event in the order (lastEventWalkFields):
//     issue_last_event_last_event_id backwards across projects, and
//     issue_last_event_project_last_event_id for one project or grouped by project, each candidate
//     tested against its issue, read by key, and the filters behind OFFSET 0 (fencedPageFilters'
//     reason), so no plan joins the walk to every issue and sorts the join, one leaf for each seek
//     of a position (positionSeeks' indexed), each with an order and a limit of its own, as the
//     board order's seeks are (issueListingQuery). Every issue with an event has its row at its
//     newest event id (issueLastEventID says why).
//   - The tail: the issues with no row, which have no event, answer null and sort as 0
//     (issueLastEventOrder), so newest first lists them after every issue of their group that
//     has an event, by key in byte order (lastEventTailFields). last_event_walked counts the first
//     limit plus offset rows of the walk, and last_event_tail reads, only where the walk falls
//     short of them (or, grouped, where its rows pass the end of a project), whether a tail issue
//     stands after the position among the issues the page could reach: every one where the walk
//     falls short, and grouped by project, else, those of the projects from the position's to the
//     last the walk reached, before it, an index range of issues by project key in byte order,
//     empty while the walk stays in one project. The tail of the last project the walk reached
//     comes after that project's rows the walk did not read, so it is past the page. A position
//     in the tail, 0 and a key, holds the walk to no row (no stored id is 0) and the tail to the
//     keys past the position's, the tail's seeks being positionSeeks over its own fields.
//
// The tail test and the tail's leaf read issues until issueResolvedValuesFilled reads done in this
// statement, a scan of every issue the range allows, which is every issue on a page where the
// walk falls short across projects. Once it reads done, both reach their candidates through
// issue_resolved_priority_last_event_order (20261210120009), whose expressions they repeat so its
// scan serves them: coalesce(r.priority, 4) in (0, 1, 2, 3, 4), every value a priority takes, 0
// to 3 or null (0024's check), and coalesce(r.last_event_id, 0) = 0. Each candidate joins its
// issue by key and meets every tail condition above behind OFFSET 0 (fencedPageFilters' reason),
// so the answer is the scan's. The fill records itself done only after issue_resolved's own fill
// is done and no row holds a null copy of last_event_id where issue_last_event holds a row
// (store's issueResolvedValuesOwed), and writer 5, the deferred trigger of 20261210120002, keeps
// the copy equal to that row's last_event_id at every commit, null once the row goes: so a filled
// issue with no row of issue_last_event has a null copy. Each source is gated as a whole by the
// one uncorrelated readiness subquery, so Postgres runs one of them, as resolvedPageRows does.
//
// The page is one of two alternatives, each gated by last_event_tail as a whole, which Postgres
// tests before it runs any node below the gate: where no tail issue is owed, the walk's leaves
// merged in the order; where one is, the walk's leaves and the tail merged in the order. The tail
// is never a leaf of the walk's merge, since its last_event_id is a constant the planner leaves out
// of its order, and a merge would then sort it, an empty sort that still runs. The walk and the
// tail hold every issue with no other between them.
func lastEventPageRows(order issueListOrdering, filters, pageProject, pinnedJoin string, after bool, parameter int) (terms, page, answered string) {
	walkFields, tailFields := order.lastEventWalkFields(), order.lastEventTailFields()
	limit := fmt.Sprintf("$%d::bigint + $%d::bigint", parameter, parameter+1)
	walkSelected, walkOrder := orderColumns(walkFields)
	tailSelected, tailOrder := orderColumns(tailFields)
	walkSeeks, tailSeeks := []string{""}, []string{}
	if after {
		walkSeeks = positionSeeks(walkFields, parameter+2, true, pageProject == oneProjectPredicate)
		tailSeeks = positionSeeks(tailFields, parameter+2, false, false)
	}
	walkWhere := "where " + lastEventWalkProject(pageProject) +
		" and exists (select 1 from issues i\n\t\t\t" + strings.Replace(filters, "where "+pageProject, "where i.key = l.key", 1) + " offset 0)"
	// A pinned page joins the reader's pinned rows to the walk by the candidate's key, as it
	// joins them to the issues of every other page.
	walkPinned := strings.Replace(pinnedJoin, "s.issue_key = i.key", "s.issue_key = l.key", 1)
	walkLeaves := make([]string, 0, len(walkSeeks))
	for _, seek := range walkSeeks {
		where := walkWhere
		if seek != "" {
			where += "\n\t\t\t  and " + seek
		}
		walkLeaves = append(walkLeaves, fmt.Sprintf("(select l.key, %s\n\t\t\tfrom issue_last_event l%s\n\t\t\t%s\n\t\t\torder by %s\n\t\t\tlimit %s)",
			walkSelected, walkPinned, where, walkOrder, limit))
	}
	merged := seekOrder(walkFields, "seek")
	// The tail's range: grouped by project, the projects from the position's to the last the walk
	// reached, before it (issueLastEventTailEnd where the walk falls short); across projects, every
	// issue, where the walk falls short.
	walkedColumns, tailRange := "count(*) < "+limit+" as short", "\n\t\t\t  and (select short from last_event_walked)"
	if order.group == "project" {
		walkedColumns += ", case when count(*) < " + limit + " then " + issueLastEventTailEnd + " else max(walked.seek_1) end as upper"
		tailRange = "\n\t\t\t  and i.project_key collate \"C\" < (select upper from last_event_walked)"
		if after {
			tailRange += fmt.Sprintf("\n\t\t\t  and i.project_key collate \"C\" >= $%d::text", parameter+2)
		}
	}
	tailWhere := filters + "\n\t\t\t  and not exists (select from issue_last_event l where l.key = i.key)" + tailRange + anyOfSeeks(tailSeeks)
	ready := "last_event_tail_ready as materialized (\n\t\tselect " + issueResolvedValuesFilled + " as ready\n\t), "
	filledTailFrom := "issue_resolved r\n\t\t\tjoin issues i on i.key = r.issue_key" + pinnedJoin
	filledTailWhere := "where coalesce(r.priority, 4) in (0, 1, 2, 3, 4)\n\t\t\t  and coalesce(r.last_event_id, 0) = 0\n\t\t\t  and exists (select 1 " + tailWhere + " offset 0)"
	terms = ready + fmt.Sprintf(`last_event_walked as materialized (
		select %s
		from (select seek.* from (
			%s
		) seek
		order by %s
		limit %s) walked
	), last_event_tail as materialized (
		select exists (select 1 from issues i%s
			%s) as owed
		where not (select ready from last_event_tail_ready)
		union all
		select exists (select 1 from %s
			%s) as owed
		where (select ready from last_event_tail_ready)
	), `, walkedColumns, strings.Join(walkLeaves, "\n\t\t\tunion all\n\t\t\t"), merged, limit, pinnedJoin, tailWhere, filledTailFrom, filledTailWhere)
	unfilledTail := fmt.Sprintf("(select i.key, %s\n\t\t\tfrom issues i%s\n\t\t\t%s\n\t\t\torder by %s\n\t\t\tlimit %s)",
		tailSelected, pinnedJoin, tailWhere, tailOrder, limit)
	filledTail := fmt.Sprintf("(select i.key, %s\n\t\t\tfrom %s\n\t\t\t%s\n\t\t\torder by %s\n\t\t\tlimit %s)",
		tailSelected, filledTailFrom, filledTailWhere, tailOrder, limit)
	tail := fmt.Sprintf("((select tail.* from %s tail\n\t\twhere not (select ready from last_event_tail_ready))\n\t\tunion all\n\t\t(select tail.* from %s tail\n\t\twhere (select ready from last_event_tail_ready)))",
		unfilledTail, filledTail)
	paged := func(leaves []string) string {
		return fmt.Sprintf("select seek.* from (\n\t\t\t%s\n\t\t) seek\n\t\torder by %s\n\t\tlimit $%d offset $%d",
			strings.Join(leaves, "\n\t\t\tunion all\n\t\t\t"), merged, parameter, parameter+1)
	}
	page = fmt.Sprintf("(select walk_page.* from (%s) walk_page\n\t\twhere not (select owed from last_event_tail))\n\t\tunion all\n\t\t(select tail_page.* from (%s) tail_page\n\t\twhere (select owed from last_event_tail))",
		paged(walkLeaves), paged(append(slices.Clip(walkLeaves), tail)))
	return terms, page, seekOrder(walkFields, "listed")
}

// issueResolvedValuesFilled is true, in the statement that reads it, once the fill of
// issue_resolved's copies of the list's order fields (store.FillIssueResolvedValues) has recorded
// itself done in its progress row (migration 20261210120003): from then on every row of
// issue_resolved holds its issue's rank, created_at, project_key and status and its row of
// issue_last_event's last_event_id, which the deferred triggers of 20261210120001
// (issues_issue_resolved_values) and 20261210120002 (issue_last_event_issue_resolved) keep at each
// commit, the fill of issue_resolved having recorded itself done before it (store's
// issueResolvedValuesOwed). It is the one readiness source of the orders that walk the copies
// (resolvedPageRows) and of lastEventPageRows' tail, read in the statement whose answer depends on
// it, never before it, so one snapshot answers both the test and the rows.
const issueResolvedValuesFilled = `coalesce((select f.done from issue_resolved_values_fill f), false)`

// issueResolvedOrders are the orders of GET /api/v2/issues whose page of every project walks an
// index of issue_resolved's copies (resolvedPageRows), each with the index (migrations
// 20261210120004 to 20261210120009): the priority orders and the grouped orders by priority and,
// newest update first, by status, whose sort fields all run one way after the group.
var issueResolvedOrders = map[issueListOrdering]string{
	{sort: querySort{Field: "priority"}, group: "none"}:                      "issue_resolved_priority_order",
	{sort: querySort{Field: "priority", Descending: true}, group: "none"}:    "issue_resolved_priority_order",
	{sort: querySort{Field: "priority"}, group: "priority"}:                  "issue_resolved_priority_order",
	{sort: querySort{Field: "rank"}, group: "priority"}:                      "issue_resolved_priority_order",
	{sort: querySort{Field: "priority"}, group: "project"}:                   "issue_resolved_project_priority_order",
	{sort: querySort{Field: "priority"}, group: "status"}:                    "issue_resolved_status_priority_order",
	{sort: querySort{Field: "created", Descending: true}, group: "priority"}: "issue_resolved_priority_created_order",
	{sort: querySort{Field: "updated", Descending: true}, group: "status"}:   "issue_resolved_status_last_event_order",
	{sort: querySort{Field: "updated", Descending: true}, group: "priority"}: "issue_resolved_priority_last_event_order",
}

// walksIssueResolved answers whether order's page of every project walks issue_resolved's copies
// (issueResolvedOrders), whatever order.storedPriority says.
func (order issueListOrdering) walksIssueResolved() bool {
	_, walks := issueResolvedOrders[issueListOrdering{sort: order.sort, group: order.group}]
	return walks
}

// resolvedPriorityOrder is the priority of the row of issue_resolved aliased r as its walk sorts
// it: the resolved priority, 0 to 3 (0024's check), and 4 for none, so none sorts last where the
// priority ascends and first where it descends, as the order's nulls do, and the field is never
// null, so a position past it is one row comparison an index seeks. A position's priority, null
// for none, compares with it as resolvedPriorityValue.
const resolvedPriorityOrder = `coalesce(r.priority, 4)`

// resolvedPriorityValue is the position's priority (issuePositionValues' priority) as a walk of
// issue_resolved compares it with resolvedPriorityOrder (issueOrderField.compareAs).
const resolvedPriorityValue = `coalesce(%s, 4)`

// resolvedStatusOrder is the lifecycle order (issueStatusOrderSQL) over the copy of the status on
// the row of issue_resolved aliased r.
var resolvedStatusOrder = issueStatusOrderSQL("r.status")

// resolvedWalkFields are order's fields (issueListOrdering.fields) as a walk of issue_resolved
// aliased r reads them, by the same names in the same directions, so a position binds the same
// values to both: each copy in place of the issue's own column, the key the row's issue_key in the
// order's collation, the priority resolvedPriorityOrder and the last event's id the copy, 0 for
// none, as issueLastEventOrder sorts it. Each is the expression of an index of
// issueResolvedOrders, and none is null.
func (order issueListOrdering) resolvedWalkFields() []issueOrderField {
	fields := order.fields("")
	for index := range fields {
		field := &fields[index]
		switch field.name {
		case "project":
			field.expression = `r.project_key collate "C"`
		case "status":
			field.expression = resolvedStatusOrder
		case "priority":
			field.expression, field.nulls, field.compareAs = resolvedPriorityOrder, "", resolvedPriorityValue
		case "rank":
			field.expression = "r.rank"
		case "created_at":
			field.expression = "r.created_at"
		case "last_event_id":
			field.expression = "coalesce(r.last_event_id, 0)"
		case "key":
			field.expression = strings.Replace(field.expression, "i.key", "r.issue_key", 1)
		default:
			panic("a walk of issue_resolved has no field " + field.name)
		}
	}
	return fields
}

// resolvedPageRows writes the page of every project of an order of issueResolvedOrders over
// filters, the version's filters with no project arm, as issueListingQuery's indexed page reads
// it: terms, the WITH members its page reads, each followed by a comma, the page, which selects
// each row's key and its seek columns (orderColumns) in the order and cuts the limit and the offset
// itself, and the answer's order over those columns as listed carries them. The page is one of two
// alternatives, and resolved_walk says, in the statement, which answers
// (issueResolvedValuesFilled):
//
//   - Where the fill of the copies is done, the walk of the order's index of issue_resolved in the
//     order (resolvedWalkFields), each candidate joined to its issue by key and tested against the
//     filters behind OFFSET 0 (fencedPageFilters' reason), one leaf for each seek of a position
//     (positionSeekLeaves' indexed), each with an order and a limit of its own
//     (issueListingQuery's reason), merged in the order. A seek's test of the position's values
//     alone is its leaf's limit, the page's where the test holds and 0 where it does not, so the
//     leaf keeps its index order in every plan: a filter of a constant false, which a custom plan
//     makes of the test, leaves a result of no rows with no order, which the merge would sort.
//     Every issue has its row of issue_resolved (its insert's recompute writes it in the insert's
//     commit, and the fill of issue_resolved is done), so the walk holds every issue and needs no
//     tail.
//   - Where it is not, a sort of the filtered rows by the order's own fields over priority, the
//     priority each issue resolves to as the present sort reads it (issueListingQuery's
//     pagePriority, attached by priorityJoin), which selects each priority as the walk does, 4 for
//     none, so the two alternatives answer the same columns.
//
// The sort's gate is a filter of its sorted, cut rows, which Postgres keeps above the sort since a
// filter cannot pass a limit, and tests before it runs the sort, so a page the walk answers sorts
// no row. The sort is never a leaf of the walk's merge, which would sort its rows again wherever
// the planner cannot read the merge's order from the sort's (a priority it selects 4 for none, a
// newest event read by a subquery), an empty sort that still runs. The two alternatives answer the
// same rows in the same order: the copies are the sources' present values, and issue_resolved's
// priority is the walk's (migration 20261205103100). The answer keeps the page's order, the
// copies' where the walk answers, since issueListingQuery orders it by the columns the page
// selected.
func resolvedPageRows(order issueListOrdering, filters, pinnedJoin, priority, priorityJoin string, after bool, parameter int) (terms, page, answered string) {
	walkFields, sortFields := order.resolvedWalkFields(), order.fields(priority)
	limit := fmt.Sprintf("$%d::bigint + $%d::bigint", parameter, parameter+1)
	walkSelected, walkOrder := orderColumns(walkFields)
	selectedFields := slices.Clone(sortFields)
	for index := range selectedFields {
		if selectedFields[index].name == "priority" {
			selectedFields[index].expression = "coalesce(" + selectedFields[index].expression + ", 4)"
		}
	}
	sortSelected, _ := orderColumns(selectedFields)
	_, sortOrder := orderColumns(sortFields)
	walkSeeks, sortSeeks := []positionSeek{{}}, []string{}
	if after {
		walkSeeks = positionSeekLeaves(walkFields, parameter+2, true, false)
		sortSeeks = positionSeeks(sortFields, parameter+2, false, false)
	}
	walkWhere := "where (select ready from resolved_walk) and exists (select 1 " + filters + " offset 0)"
	leaves := make([]string, 0, len(walkSeeks))
	for _, seek := range walkSeeks {
		where, leafLimit := walkWhere, limit
		if seek.seek != "" {
			where += "\n\t\t\t  and " + seek.seek
		}
		if seek.guard != "" {
			leafLimit = fmt.Sprintf("case when %s then %s else 0 end", seek.guard, limit)
		}
		leaves = append(leaves, fmt.Sprintf("(select r.issue_key as key, %s\n\t\t\tfrom issue_resolved r\n\t\t\tjoin issues i on i.key = r.issue_key%s\n\t\t\t%s\n\t\t\torder by %s\n\t\t\tlimit %s)",
			walkSelected, pinnedJoin, where, walkOrder, leafLimit))
	}
	terms = "resolved_walk as materialized (\n\t\tselect " + issueResolvedValuesFilled + " as ready\n\t), "
	page = fmt.Sprintf("(select seek.* from (\n\t\t\t%s\n\t\t) seek\n\t\torder by %s\n\t\tlimit $%d offset $%d)\n\t\tunion all\n\t\t(select sorted.* from (select i.key, %s\n\t\t\tfrom issues i%s\n\t\t\t%s\n\t\t\t%s%s\n\t\t\torder by %s\n\t\t\tlimit $%d offset $%d) sorted\n\t\twhere not (select ready from resolved_walk))",
		strings.Join(leaves, "\n\t\t\tunion all\n\t\t\t"), seekOrder(walkFields, "seek"), parameter, parameter+1,
		sortSelected, pinnedJoin, priorityJoin, filters, anyOfSeeks(sortSeeks), sortOrder, parameter, parameter+1)
	return terms, page, seekOrder(walkFields, "listed")
}

// lastEventWalkFields are order's fields (issueListOrdering.fields) as a walk of issue_last_event
// aliased l reads them, by the same names in the same directions, so a position binds the same
// values to both: the project key and the key in byte order, as the table's indexes hold them,
// and the stored last_event_id, which is never null, in place of issueLastEventOrder.
func (order issueListOrdering) lastEventWalkFields() []issueOrderField {
	return order.lastEventFields(`l.project_key collate "C"`, "l.last_event_id", `l.key collate "C"`)
}

// lastEventTailFields are order's fields as the tail of a last-update page reads them over the
// issues aliased i that have no row of issue_last_event (lastEventPageRows): each one's
// last_event_id is 0, as issueLastEventOrder sorts an issue with no event.
func (order issueListOrdering) lastEventTailFields() []issueOrderField {
	return order.lastEventFields(`i.project_key collate "C"`, "0::bigint", issueKeyByteOrder)
}

// lastEventFields are order's fields, by the same names in the same directions, with the
// expressions project, lastEvent and key in place of theirs.
func (order issueListOrdering) lastEventFields(project, lastEvent, key string) []issueOrderField {
	fields := order.fields("")
	for index := range fields {
		switch fields[index].name {
		case "project":
			fields[index].expression = project
		case "last_event_id":
			fields[index].expression = lastEvent
		case "key":
			fields[index].expression = key
		default:
			panic("a last-update walk has no field " + fields[index].name)
		}
	}
	return fields
}

// lastEventWalkProject is the project predicate of a walk of issue_last_event aliased l for the
// predicate pageProject of the issues of the same page: none for every project, the project key
// in byte order for one, which issue_last_event_project_last_event_id seeks, and the projects
// named for several, which the walk of issue_last_event_last_event_id filters.
func lastEventWalkProject(pageProject string) string {
	switch pageProject {
	case noProjectPredicate:
		return noProjectPredicate
	case oneProjectPredicate:
		return `l.project_key collate "C" = $1`
	}
	return strings.Replace(pageProject, "i.project_key", "l.project_key", 1)
}

// rankOrderFields are the fields of clause, an order of the issue aliased i the package declares
// (issueRankOrder, issueRankOrderDesc): each term `i.<column> asc` or `i.<column> desc`, with an
// optional `collate "C"` before its direction, named by its column. The direction is the term's
// last word, and the expression keeps the collation, so a key in byte order stays in byte order.
func rankOrderFields(clause string) []issueOrderField {
	terms := strings.Split(clause, ", ")
	fields := make([]issueOrderField, len(terms))
	for index, term := range terms {
		expression, direction := term, ""
		if cut := strings.LastIndex(term, " "); cut >= 0 {
			expression, direction = term[:cut], term[cut+1:]
		}
		column, _, _ := strings.Cut(expression, " ")
		fields[index] = issueOrderField{name: strings.TrimPrefix(column, "i."), expression: expression, descending: direction == "desc"}
	}
	return fields
}

func (order issueListOrdering) sql(priority string) string {
	if !order.sort.Descending && (order.sort.Field == "" || order.sort.Field == "status") && order.ungrouped() {
		return issueListOrder
	}
	fields := order.fields(priority)
	terms := make([]string, len(fields))
	for index, field := range fields {
		terms[index] = field.term(field.expression)
	}
	return strings.Join(terms, ", ")
}

// issueListSorts and issueListGroups are the sort fields and the groups the query of the lists of
// issues takes (issueFiltersV2): each pairing is an order, with texts of its own (listingOrdersV2)
// and a position (issueListPositions).
var (
	issueListSorts  = []string{"status", "rank", "priority", "updated", "created"}
	issueListGroups = []string{"none", "project", "status", "priority"}
)

// issueListPositions are the positions GET /api/v2/issues reads after by, one for each order its
// sort and group name (routeRow.Positions), each the names of the fields the order sorts by
// (issueListOrdering.fields), comma-joined: sort=status reads status,rank,created_at,key, and
// group=status&sort=status status,status,rank,created_at,key. The route's row declares them, its
// description names them (issueListPositionText), and readIssuePosition reads after by them.
var issueListPositions = func() []orderPosition {
	positions := make([]orderPosition, 0, len(issueListSorts)*len(issueListGroups))
	for _, sort := range issueListSorts {
		for _, group := range issueListGroups {
			fields := issueListOrdering{sort: querySort{Field: sort}, group: group}.fields("")
			names := make([]string, len(fields))
			for index, field := range fields {
				names[index] = field.name
			}
			positions = append(positions, orderPosition{Sort: sort, Group: group, Field: strings.Join(names, ",")})
		}
	}
	return positions
}()

// issuePositionValue is how a position writes one field of a /api/v2 listing order, by the
// field's name (issueOrderField.name): the words a refusal names it by, the parse of its text into
// the argument the page's text binds, false for a text that is no value of the field, and the
// expression over that argument the order's own expression is compared with (positionSeeks).
type issuePositionValue struct {
	words string
	parse func(text string) (any, bool)
	bound func(parameter string) string
}

// issuePositionValues are the fields of every /api/v2 listing order's position, by name, each
// written as the answer writes the row's own: project the issue's project key, status its
// lifecycle status, priority its resolved_priority from 0 to 3 or none, rank its rank, created_at
// its time in RFC3339, to the microsecond the store holds, last_event_id its last_event_id in
// decimal, 0 for an issue whose last_event_id is null (issueLastEventOrder), and key its key. No
// value holds a comma (a rank is base62, rank.go; a key, a project key and a status none), so a
// position splits at each comma into exactly its fields. A time binds as a pointer, as every time
// the listing binds does (store.MicrosecondCeiling).
var issuePositionValues = func() map[string]issuePositionValue {
	text := func(parameter string) string { return parameter + "::text" }
	named := func(value string) (any, bool) { return value, value != "" }
	return map[string]issuePositionValue{
		"project": {
			words: "a project key", bound: text,
			parse: func(value string) (any, bool) { return value, projectKeyPattern.MatchString(value) },
		},
		"status": {
			words: "a lifecycle status",
			parse: func(value string) (any, bool) { return value, slices.Contains(model.IssueStatuses, value) },
			bound: func(parameter string) string { return issueStatusOrderSQL(parameter + "::text") },
		},
		"priority": {
			words: "a priority from 0 to 3 or none",
			parse: func(value string) (any, bool) {
				switch {
				case value == "none":
					return nil, true
				case len(value) == 1 && value[0] >= '0' && value[0] <= '3':
					return int(value[0] - '0'), true
				}
				return nil, false
			},
			bound: func(parameter string) string { return parameter + "::smallint" },
		},
		"rank": {words: "a rank", parse: named, bound: text},
		"created_at": {
			words: "an RFC3339 time",
			parse: func(value string) (any, bool) {
				when, err := time.Parse(time.RFC3339Nano, value)
				return &when, err == nil
			},
			bound: func(parameter string) string { return parameter + "::timestamptz" },
		},
		"last_event_id": {
			words: "an event id, 0 for an issue with none",
			parse: func(value string) (any, bool) {
				id, err := strconv.ParseInt(value, 10, 64)
				return id, err == nil && id >= 0 && strconv.FormatInt(id, 10) == value
			},
			bound: func(parameter string) string { return parameter + "::bigint" },
		},
		"key": {words: "an issue key", parse: named, bound: text},
	}
}()

// positionSeeks are the conditions a row past a position passes in the order fields name, the
// position's values bound from $first on in the fields' order (issuePositionValues): disjoint
// conditions whose union is every row after the position, which only the page term reads, so the
// count and the empty page's row read none of them. The fields fall into runs, each a field that
// can be null or the longest stretch of fields that cannot and sort one way, and each condition
// holds the runs before its own at the position's values and its own run past them. A run that
// cannot be null is past the position by one row comparison, which an index held in that run's
// order seeks to: an order that sorts every field one way is one condition, its key and all, and a
// grouped order whose sort descends, the group always ascending, is two, the groups past the
// position's and the position's group with the rest past, each a seek of the index held in the
// order, whose union the page reads in order (issueListingQuery).
//
// indexed writes the seeks of a page read from an index held in its order, each a leaf of that
// union: a leaf holds each run before its own at the position's value by `= any(array[value])`,
// which the index seeks as it seeks `=`. An equality would make the run a constant of the leaf,
// and the planner leaves a constant out of the leaf's order, so the page could merge the leaf only
// by sorting it, and any index held in the leaf's other fields would serve the leaf as well as the
// order's own: a grouped creation page then read its position's group from issues_created_order,
// filtering out the rows of every other group past the position's time. inclusive writes the last
// run, which ends on the key, past the position by an inclusive row comparison beside an
// inequality on the key, which together pass the rows the strict comparison passes, since no two
// rows share a key. The planner estimates a row comparison by its first field alone, and strictly
// past the position's own value of that field it counts none of the rows that hold the value, the
// rows the page reads first: past a position at the lowest rank, a descending one-project page
// (oneProjectPredicate) then cost issues_rank_order, which holds the run alone and filters the
// project, no more than issues_project_rank_order, which holds the project first.
//
// indexed also reads an order whose first two fields sort one expression one way, as
// group=priority sort=priority's walk of issue_resolved does (resolvedWalkFields), as the order
// without its second field: the row comparison of both would hold the expression twice, and an
// index that holds it once reads only its first column from such a comparison, so a leaf would
// walk the position's whole group to the position. With the two values x and y, every row past the
// position is, where x = y, a row past the position without its second field; where x is past y, a
// row whose expression is x or past it; and where y is past x, a row whose expression is past x.
// Each case is the seeks of its own, behind a test of x and y alone that leaves out the leaves of
// the other two cases, so a position from a row, whose two values are one, reads one seek. Each
// condition is that test and the seek (positionSeekLeaves), and a page that reads them as leaves
// makes the test the leaf's limit (resolvedPageRows).
func positionSeeks(fields []issueOrderField, first int, indexed, inclusive bool) []string {
	leaves := positionSeekLeaves(fields, first, indexed, inclusive)
	seeks := make([]string, len(leaves))
	for index, leaf := range leaves {
		seeks[index] = leaf.seek
		if leaf.guard != "" {
			seeks[index] = leaf.guard + " and " + leaf.seek
		}
	}
	return seeks
}

// positionSeek is one condition of positionSeeks as a leaf of an indexed page takes it: guard, the
// test of the position's values alone that comes before the seek, empty where there is none, and
// seek, the condition over the order's expressions. A leaf that makes guard its limit, the page's
// where guard holds and 0 where it does not, keeps its index order in the plan made for a position
// guard refuses, where a constant false beside the seek would leave the leaf's scan empty and its
// order to a sort of no rows that still runs.
type positionSeek struct{ guard, seek string }

// positionSeekLeaves are positionSeeks' conditions, each its guard and its seek.
func positionSeekLeaves(fields []issueOrderField, first int, indexed, inclusive bool) []positionSeek {
	values := make([]string, len(fields))
	for index, field := range fields {
		values[index] = issuePositionValues[field.name].bound(fmt.Sprintf("$%d", first+index))
		if field.compareAs != "" {
			values[index] = fmt.Sprintf(field.compareAs, values[index])
		}
	}
	if indexed && len(fields) > 1 && fields[0].nulls == "" && fields[1] == fields[0] {
		past, through := " > ", " >= "
		if fields[0].descending {
			past, through = " < ", " <= "
		}
		expression, x, y := fields[0].expression, values[0], values[1]
		seeks := positionSeeksOf(append(fields[:1:1], fields[2:]...), append(values[:1:1], values[2:]...), indexed, inclusive)
		leaves := make([]positionSeek, 0, len(seeks)+2)
		for _, seek := range seeks {
			leaves = append(leaves, positionSeek{guard: x + " = " + y, seek: seek})
		}
		return append(leaves, positionSeek{guard: x + past + y, seek: expression + through + x}, positionSeek{guard: y + past + x, seek: expression + past + x})
	}
	seeks := positionSeeksOf(fields, values, indexed, inclusive)
	leaves := make([]positionSeek, len(seeks))
	for index, seek := range seeks {
		leaves[index] = positionSeek{seek: seek}
	}
	return leaves
}

// positionSeeksOf are positionSeeks of fields, each compared with its value in values.
func positionSeeksOf(fields []issueOrderField, values []string, indexed, inclusive bool) []string {
	type positionRun struct {
		field               issueOrderField
		expressions, values []string
	}
	var runs []positionRun
	for index, field := range fields {
		value := values[index]
		if last := len(runs) - 1; last >= 0 && field.nulls == "" && runs[last].field.nulls == "" && runs[last].field.descending == field.descending {
			runs[last].expressions = append(runs[last].expressions, field.expression)
			runs[last].values = append(runs[last].values, value)
			continue
		}
		runs = append(runs, positionRun{field: field, expressions: []string{field.expression}, values: []string{value}})
	}
	seeks := make([]string, 0, len(runs))
	var at []string
	for place, run := range runs {
		past, through := " > ", " >= "
		if run.field.descending {
			past, through = " < ", " <= "
		}
		expression, value := run.expressions[0], run.values[0]
		var beyond string
		switch {
		case run.field.nulls == " nulls last":
			// A null sorts after every value: past every position but a null one.
			beyond = "(" + expression + past + value + " or (" + expression + " is null and " + value + " is not null))"
		case run.field.nulls == " nulls first":
			// A null sorts before every value: a value is past a null position.
			beyond = "(" + expression + past + value + " or (" + expression + " is not null and " + value + " is null))"
		case len(run.expressions) == 1:
			beyond = expression + past + value
		case inclusive && place == len(runs)-1:
			key := len(run.expressions) - 1
			beyond = "(" + strings.Join(run.expressions, ", ") + ")" + through + "(" + strings.Join(run.values, ", ") + ")" +
				" and " + run.expressions[key] + " <> " + run.values[key]
		default:
			beyond = "(" + strings.Join(run.expressions, ", ") + ")" + past + "(" + strings.Join(run.values, ", ") + ")"
		}
		seeks = append(seeks, strings.Join(append(slices.Clone(at), beyond), " and "))
		for index, compared := range run.expressions {
			switch {
			case run.field.nulls != "":
				at = append(at, compared+" is not distinct from "+run.values[index])
			case indexed:
				at = append(at, compared+" = any(array["+run.values[index]+"])")
			default:
				at = append(at, compared+" = "+run.values[index])
			}
		}
	}
	return seeks
}

// Build each statement once: neither ordering SQL nor filter/parameter texts are built per read.
// The default retains the existing listing texts, including /api/v1's source selection.
var listingOrdersV2 = func() map[issueListOrdering]listingTexts {
	texts := make(map[issueListOrdering]listingTexts)
	for _, field := range issueListSorts {
		for _, descending := range []bool{false, true} {
			for _, group := range issueListGroups {
				if group == "none" && (field == "rank" || (field == "updated" && descending)) {
					continue // rankIssueListsV2 and updatedIssueListsV2 supply the indexed, scope-specific texts.
				}
				for _, stored := range []bool{false, true} {
					order := issueListOrdering{sort: querySort{Field: field, Descending: descending}, group: group, storedPriority: stored}
					if stored && !order.needsPriority() {
						continue
					}
					if field == "status" && !descending && group == "none" {
						texts[order] = listingTextsV2
						continue
					}
					texts[order] = listingTexts{
						walk: listingShapesV2(listingWalk, order), stored: listingShapesV2(listingStored, order),
						resolved: listingShapesV2(listingResolved, order),
					}
				}
			}
		}
	}
	return texts
}()

// groupedIssueListsV2 are the texts of each order whose page reads an index held in its order into
// the page limit, for a request that names no project: rank and newest creation grouped by
// project or by status, the orders of issues_group_project_rank_order,
// issues_group_project_created_order, issues_group_status_rank_order and
// issues_group_status_created_order (migrations 20261209120000 to 20261209120003); newest update
// grouped by project, the order of issue_last_event_project_last_event_id (20261203094524), which
// the page walks with the tail of the issues with no event (lastEventPageRows); and the orders of
// issueResolvedOrders, whose page walks the index of issue_resolved's copies it names where the
// copies' fill is done and sorts the filtered rows until then (resolvedPageRows), each of them that
// orders by the priority once for each storedPriority, which the sort reads. They are
// newIssueOrderedListingTexts' texts with no project predicate, as rankIssueListsV2's rankScopeAll
// texts are, so the handler drops the project argument. A request that names projects keeps
// listingOrdersV2's texts: those indexes lead with the group, so a generic plan, which cannot read
// the projects named, would walk the entries of every project before them. The status indexes
// hold issueStatusCase over the column unqualified, so a change to model.IssueStatuses needs new
// indexes of its new expression, without which these pages sort again
// (TestIssueListV2WalksAnIndexForGroupedOrders and TestTheStoredSortValuesPagesWalkIssueResolved
// fail).
var groupedIssueListsV2 = func() map[issueListOrdering]listingTexts {
	texts := make(map[issueListOrdering]listingTexts)
	for _, group := range []string{"project", "status"} {
		for _, sort := range []querySort{{Field: "rank"}, {Field: "created", Descending: true}} {
			order := issueListOrdering{sort: sort, group: group}
			texts[order] = newIssueOrderedListingTexts(true, noProjectPredicate, order).present
		}
	}
	updated := issueListOrdering{sort: querySort{Field: "updated", Descending: true}, group: "project"}
	texts[updated] = newIssueOrderedListingTexts(true, noProjectPredicate, updated).present
	for order := range issueResolvedOrders {
		for _, stored := range []bool{false, true} {
			if stored && !order.needsPriority() {
				continue
			}
			order.storedPriority = stored
			texts[order] = newIssueOrderedListingTexts(true, noProjectPredicate, order).present
		}
	}
	return texts
}()

// subtreeListingsV2 holds the texts of a Whole-subtree page (ancestor=) by order
// (subtreeListingTextsV2), each order's built the first time a request of it reads one and kept
// from then on, so no text is built per read and the process holds only the orders its readers
// ask for.
var subtreeListingsV2 sync.Map // issueListOrdering -> listingTexts

// subtreeListingTextsV2 are the texts of a Whole-subtree page in order, every order rank's
// included: /api/v2's filters over rows whose `matched` reads the walk below the anchor by key
// (listingRowsSubtreeV2, issueListFilteredOverSubtree), each row with its cut ancestors. A rank
// order takes them too, rather than the ordered index rankIssueListsV2 reads, which a subtree
// would read past every issue of its projects to fill a page.
func subtreeListingTextsV2(order issueListOrdering) listingTexts {
	if texts, held := subtreeListingsV2.Load(order); held {
		return texts.(listingTexts)
	}
	shapes := func(source issueListingSource) listingShapes {
		return listingShapesOf(func(pinned, paged, after bool) string {
			return issueListingQuery(listingForm{pinned: pinned, paged: paged, after: after, readAdvances: true}, source, order, "", listingRowsSubtreeV2)
		}, true)
	}
	texts, _ := subtreeListingsV2.LoadOrStore(order, listingTexts{
		walk: shapes(listingWalk), stored: shapes(listingStored), resolved: shapes(listingResolved),
	})
	return texts.(listingTexts)
}

// of is the shapes of source, one of the three sources of the present (listingSource): walking,
// stored or resolved.
func (texts listingTexts) of(source issueListingSource) listingShapes {
	switch source {
	case listingStored:
		return texts.stored
	case listingResolved:
		return texts.resolved
	}
	return texts.walk
}

// selectText is the text a listing of the present sends from source, one of the three sources of
// the present (listingSource): the shape pinned and paged pick, walking, stored or resolved. A
// listing at a cut picks no text here, since it has texts of its own (listIssuesQueryAtCut).
func (texts listingTexts) selectText(pinned, paged bool, source issueListingSource) string {
	return texts.of(source).pick(pinned, paged)
}

// selectAfterText is the text a /api/v2 listing of the present sends from source to read the
// page after a position of its order: the paged one that reads past it (positionSeeks), pinned
// where the request lists the reader's pinned issues alone.
func (texts listingTexts) selectAfterText(pinned bool, source issueListingSource) string {
	return texts.of(source).pickAfter(pinned)
}

// listingSource says which texts a listing of the present sends. The walking texts, unless the
// request names an `advances` key (an id, `none` or `any`), the filter the stored members serve,
// and the fill of priority_members is done (priorityMembersFilled): `own=true` alone names none,
// and filters nothing, and a listing that names none keeps the walking text, which computes each
// row's `advances` from the chain it already climbs: the stored text would scan priority_members
// for the rows it lists, work that filters no row, and can make the generic plan read more. Of a
// listing that takes the stored members, the resolved texts once the fill of issue_resolved is
// done too (issueResolvedFilled), and the stored texts, which climb each row's chain for its
// other values, until then.
func (s *server) listingSource(ctx context.Context, namesAdvances bool) issueListingSource {
	switch {
	case !namesAdvances || !s.priorityMembersFilled(ctx):
		return listingWalk
	case !s.issueResolvedFilled(ctx):
		return listingStored
	}
	return listingResolved
}

// issueSummaryQuery writes one listing statement. `matched` applies every filter to `issues i`
// and to the terms the `advances` and `priority` filters compute once per request
// (issueListFilters), so `total` is a count over `filtered`, which runs none of the joins that
// resolve a row's values, and the paged text orders and cuts it before anything else is resolved:
// those joins then run for the page's rows alone, and a listing of twenty rows costs twenty
// issues' blockers, specs, open asks, children, components, repository and resolved priority
// rather than every matching issue's. Both counts come from the one statement, since two
// statements read two snapshots and can disagree about a table a write is moving.
//
// `filtered` is the matched issues read back by their places in one array (generate_subscripts)
// rather than straight from the scan that matches them, so every plan sizes it at the 1,000 rows
// generate_subscripts plans, rather than at the one issue the generic plan estimates through
// issueListFilters' arms: each join that attaches a value to the matched issues then reads its
// grouped term once rather than once for each issue. The array
// holds each matched row's address (ctid), which the read takes back in the same statement and so
// under the same snapshot. It holds addresses rather than keys because Postgres finds an element
// of fixed width at its place at once, and the n-th key of an array of text only by reading the
// n-1 before it. TestNoListingShapeReadsMoreThanMainsText holds this read to main's shared
// buffers.
//
// The unpaged text lists every filtered issue, so `filtered` carries every column of them that
// the select and the walk up their chains (`subjects_chain`) read (issueListRowColumns): the
// select reads its rows from `filtered` rather than from the issues table once more, and the walk
// starts from the same rows. The paged text resolves its page alone, so its `filtered` holds the
// columns the page is ordered by, and the select and the walk read the page's issues by their
// keys.
//
// The unpaged stored and resolved texts read each address through a fenced lateral probe
// (issueListFilteredByProbe), rather than letting the planner hash every issue's wide listing
// columns to recover the matched rows. The address term keeps generate_subscripts' row estimate
// and materializes the individual addresses, so a lateral cache key cannot hold the whole array.
//
// An empty page still carries the count the caller asked for, so `listed` answers one issue of
// the filtered set marked `in_page` false when the page holds nothing, and scanIssuePage drops
// it without resolving it; an empty filtered set answers no row at all, and the total is then 0.
// The order ends on the key, the one column no two issues share, so it is total and consecutive
// offsets cannot show a row twice or never while the listing does not change between the reads
// (issuePage.of says what a change does). Without the key they could: ranks repeat across
// projects (every project's first issue is "U"), nothing makes one unique within a project, and
// created_at is the creating transaction's start.
//
// The components, repository, priority and `advances` relations of a row each take a value from
// the issues above it by a rule of their own, and the statement climbs the rows' parent chains
// once for all four: `subjects_chain` (refs.IssueChainTerm) walks up from every issue of
// `subjects`, and each of the four reads from it the rows its own walk would make
// (issueComponentsTermsOn, refs.IssueRepoTermsOn, refs.IssuePriorityTermsOn,
// issueAdvancesTermsOn, each taking the walk's name), so each answers what its own walk answers,
// by the same text, while the statement reads the issues table for one walk rather than for four:
// four walks read it four times, and a plan that hashes the table for a walk hashed it four times.
// The priority filter's walk climbs from its own candidates rather than from these rows, before
// they are known, so it keeps its own (issuePriorityFilterTerms). The walk's steps up are a join
// to the issues table
// that the planner may hash, and it is left free to: a probe of issues_pkey compares text keys
// under the database's collation at each level of the index, and with the steps fenced into
// probes a priority's whole list answered at a p90 of 91.8 ms on the generic plan, against
// 80.3 ms with the one pass over the table, on a scratch copy of seedListCorpus raised to
// production's counts of 2026-11-28 (2,060 rows, a walk of 6,478; build Job
// infra-5609-r4-cuts-2b-6vfbd).
//
// The resolved texts (listingResolved) climb no listed row's chain: each row's repository,
// priority and component owner are its row of issue_resolved, which the same walks' rules wrote
// (migration 20261205103100), and its `advances` are read from priority_members, as the stored
// texts read them; only the priority filter keeps its own walk from its candidates
// (issuePriorityFilterTerms), as in every text. A listed row then costs one read of its stored row
// in place of a climb of up to parentDepthCap links, which is why the server sends them once the
// fill of issue_resolved is done (listingSource): TestNoListingShapeReadsMoreThanMainsText holds
// each shape to main's reads, and TestAPriorityListAnswersWithinItsBoundOnEveryPlan a priority's
// list to its bound on either plan.
//
// The components terms the listing reads sort and group their issue keys in byte order, where every
// other statement's sort them under the database's collation: the two forms answer the same, and
// the byte order is cheaper over a list's many keys and dearer for one issue
// (issueComponentsTermsWith).
//
// readAdvances false is the one listing text that answers no `advances` relation: it leaves out
// the relation read (the reading of the log for every issue of the rows' chains) and the columns'
// join, and keeps `subjects_chain`, which the components, repository and priority terms read too.
// It answers the three columns as the constants an issue with no relation reads as, so one scan
// and one argument list serve both texts. Its one caller is the speed test that holds the
// relation read to twice the work of the same page without it; every text the server runs passes
// true. The `advances` filter term stays in both, because it is a filter rather than a read: a
// request that names no `advances` key leaves its seed gated off (issueAdvancesFilterTerms), so
// the text without the read measures the read alone. The move into `backlog` or `icebox` stays in
// both for the same reason: it is read only under `?moved=true` ($14), and a request without it
// reads no event.
// source is where the text reads the `advances` filter's members, each row's `advances`, and each
// row's components, repository and priority from (issueListingSource).
func issueSummaryQuery(pinned, paged, readAdvances bool, source issueListingSource) string {
	return issueListingQuery(listingForm{pinned: pinned, paged: paged, readAdvances: readAdvances}, source, issueListOrdering{}, "", listingRowsV1)
}

// issueListingSource is where a listing text reads the `advances` filter's members and each
// row's own and inherited `advances` ids from, and each row's components, repository and priority.
type issueListingSource int

const (
	// listingWalk walks issues.parent_key from the relations of the present: down from them for
	// the filter (issueAdvancesFilterTerms) and up each row's chain for its ids
	// (issueAdvancesTermsOn) and its other values (subjects_chain).
	listingWalk issueListingSource = iota
	// listingStored reads the filter and the ids from priority_members
	// (issueAdvancesFilterTermsStored, issueAdvancesTermsStored), which holds the membership of the
	// present alone, so no text reads it at a cut, and walks up each row's chain for its other
	// values as listingWalk does.
	listingStored
	// listingAtCut walks as listingWalk does, for a read at a cut: it reads which priorities were
	// live at the cut (prioritiesLiveAtCutTerm) in place of priority_nodes, which keeps only the
	// present state, reads no component member (issueComponentsTermsAtCutOn), and filters in one
	// term (issueListFilteredAtCut).
	listingAtCut
	// listingResolved reads as listingStored does, and takes each row's component owner,
	// repository and priority from issue_resolved (issueComponentsTermsResolved,
	// listingValuesResolved), which the walks' own rules wrote, in place of the walk up its chain:
	// the text climbs no listed row's chain, and only the priority filter keeps its own walk from
	// its candidates (issuePriorityFilterTerms), as in every text. issue_resolved holds what each
	// issue resolves now, so no text reads it at a cut either.
	listingResolved
)

// listingValues are the columns and the joins that answer a listing row's resolved priority and
// repository, in issueSummaryRow's order (refs.IssuePriorityColumns, refs.IssueRepoColumns), and
// attach its component attachment, the term comp, which the statement's terms define before them.
type listingValues struct {
	priorityColumns, repoColumns, joins string
}

// listingValuesWalked read the three from the terms over the walk up each row's chain
// (refs.IssuePriorityTermsOn, refs.IssueRepoTermsOn, issueComponentsTermsOn).
var listingValuesWalked = listingValues{
	priorityColumns: refs.IssuePriorityColumns,
	repoColumns:     refs.IssueRepoColumns,
	joins: issueComponentsJoin + `
	` + refs.IssueRepoJoin + `
	` + refs.IssuePriorityJoin,
}

// listingValuesResolved read them from each row's own row of issue_resolved, joined once
// (issueResolvedJoin), with the project's default repository as refs.IssueRepoJoin reads it, and
// comp from issueComponentsTermsResolved. The stored row holds the walks' answers,
// refs.IssueRepoTerms' `owned` and `too_deep` and refs.IssuePriorityTerms' `priority` and
// `source`, so the repository columns are refs' own rule over it (refs.IssueRepoColumnsOver) and
// the priority columns read it as refs.IssuePriorityColumns reads the walk: a row the walk
// resolves no priority for holds null in both, as the walk's left join reads, and an issue with no
// stored row, which no write leaves once the fill is done, reads as one that resolves nothing.
var listingValuesResolved = listingValues{
	priorityColumns: `res.priority, res.priority_source`,
	repoColumns:     refs.IssueRepoColumnsOver(`res.repo`, `res.repo_too_deep`),
	joins: issueComponentsJoin + `
	` + issueResolvedJoin,
}

// issueResolvedJoin attaches the issue aliased `i`'s row of issue_resolved, and its project's row
// for its default repository, as refs.IssueRepoJoin attaches the project's.
const issueResolvedJoin = `left join issue_resolved res on res.issue_key = i.key
	` + refs.IssueRepoDefaultJoin

// listingForm is which of a source's texts issueListingQuery writes: pinned lists the reader's
// pinned issues alone, paged cuts the page in SQL, after reads the page after a position of the
// order (a paged text), and readAdvances reads each row's `advances` relations, which only the
// speed test's text leaves out (issueSummaryQuery's readAdvances).
type listingForm struct {
	pinned, paged, after, readAdvances bool
}

// issueListingQuery is issueSummaryQuery over shape, the version's rows (listingRows): its
// filters, the where clause of `matched`, which binds parameters $1 to its parameters, and its
// priorityTerms, the priority filter's terms over the same project arm
// (issuePriorityFilterTermsOver): the pinned login and the page bind the parameters after them.
// /api/v1 passes listingRowsV1, over issueListFilters and issuePriorityFilterTerms, and /api/v2
// listingRowsV2 or listingRowsSubtreeV2, over issueListFiltersV2 and issuePriorityFilterTermsV2,
// so the two versions run one statement shape; shape also holds the terms its filters read, the
// parent each row answers, whether each row answers /api/v2's trailing columns, and whether the
// text is a Whole-subtree page's. form is which text of source it writes (listingForm).
// order is the shared page/answer ordering; its zero value keeps the v1/default lifecycle order.
// A present page that reads an ordered index (newIssueOrderedListingTexts: a rank page, a
// /api/v2 page of every project whose order holds an index of its own, groupedIssueListsV2, and a
// newest-update page, updatedIssueListsV2) reads that index before resolving any issue, under
// pageProject, the predicate of its project arm, which the index scan reads with the other filters
// fenced per candidate (fencedPageFilters); a newest-update page walks issue_last_event's index
// and reads the issues with no event after it (lastEventPageRows), and a page of
// issueResolvedOrders walks issue_resolved's copies or sorts the filtered rows, as resolved_walk
// says in the statement (resolvedPageRows). pageProject is empty for a page that orders and cuts
// the filtered rows. Its count is a separate read in this statement, under the same snapshot.
//
// form.after writes the paged text that reads the page after a position of order
// (readIssuePosition): its values bind the parameters after the page's offset, one for each field
// of the order, and the page term alone reads past them (positionSeeks), so the count, `matched`,
// `filtered` and the empty page's row read every issue the filters match, and a position past the
// last row answers that row and the count. An indexed page reads past the position beside its
// fenced filters, by seeks written for an index (positionSeeks' indexed, and inclusive where
// pageProject is oneProjectPredicate), and where the order's directions part it into several
// seeks it reads each from the index and the union of them in the order, each a range of the
// index held in that order.
func issueListingQuery(form listingForm, source issueListingSource, order issueListOrdering, pageProject string, shape listingRows) string {
	filters, priorityTerms := shape.filters, shape.priorityTerms
	indexedPage := pageProject != ""
	parameter := shape.parameters + 1
	pinnedJoin := ""
	if form.pinned {
		pinnedJoin = fmt.Sprintf("\n\t\tjoin user_issue_state s on s.issue_key = i.key and s.login = $%d and s.pinned", parameter)
		parameter++
	}
	const chain = "subjects_chain"
	// seed is where the walk up the rows' chains starts (refs.IssueChainTerm): the rows of
	// `filtered`, which carry every column the walk reads, for the unpaged text, and the page's
	// issues by their keys for the paged one.
	seed := "filtered i"
	if form.paged {
		seed = "subjects s join issues i on i.key = s.key"
	}
	// walked are the terms of a text that reads its rows' values over one walk up their chains:
	// the walk, which the `advances` terms read too, and the components terms (componentsOn) and
	// the repository and priority terms over it.
	walked := func(componentsOn func(string) string) (walk, valueTerms string) {
		return refs.IssueChainTerm(chain, seed) + `, `,
			componentsOn(chain) + `, ` + refs.IssueRepoTermsOn(chain) + `, ` + refs.IssuePriorityTermsOn(chain)
	}
	// Each source names the `advances` filter's terms and the rows' `advances` terms, the walk up
	// the rows' chains (none where the values are read from issue_resolved), the terms the rows'
	// other values read, their columns and joins (values), and the `matched` and `filtered` terms.
	var filterTerms, advancesTerms, walk, valueTerms string
	values, filtered := listingValuesWalked, issueListFiltered
	switch source {
	case listingStored:
		filterTerms, advancesTerms = issueAdvancesFilterTermsStored, issueAdvancesTermsStored
		if !form.paged {
			filtered = issueListFilteredByProbe
		}
		walk, valueTerms = walked(issueComponentsTermsOn)
	case listingResolved:
		filterTerms, advancesTerms = issueAdvancesFilterTermsStored, issueAdvancesTermsStored
		if !form.paged {
			filtered = issueListFilteredByProbe
		}
		values, valueTerms = listingValuesResolved, issueComponentsTermsResolved
	case listingAtCut:
		filterTerms = prioritiesLiveAtCutTerm + `, ` + issueAdvancesFilterTermsAtCut
		advancesTerms = issueAdvancesTermsOn(chain, issueAdvancesLiveAtCut)
		filtered = issueListFilteredAtCut
		walk, valueTerms = walked(issueComponentsTermsAtCutOn)
	default:
		filterTerms, advancesTerms = issueAdvancesFilterTerms, issueAdvancesTermsOn(chain, prioritystore.AdvancesLiveJoin)
		walk, valueTerms = walked(issueComponentsTermsOn)
	}
	advancesColumns := issueAdvancesColumns
	if !form.readAdvances {
		advancesColumns = issueAdvancesColumnsUnread
	}
	pagePriority, priorityJoin := "", ""
	if order.needsPriority() && form.paged {
		if order.storedPriority || source == listingResolved {
			pagePriority = "sort_priority.priority"
			priorityJoin = "left join issue_resolved sort_priority on sort_priority.issue_key = i.key"
		} else {
			// The existing filter walk resolves the inherited priorities once. Activating its
			// seed also when ordering needs it avoids a second ancestry walk or resolution rule.
			priorityTerms = strings.Replace(priorityTerms, issuePriorityFilterSeeded, "true", 1)
			pagePriority = "coalesce(i.priority, sort_priority.priority)"
			priorityJoin = "left join priority_inherited sort_priority on sort_priority.key = i.key"
		}
	}
	answerPriority := refs.IssuePriorityResolved
	if source == listingResolved {
		answerPriority = "res.priority"
	}
	answerOrder, pageOrder := order.sql(answerPriority), order.sql(pagePriority)
	// rowColumns are the columns `filtered` takes of each matched issue: every one the select and
	// the walk read for the unpaged text, which both read their rows from `filtered`, and the
	// page's order alone for the paged one, which reads the page's issues by their keys. A page
	// read from the ordered index (pageProject) has no `filtered` term and resolves only its keys.
	rowColumns, rows, from := issueListRowColumns, "filtered", "filtered i"
	pageTerms, columns := "", issueSummaryColumns(advancesColumns, values, shape.parent)
	if shape.v2Columns {
		columns += ",\n\t       " + issueListAncestorsCutV2 + ",\n\t       " + issueLastEventID + " as last_event_id"
	}
	if form.paged {
		rowColumns, rows, from = `i.key, i.status, i.rank, i.created_at`, "listed", "listed join issues i on i.key = listed.key"
		if order.group == "project" {
			rowColumns += ", i.project_key"
		}
		if order.needsPriority() {
			rowColumns += ", i.priority"
		}
		var seeks []string
		if form.after {
			seeks = positionSeeks(order.fields(pagePriority), parameter+2, indexedPage, pageProject == oneProjectPredicate)
		}
		if indexedPage {
			pageFilters := fencedPageFilters(filters, pageProject)
			walkTerm, page, pageRows, rowsOrder := "", "", "select i.key from issues i"+pinnedJoin+"\n\t\t"+pageFilters, pageOrder
			switch {
			case order.walksIssueResolved() && pageProject == noProjectPredicate:
				// A priority page, or a grouped last-update page by status or priority, of every
				// project walks issue_resolved's copies where their fill is done and sorts the
				// filtered rows by pagePriority until then (resolvedPageRows).
				walkTerm, page, answerOrder = resolvedPageRows(order, filters, pinnedJoin, pagePriority, priorityJoin, form.after, parameter)
			case order.sort.Field == "updated":
				// A last-update page walks issue_last_event, not issues (lastEventPageRows).
				walkTerm, page, answerOrder = lastEventPageRows(order, filters, pageProject, pinnedJoin, form.after, parameter)
			case len(seeks) == 1:
				pageRows += "\n\t\t  and " + seeks[0]
			case len(seeks) > 1:
				// Each seek is a leaf that reads its own range of the index in the order, and the
				// page merges the leaves in that order. A leaf keeps an order and a limit of its
				// own: one with a where clause of its own is no union member the planner can fold
				// into the page, and one planned with no order reads its whole range. Each leaf
				// answers the order's values as columns, and holds the runs before its own by an
				// array equality (positionSeeks' indexed), which leaves them in its order, so the
				// page reads the union in their order, merging the leaves rather than sorting them.
				fields := order.fields(pagePriority)
				selected, merged := make([]string, len(fields)), make([]string, len(fields))
				for index, field := range fields {
					column := fmt.Sprintf("seek_%d", index+1)
					selected[index], merged[index] = field.expression+" as "+column, field.term("seek."+column)
				}
				leaves := make([]string, len(seeks))
				for index, seek := range seeks {
					leaves[index] = fmt.Sprintf("(select i.key, %s from issues i%s\n\t\t\t%s\n\t\t\t  and %s\n\t\t\torder by %s\n\t\t\tlimit $%d::bigint + $%d::bigint)",
						strings.Join(selected, ", "), pinnedJoin, pageFilters, seek, pageOrder, parameter, parameter+1)
				}
				pageRows, rowsOrder = "select seek.key from (\n\t\t\t"+strings.Join(leaves, "\n\t\t\tunion all\n\t\t\t")+"\n\t\t) seek", strings.Join(merged, ", ")
			}
			// A walked page (resolvedPageRows, lastEventPageRows) cuts its own rows and selects
			// each one's seek columns, which listed carries, null for the empty page's row, and
			// the answer is ordered by them, so it keeps the order the page walked: the stored
			// values a walk reads, where the issues' own columns would order the page's rows
			// again by the sources.
			listedSeeks, listedNulls := "", ""
			if page == "" {
				page = fmt.Sprintf("%s\n\t\torder by %s\n\t\tlimit $%d offset $%d", pageRows, rowsOrder, parameter, parameter+1)
			} else {
				for index := range order.fields("") {
					listedSeeks += fmt.Sprintf(", p.seek_%d", index+1)
					listedNulls += ", null"
				}
			}
			pageTerms = fmt.Sprintf(`%spage as materialized (
		%s
	), listed as (
		select p.key, true as in_page%s from page p
		union all
		select (select i.key from issues i%s %s limit 1), false%s
		where not exists (select 1 from page)
	)`, walkTerm, page, listedSeeks, pinnedJoin, filters, listedNulls)
			columns = "(select count(*) from issues i" + pinnedJoin + "\n\t\t" + filters + ") as total, listed.in_page,\n\t       " + columns
		} else {
			pageWhere := ""
			if len(seeks) == 1 {
				pageWhere = "\n\t\twhere " + seeks[0]
			} else if len(seeks) > 1 {
				pageWhere = "\n\t\twhere (" + strings.Join(seeks, ")\n\t\t   or (") + ")"
			}
			pageTerms = fmt.Sprintf(`, page as (
		select i.key from filtered i
		%s%s
		order by %s
		limit $%d offset $%d
	), listed as (
		select p.key, true as in_page from page p
		union all
		select (select f.key from filtered f limit 1), false where not exists (select 1 from page)
	)`, priorityJoin, pageWhere, pageOrder, parameter, parameter+1)
			columns = "(select count(*) from filtered) as total, listed.in_page,\n\t       " + columns
		}
	}
	terms := valueTerms
	if form.readAdvances {
		terms = advancesTerms + `, ` + terms
	}
	if form.paged && order.ungroupedCreation() {
		// The page must see the ordered base relation, not the materialized ctid array.
		// Count and page inline the same predicates under this statement's one snapshot.
		filtered = issueListFilteredForOrder
	}
	if shape.subtree {
		// A Whole-subtree page reads the walk's issues by key whatever its order, so it scans the
		// subtree and never the table or an ordered index over it.
		filtered = issueListFilteredOverSubtree
	}
	filteredTerms := pageTerms
	if !indexedPage {
		filteredTerms = filtered(filters, rowColumns, pinnedJoin) + pageTerms
	}
	return `with recursive ` + shape.terms + filterTerms + `, ` + priorityTerms + `, ` + filteredTerms + `, subjects as (
		select key from ` + rows + `
	), ` + walk + terms + `
	select ` + columns + `
	from ` + from + `
	` + issueSummaryJoins(form.readAdvances, values) + `
	order by ` + answerOrder + `
`
}

// issueListFiltered is the listing's `matched` and `filtered` terms: filters, the where clause of
// `matched`, applied to `issues i` (joined to the reader's pinned rows by pinnedJoin), and the
// matched issues read back by their addresses with columns.
func issueListFiltered(filters, columns, pinnedJoin string) string {
	return `matched as (
		select i.ctid as address
		from issues i` + pinnedJoin + `
		` + filters + `
	), filtered as (
		select ` + columns + `
		from (select array_agg(address) as addresses from matched) m
		cross join generate_subscripts(m.addresses, 1) as place(n)
		join issues i on i.ctid = m.addresses[place.n]
	)`
}

// issueListFilteredByProbe is the unpaged membership-backed listing's read-back of the matched
// issues. Keep the same filters and fixed-width address array as issueListFiltered, but fetch
// each row by its address in a lateral fenced by offset 0, as the subtree's key probes are
// fenced (issueListFilteredOverSubtree). The extra term projects each address before the probe,
// so its only outer reference is one tid, not the array and its subscript.
func issueListFilteredByProbe(filters, columns, pinnedJoin string) string {
	return `matched as (
		select i.ctid as address
		from issues i` + pinnedJoin + `
		` + filters + `
	), matched_addresses as materialized (
		select m.addresses[place.n] as address
		from (select array_agg(address) as addresses from matched) m
		cross join generate_subscripts(m.addresses, 1) as place(n)
	), filtered as (
		select ` + columns + `
		from matched_addresses a
		cross join lateral (
			select ` + columns + `
			from issues i
			where i.ctid = a.address
			offset 0
		) i
	)`
}

func issueListFilteredForOrder(filters, columns, pinnedJoin string) string {
	return `filtered as not materialized (
		select ` + columns + `
		from issues i` + pinnedJoin + `
		` + filters + `
	)`
}

// issueListFilteredOverSubtree is issueListFiltered for a Whole-subtree page (ancestor=): `matched`
// reads each issue of the walk below the anchor (subtree, issueSubtreeTermV2) by its key, one probe
// of issues_pkey for each in a lateral fenced by offset 0, and tests the filters on that one row,
// so the read scans the subtree rather than the table, whatever plan the filters' other arms make
// and whatever order the page takes. Each key is probed once, distinct, though a walk never
// reaches one twice under a tree. The filters' own ancestor arm reads the same term, which the
// statement holds once.
func issueListFilteredOverSubtree(filters, columns, pinnedJoin string) string {
	return `matched as (
		select walked_issue.address
		from (select distinct walked.key from subtree walked where walked.depth > 0) walked
		cross join lateral (
			select i.ctid as address
			from issues i` + pinnedJoin + `
			` + filters + `
			  and i.key = walked.key
			offset 0
		) walked_issue
	), filtered as (
		select ` + columns + `
		from (select array_agg(address) as addresses from matched) m
		cross join generate_subscripts(m.addresses, 1) as place(n)
		join issues i on i.ctid = m.addresses[place.n]
	)`
}

// issueListFilteredAtCut is issueListFiltered for a read at a cut. At a cut `issues` names the
// issues shadow, a WITH member, which has no ctid to read the matched issues back by. So the text
// for a cut filters in one term, as the listing did before it read the matched issues back by
// their addresses.
func issueListFilteredAtCut(filters, columns, pinnedJoin string) string {
	return `filtered as (
		select ` + columns + `
		from issues i` + pinnedJoin + `
		` + filters + `
	)`
}

// issueListRowColumns are the columns of an issue that the unpaged listing reads of each row from
// `filtered`, beside the terms its joins attach: every `i.` column of issueSummaryColumns,
// issueSummaryJoins and issueListOrder, and the columns refs.IssueChainTerm reads of the rows it
// starts from (key, parent_key, project_key, priority and repo). The unpaged text takes them into
// `filtered` once and reads them there (issueSummaryQuery), so a column the select or the walk
// comes to read is added here, or the unpaged text fails to prepare.
const issueListRowColumns = `i.key, i.project_key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
		       i.repo, i.due_date, i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at,
		       i.claimed_by, i.claimed_at, i.tasks_done, i.tasks_total, i.closed_at`

// issueListFilters are the eleven filters a listing request carries, written as sixteen
// parameters (the label filter takes its keys and the two strings of its map, the priority filter
// a list and a flag for the unset, and the `advances` filter a list and a flag for each of its two
// keywords), every one but the priority and `advances` filters written against `issues i` alone.
// The status filter ($2) is a list of the statuses named, an issue standing in any of them, and
// the empty list is every status. The label filter ($5) is the labelKey of each label named. An
// issue matches when it carries a label of each key. The statement maps each stored label with
// translate() and the two strings of labelFoldMap ($16, $17), so a stored label matches a key
// exactly where strings.EqualFold matches it, whatever the collation of the column.
// The closed window ($9, $10) is [closed_since, closed_before), and an open issue, closed at no
// time, is outside every window. The priority and `advances` filters are the two whose answer an
// issue above the issue can decide, so no column of its own row holds it: each reads terms
// computed once per request and tests each issue's key for membership in them, so `matched`
// resolves nothing per row. The page and the count both read them. The priority filter matches
// the priority each issue resolves to (refs.IssuePriorityTerms), not its own alone: a level of $7
// matches each issue whose own priority it is and each one `priority_inherited` holds at it
// (issuePriorityFilterTerms), and none ($8) each issue with no priority of its own that
// `priority_inherited` does not hold. The `advances` filter reads issueAdvancesFilterTerms. Its
// named ids ($11) and the work under any ($13) are one test of membership in `advancing`. The
// work under none ($12) is every issue `advancing` does not hold. `?own=true` ($15) reads the
// arms over `advances_originating` instead: the ids named and any, one test of membership over
// the issues that state a matched priority no issue above them carries, and none over nothing.
//
// Each test is an `in` or a `not in` over a term, never a join to it. Postgres plans an
// uncorrelated `in` as a hashed subplan whenever the term's estimated rows fit in hash_mem: the
// term is hashed once per execution and each issue costs one probe, whatever the plan expects of
// the issues. A join leaves that choice to the estimate. pgx prepares every statement, and from a
// connection's sixth run Postgres may run the generic plan, made with no argument known
// (speedCustomPlans); every arm above that a parameter can switch off is a guess to that plan,
// and together they estimate one issue, where a join loops every issue over the whole term. The
// arms are disjunctions, as the request's union needs, so the planner cannot make a semi-join of
// them either.
//
// $14, `?moved=true`, is no filter: it is the gate on the move read the joins make
// (issueSummaryJoins). $16 and $17 are the two strings of the label filter's map (labelFoldMap),
// and the parameters after them are the pinned login and the page.
const issueListFilters = `where ` + issueListProjectFilter + issueListFilterTerms

// issueListFiltersParameters is the last parameter issueListFilters binds.
const issueListFiltersParameters = 17

// issueListFilterTerms are the filters $2 to $13, $15 (`own`) and the label filter's map at $16
// and $17, which both versions' listings write alike; $14 between them is the move read's gate
// and no filter.
const issueListFilterTerms = `
		  and (cardinality($2::text[]) = 0 or i.status = any($2::text[]))
		  and ($3 = '' or i.parent_key = $3)
		  and ($4::timestamptz is null or i.updated_at >= $4)
		  and ($5::text[] = '{}' or (select array_agg(translate(label, $16::text, $17::text)) from unnest(i.labels) as label) @> $5)
		  and ` + issueListOpenFilter + `
		  and ((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or i.priority = any($7::smallint[])
		       or i.key in (select key from priority_inherited where priority = any($7::smallint[]))
		       or ($8::boolean and i.priority is null and i.key not in (select key from priority_inherited)))
		  and ($9::timestamptz is null or i.closed_at >= $9)
		  and ($10::timestamptz is null or i.closed_at < $10)
		  and ((cardinality($11::text[]) = 0 and not $12::boolean and not $13::boolean)
		       or (not $15::boolean and (i.key in (select key from advancing where named or $13::boolean)
		           or ($12::boolean and i.key not in (select key from advancing))))
		       or ($15::boolean and i.key in (select key from advances_originating where named or $13::boolean)))`

// issueListFiltersV2 are the filters of GET /api/v2/issues (R1.3, R1.5): issueListFilters with
// the project a list ($1, any of the projects named, and the empty list every project, since the
// list across projects has no default one: issueListProjectFilterV2), $4 and $18 the updated_at
// window [updated_from, updated_to) as $9 and $10 are closed_at's, and $19 the keys an external
// reference resolved to (ref=), null where the request named no reference and the empty list for
// one that resolved to none. $14 is the gate on the move read, $15 `own`, and $16 and $17 the
// label filter's map, as in issueListFilters. $20 is the reader's visibility argument
// (access.VisibilityArgument), $21 the assignee logins and $22 whether none was named, $23 the
// excluded labels' keys, and $26 the projects the reader sees (access.SeenProjects), which the
// list's own visibility test reads beside $20's "all" (issueListAccessFilterV2). Both label lists
// share one fold map, so their comparisons follow the same Unicode rule.
//
// The three hierarchy filters of R7 (dispatch://INFRA-8202/spec) read the reader's visibility
// argument at $20 (access.ProjectClause), so an issue the reader may not read is in no result and
// no pairing of a readable issue with a hidden parent shows: parent= ($3), whose exact match on
// parent_key issueListFilterTerms keeps, also asks that the reader may read the issue it names,
// read once by key, so a hidden parent answers as a key no issue holds does; roots=true ($24)
// keeps the issues with no parent the reader may read, one whose parent_key is null, names a row
// that is gone, or names an issue of a project the reader does not see, each parent read by key;
// and ancestor= ($25) keeps the issues of the walk below the issue it names (subtree,
// issueSubtreeTermV2), which passes through no issue the reader may not read. The handler refuses
// any two of them together.
var issueListFiltersV2 = `where ` + issueListProjectFilterV2 + issueListFilterTerms + `
		  and ($18::timestamptz is null or i.updated_at < $18)
		  and ($19::text[] is null or i.key = any($19::text[]))
		  and ` + issueListAccessFilterV2 + `
		  and ((cardinality($21::text[]) = 0 and not $22::boolean)
		       or i.assignee = any($21::text[])
		       or ($22::boolean and i.assignee is null))
		  and (cardinality($23::text[]) = 0 or not exists (
		      select 1 from unnest(i.labels) as label
		      where translate(label, $16::text, $17::text) = any($23::text[])))
		  and ($3 = '' or ` + issueReadableSQL("$3", "named_parent") + `)
		  and (not $24::boolean or i.parent_key is null or not ` + issueReadableSQL("i.parent_key", "root_parent") + `)
		  and ($25::text = '' or i.key in (select walked.key from subtree walked where walked.depth > 0))`

// issueListAccessFilterV2 is the list's own visibility test, applied to the filtered set before
// either the page or its total is computed: access.SeenProjectClause, which reads the projects the
// reader sees off the text[] $26 binds (access.SeenProjects(viewer)) and the server's own viewer
// off "all" of the visibility argument $20 binds (access.VisibilityArgument of the same viewer).
// An index of issues by project_key can serve its `= any($26::text[])`, where
// access.ProjectClause's jsonb test of each row made the count read every row. It passes the rows
// access.ProjectClause passes; the list's other reads of the viewer (issueReadableSQL,
// issueSubtreeTermV2) keep that clause over $20.
var issueListAccessFilterV2 = access.SeenProjectClause("i.project_key", "$20", "$26")

// issueListScopeFilterV2 is project, a /api/v2 listing's project predicate, beside the list's own
// visibility test (issueListAccessFilterV2): the project arm of the priority filter's candidates
// in every /api/v2 text (issuePriorityFilterTermsV2, and newIssueOrderedListingTexts' for its own
// project predicate).
func issueListScopeFilterV2(project string) string {
	return project + ` and ` + issueListAccessFilterV2
}

// issueListFiltersV2Parameters is the last parameter issueListFiltersV2 binds: $26, the projects
// the reader sees (issueListAccessFilterV2).
const issueListFiltersV2Parameters = 26

// issueReadableSQL is true where the reader whose visibility $20 binds may read the issue keyExpr
// names: a row of issues holds the key, read by its primary key under alias, and its project is
// one the reader sees (access.ProjectClause). A key no row holds, and a null one, read as an issue
// no reader may read.
func issueReadableSQL(keyExpr, alias string) string {
	return `exists (select from issues ` + alias + ` where ` + alias + `.key = ` + keyExpr + ` and ` +
		access.ProjectClause(alias+".project_key", "$20") + `)`
}

// issueSubtreeTermV2 is the term `subtree` of every /api/v2 listing text, the walk ancestor= ($25)
// reads (R7's Whole subtree): the issue it names at depth 0, where the reader may read it
// (issueReadableSQL's rule over the anchor's own row), and each issue below it through parent_key,
// one link deeper, that the reader may read, up to parentDepthCap links, the bound of every issue
// walk, so a raced reparent that committed a cycle still ends. A step stops at an issue the reader
// may not read: nothing below it is reached through it, so a readable issue under a hidden one is
// in no subtree above that hidden issue for that reader, and a hidden or unknown anchor walks
// nothing. The anchor never comes back as a step (c.key <> $25), and the filter keeps depth above
// 0, so the named issue is never in its own subtree. Each step reads the issue's children through
// issues_parent_key in a lateral fenced by offset 0, so the walk reads the subtree and never the
// table, whatever the planner makes of its estimate. A text whose request names no ancestor reads
// the term nowhere: its filter's arm testing $25 for the empty key answers first, and the anchor
// matches no key.
var issueSubtreeTermV2 = `subtree as (
		select anchor.key, 0 as depth
		from issues anchor
		where anchor.key = $25::text and ` + access.ProjectClause("anchor.project_key", "$20") + `
		union all
		select below.key, walked.depth + 1
		from subtree walked
		cross join lateral (
			select c.key from issues c
			where c.parent_key = walked.key and c.key <> $25::text and ` + access.ProjectClause("c.project_key", "$20") + `
			offset 0
		) below
		where walked.depth < ` + parentDepthCapSQL + `
	)`

// issueListParentCutV2 is the parent a /api/v2 listing row answers: its parent_key where the reader
// may read that issue (issueReadableSQL), and null otherwise, so the issue reads as a root to that
// reader, as Roots only lists it.
var issueListParentCutV2 = `case when ` + issueReadableSQL("i.parent_key", "row_parent") + ` then i.parent_key end`

// issueListAncestorsCutV2 is the trailing column of every /api/v2 listing row, whatever its page,
// order, grouping or hierarchy filter: the chain above the issue, nearest first, as its stored row
// of issue_resolved holds it (issue_resolved.ancestors), cut before its first entry the reader may
// not read (each entry read by key, issueReadableSQL, a gone one unreadable), as model.CutAncestry
// cuts an event's: so that entry and every one above it are left out, and a chain whose first
// entry is hidden reads as the empty one, as a root's does. It is null, an unknown chain, where the
// row holds no chain or there is no row. It is read in the page's own statement, by key, with no
// walk, so it reads no subtree and changes no filter.
var issueListAncestorsCutV2 = `(select stored_chain.ancestors[1:coalesce((
			select (min(entry.place) - 1)::int
			from unnest(stored_chain.ancestors) with ordinality as entry(key, place)
			where not ` + issueReadableSQL("entry.key", "ancestor_row") + `
		), cardinality(stored_chain.ancestors))]
		from issue_resolved stored_chain where stored_chain.issue_key = i.key)`

// listingRows is what one version's listing text filters, answers on each row and reads its rows
// from (issueListingQuery): its filters, the where clause of `matched`, which binds $1 to
// $parameters; priorityTerms, the priority filter's terms over the same project arm
// (issuePriorityFilterTermsOver); the WITH members its filters read, written first with the comma
// after them ("" for none); the column each row answers as its parent; whether each row answers
// the two trailing columns of /api/v2, its cut ancestors (issueListAncestorsCutV2) and its
// last_event_id (issueLastEventID), which scanIssuePage and scanIssueSummaries read when told to;
// and, for a Whole-subtree page, that `matched` reads the walk's issues by key rather than
// scanning issues (issueListFilteredOverSubtree).
type listingRows struct {
	filters, priorityTerms string
	parameters             int
	terms                  string
	parent                 string
	v2Columns              bool
	subtree                bool
}

var (
	// listingRowsV1 is /api/v1's: its filters, no term, each row's stored parent, and no trailing
	// column.
	listingRowsV1 = listingRows{
		filters: issueListFilters, priorityTerms: issuePriorityFilterTerms, parameters: issueListFiltersParameters,
		parent: "i.parent_key",
	}
	// listingRowsV2 is the rows of every /api/v2 page but a Whole-subtree one: /api/v2's filters,
	// the walk they read, and each row's parent and ancestors cut for its reader and its
	// last_event_id.
	listingRowsV2 = listingRows{
		filters: issueListFiltersV2, priorityTerms: issuePriorityFilterTermsV2, parameters: issueListFiltersV2Parameters,
		terms: issueSubtreeTermV2 + `, `, parent: issueListParentCutV2, v2Columns: true,
	}
	// listingRowsSubtreeV2 is a Whole-subtree page's (ancestor=, subtreeListingTextsV2):
	// listingRowsV2's rows, read from the walk below the anchor.
	listingRowsSubtreeV2 = listingRows{
		filters: issueListFiltersV2, priorityTerms: issuePriorityFilterTermsV2, parameters: issueListFiltersV2Parameters,
		terms: issueSubtreeTermV2 + `, `, parent: issueListParentCutV2, v2Columns: true, subtree: true,
	}
)

// issueListProjectFilter and issueListOpenFilter are the project ($1) and `open` ($6) arms of
// issueListFilters, over `issues i`, each written once: `matched` reads them, and so does the
// priority filter's `priority_candidates` (issuePriorityFilterTerms), which must hold every issue
// those two arms let through, so an arm widened for the one is widened for the other.
// issueListProjectFilterV2 is /api/v2's project arm, $1 a list of projects, which
// issueListFiltersV2 and its `priority_candidates` (issuePriorityFilterTermsV2) read alike.
const (
	issueListProjectFilter   = `($1 = '' or i.project_key = $1)`
	issueListProjectFilterV2 = `(cardinality($1::text[]) = 0 or i.project_key = any($1::text[]))`
	issueListOpenFilter      = `(not $6::boolean or i.closed_at is null)`
)

// issueListOrder is the listing's order, over the issue aliased `i`: the lifecycle status, the
// rank, the creation time, then the key. The paged text orders the filtered keys by it and the
// statement orders its answer by it again, since a join keeps no order of its own.
var issueListOrder = issueStatusCase + ", " + issueRankOrder

const (
	issueRankOrder     = `i.rank asc, i.created_at asc, i.key asc`
	issueRankOrderDesc = `i.rank desc, i.created_at desc, i.key desc`
)

// rankScope is the project scope of a rank listing, which picks its text: no project predicate or
// argument for every project, a scalar equality for one project, including on v2, so a generic
// plan can seek issues_project_rank_order, and v2's array filter for several projects.
type rankScope int

const (
	rankScopeAll rankScope = iota
	rankScopeOneProject
	rankScopeProjects
)

// noProjectPredicate is the project predicate of a rank listing of every project, and
// oneProjectPredicate of one project, whose page after a position seeks inclusive
// (positionSeeks).
const (
	noProjectPredicate  = "true"
	oneProjectPredicate = "i.project_key = $1"
)

// rankScopeProjectPredicates are the project predicates of a v2 listing in each rankScope:
// v2's array filter for several projects beside the two above.
var rankScopeProjectPredicates = [3]string{
	rankScopeAll:        noProjectPredicate,
	rankScopeOneProject: oneProjectPredicate,
	rankScopeProjects:   "i.project_key = any($1::text[])",
}

// Ordered texts are built once, as the default texts are, for each source a listing of the
// present reads (listingSource) and, on /api/v1, for a read at a cut, in each rankScope.
var (
	rankIssueLists = [2]issueOrderedListingTexts{
		rankScopeAll:        newIssueOrderedListingTexts(false, noProjectPredicate, issueListOrdering{sort: querySort{Field: "rank"}}),
		rankScopeOneProject: newIssueOrderedListingTexts(false, oneProjectPredicate, issueListOrdering{sort: querySort{Field: "rank"}}),
	}
	rankIssueListsV2 = func() [2][3]issueOrderedListingTexts {
		var texts [2][3]issueOrderedListingTexts
		for direction, descending := range []bool{false, true} {
			order := issueListOrdering{sort: querySort{Field: "rank", Descending: descending}}
			for scope, project := range rankScopeProjectPredicates {
				texts[direction][scope] = newIssueOrderedListingTexts(true, project, order)
			}
		}
		return texts
	}()
	// updatedIssueListsV2 are the texts of the ungrouped newest-update order (sort=-updated) in
	// each rankScope, whose page walks issue_last_event and reads the issues with no event after
	// the walk (lastEventPageRows): issue_last_event_last_event_id backwards for every project and
	// for several, which it filters, and issue_last_event_project_last_event_id for one.
	updatedIssueListsV2 = func() [3]listingTexts {
		order := issueListOrdering{sort: querySort{Field: "updated", Descending: true}}
		var texts [3]listingTexts
		for scope, project := range rankScopeProjectPredicates {
			texts[scope] = newIssueOrderedListingTexts(true, project, order).present
		}
		return texts
	}()
)

// issueOrderedListingTexts are one order's texts: the four shapes of each source of the present
// (listingTexts), and /api/v1's unpaged and paged texts at a cut.
type issueOrderedListingTexts struct {
	present           listingTexts
	atCut, pagedAtCut string
}

// newIssueOrderedListingTexts writes the texts of one order whose page reads an index held in that
// order: a rank listing in a rankScope, a /api/v2 page of every project whose order holds an index
// of its own (groupedIssueListsV2), and a newest-update page in a rankScope (updatedIssueListsV2),
// which reads issue_last_event's index (lastEventPageRows). project is the project predicate that
// replaces the version's project arm (issueListProjectFilter, issueListProjectFilterV2), and
// noProjectPredicate drops the project argument. Each paged text reads its page in order into the
// page limit, /api/v2's that read the page after a position from that position
// (issueListingQuery's form.after), and its count and every other text read the filters as
// issueListingQuery writes them.
func newIssueOrderedListingTexts(v2 bool, project string, order issueListOrdering) issueOrderedListingTexts {
	rows, projectArm, priorityProject := listingRowsV1, issueListProjectFilter, project
	if v2 {
		rows, projectArm, priorityProject = listingRowsV2, issueListProjectFilterV2, issueListScopeFilterV2(project)
	}
	rows.filters = strings.Replace(rows.filters, projectArm, project, 1)
	rows.priorityTerms = issuePriorityFilterTermsOver(priorityProject)
	// Removing the project argument leaves $2 as the first placeholder in the shared filters
	// and joins. Renumber the finished text once so PostgreSQL has no untyped, unused $1. The
	// highest placeholder is the last value of a position, after the pinned login and the page.
	var withoutProject *strings.Replacer
	if project == noProjectPredicate {
		highest := rows.parameters + 3 + len(order.fields(""))
		pairs := make([]string, 0, 2*highest)
		for parameter := highest; parameter > 1; parameter-- {
			pairs = append(pairs, fmt.Sprintf("$%d", parameter), fmt.Sprintf("$%d", parameter-1))
		}
		withoutProject = strings.NewReplacer(pairs...)
	}
	build := func(pinned, paged, after bool, source issueListingSource) string {
		pageProject := ""
		if paged && source != listingAtCut {
			pageProject = project
		}
		text := issueListingQuery(listingForm{pinned: pinned, paged: paged, after: after, readAdvances: true}, source, order, pageProject, rows)
		if withoutProject != nil {
			text = withoutProject.Replace(text)
		}
		return text
	}
	shapes := func(source issueListingSource) listingShapes {
		return listingShapesOf(func(pinned, paged, after bool) string { return build(pinned, paged, after, source) }, v2)
	}
	texts := issueOrderedListingTexts{present: listingTexts{
		walk: shapes(listingWalk), stored: shapes(listingStored), resolved: shapes(listingResolved),
	}}
	if !v2 {
		texts.atCut, texts.pagedAtCut = build(false, false, false, listingAtCut), build(false, true, false, listingAtCut)
	}
	return texts
}

// query is the text a listing sends from source: at a cut, /api/v1's text for one (a pinned
// listing at a cut is refused before it reads), and otherwise the shape pinned and paged pick of
// the source of the present (listingTexts.selectText).
func (texts issueOrderedListingTexts) query(pinned, paged bool, source issueListingSource) string {
	if source == listingAtCut {
		if paged {
			return texts.pagedAtCut
		}
		return texts.atCut
	}
	return texts.present.selectText(pinned, paged, source)
}

// issueClaimColumns is the claim half of an issue select, named once like
// issueComponentsColumns so every read scans the two columns in one order.
const issueClaimColumns = `i.claimed_by, i.claimed_at`

// issueProgressColumns are an issue's progress in one order (progressScan): the task counts a
// version write stored on the row, and its direct children counted on this read, every status,
// done being `status = 'done'`. A grouped read answers no row for an issue with no child, where
// the single-issue lateral answers 0, so both coalesce to the count progressScan expects.
const issueProgressColumns = `i.tasks_done, i.tasks_total, coalesce(progress.children_done, 0), coalesce(progress.children_total, 0)`

// issueProgressLateral counts one issue's direct children in one pass over the partial
// issues_parent_key index, for the single-issue read; a listing counts the children of its whole
// page in one grouped read instead (issueSummaryJoins).
const issueProgressLateral = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c where c.parent_key = i.key
	) progress on true`

// issueProgressLateralAtCut is issueProgressLateral for the single-issue read at a cut
// (issueRowStatementAtCut). At a cut parent_key is a value the issues shadow takes from a
// payload, and the shadow cannot take a filter on it to an index, so counted as
// issueProgressLateral counts them the read builds the state of every issue in the database. So
// it counts this issue's children from their candidates (issueCandidateChildren), and builds the
// state of those issues alone.
var issueProgressLateralAtCut = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from ` + issueCandidateChildren(`i.key`, `c.status`, `c`) + `
	) progress on true`

// issueCandidates is the derived table candidate, whose one column candidate_key is each key
// that candidates, a select of issue keys that names a key once for each of its events
// (asof.IssuesNamingParent, asof.IssuesNamingBlocker), names, once. No shadowed table has a column
// of that name, so no unqualified column of a statement that reads it beside a shadow is
// ambiguous. The forms at a cut read each candidate by its key in a lateral fenced by offset 0
// (issueChildrenStatementAtCut says why).
func issueCandidates(candidates string) string {
	return `(select distinct n.issue_key as candidate_key from (` + candidates + `) n) candidate`
}

// issueCandidateChildren is the from list of parent's children at a cut, for each form at a cut
// that reads issues by parent_key (issueProgressLateralAtCut, and issueChildrenStatementAtCut's
// first children and its walk): the issues whose whole-issue events at or before the cut name
// parent (asof.IssuesNamingParent, through events_issue_parent), each once (issueCandidates), and
// then the issues shadow read by each candidate's key in a lateral fenced by offset 0, aliased c
// inside, which answers columns under alias. parent is a SQL expression, $1 or a column of the
// statement around it (i.key, s.key).
//
// It holds the test on parent for each read that starts from the candidates.
// issueChildrenStatementAtCut's read of each direct child it answers starts from the rollup's root
// by key and repeats the same test, c.parent_key = $1. The candidates are a superset of the children:
// an issue moved away from parent before the cut is named by its earlier events. So the lateral
// keeps the shadow's own parent_key = parent beside the key, and that test decides the answer.
// issueChildrenStatementAtCut says why each read by a candidate is a fenced lateral.
func issueCandidateChildren(parent, columns, alias string) string {
	return issueCandidates(asof.IssuesNamingParent(parent)) + `
		cross join lateral (select ` + columns + ` from issues c where c.key = candidate.candidate_key and c.parent_key = ` + parent + ` offset 0) ` + alias
}

// issueAdvancesColumns are the three values every issue read answers for its `advances`
// relations, in advancesScan's order: the live priority ids the issue's own row states now, the
// revision a whole-set write of them carries, and the live ids it inherits from the issues above
// it. An issue that states none and inherits none reads as two empty lists and revision 0. The
// revision is the issue's own relations alone, inheritance counted in neither: it is what a
// write of this issue's own set is held against, and no write of this issue states or retracts
// an inherited relation.
const issueAdvancesColumns = `coalesce(advances.ids, '{}'), coalesce(advances.revision, 0), coalesce(advances.inherited, '{}')`

// issueAdvancesColumnsUnread answers those three columns as the constants an issue with no
// relation reads as, for the one listing text that leaves the relation read out
// (issueSummaryQuery's readAdvances): the row keeps its shape, so one scan serves both texts.
const issueAdvancesColumnsUnread = `'{}'::text[], 0::bigint, '{}'::text[]`

// issueAdvancesTerms are the `advances` relations of every issue of `subjects` — its own and
// the ones it inherits — which the issue read (issueRowStatement, issueRowsStatement) and the
// priorities read (priorityReadQuery) splice into their `with recursive` list and join to
// (issueAdvancesJoin); the listing reads the same terms over its shared walk
// (issueAdvancesTermsOn) and joins them with issueListAdvancesJoin.
// An issue advances a priority when its own row names it or when any issue on its parent chain
// does, so the answer is read every time and stored nowhere; a relation on a child places no issue
// above it, which is why the walk climbs and never descends.
//
// `advances_chain` is that climb, one row per (subject, issue whose relations the subject
// reads): the subject itself at depth 0 and each issue above it one deeper, bounded by
// parentDepthCap like legionManagedStatusSQL's walk of the same chain for the `legion` label,
// so it terminates even if a raced reparent ever commits a cycle. One walk climbs every
// subject's chain together, as refs.IssueRepoTerms' does, so a page of issues pays one walk
// rather than one per row. These terms walk on their own (issueAdvancesWalk); the listing reads
// the same chains from the one walk its other values share instead (issueAdvancesTermsOn).
//
// `advances_current` is prioritystore.AdvancesTupleRead's reading of the log for every issue
// those chains name at once (over priority_tuples_current): the newest tuple per (issue,
// priority), asserted or not, read once however many subjects inherit from that issue.
//
// `advances` groups the two back onto the subject. The ids are the asserted relations to live
// priorities alone: a relation whose last word is a retraction is no relation now, and a priority
// whose state is `gone` is no priority, so the join to priority_nodes leaves it out of both
// lists, as issueAdvancesFilterTerms' join leaves it out of the filter and priorityMemberTerms
// out of the priorities read. Without it the issue read and every listing row would name a
// priority that `advances=none` and the first fault already count as none. Depth 0 answers the
// issue's own ids and the revision, and every greater depth answers what it inherits.
//
// The revision is the greatest seq of the issue's own set, retractions and relations to a gone
// priority counted, because it is what the store holds for the issue rather than what it answers,
// and a tuple a writer did not see must move it whichever of the two it is. The join to the live
// priorities is a left join on their key, so it drops no tuple from the max. A tuple that is the
// greatest of the issue is the newest of its own pair as well, so the max over these rows is the
// max over every tuple.
//
// Both lists come back in the byte order of the id, whatever the database's collation, which is
// the order advancesScan merges them in with Go's own comparison of the strings. The `collate
// "C"` names that order, as rankorder.PriorityRankKey does for the rank: to_id is plain `text`, and
// left to the default collation an order that weighs punctuation last (glibc's en_US, which a
// deployment's database was created with) answers `cicd` before `ci-fixes` where Go puts
// `ci-fixes` first, and the merge then lists an id the issue holds both ways twice.
var issueAdvancesTerms = prioritystore.AdvancesTermsJoining(issueAdvancesWalk, prioritystore.AdvancesLiveJoin)

// issueAdvancesTermsAtCut are issueAdvancesTerms for a read at a cut (asof): the priority of a
// relation is live when it was live at the cut (prioritiesLiveAtCutTerm), which the statement
// defines before these terms.
var issueAdvancesTermsAtCut = prioritystore.AdvancesTermsJoining(issueAdvancesWalk, issueAdvancesLiveAtCut)

// issueAdvancesLiveAtCut joins the priority a relation names (cu.to_id) to the one live at the
// cut, in place of prioritystore.AdvancesLiveJoin.
const issueAdvancesLiveAtCut = `priorities_live_at_cut live on live.id = cu.to_id`

// issueAdvancesWalk is advances_chain as a walk of its own, which the issue read and the
// priorities read climb.
var issueAdvancesWalk = `advances_chain as (
		select s.key as start, s.key as issue_key, 0 as depth
		from subjects s
		union all
		select c.start, p.parent_key, c.depth + 1
		from advances_chain c join issues p on p.key = c.issue_key
		where p.parent_key is not null and c.depth < ` + parentDepthCapSQL + `
	)`

// issueAdvancesTermsOn are issueAdvancesTerms over chain, the name of a refs.IssueChainTerm the
// statement defines before them, as refs.IssueRepoTermsOn are IssueRepoTerms over one: the listing
// reads its rows' relations so (issueSummaryQuery), with live, the join
// prioritystore.AdvancesTermsJoining takes.
func issueAdvancesTermsOn(chain, live string) string {
	return prioritystore.AdvancesTermsJoining(prioritystore.AdvancesChainOf(chain), live)
}

// issueAdvancesTermsStored are issueAdvancesTermsOn read from priority_members rather than
// climbed: the term `advances` for each of `subjects`, with the same three columns. The ids are
// the live priorities the subject's own newest tuple asserts (`own`) and the inherited ids those an
// issue 1 to parentDepthCap links above it does (`inherited`), each in byte order, the two flags
// of the stored rows that the climb's depth 0 and depth over 0 mean. The revision is the greatest
// seq among the subject's own tuples of the relation, whatever their priority and whether they
// assert it, which the table does not keep, so it is read from the subject's own tuples alone
// (priority_tuples_current), not from every tuple on its chain.
var issueAdvancesTermsStored = `advances_held as materialized (
		select m.issue_key, m.priority_id, m.own, m.inherited
		from priority_members m
		` + priorityMembersLive + `
		where m.issue_key in (select key from subjects)
	), advances_revision as materialized (
		select t.from_id as issue_key, max(t.seq) as revision
		from priority_tuples t
		where t.from_kind = '` + prioritystore.KindIssue + `' and t.kind = '` + prioritystore.RelationAdvances + `'
			and t.to_kind = '` + prioritystore.KindPriority + `'
			and t.from_id in (select key from subjects)
		group by t.from_id
	), advances as materialized (
		select s.key collate "C" as issue_key,
		       coalesce(array_agg(h.priority_id collate "C" order by h.priority_id collate "C") filter (where h.own), '{}') as ids,
		       coalesce(max(r.revision), 0) as revision,
		       coalesce(array_agg(h.priority_id collate "C" order by h.priority_id collate "C") filter (where h.inherited), '{}') as inherited
		from subjects s
		left join advances_held h on h.issue_key = s.key
		left join advances_revision r on r.issue_key = s.key
		group by s.key collate "C"
	)`

// priorityMembersLive joins each row of priority_members m to its priority where that priority
// is live: a priority that has gone is no priority, so its stored rows drop out as the walk drops
// its relations (prioritystore.AdvancesLiveJoin, issueAdvancesFilterTerms).
const priorityMembersLive = `join priority_nodes live on live.kind = '` + prioritystore.KindPriority + `' and live.id = m.priority_id
			and live.state = '` + prioritystore.StateLive + `'`

// prioritiesLiveAtCutTerm is the term priorities_live_at_cut: each priority that was live at the
// cut, for a read at a cut. priority_nodes keeps only the state that a priority has now, so a
// priority deleted or restored after the cut would read in its present state. The state of a
// priority is its newest state tuple (prioritystore.Create, prioritystore.SetState), and the
// shadow of priority_tuples holds the tuples at the cut.
const prioritiesLiveAtCutTerm = `priorities_live_at_cut as (
		select stated.id from (
			select distinct on (t.from_id) t.from_id as id, t.to_id as state
			from priority_tuples t
			where t.from_kind = '` + prioritystore.KindPriority + `' and t.kind = '` + prioritystore.AttributeState + `'
				and t.to_kind = '` + prioritystore.KindValue + `'
			order by t.from_id, t.seq desc
		) stated
		where stated.state = '` + prioritystore.StateLive + `'
	)`

// issueAdvancesJoin attaches issueAdvancesTerms' answer to the issue aliased `i`, one row per
// subject.
const issueAdvancesJoin = `left join advances on advances.issue_key = i.key`

// issueListAdvancesJoin is issueAdvancesJoin for the listing, whose `advances` answers its keys in
// collation "C" (prioritystore.AdvancesChainOf): the row's key is compared in the same
// collation, which holds the same keys equal.
const issueListAdvancesJoin = issueAdvancesJoin + ` collate "C"`

// issueAdvancesFilterTerms answer the listing's `advances` query keys, as terms computed once
// per request rather than a read per row: $11 is the priority ids the request named, $12 is
// whether it asked for the work that advances none, $13 whether it asked for the work that
// advances any, and $15 whether it asked for `own`. `advancing` holds one row per issue that
// advances a live priority by either route, `named` saying whether one of them is an id the
// request asked for, and `advances_originating` the same of the issues that state a priority no
// issue above them carries, so `matched` decides every key by a test of its membership in these
// terms (issueListFilters says why it is not a join) and still resolves nothing per row.
//
// `advances_relations` is the relations the issues' own rows state now, one row per (issue,
// priority), by the reading of the log issueAdvancesTerms makes for a page. A priority whose
// state is `gone` is no priority, so the join to priority_nodes drops it and the work under it
// advances none. The read is gated on the request naming an `advances` key at all: the clause
// holds no column, so the planner makes it a one-time filter and a listing that asks for no
// priority reads no tuple. `advances_stated` groups them by issue.
//
// `advances_spread` carries each seed down to the issues below it, which is the same
// inheritance the read climbs, written as one descent per request instead of one climb per row;
// it is bounded by parentDepthCap, which no chain passes (refuseParentTooDeep), so a descendant
// the cap cuts off is one no chain could have reached anyway. Under `?own=true` no arm reads it,
// so its seed is gated off there. A request that names priorities and neither keyword descends
// only from the issues that state a named one (`s.named`), not from every issue that states any
// live priority: the one arm such a request runs keeps the issues `advancing` marks named, and
// an issue is marked named exactly when it or an issue above it is a named seed, so an issue
// reached from unnamed seeds alone was walked to only to be dropped. `none` ($12) reads every
// issue `advancing` holds, and `any` ($13) keeps every one, so a request with either keyword
// still descends from every issue that states a live priority.
//
// `advances_originating` is advancesOriginTerms over the issues that state a matched priority,
// read only under `?own=true`: a request without the key climbs from no issue.
var issueAdvancesFilterTerms = issueAdvancesFilterTermsJoining(`priority_nodes n on n.kind = '` + prioritystore.KindPriority + `' and n.id = newest.to_id
			and n.state = '` + prioritystore.StateLive + `'`)

// issueAdvancesFilterTermsAtCut are issueAdvancesFilterTerms for a read at a cut (asof): the
// priority of a relation is live when it was live at the cut (prioritiesLiveAtCutTerm), which the
// statement defines before these terms.
var issueAdvancesFilterTermsAtCut = issueAdvancesFilterTermsJoining(`priorities_live_at_cut n on n.id = newest.to_id`)

// issueAdvancesFilterTermsJoining writes issueAdvancesFilterTerms with live, the join of the
// priority that a relation names (newest.to_id) to a live priority, aliased n.
func issueAdvancesFilterTermsJoining(live string) string {
	return `advances_relations as (
		select newest.from_id as key, newest.to_id as priority
		from (
			` + prioritystore.AdvancesTupleRead(`, t.asserted`, `and (cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)`) + `
		) newest
		join ` + live + `
		where newest.asserted
	), advances_stated as (
		select key, bool_or(priority = any($11::text[])) as named
		from advances_relations
		group by key
	), advances_spread as (
		select s.key, s.named, 0 as depth from advances_stated s where not $15::boolean and (s.named or $12::boolean or $13::boolean)
		union all
		select c.key, a.named, a.depth + 1
		from advances_spread a join issues c on c.parent_key = a.key
		where a.depth < ` + parentDepthCapSQL + `
	), advancing as (
		select key, bool_or(named) as named from advances_spread group by key
	), advances_origin_keys as (
		select key from advances_stated where $15::boolean and (named or $13::boolean)
	), ` + advancesOriginTerms("advances_relations", "advances_origin_keys") + `, advances_originating as (
		select key, bool_or(priority = any($11::text[])) as named
		from advances_origins
		group by key
	)`
}

// issueAdvancesFilterTermsStored are issueAdvancesFilterTerms read from priority_members rather
// than walked: the same two terms `matched` tests, over the same parameters ($11 the ids named,
// $12 none, $13 any, $15 own). The server sends them only for a request that names an `advances`
// key (server.listingSource), and each arm reads rows only for the keys it answers. A row of the
// table is an issue that advances a priority, by its own relation or by one above it, so
// `advancing` is its rows for the live priorities (priorityMembersLive): those of a named id,
// `named`, and, where the request asks for none or any, the rest too, not `named`, as the walk's
// seeds are every relation then. `advances_originating` is the issues whose own relation to a
// live priority no issue 1 to parentDepthCap links above them states too: the stored row's `own`
// and not its `inherited`, which the table reads over the same climb as advancesOriginTerms. It
// is read only under `?own=true`.
var issueAdvancesFilterTermsStored = `advances_originating as (
		select m.issue_key as key, bool_or(m.priority_id = any($11::text[])) as named
		from priority_members m
		` + priorityMembersLive + `
		where $15::boolean and (cardinality($11::text[]) > 0 or $13::boolean) and m.own and not m.inherited
			and (m.priority_id = any($11::text[]) or $13::boolean)
		group by m.issue_key
	), advancing as (
		select m.issue_key as key, true as named
		from priority_members m
		` + priorityMembersLive + `
		where not $15::boolean and cardinality($11::text[]) > 0 and m.priority_id = any($11::text[])
		union all
		select m.issue_key, false
		from priority_members m
		` + priorityMembersLive + `
		where not $15::boolean and ($12::boolean or $13::boolean) and m.priority_id <> all($11::text[])
	)`

// advancesOriginTerms are the terms that read which priorities an issue originates: the ones
// its own row names that no issue above it carries. relations names a term of (key, priority)
// rows, the live `advances` relations as the issues' own rows state them, and keys a term of the
// issues to read. An issue carries every priority it or an issue above it states, so a relation
// is carried from above exactly when an issue on the stating issue's parent chain states the same
// priority. The listing's `?own=true` (issueAdvancesFilterTerms) reads it; the second fault of the
// priorities read writes the same rule over its own seed, shaped for its plans
// (priorityBacklogTerms).
//
// `advances_above` climbs from each key to every issue above it, bounded by parentDepthCap like
// every walk of the chain, so a raced reparent that ever committed a cycle still terminates.
// `advances_origins` keeps each relation of a key that no issue of its climb states too.
func advancesOriginTerms(relations, keys string) string {
	return `advances_above as (
		select k.key, i.parent_key as above, 1 as depth
		from ` + keys + ` k join issues i on i.key = k.key
		where i.parent_key is not null
		union all
		select a.key, p.parent_key, a.depth + 1
		from advances_above a join issues p on p.key = a.above
		where p.parent_key is not null and a.depth < ` + parentDepthCapSQL + `
	), advances_origins as (
		select r.key, r.priority
		from ` + relations + ` r
		where r.key in (select key from ` + keys + `)
			and not exists (
				select 1
				from advances_above a
				join ` + relations + ` up on up.key = a.above and up.priority = r.priority
				where a.key = r.key
			)
	)`
}

// issuePriorityFilterTermsOver writes the terms that answer the listing's `priority` query key by
// the priority each issue resolves to (J1 of dispatch://INFRA-5793), as terms computed once per
// request rather than a read per row (issueListFilters says why): $7 is the levels the request
// named and $8 whether it asked for the issues with none. An issue with a priority of its own
// resolves to it, which `matched` tests on its row, so the walk climbs only from
// `priority_candidates`, the issues with none of their own that `matched` can keep: it reads two
// of matched's own arms, the project ($1, projectFilter, the version's own) and `open` ($6), as
// the same text (issueListProjectFilter or issueListProjectFilterV2, issueListOpenFilter), so it
// holds every such issue whatever the other filters cut, and a project's listing climbs from that
// project's issues alone. The seed is gated on a priority filter (issuePriorityFilterSeeded),
// which a page that orders by the priority before issue_resolved is read-ready replaces with true
// in the terms it was given (issueListingQuery), whatever their project arm. Otherwise it starts
// from no issue.
// `priority_inherited` is
// refs.IssuePriorityTermsOver those candidates, the one rule every issue read resolves a priority
// by: a row for each candidate that takes a priority from an issue above it, with that priority,
// and none for a candidate that resolves none.
func issuePriorityFilterTermsOver(projectFilter string) string {
	return `priority_candidates as (
		select i.key from issues i
		where ` + issuePriorityFilterSeeded + ` and i.priority is null
		  and ` + projectFilter + ` and ` + issueListOpenFilter + `
	), ` + refs.IssuePriorityTermsOver("priority_candidates", "priority_inherited")
}

// issuePriorityFilterSeeded is the gate of issuePriorityFilterTermsOver's seed: a request that
// filters by priority.
const issuePriorityFilterSeeded = "(cardinality($7::smallint[]) > 0 or $8::boolean)"

// issuePriorityFilterTerms are the priority filter's terms of /api/v1's listing, and
// issuePriorityFilterTermsV2 those of /api/v2's, each over its version's project arm, /api/v2's
// beside the list's own visibility test (issueListScopeFilterV2).
var (
	issuePriorityFilterTerms   = issuePriorityFilterTermsOver(issueListProjectFilter)
	issuePriorityFilterTermsV2 = issuePriorityFilterTermsOver(issueListScopeFilterV2(issueListProjectFilterV2))
)

// issueSummaryColumns are the columns a listing row scans, in issueSummaryRow's order, around
// the three `advances` columns the text was built with: either the relation read's
// (issueAdvancesColumns) or the constants of the text that leaves it out
// (issueAdvancesColumnsUnread), which is why they are a parameter rather than spliced in here.
// The two cells of the move (issueMovedColumns) stand right behind them, and the priority the
// issue resolves to and its source behind those. values names the columns of the resolved
// priority and repository (listingValues), over the walk or over issue_resolved, and parent the
// column the row answers as its parent (listingRows.parent: /api/v1's stored one, /api/v2's cut
// for its reader).
func issueSummaryColumns(advances string, values listingValues, parent string) string {
	return `i.key, i.title, i.status, i.priority, i.rank, i.labels, ` + parent + `,
	       coalesce(blockers.keys, '{}'),
	       ` + advances + `,
	       ` + issueMovedColumns + `,
	       ` + values.priorityColumns + `,
	       i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at,
	       coalesce(spec.id, ''),
	       ` + issueClaimColumns + `,
	       case when i.closed_at is null then coalesce(open_asks.total, 0) else 0 end,
	       ` + issueProgressColumns + `,
	       ` + issueComponentsColumns + `,
	       ` + values.repoColumns + `,
	       to_char(i.due_date, 'YYYY-MM-DD'),
	       i.closed_at`
}

// issueMovedColumns are the two cells `?moved=true` answers on a listing row, in
// issueSummaryRow's order: when the issue was moved into `backlog` or `icebox` and who moved it
// (backlogMoveLateral). Both are null on every row of a request that did not ask for them, and on
// a row the read finds no move for.
const issueMovedColumns = `moved.created_at, moved.actor`

// issueMovedJoin is that read for the issue aliased `i`, gated on the request asking for it ($14)
// and on the issue standing in one of the two statuses now. A row the gate is false for reads no
// event, so a listing without the key pays nothing for the read and one with it pays for its
// parked rows alone. An issue standing in any other status answers null although it may once
// have been moved there, since the cells say how the issue came to stand where it stands.
var issueMovedJoin = backlogMoveLateral("i", `$14::boolean and i.status in (`+store.QuoteLiterals(priorityBacklogStatuses)+`)`)

// issueSummaryJoins resolve the eight values a listing row carries beside the issue's own
// columns, each for every issue of `subjects` at once rather than for one row at a time, and the
// move a request asked for (issueMovedJoin), one issue at a time. The open-ask read keeps the
// state filter in its own where clause, so it matches the partial asks_open(issue_key) where
// state = 'open' index instead of scanning asks, and the closed-issue rule stays in the select
// list: a closed issue reports 0 open asks however many it has. The `advances` join is the one a
// text may leave out (issueSummaryQuery's readAdvances), since nothing else reads its terms.
// values names the joins of the components, repository and priority (listingValues).
//
// The open-ask count reads the ask's row's state, not its node's: the one writer of an answer
// state writes the two in one transaction (asks.Settle), so they differ only inside a roll's
// window, between a process of the release before writing an answer state to the row alone and
// the decisions step's catch-up tick that states it on the node; R3 holds the reads that show an
// answer to the node, and a count shows none.
func issueSummaryJoins(readAdvances bool, values listingValues) string {
	joins := `left join (
		select l.issue_key, array_agg(l.target_key order by l.target_key) as keys
		from issue_links l
		where l.kind = 'blocked_by' and l.issue_key in (select key from subjects)
		group by l.issue_key
	) blockers on blockers.issue_key = i.key
	left join (
		select a.issue_key, a.id::text as id
		from artifacts a
		where a.is_primary and a.issue_key in (select key from subjects)
	) spec on spec.issue_key = i.key
	left join (
		select a.issue_key, count(*) as total
		from asks a
		where a.state = 'open' and a.issue_key in (select key from subjects)
		group by a.issue_key
	) open_asks on open_asks.issue_key = i.key
	left join (
		select c.parent_key, count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c
		where c.parent_key in (select key from subjects)
		group by c.parent_key
	) progress on progress.parent_key = i.key
	`
	if readAdvances {
		joins += issueListAdvancesJoin + `
	`
	}
	return joins + values.joins + `
	` + issueMovedJoin
}

const (
	// maxRepoLabel16 bounds a `label` filter value that names a repository (repoLabelPrefix):
	// the prefix, an owner of up to 39 characters, a slash and a name of up to 100, GitHub's own
	// limits.
	maxRepoLabel16 = len(repoLabelPrefix) + 39 + 1 + 100
	// unsetPriorityFilter is the `priority` query value that matches an issue with no priority.
	unsetPriorityFilter = "none"
	// noAdvancesFilter is the `advances` query value that matches an issue advancing no live
	// priority, by its own row or by an issue above it, and anyAdvancesFilter the one that
	// matches an issue advancing at least one, which is every other issue. A priority create
	// refuses each as an id, given or derived (priorityIDRefusal), so a keyword can never also
	// name a priority.
	noAdvancesFilter  = "none"
	anyAdvancesFilter = "any"
)

// parseStatusFilter reads the repeated `status` query parameter: the listing answers the issues
// standing in any status named. No value means every status, and so does a blank one, which is
// what `status=` has always answered; one value means what it meant when the key took one. Each
// value is matched as written, so one the lifecycle does not hold (model.IssueStatuses), or one
// spelled in another case, is a status no issue stands in: alone it answers no issue, as the
// listing always has, and beside a status of the lifecycle it adds nothing. None is refused, so
// every request that names at most one status is answered as it was before the key repeated;
// a repeated key, which the listing read as its first value alone, now answers the union.
// The list is never nil: pgx writes a nil slice as NULL, which the statement's empty-list test
// does not read as every status.
func parseStatusFilter(values []string) []string {
	statuses := make([]string, 0, len(values))
	for _, raw := range values {
		if value := strings.TrimSpace(raw); value != "" {
			statuses = append(statuses, value)
		}
	}
	slices.Sort(statuses)
	return slices.Compact(statuses)
}

// parsePriorityFilter reads the repeated `priority` query parameter: each value is 0..3, or
// "none" for an issue with no priority. No values means no priority filter.
func parsePriorityFilter(values []string) (priorities []int16, unset bool, err error) {
	priorities = []int16{}
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		if value == unsetPriorityFilter {
			unset = true
			continue
		}
		switch value {
		case "0", "1", "2", "3":
			priorities = append(priorities, int16(value[0]-'0'))
		default:
			return nil, false, errorf(apicode.InvalidPriority, "priority filter values must be 0 to 3 or %s, got %q", unsetPriorityFilter, raw)
		}
	}
	return priorities, unset, nil
}

// parseAdvancesFilter reads the repeated `advances` query parameter: each value is a priority
// id, "none" for an issue that advances none, or "any" for an issue that advances one. No values
// means no advances filter, and several together are a union, as the `priority` filter's two
// halves are, so "none" and "any" together are every issue. An id no priority carries, and one
// of a priority that is gone, matches no issue rather than refusing: the listing answers what
// the store holds now. A blank value is refused, since it names neither a priority nor a
// keyword.
func parseAdvancesFilter(values []string) (ids []string, none, some bool, err error) {
	ids = []string{}
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		switch value {
		case noAdvancesFilter:
			none = true
		case anyAdvancesFilter:
			some = true
		case "":
			return nil, false, false, errorf(apicode.InvalidAdvances,
				"advances filter values must be a priority id, %s or %s, got %q", noAdvancesFilter, anyAdvancesFilter, raw)
		default:
			ids = append(ids, value)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), none, some, nil
}

// claimScan reads an issue's two claim columns as one nullable claim. A row has both or
// neither (the issues_claim_complete constraint), so either absent means unclaimed.
type claimScan struct {
	actor []byte
	at    *time.Time
}

func (c *claimScan) targets() []any { return []any{&c.actor, &c.at} }

func (c *claimScan) resolve(key string) (*model.IssueClaim, error) {
	if len(c.actor) == 0 || c.at == nil {
		return nil, nil
	}
	claim := model.IssueClaim{At: *c.at}
	if err := json.Unmarshal(c.actor, &claim.Actor); err != nil {
		return nil, fmt.Errorf("decode issue %s claim actor: %w", key, err)
	}
	return &claim, nil
}

// progressScan reads issueProgressColumns for one issue. The task columns are null together on an
// issue whose spec was never counted (issues_task_progress_complete), and a counted spec with no
// task item is total 0: both answer nil, so the API's `tasks: null` means "no task list" either
// way. Children is nil for an issue with no child.
type progressScan struct {
	tasksDone, tasksTotal       *int
	childrenDone, childrenTotal int
}

func (p *progressScan) targets() []any {
	return []any{&p.tasksDone, &p.tasksTotal, &p.childrenDone, &p.childrenTotal}
}

func (p *progressScan) resolve() model.IssueProgress {
	var progress model.IssueProgress
	if p.tasksTotal != nil && *p.tasksTotal > 0 {
		progress.Tasks = &model.ProgressCount{Done: *p.tasksDone, Total: *p.tasksTotal}
	}
	if p.childrenTotal > 0 {
		progress.Children = &model.ProgressCount{Done: p.childrenDone, Total: p.childrenTotal}
	}
	return progress
}

// advancesScan reads issueAdvancesColumns for one issue: the priority ids of its own current
// `advances` relations, the revision the store holds for them, and the ids it inherits from the
// issues above it.
type advancesScan struct {
	ids       []string
	revision  int64
	inherited []string
}

func (a *advancesScan) targets() []any { return []any{&a.ids, &a.revision, &a.inherited} }

// resolve answers one entry per priority the issue advances, in the byte order of the id: the
// issue's own marked Inherited false, the rest true. An id the issue holds both ways is one entry
// marked own, since a write of this issue's set states and retracts that one. Both lists arrive
// in that byte order whatever the database's collation (issueAdvancesTerms' `collate "C"`), which
// is the order `<=` compares in, so this is one merge rather than a sort.
func (a *advancesScan) resolve() []model.IssueAdvance {
	entries := make([]model.IssueAdvance, 0, len(a.ids)+len(a.inherited))
	own, inherited := a.ids, a.inherited
	for len(own) > 0 || len(inherited) > 0 {
		if len(own) > 0 && (len(inherited) == 0 || own[0] <= inherited[0]) {
			if len(inherited) > 0 && inherited[0] == own[0] {
				inherited = inherited[1:]
			}
			entries = append(entries, model.IssueAdvance{ID: own[0], Inherited: false})
			own = own[1:]
			continue
		}
		entries = append(entries, model.IssueAdvance{ID: inherited[0], Inherited: true})
		inherited = inherited[1:]
	}
	return entries
}

// labelKey is the key that two labels share exactly when strings.EqualFold matches them: each rune
// of the label is replaced by the least rune of its unicode.SimpleFold orbit. So Ä and ä share a
// key, and K, k and the Kelvin sign U+212A share one. LEGİON (with U+0130) and legion do not:
// strings.ToLower maps U+0130 to i, but U+0130 is alone in its orbit. R26 (holdsLegionLabel) and
// the Legion daemon (CarriesLegionLabel) read the legion label by strings.EqualFold, so Dispatch
// must keep two labels apart wherever strings.EqualFold does. Otherwise labels_add of legion on
// an issue that carries LEGİON adds nothing, and neither R26 nor the daemon reads the issue as a
// Legion issue.
func labelKey(label string) string {
	return strings.Map(leastFold, label)
}

// leastFold is the least rune of the unicode.SimpleFold orbit of r.
func leastFold(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return least
}

// labelFoldMap is the map that the listing's label filter applies to each stored label with
// translate() (issueListFilters). from holds every rune of the unicode.SimpleFold orbit of every
// rune of labels, each rune once. to holds, at the same place, the least rune of that rune's
// orbit. The map is exact for this reason. A label rune in from becomes the least rune of its
// orbit, as labelKey writes it. A label rune not in from stays itself and cannot equal a rune of a
// key, because each rune of a key is the least rune of an orbit that from holds whole. So a mapped
// label equals labelKey(filter) exactly when the two have the same count of runes and each rune
// of the label is in the orbit of the filter's rune at that place, which is strings.EqualFold.
// translate() reads no collation, so the database's collation cannot change the match.
func labelFoldMap(labels []string) (from, to string) {
	var fromRunes, toRunes strings.Builder
	seen := make(map[rune]struct{})
	for _, label := range labels {
		for _, r := range label {
			if _, added := seen[r]; added {
				continue
			}
			least := leastFold(r)
			f := r
			for {
				seen[f] = struct{}{}
				fromRunes.WriteRune(f)
				toRunes.WriteRune(least)
				if f = unicode.SimpleFold(f); f == r {
					break
				}
			}
		}
	}
	return fromRunes.String(), toRunes.String()
}

// normalizeIssueLabels holds the labels a caller names to a caller's limits (callerLabelLimit).
func normalizeIssueLabels(values []string) ([]string, error) {
	return normalizeLabels(values, callerLabelLimit)
}

// labelLimit is what one label is held to, by its lower-cased key: the most UTF-16 units it may
// run to, with no bound where that is 0, and whether it counts toward contracts.MaxIssueLabels.
type labelLimit func(key string) (units int, counted bool)

// callerLabelLimit is a caller's limits: every label counts, and runs to contracts.IssueLabelMax
// units.
func callerLabelLimit(string) (int, bool) {
	return contracts.IssueLabelMax, true
}

// labelFilterLimit holds a `label` filter value to a caller's limits, except one that names a
// repository (repoLabelPrefix), which runs to maxRepoLabel16 units: the repo: label an import
// through the default project wrote is held to no caller's 40 but to this bound, and it exists
// so that its repository stays filterable.
func labelFilterLimit(key string) (int, bool) {
	if strings.HasPrefix(key, repoLabelPrefix) {
		return maxRepoLabel16, true
	}
	return contracts.IssueLabelMax, true
}

// normalizeLabels trims values and folds them case-insensitively, keeping each label's first
// spelling. It refuses a blank label, one past the units its limit gives it, and more than
// contracts.MaxIssueLabels values that their limits count, counted before the fold as they always
// were.
func normalizeLabels(values []string, limit labelLimit) ([]string, error) {
	counted := 0
	for _, value := range values {
		if _, counts := limit(strings.ToLower(strings.TrimSpace(value))); counts {
			counted++
		}
	}
	if counted > contracts.MaxIssueLabels {
		return nil, countExceededError(apicode.LabelsInput, "labels", counted, contracts.MaxIssueLabels)
	}
	labels := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		label := strings.TrimSpace(value)
		units, _ := limit(strings.ToLower(label))
		if length := itemblocks.Units16(label); length == 0 || (units > 0 && length > units) {
			return nil, errorf(apicode.LabelsInput, "each label must be 1 to %d characters", units)
		}
		key := labelKey(label)
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		seen[key] = struct{}{}
		labels = append(labels, label)
	}
	return labels, nil
}

// normalizedLabelKeys are the keys (labelKey) of the labels a listing's label filter names,
// held to labelFilterLimit and folded as normalizeLabels folds them, which the filters compare
// with each issue's labels through the fold map (labelFoldMap).
func normalizedLabelKeys(values []string) ([]string, error) {
	labels, err := normalizeLabels(values, labelFilterLimit)
	if err != nil {
		return nil, err
	}
	for index, label := range labels {
		labels[index] = labelKey(label)
	}
	return labels, nil
}

func (s *server) listIssues(w http.ResponseWriter, r *http.Request) {
	if refuseListingFilterAtCut(w, r) {
		return
	}
	query := r.URL.Query()
	order := "status"
	if query.Has("order") {
		order = query.Get("order")
		if order != "status" && order != "rank" {
			writeError(w, r, apicode.InvalidQuery, "order must be status or rank")
			return
		}
	}
	pinned := query.Get("pinned") == "true"
	login := ""
	if pinned {
		actor, ok := s.actingPerson(w, r)
		if !ok {
			return
		}
		login = actor.ID
	} else if !s.requireAuthenticated(w, r) {
		return
	}
	project := strings.TrimSpace(query.Get("project"))
	statuses := parseStatusFilter(query["status"])
	parent := strings.TrimSpace(query.Get("parent"))
	labels, err := normalizedLabelKeys(query["label"])
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	labelsFrom, labelsTo := labelFoldMap(labels)
	// Each time bound is read under its literal key rather than through a helper taking the key,
	// so routes_query_keys_test.go's walk can tie each one to issueListQuery.
	var updatedSince *time.Time
	if query.Has("updated_since") {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(query.Get("updated_since")))
		if err != nil {
			writeError(w, r, apicode.InvalidUpdatedSince, "updated_since must be an RFC3339 timestamp")
			return
		}
		updatedSince = &parsed
	}
	var closedSince *time.Time
	if query.Has("closed_since") {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(query.Get("closed_since")))
		if err != nil {
			writeError(w, r, apicode.InvalidClosedSince, "closed_since must be an RFC3339 timestamp")
			return
		}
		closedSince = &parsed
	}
	var closedBefore *time.Time
	if query.Has("closed_before") {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(query.Get("closed_before")))
		if err != nil {
			writeError(w, r, apicode.InvalidClosedBefore, "closed_before must be an RFC3339 timestamp")
			return
		}
		closedBefore = &parsed
	}
	// The window is judged as the caller wrote it, before rounding: two bounds inside one
	// microsecond are a valid window, not a backwards one, and the statement answers whatever
	// stored times fall between their rounded values (none, unless the lower bound is whole).
	if closedSince != nil && closedBefore != nil && !closedSince.Before(*closedBefore) {
		writeError(w, r, apicode.InvalidClosedWindow, "closed_since must be before closed_before")
		return
	}
	priorities, unsetPriority, err := parsePriorityFilter(query["priority"])
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	advances, noAdvances, anyAdvances, err := parseAdvancesFilter(query["advances"])
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	routeStatus, err := parseRouteStatusFilter(query.Get("route_status"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	page, err := parseIssuePage(query)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// A route matters only while there is work to reach, so the route_status filter reads open
	// issues alone: the owner audit is every open issue whose route reaches nobody.
	open := query.Get("open") == "true" || routeStatus != ""
	// The move into `backlog` or `icebox` is read only when the request asks for it, and a row
	// carries its two cells only then (model.IssueSummary's MovedAt and MovedBy).
	moved := query.Get("moved") == "true"
	// `own` narrows the `advances` filter to the issues that originate a matched priority
	// (advancesOriginTerms); without an `advances` value it filters nothing.
	own := query.Get("own") == "true"
	arguments := []any{project, statuses, parent, store.MicrosecondCeiling(updatedSince), labels, open, priorities, unsetPriority,
		store.MicrosecondCeiling(closedSince), store.MicrosecondCeiling(closedBefore), advances, noAdvances, anyAdvances, moved, own,
		labelsFrom, labelsTo}
	if pinned {
		arguments = append(arguments, login)
	}
	// SQL cuts the page only when no route_status filter runs after the read: that filter needs
	// the Envoy roster, which this read cannot reach, and total counts what is left after it.
	inSQL := page != nil && routeStatus == ""
	// At a cut the request carries no pinned filter (refuseListingFilterAtCut), and the listing
	// walks the relations at the cut, which priority_members does not hold.
	_, atCut := asof.CutFrom(r.Context())
	source := listingAtCut
	if !atCut {
		source = s.listingSource(r.Context(), len(advances) > 0 || noAdvances || anyAdvances)
	}
	var listQuery string
	switch {
	case order == "rank":
		scope := rankScopeOneProject
		if project == "" {
			scope = rankScopeAll
			arguments = arguments[1:]
		}
		listQuery = rankIssueLists[scope].query(pinned, inSQL, source)
	case atCut && inSQL:
		listQuery = listIssuesPageQueryAtCut
	case atCut:
		listQuery = listIssuesQueryAtCut
	default:
		listQuery = listingTextsV1.selectText(pinned, inSQL, source)
	}
	if page != nil {
		page.order = order
	}
	if inSQL {
		arguments = append(arguments, page.limit, page.offset)
	}
	issues, total, ok := s.readIssueListing(w, r, listQuery, arguments, inSQL, false, routeStatus)
	if !ok {
		return
	}
	if inSQL {
		WriteJSON(w, http.StatusOK, page.holding(issues, total))
		return
	}
	// A route_status page is cut from the listing every filter has narrowed, that one included,
	// so total counts what the caller's filters match.
	if page != nil {
		WriteJSON(w, http.StatusOK, page.of(issues))
		return
	}
	WriteJSON(w, http.StatusOK, issues)
}

// readIssueListing is the listing both versions of GET issues read once each has parsed its
// query into a statement and its arguments: the rows listQuery answers - one page and the count
// of every row the filters match where inSQL, the statement cutting the page, and every matching
// row otherwise - each routed row's reach read from the Envoy roster, and the rows whose route
// does not stand in routeStatus left out where the request names one. A route_status read cuts
// its page itself from what is left, since that filter runs here, after the read. v2Columns is
// whether listQuery answers the two trailing columns of /api/v2, each row's cut ancestors and its
// last_event_id (every /api/v2 text's and no /api/v1 one's, listingRows.v2Columns). It writes a
// refusal itself and answers false.
func (s *server) readIssueListing(
	w http.ResponseWriter, r *http.Request, listQuery string, arguments []any, inSQL, v2Columns bool, routeStatus string,
) ([]model.IssueSummary, int, bool) {
	var issues []model.IssueSummary
	total := 0
	var err error
	if inSQL {
		issues, total, err = s.scanIssuePage(r.Context(), listQuery, arguments, v2Columns)
	} else {
		issues, err = s.scanIssueSummaries(r.Context(), listQuery, arguments, v2Columns)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, 0, false
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		// At a cut the listing reads no route roster, and the request carries no route_status
		// (refuseListingFilterAtCut), so the page is cut in SQL whenever it is paged.
		prefix := ""
		if inSQL {
			prefix = "/issues"
		}
		if err := s.issueSummariesAtTheCut(r.Context(), issues, prefix); err != nil {
			s.writeHandlerError(w, r, err)
			return nil, 0, false
		}
	} else if routed := slices.ContainsFunc(issues, func(issue model.IssueSummary) bool { return issue.Route != nil }); routed {
		judged := routeStatus != "" && routeStatus != model.RouteUnknown
		var roster routeRoster
		if judged {
			// A filter for a judged state cannot be cut from an answer it could not read: a failed
			// read of the stored answer is the database's failure and is answered as one, and only
			// a listener that did not answer is the listener's.
			if roster, err = s.readRouteRoster(r.Context()); err != nil {
				s.writeHandlerError(w, r, err)
				return nil, 0, false
			}
		} else {
			roster = s.routeRosterOrUnknown(r.Context())
		}
		if judged && !roster.answered {
			// No route can be judged, so a filter for a judged state refuses rather than answer
			// a list that would read as "every route reaches someone" (or "nobody's does").
			if roster.reason == model.RouteReasonRefilling {
				writeEnvoyRefilling(w, r, roster.retryAfter)
				return nil, 0, false
			}
			writeError(w, r, apicode.EnvoyUnavailable,
				"the Envoy listener did not answer, so Dispatch cannot tell which routes reach a live session; route_status=unknown lists the routed issues")
			return nil, 0, false
		}
		for index := range issues {
			issues[index].IssueRouteReach = roster.reach(issues[index].Route)
		}
	}
	if routeStatus != "" {
		issues = slices.DeleteFunc(issues, func(issue model.IssueSummary) bool {
			return issue.RouteStatus == nil || *issue.RouteStatus != routeStatus
		})
	}
	return issues, total, true
}

// issueSummaryRow holds one listing row as the statement answers it. Scanning and resolving are
// two steps because a paged read answers one row that is no part of its page (issueSummaryQuery
// says why), and resolving that row would refuse a page over a parent chain of its own.
type issueSummaryRow struct {
	issue      model.IssueSummary
	advances   advancesScan
	claim      claimScan
	progress   progressScan
	components componentsScan
	repo       repoScan
}

// targets are the row's scan targets, after leading, which a paged read fills with the columns
// it carries ahead of the issue's own.
func (r *issueSummaryRow) targets(leading ...any) []any {
	targets := append(leading, &r.issue.Key, &r.issue.Title, &r.issue.Status, &r.issue.Priority, &r.issue.Rank, &r.issue.Labels, &r.issue.Parent, &r.issue.BlockedBy)
	targets = append(targets, r.advances.targets()...)
	targets = append(targets, &r.issue.MovedAt, &r.issue.MovedBy, &r.issue.ResolvedPriority, &r.issue.PriorityFrom)
	targets = append(targets, &r.issue.Assignee, &r.issue.Route, &r.issue.UpdatedAt, &r.issue.LastSeq, &r.issue.CreatedBy, &r.issue.CreatedAt, &r.issue.PrimaryArtifactID)
	targets = append(targets, r.claim.targets()...)
	targets = append(targets, &r.issue.OpenAsks)
	targets = append(targets, r.progress.targets()...)
	targets = append(targets, r.components.targets()...)
	targets = append(targets, r.repo.targets()...)
	return append(targets, &r.issue.DueDate, &r.issue.ClosedAt)
}

// resolve turns the scanned row into the summary the response carries, refusing an issue whose
// parent chain the repository walk could not finish (repoScan.resolve).
func (r *issueSummaryRow) resolve() (model.IssueSummary, error) {
	issue := r.issue
	var err error
	if issue.Repo, issue.ResolvedRepo, err = r.repo.resolve(issue.Key); err != nil {
		return model.IssueSummary{}, err
	}
	claim, err := r.claim.resolve(issue.Key)
	if err != nil {
		return model.IssueSummary{}, err
	}
	issue.Claim = claim
	issue.Advances = r.advances.resolve()
	issue.AdvancesRevision = r.advances.revision
	issue.Progress = r.progress.resolve()
	issue.Components = r.components.resolve(issue.Key)
	return issue, nil
}

// scanIssueSummaries runs an unpaged list query and returns its rows with the pooled connection
// already released, so the listener read that follows holds nothing. v2Columns is whether the
// query answers each row's cut ancestors and last_event_id in two trailing columns
// (readIssueListing).
func (s *server) scanIssueSummaries(ctx context.Context, listQuery string, arguments []any, v2Columns bool) ([]model.IssueSummary, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	issues := []model.IssueSummary{}
	var row issueSummaryRow
	targets := row.targets()
	if v2Columns {
		targets = append(targets, &row.issue.Ancestors, &row.issue.LastEventID)
	}
	for rows.Next() {
		// Reuse the scan destinations, not the decoded values: each result must retain its own
		// pointers and slice backing storage after the next row is scanned.
		row = issueSummaryRow{}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		issue, err := row.resolve()
		if err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	return issues, rows.Err()
}

// scanIssuePage runs a paged list query and returns the page's rows and the count of every issue
// the filters match, which the same statement made of the same snapshot. The row the statement
// answers for an empty page carries that count alone: it is dropped before it is resolved, so a
// parent chain of an issue off the page refuses nothing. No row at all is an empty filtered set,
// whose count is 0. v2Columns is whether the query answers each row's cut ancestors and
// last_event_id in two trailing columns (readIssueListing).
func (s *server) scanIssuePage(ctx context.Context, listQuery string, arguments []any, v2Columns bool) ([]model.IssueSummary, int, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	issues := []model.IssueSummary{}
	total := 0
	var row issueSummaryRow
	var inPage bool
	targets := row.targets(&total, &inPage)
	if v2Columns {
		targets = append(targets, &row.issue.Ancestors, &row.issue.LastEventID)
	}
	for rows.Next() {
		row = issueSummaryRow{}
		if err := rows.Scan(targets...); err != nil {
			return nil, 0, err
		}
		if !inPage {
			continue
		}
		issue, err := row.resolve()
		if err != nil {
			return nil, 0, err
		}
		issues = append(issues, issue)
	}
	return issues, total, rows.Err()
}

// getIssue answers the issue page's read. Its database work is two batches, each one round trip
// on one pooled connection once that connection has prepared their statements (pgx prepares a
// statement it has not cached in a round trip of its own first, as before a single query), where
// it was a statement at a time: the issue row, its links, its artifacts, a version query per
// artifact, its documents' reviews and approval requests, its open asks with their events and
// counts, its children and its own backlink count, every one of them a connection taken and
// given back in turn (store.sharedPoolSize says what that costs a loaded server).
//
// Batch 1 is everything keyed on the issue key alone: the issue row, its external links, the
// issues it blocks, its artifacts, its open asks, its children, its comment count and its backlink
// count. A key no issue carries is what the issue row's callback records, answered as that row's
// pgx.ErrNoRows - 404 NOT_FOUND - once the batch has closed: a callback that returned the error
// would close the batch on it, and pgx invalidates every statement of a batch whose Close answers
// an error in the connection's statement and description caches
// (invalidateCachesOnBatchResultsError), so one 404 would cost that connection the whole read's
// prepared statements. The other callbacks run against an issue with no row, answer empty lists,
// and readIssue drops them with the rest of the read.
// Outside a cut, batch 1 also reads the issue's pull request (issuePullRequestStatement).
// An issue with none answers no row, and its callback takes that row's pgx.ErrNoRows as no
// pull request rather than returning it, for the reason above.
//
// Batch 2 is what only batch 1's answers name: every artifact's versions in one statement, the
// documents' latest reviews and open approval requests, and the open asks' identity events and
// backlink counts. An issue with no artifact and no open ask names nothing, so it makes no
// second round trip at all.
//
// Each batch's results are closed before anything else reads: a batch holds its connection until
// then, and a second connection taken while it is held is the nesting store.ErrNestedAcquire exists
// to stop. The pool would not refuse it here: store.Pool.SendBatch checks the request's mark when
// the batch is sent but sets none while the batch is open, so no callback below reads the database.
// The route's reach is read after both (routeRosterOrUnknown), and only for an issue with a route:
// a statement of its own for the listener's stored answer (storedRouteRoster), and a shared listener
// fetch only when that answer is stale, so a routed issue's read is one round trip more.
func (s *server) getIssue(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	trees := wantsDisplayTrees(r)
	read, err := s.readIssue(r.Context(), who, r.PathValue("key"), trees)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// One roster read serves both answers beside the issue: where its route reaches, and what
	// state the session holding its claim is in. An issue with neither costs no listener call.
	// At a cut the read reads no roster, which keeps no past state (issueAtTheCut).
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		if err := s.issueAtTheCut(r.Context(), &read, trees); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	} else if read.Route != nil || issueClaimSession(read.Claim) != "" {
		roster := s.routeRosterOrUnknown(r.Context())
		read.IssueRouteReach = roster.reach(read.Route)
		read.IssueClaimLiveness = roster.claimLiveness(read.Claim, time.Now())
	}
	WriteJSON(w, http.StatusOK, read)
}

// issueDetail is everything GET /api/v1/issues/{key} answers, in the shape its response carries:
// readIssue fills every field but the route's reach and the claim's liveness, which getIssue takes
// from the roster, and the batch test builds one from the sequential loaders, so one type is the
// encoding all three answer.
type issueDetail struct {
	model.Issue
	// Blocks is the keys of the issues whose blocked_by names this one, sorted, [] when none: the
	// issue_links rows blocked_by reads, read by their target (issueBlocksStatement, or
	// issueBlocksStatementAtCut at a cut). It is this read's alone. model.Issue is also an issue
	// event's payload and a write's answer, which a write of another issue never updates, and a
	// listing row (model.IssueSummary) carries none.
	// It comes before the lists below, so a reader that keeps only the start of a long read - an
	// agent whose context cuts the rest, say - still has it. readIssue always sets it, so the read
	// always writes it; omitzero leaves out only a nil list, and makes the field optional in the
	// generated types, so a value typed before the field still type-checks.
	Blocks []string `json:"blocks,omitzero"`
	model.IssueRouteReach
	// IssueClaimLiveness sits beside the issue rather than inside its claim: model.IssueClaim
	// is the payload of issue.claimed and issue.released, and a state read at this moment
	// must never be stored in one (model.IssueClaimLiveness carries the rest of the reason).
	model.IssueClaimLiveness
	Progress model.IssueProgress `json:"progress"`
	// PullRequest is the pull request pull_request_heads attributes to the issue
	// (issuePullRequestStatement). omitzero leaves a nil pointer out. The OpenAPI emitter marks
	// the field optional, so a value typed before the field still type-checks.
	// It comes before the lists below, so a reader that keeps only the start of a long read still
	// has it.
	PullRequest *issuePullRequest `json:"pull_request,omitzero"`
	// ApprovalGate lists this issue's document approvals in the order its project gates them.
	ApprovalGate []model.ApprovalGateLine `json:"approval_gate,omitempty"`
	// CommentCount is how many comments the issue holds, each one its comment list (GET
	// /api/v1/issues/{key}/comments) answers, so a reader of the issue alone knows it has comments
	// to read. An issue with none leaves it out. It comes before the lists below, so a reader that
	// keeps only the start of a long read still has it.
	CommentCount int                `json:"comment_count,omitempty"`
	Artifacts    []artifactRead     `json:"artifacts"`
	OpenAsks     []issueOpenAsk     `json:"open_asks"`
	Children     []model.IssueChild `json:"children"`
	// DesignGates is the document each of this issue's Legion design-gate steps records
	// (design_gates, PUT /api/v1/issues/{key}/design-gates), with whether the deployment's gate
	// holds the issue's tree on that step (null where the daemon that published it said nothing
	// of it), in the order a gate runs the steps. An issue whose gates record nothing carries [],
	// as the route's own answer does: the record Dispatch holds is part of the issue, and a
	// missing list would say the read never asked rather than that no gate names a document here.
	DesignGates []issueDesignGate `json:"design_gates"`
	// ReferencedByCount is what the header's `Referenced by (N)` control names. The page
	// pays for it here, with the detail it already reads, instead of a graph request of
	// its own; the edges themselves are read only when the reader opens the panel.
	ReferencedByCount int `json:"referenced_by_count"`
	// ComponentsReasonTree is the tree of the reason the issue's attachment gives for touching no
	// component (Components.Reason, of mode `none`), which its writer typed in a box that carries
	// the reference picker and the header's Components line draws through the renderer. It
	// stands beside the issue rather than inside its components because model.Issue is the
	// payload of the issue's events and no payload gains a field, and it stands last, so an
	// answer to a caller that asked for no trees keeps its bytes.
	ComponentsReasonTree model.DisplayTree `json:"components_reason_tree,omitempty"`
}

// issuePullRequest is the pull request an issue's read names (issueDetail.PullRequest): its
// repository, under the name pull_request_heads keys its row by, its number, its state and its
// address on GitHub.
type issuePullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state" enum:"open,merged,closed"`
	// URL is the address the row stores, the one GitHub's event or read named, else
	// https://github.com/<repo>/pull/<number> where the row stores none (scanIssuePullRequest).
	URL string `json:"url"`
}

// issueReadParts are the parts of an issue's read beyond its row, its progress and its external
// links: GET /api/v1/issues/{key} reads every one of them (everyIssueReadPart), and GET
// /api/v2/issues/{key} its artifacts unless its exclude= names them and each other part only where
// its include= names it (the route map's J3). Given no part, readIssueParts reads the row alone:
// one batch of the row's statement and its external links', the two statements PATCH's answer
// runs (loadIssueWithProgress), and no second batch. pullRequest is GET /api/v1/issues/{key}'s:
// getIssueV2 does not name it, since issueReadV2 carries no pull request
// (dispatch://INFRA-4071/spec R2).
type issueReadParts struct {
	artifacts, blocks, openAsks, children, commentCount, designGates, referencedByCount, pullRequest, approvalGate bool
}

// everyIssueReadPart are the parts of an issue's read, GET /api/v1/issues/{key}'s.
var everyIssueReadPart = issueReadParts{
	artifacts: true, blocks: true, openAsks: true, children: true, commentCount: true, designGates: true,
	referencedByCount: true, pullRequest: true, approvalGate: true,
}

// issueRead is what readIssueParts read of one issue: its row with its external links, its
// progress, and each part parts named, its artifacts with every version, review and approval
// request among them; a part it did not name is left at its zero value, so a read that names no
// artifacts holds none.
type issueRead struct {
	issue             model.Issue
	progress          model.IssueProgress
	blocks            []string
	artifacts         []model.Artifact
	asks              []model.Ask
	replies           map[string]model.AskLastReply
	children          []model.IssueChild
	commentCount      int
	designGates       []issueDesignGate
	gatedSteps        []string
	referencedByCount int
	pullRequest       *issuePullRequest
}

// readIssue runs getIssue's two batches, whose statements and scans are the ones the sequential
// loaders run - loadIssueWithProgress, issueBlocksStatement, loadArtifacts, queryOwnerAsks with
// issueOpenAsksOf, issueChildrenStatement with scanIssueChildren, issueCommentCountStatement and
// refs.BacklinkCounts - so the two paths answer the same bytes. trees is what the request asked
// for (wantsDisplayTrees): the display trees of the documents' approval reasons, the open asks'
// texts and the attachment's reason for touching no component, which only the dashboard reads.
// At a cut it reads the blocks and the children by their forms at the cut, as the row
// (issueBlocksStatementAt, issueChildrenStatementAt, issueRowStatementAt), and it does not read
// the design gates or the issue's backlink count, which keep no history and which the answer
// leaves out (issueAtTheCut).
// It does not read the pull request either, since pull_request_heads keeps only the present
// state of each pull request.
//
// The first batch also reads the project's gated steps and the issue's attributed pull request.
func (s *server) readIssue(ctx context.Context, who model.Actor, key string, trees bool) (issueDetail, error) {
	parts, err := s.readIssueParts(ctx, who, key, everyIssueReadPart)
	if err != nil {
		return issueDetail{}, err
	}
	read := issueDetail{
		Issue: parts.issue, Blocks: parts.blocks, Progress: parts.progress, PullRequest: parts.pullRequest,
		CommentCount: parts.commentCount, Children: parts.children, DesignGates: parts.designGates,
		ReferencedByCount: parts.referencedByCount,
		ApprovalGate:      issueApprovalGate(parts.issue, parts.gatedSteps, parts.artifacts),
	}
	// The approvals are read by the second batch, so their reasons are registered after it,
	// where the sequential loader read them after loadArtifacts. The reasons, the open asks'
	// texts and the attachment's reason are one query of the stored trees, and what it did not
	// hold is stored on a goroutine of its own, beside the rest of the request.
	reader := s.readDisplayTrees(ctx, trees)
	read.Artifacts = artifactReads(parts.artifacts, reader)
	read.OpenAsks = issueOpenAsksOf(parts.asks, parts.replies, reader)
	if read.Issue.Components.Mode == "none" {
		reader.textOf(&read.ComponentsReasonTree, read.Issue.Components.Reason)
	}
	reader.resolve()
	return read, nil
}

// readIssueParts is the database work of an issue's read, both versions': its two batches, each
// read as who may see it. The first queues the row, its external links and each part parts names
// that the issue's key alone addresses; the second, what only the first's answers name. The
// issue's artifacts are read only where parts names them, so a read that names neither the
// artifacts nor the open asks names nothing for the second batch and sends none. A key no issue
// carries answers pgx.ErrNoRows.
func (s *server) readIssueParts(ctx context.Context, who model.Actor, key string, parts issueReadParts) (issueRead, error) {
	var read issueRead
	var links []model.ExternalLink
	issueCounts := map[string]int{}
	missing := false

	first := &pgx.Batch{}
	first.Queue(issueRowStatementAt(ctx), key).QueryRow(func(row pgx.Row) error {
		issue, progress, err := scanIssueRow(row)
		if errors.Is(err, pgx.ErrNoRows) {
			missing = true
			return nil
		}
		read.issue, read.progress = issue, progress
		return err
	})
	first.Queue(issueExternalLinksStatement, key).Query(func(rows pgx.Rows) error {
		scanned, err := scanExternalLinks(rows)
		links = scanned
		return err
	})
	if parts.blocks {
		first.Queue(issueBlocksStatementAt(ctx), key).QueryRow(func(row pgx.Row) error {
			return row.Scan(&read.blocks)
		})
	}
	if parts.artifacts {
		first.Queue(issueArtifactsStatement, key).Query(func(rows pgx.Rows) error {
			scanned, err := collectArtifacts(rows)
			read.artifacts = scanned
			return err
		})
	}
	if parts.openAsks {
		first.Queue(listIssueAsksQueryOpen, key).Query(func(rows pgx.Rows) error {
			scannedAsks, scannedReplies, err := scanAskReads(rows)
			read.asks, read.replies = scannedAsks, scannedReplies
			return err
		})
	}
	if parts.children {
		first.Queue(issueChildrenStatementAt(ctx), key).Query(func(rows pgx.Rows) error {
			scanned, err := scanIssueChildren(rows)
			read.children = scanned
			return err
		})
	}
	// At a cut the read reads neither the design gates nor the issue's backlink count, which keep
	// no history and which the answer leaves out (issueAtTheCut).
	_, atCut := asof.CutFrom(ctx)
	if parts.pullRequest && !atCut {
		// pull_request_heads keeps only each pull request's present state, so a read at a cut does
		// not read it. An issue no pull request is attributed to answers no row, which the read
		// leaves without one (getIssue's batch 1 says why the callback answers nil for it).
		first.Queue(issuePullRequestStatement, key).QueryRow(func(row pgx.Row) error {
			pullRequest, err := scanIssuePullRequest(row)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			read.pullRequest = pullRequest
			return err
		})
	}
	if parts.designGates && !atCut {
		first.Queue(issueDesignGatesStatement, key, model.GatedStepsKnown).Query(func(rows pgx.Rows) error {
			scanned, err := scanIssueDesignGates(rows)
			read.designGates = scanned
			return err
		})
	}
	if parts.approvalGate {
		first.Queue(issueGatedStepsStatement, key).Query(func(rows pgx.Rows) error {
			steps, err := scanIssueGatedSteps(rows)
			read.gatedSteps = steps
			return err
		})
	}
	if parts.commentCount {
		first.Queue(issueCommentCountStatement, key).QueryRow(func(row pgx.Row) error {
			return row.Scan(&read.commentCount)
		})
	}
	if parts.referencedByCount && !atCut {
		if err := refs.QueueBacklinkCounts(ctx, first, who, "issue", []string{key}, nil, issueCounts); err != nil {
			return issueRead{}, err
		}
	}
	if err := s.deps.Store.Pool.SendBatch(ctx, first).Close(); err != nil {
		return issueRead{}, err
	}
	if missing {
		return issueRead{}, pgx.ErrNoRows
	}
	read.issue.ExternalLinks = links
	read.referencedByCount = issueCounts[read.issue.Key]

	if err := s.readIssueDetails(ctx, who, artifactPointers(read.artifacts), askReadPointers(read.asks)); err != nil {
		return issueRead{}, err
	}
	return read, nil
}

// readIssueDetails is getIssue's second batch: what only the first batch's answers name, filled
// into the artifacts and asks it read, by the one queue-and-apply each of them has
// (queueArtifactDetails, queueAskDetails). An issue with no artifact and no open ask names
// nothing, so it queues nothing and sends no batch.
func (s *server) readIssueDetails(ctx context.Context, who model.Actor, artifacts []*model.Artifact, asks []*model.Ask) error {
	batch := &pgx.Batch{}
	applyArtifacts := queueArtifactDetails(ctx, batch, artifacts)
	applyAsks := queueAskDetails(ctx, batch, who, asks)
	if batch.Len() == 0 {
		return nil
	}
	if err := s.deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	applyArtifacts()
	return applyAsks()
}

// issueOpenAsk is an open ask on the issue detail together with the newest
// comment in its thread — the same last_reply the inbox row carries — so the
// issue header can show who spoke last beside the ask's waiting_on.
type issueOpenAsk struct {
	shapedAsk
	LastReply *model.AskLastReply `json:"last_reply"`
}

// issueOpenAsksOf pairs each ask with the newest reply in its thread, the shape the detail
// response lists; an ask nobody has replied to carries a null last_reply. Each ask is read as
// the dashboard reads one (shapedAsk.shape), its texts registered with the request's reader.
func issueOpenAsksOf(asks []model.Ask, replies map[string]model.AskLastReply, reader *displayTreeReader) []issueOpenAsk {
	openAsks := make([]issueOpenAsk, len(asks))
	for index, ask := range asks {
		openAsks[index].shapedAsk.Ask = ask
		openAsks[index].shapedAsk.shape(reader)
		if reply, ok := replies[ask.ID]; ok {
			openAsks[index].LastReply = &reply
		}
	}
	return openAsks
}

func (s *server) loadIssue(ctx context.Context, q queryer, key string) (model.Issue, error) {
	issue, _, err := s.loadIssueWithProgress(ctx, q, key)
	return issue, err
}

// queueLoadIssue reads the same issue and links as loadIssue. Neither read needs the other
// statement's result, and a write can queue both after it writes the rows they read.
func queueLoadIssue(ctx context.Context, b *store.WriteBatch, key string, issue *model.Issue) {
	b.Queue("", issueRowStatementAt(ctx), key).QueryRow(func(row pgx.Row) error {
		var err error
		*issue, _, err = scanIssueRow(row)
		return err
	})
	b.Queue("", issueExternalLinksStatement, key).Query(func(rows pgx.Rows) error {
		var err error
		issue.ExternalLinks, err = scanExternalLinks(rows)
		return err
	})
}

// loadIssues reads every issue of keys, which names each key once, as loadIssue reads one, in one
// statement (issueRowsStatement) rather than one loadIssue per key, and answers them by key. A key
// no issue carries has no entry.
func (s *server) loadIssues(ctx context.Context, q queryer, keys []string) (map[string]model.Issue, error) {
	issues := make(map[string]model.Issue, len(keys))
	if len(keys) == 0 {
		return issues, nil
	}
	rows, err := q.Query(ctx, issueRowsStatement, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var links []byte
		issue, _, err := scanIssueRow(rows, &links)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(links, &issue.ExternalLinks); err != nil {
			return nil, fmt.Errorf("decode the external links of %s: %w", issue.Key, err)
		}
		issues[issue.Key] = issue
	}
	return issues, rows.Err()
}

// issueRowStatement reads one issue with its progress, $1 its key; scanIssueRow decodes it. It
// is the issue read's first queued statement (getIssue), whose callback records a missing issue
// for the read to answer as this row's pgx.ErrNoRows whatever the rest of the batch found. The
// text is built once, at start, rather than on every read: its component, repository and
// priority terms are package-level values of their own, so the concatenation is work a request
// would repeat for a statement that never differs, and pgx caches a prepared plan per statement
// text.
var issueRowStatement = issueRowSelect(`select $1::text as key`, ``, `i.key = $1`, issueAdvancesTerms, issueComponentsTerms, issueProgressLateral, false)

// issueRowStatementAtCut is issueRowStatement for a read at a cut (asof): it reads which
// priorities were live at the cut (prioritiesLiveAtCutTerm) in place of priority_nodes, which
// keeps only the present state, reads no component member (issueComponentsTermsAtCut), counts
// the issue's children from their candidate keys (issueProgressLateralAtCut), and excludes
// updates and checkpoints from the decisions document lookup.
var issueRowStatementAtCut = issueRowSelect(`select $1::text as key`, ``, `i.key = $1`, prioritiesLiveAtCutTerm+`,
		`+issueAdvancesTermsAtCut, issueComponentsTermsAtCut, issueProgressLateralAtCut, true)

// issueRowStatementAt is the issue row's statement for a read under ctx: issueRowStatementAtCut
// when ctx carries a cut, else issueRowStatement.
func issueRowStatementAt(ctx context.Context) string {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return issueRowStatementAtCut
	}
	return issueRowStatement
}

// issueRowsStatement is issueRowStatement's key-array form: every issue of $1, a text array that
// names each key once, read as issueRowStatement reads one, in one statement, each row with the
// issue's external links after the columns scanIssueRow scans (issueRowLinksColumn), which the
// single read takes from a statement of its own (issueExternalLinksStatement). A key no issue
// carries answers no row, and the rows come in no order. Its terms climb every key's chain
// together, as the listing's do for a page, so a write that appends an event on each of many
// issues reads every payload in one round trip (loadIssues). A write reads no cut, so it has no
// form for one.
var issueRowsStatement = issueRowSelect(`select unnest($1::text[]) as key`, `,
		       `+issueRowLinksColumn, `i.key = any($1::text[])`, issueAdvancesTerms, issueComponentsTerms, issueProgressLateral, false)

// issueRowLinksColumn is the external links of the issue aliased `i` as one JSON array, in the
// order issueExternalLinksStatement reads them, '[]' for none: the column issueRowsStatement,
// issueChildrenStatement and its form at a cut (issueChildrenSelect) and the architecture tree's
// treeIssuesQuery each read them by.
const issueRowLinksColumn = `coalesce((select json_agg(json_build_object('url', l.url, 'kind', l.kind) order by l.url)
		                 from issue_external_links l where l.issue_key = i.key), '[]')`

// issueRowSelect is the text of issueRowStatement, of its form at a cut, issueRowStatementAtCut,
// and of its key-array form, issueRowsStatement, so the three read every column alike: subjects
// is the term of the keys whose chains the terms climb, links the columns after every one
// scanIssueRow scans ("" for none), where the issues the statement answers, advances the terms
// that answer `advances`, components the terms that answer `comp`, progress the lateral that
// counts the issue's children (issueProgressLateral, or issueProgressLateralAtCut at a cut), and
// atCut selects the historical decisions document predicate.
func issueRowSelect(subjects, links, where, advances, components, progress string, atCut bool) string {
	return `
		with recursive subjects as (` + subjects + `),
		` + advances + `,
		` + components + `,
		` + refs.IssueRepoTerms + `,
		` + refs.IssuePriorityTerms + `
		select i.key, i.project_key, i.number, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
		       coalesce((select array_agg(l.target_key order by l.target_key) from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'), '{}'),
		       ` + issueAdvancesColumns + `,
		       ` + refs.IssuePriorityColumns + `,
		       i.assignee, i.route, i.created_by, i.created_at, i.updated_at, i.closed_at,
		       coalesce((select a.id::text from artifacts a where a.issue_key = i.key and a.is_primary), ''),
		       coalesce((select a.id::text from artifacts a where a.issue_key = i.key and ` + aliasedVerificationRole + `), ''),
		       coalesce((select a.id::text from artifacts a where a.issue_key = i.key and ` + aliasedPlanRole + `), ''),
		       coalesce((select a.id::text ` + refs.DecisionsDocumentOf("i.key", atCut) + `), ''), -- kept for one release: compat-objects
		       i.last_seq, ` + issueClaimColumns + `,
		       ` + issueProgressColumns + `,
		       ` + issueComponentsColumns + `,
		       ` + refs.IssueRepoColumns + `, to_char(i.due_date, 'YYYY-MM-DD')` + links + `
		from issues i
		` + progress + `
		` + issueAdvancesJoin + `
		` + issueComponentsJoin + `
		` + refs.IssueRepoJoin + `
		` + refs.IssuePriorityJoin + `
		where ` + where + `
	`
}

// issueExternalLinksStatement reads an issue's external links, $1 its key, in the order the
// response lists them; scanExternalLinks decodes them.
const issueExternalLinksStatement = `select url, kind from issue_external_links where issue_key = $1 order by url`

// issueBlocksStatement reads the keys of the issues an issue blocks, $1 its key: those whose
// blocked_by names it, sorted as blocked_by is. It answers one row for any key, '{}' for none. Its
// filter is the one issue_links_target (target_key, kind) indexes.
var issueBlocksStatement = issueBlocksSelect(`issue_links where target_key = $1 and kind = 'blocked_by'`)

// issueBlocksStatementAtCut is issueBlocksStatement for a read at a cut (asof). At a cut
// target_key is a value the issue_links shadow takes from a payload, and the shadow cannot take a
// filter on it to an index, so issueBlocksStatement's filter alone builds the state of every
// issue in the database. So it takes the candidate keys first, the issues whose whole-issue
// events name this issue in blocked_by (asof.IssuesNamingBlocker, through
// events_issue_blocked_by), each once (issueCandidates), and then reads each candidate's links by
// its key in a lateral fenced by offset 0; the shadow's own target_key still decides the answer.
// issueChildrenStatementAtCut says why each read by a candidate is such a lateral.
var issueBlocksStatementAtCut = issueBlocksSelect(issueCandidates(asof.IssuesNamingBlocker(`$1`)) + `
		cross join lateral (
			select l.issue_key from issue_links l
			where l.issue_key = candidate.candidate_key and l.target_key = $1 and l.kind = 'blocked_by' offset 0
		) l`)

// issueBlocksStatementAt is the statement of the issues an issue blocks for a read under ctx:
// issueBlocksStatementAtCut when ctx carries a cut, else issueBlocksStatement.
func issueBlocksStatementAt(ctx context.Context) string {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return issueBlocksStatementAtCut
	}
	return issueBlocksStatement
}

// issueBlocksSelect is the text of issueBlocksStatement and of its form at a cut,
// issueBlocksStatementAtCut, so the two answer alike: from is the from list and the filter of the
// links the statement answers, whose one unqualified issue_key it aggregates.
func issueBlocksSelect(from string) string {
	return `
		select coalesce(array_agg(issue_key order by issue_key), '{}')
		from ` + from + `
	`
}

// issueCommentCountStatement counts an issue's comments, $1 its key: every comment its comment
// list answers (loadOwnerComments with no ?artifact=), a reply to an ask and a comment on one of
// its documents among them. It answers one row for any key, 0 for a key no issue carries.
const issueCommentCountStatement = `select count(*) from comments where issue_key = $1`

// issuePullRequestStatement reads the pull request pull_request_heads attributes to an issue, $1
// its key: the open one with the highest number first (GitHub's numbers rise), else the one that
// merged last by merged_at, with rows that have no merged_at after all rows that have one and the
// higher number first on a tie, else the closed one with the highest number. This is the order
// delivery.NewestPullRequestHead takes for open and merged rows, with the merged order written as
// newestMergeFirst in delivery/merges.go, so the header and the results read name the same
// pull request. An edit of a pull request that merged earlier moves its event_at past a later
// merge, so event_at is not used. Open and closed rows order by number alone: upsertHeadRow writes
// merged_at only for merged rows.
//
// It answers no row for an issue none is attributed to. Its filter is the leading column of
// pull_request_heads_issue_head (issue_key, head_sha), and an issue's rows are its handful of
// pull requests. scanIssuePullRequest decodes it.
const issuePullRequestStatement = `
		select repo, number, state, url from pull_request_heads
		where issue_key = $1
		order by case state when 'open' then 0 when 'merged' then 1 else 2 end, merged_at desc nulls last, number desc
		limit 1
	`

// scanIssuePullRequest decodes the row issuePullRequestStatement answers. Its address is the url
// the row stores, else https://github.com/<repo>/pull/<number>, the one GitHub gives the pull
// request, where the row stores none: an empty url, the column's default.
func scanIssuePullRequest(row pgx.Row) (*issuePullRequest, error) {
	var pullRequest issuePullRequest
	if err := row.Scan(&pullRequest.Repo, &pullRequest.Number, &pullRequest.State, &pullRequest.URL); err != nil {
		return nil, err
	}
	if pullRequest.URL == "" {
		pullRequest.URL = "https://github.com/" + pullRequest.Repo + "/pull/" + strconv.Itoa(pullRequest.Number)
	}
	return &pullRequest, nil
}

// scanIssueRow decodes one issueRowStatement row into the issue and the progress the read
// carries beside it. ExternalLinks is left nil: issueExternalLinksStatement carries them, run
// after this row or queued beside it. extra receives the columns a row carries after those, which
// issueRowsStatement's rows do (issueRowLinksColumn).
func scanIssueRow(row pgx.Row, extra ...any) (model.Issue, model.IssueProgress, error) {
	var issue model.Issue
	var createdBy []byte
	var components componentsScan
	var claim claimScan
	var progress progressScan
	var repo repoScan
	var advances advancesScan
	targets := []any{
		&issue.Key, &issue.Project, &issue.Number, &issue.Title, &issue.Status, &issue.Priority, &issue.Rank, &issue.Labels,
		&issue.Parent, &issue.BlockedBy,
	}
	targets = append(targets, advances.targets()...)
	targets = append(targets, &issue.ResolvedPriority, &issue.PriorityFrom)
	targets = append(targets,
		&issue.Assignee, &issue.Route, &createdBy, &issue.CreatedAt, &issue.UpdatedAt, &issue.ClosedAt,
		&issue.PrimaryArtifactID, &issue.VerificationArtifactID, &issue.PlanArtifactID, &issue.DecisionsArtifactID, &issue.LastSeq,
	)
	targets = append(targets, claim.targets()...)
	targets = append(targets, progress.targets()...)
	targets = append(targets, components.targets()...)
	targets = append(targets, repo.targets()...)
	targets = append(targets, &issue.DueDate)
	if err := row.Scan(append(targets, extra...)...); err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	own, resolvedRepo, err := repo.resolve(issue.Key)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.Repo, issue.ResolvedRepo = own, resolvedRepo
	issue.Advances = advances.resolve()
	issue.AdvancesRevision = advances.revision
	issue.Components = components.resolve(issue.Key)
	resolved, err := claim.resolve(issue.Key)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.Claim = resolved
	if err := json.Unmarshal(createdBy, &issue.CreatedBy); err != nil {
		return model.Issue{}, model.IssueProgress{}, fmt.Errorf("decode issue actor: %w", err)
	}
	return issue, progress.resolve(), nil
}

// scanExternalLinks reads the rows issueExternalLinksStatement returns. An issue with none keeps
// a non-nil empty list, which the response carries as [].
func scanExternalLinks(rows pgx.Rows) ([]model.ExternalLink, error) {
	links := []model.ExternalLink{}
	for rows.Next() {
		var link model.ExternalLink
		if err := rows.Scan(&link.URL, &link.Kind); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return links, nil
}

// loadIssueWithProgress is loadIssue together with the issue's progress, which the read response
// carries beside the issue (model.IssueProgress says why it is not a field of it).
func (s *server) loadIssueWithProgress(ctx context.Context, q queryer, key string) (model.Issue, model.IssueProgress, error) {
	issue, progress, err := scanIssueRow(q.QueryRow(ctx, issueRowStatementAt(ctx), key))
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	rows, err := q.Query(ctx, issueExternalLinksStatement, key)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	defer rows.Close()
	links, err := scanExternalLinks(rows)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.ExternalLinks = links
	return issue, progress, nil
}

// issueChildrenStatement reads the issue's direct children, $1 its key, each with a rollup over
// its whole subtree (the child itself included, every status): done/total counts and the newest
// updated_at. The recursive walk uses `union` with parentDepthCap, so it terminates even if a
// raced reparent ever commits a cycle. scanIssueChildren decodes its rows.
//
// The walk reads each subtree issue's row already, so it carries that row's status and
// updated_at and the rollup counts them where it stands. Joining the walk's keys back to issues
// instead read the whole table: the planner has no estimate of a recursive CTE's size, so it
// hashed all 20,000 issues rather than key 1,834 primary-key lookups, which was 2,499 of the
// statement's 8,097 buffers on the measurement database. The two columns are functionally
// determined by the key the walk already carries, so `union` removes exactly the rows it
// removed before.
//
// A child's `needs`, the keys of the issues it waits on, are one lateral over issue_links keyed
// by the child's own key, which the table's primary key (issue_key, kind, target_key) leads
// with, so the statement makes one keyed read per child and no read of the table by anything
// else: this is the single-issue read, where issueProgressLateral counts one issue's children
// the same way and the listing counts its whole page's in one grouped read instead
// (issueSummaryJoins). Written as that grouped read, over the direct children the rollup
// already names, the planner dropped the child keys from the condition and read issue_links by
// kind alone. The claim is two columns of the child's own row, which this statement already
// reads, so it costs no join at all.
var issueChildrenStatement = issueChildrenSelect(`issues where parent_key = $1`, `issues i join subtree s on i.parent_key = s.key`,
	`issues i join rollup r on r.root = i.key`, `where i.parent_key = $1 `)

// issueChildrenStatementAtCut is issueChildrenStatement for a read at a cut (asof). At a cut
// parent_key is a value the issues shadow takes from a payload, and the shadow cannot take a
// filter on it to an index, so issueChildrenStatement's filters build the state of every issue in
// the database, once for the children and once for each step of the walk. So each read by
// parent_key reads the parent's children from their candidates (issueCandidateChildren), and
// builds the state of those issues alone; the shadow's own parent_key still decides the answer.
// The walk takes each walked issue's candidates in a lateral keyed by that issue, and the
// statement reads each direct child it answers again by its rollup's key.
//
// Each read of the issues shadow by a candidate is a lateral that reads that one key, fenced by
// offset 0, which changes no row: so the plan is a nested loop over the candidates, which
// PostgreSQL can neither flatten into a join nor reorder. The planner's estimate of the
// candidates grows with every event that names the parent, at any time, and a join it is free to
// plan it can then plan as one that builds every issue's state and joins the candidates to it. On
// the database of TestTheIssueReadAtACutReadsBlocksInProportionToItsCandidates, once it held
// 30,100 issues that no read answers, a third of them parented to the issue only after the cut,
// the walk's step, written as a join of its candidates to issues, estimated 66,270 candidates
// where it read 3 and merge-joined them to a scan of issues_pkey that built the state of 35,127
// issues: 187,700 shared blocks, against 171 before those issues. A test of the candidates in the
// join's condition, correlated with both of its sides, fares no better: PostgreSQL cannot turn it
// into a semi-join, so it builds every issue's state before it joins them.
var issueChildrenStatementAtCut = issueChildrenSelect(
	issueCandidateChildren(`$1`, `c.key, c.status, c.updated_at`, `c`),
	`subtree s
			cross join lateral `+issueCandidateChildren(`s.key`, `c.key, c.status, c.updated_at`, `i`),
	`rollup r
		cross join lateral (select c.key, c.title, c.status, c.claimed_by, c.claimed_at from issues c where c.key = r.root and c.parent_key = $1 offset 0) i`,
	``)

// issueChildrenStatementAt is the children's statement for a read under ctx:
// issueChildrenStatementAtCut when ctx carries a cut, else issueChildrenStatement.
func issueChildrenStatementAt(ctx context.Context) string {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return issueChildrenStatementAtCut
	}
	return issueChildrenStatement
}

// issueChildrenSelect is the text of issueChildrenStatement and of its form at a cut,
// issueChildrenStatementAtCut, so the two read every column alike: children is the from list and
// the filter of the walk's first issues, $1's direct children, whose key, status and updated_at it
// reads unqualified; step is the from list of the walk's recursive term, which joins each walked
// issue, aliased s, to its own children, aliased i; answers is the from list of the direct
// children the statement answers, aliased i, each joined to its rollup, aliased r; and answered is
// the statement's where clause with a space after it ("" for none).
func issueChildrenSelect(children, step, answers, answered string) string {
	return `
		with recursive subtree as (
			select key as root, key, 1 as depth, status, updated_at from ` + children + `
			union
			select s.root, i.key, s.depth + 1, i.status, i.updated_at
			from ` + step + `
			where s.depth < ` + parentDepthCapSQL + `
		), rollup as (
			select s.root,
			       count(distinct s.key) as total,
			       count(distinct s.key) filter (where s.status = 'done') as done,
			       max(s.updated_at) as active_at
			from subtree s
			group by s.root
		)
		select i.key, i.title, i.status, r.done, r.total, r.active_at,
		       ` + issueRowLinksColumn + `,
		       blockers.keys,
		       ` + issueClaimColumns + `
		from ` + answers + `
		left join lateral (
			select array_agg(l.target_key order by l.target_key) as keys
			from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'
		) blockers on true
		` + answered + `order by i.key
	`
}

// scanIssueChildren reads the rows issueChildrenStatement and issueChildrenStatementAtCut return.
// An issue with no child keeps a non-nil empty list, which the response carries as []. A child
// waiting on nothing scans a null array, so its Needs stays nil and the answer leaves it out, as
// it does a claim nobody holds.
func scanIssueChildren(rows pgx.Rows) ([]model.IssueChild, error) {
	children := []model.IssueChild{}
	for rows.Next() {
		var child model.IssueChild
		var links []byte
		var claim claimScan
		targets := []any{&child.Key, &child.Title, &child.Status,
			&child.SubtreeDone, &child.SubtreeTotal, &child.ActiveAt, &links, &child.Needs}
		if err := rows.Scan(append(targets, claim.targets()...)...); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(links, &child.ExternalLinks); err != nil {
			return nil, err
		}
		claimed, err := claim.resolve(child.Key)
		if err != nil {
			return nil, err
		}
		child.Claim = claimed
		children = append(children, child)
	}
	return children, rows.Err()
}

// issueDesignGatesStatement reads the documents an issue's design-gate steps record and whether
// each holds the issue's tree, $1 the issue's key and $2 the steps in the order a gate runs them,
// which is the order the read answers them in and the order PUT /api/v1/issues/{key}/design-gates
// answers its own write in (issue_design_gates.go). The order is a parameter rather than a case
// expression built into the text, so model.GatedStepsKnown stays the one place that order is
// written. A row of a step outside it, the retired `decisions` step a daemon of the release before
// wrote, is left out by the step filter, which goes with those rows (design-gate-rows). A key no
// issue carries returns no row, which is what the issue read's first batch requires of every
// statement beside the issue row's.
const issueDesignGatesStatement = `
		select step, artifact_id, holds from design_gates where issue = $1
		  and step = any($2::text[]) -- kept for one release: design-gate-rows
		order by array_position($2::text[], step)
	`

// scanIssueDesignGates reads the rows issueDesignGatesStatement returns. An issue whose gates
// record no document keeps a non-nil empty list, which the response carries as [].
func scanIssueDesignGates(rows pgx.Rows) ([]issueDesignGate, error) {
	gates := []issueDesignGate{}
	for rows.Next() {
		var gate issueDesignGate
		if err := rows.Scan(&gate.Step, &gate.ArtifactID, &gate.Holds); err != nil {
			return nil, err
		}
		gates = append(gates, gate)
	}
	return gates, rows.Err()
}
