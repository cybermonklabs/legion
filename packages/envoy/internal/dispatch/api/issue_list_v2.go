package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// issueListItemV2 is one row of GET /api/v2/issues and GET /api/v2/projects/{key}/issues:
// displaymodel.IssueSummary beside the id of the issue's newest event, null where the issue has
// none. displaymodel.IssueSummary and /api/v1 answers do not change.
type issueListItemV2 struct {
	displaymodel.IssueSummary
	LastEventID *int64 `json:"last_event_id"`
}

// issueListPageV2 is one page of GET /api/v2/issues and GET /api/v2/projects/{key}/issues:
// the list envelope whose total can be null (logPage), over issueListItemV2 rows, and, under
// changed_after alone, the two members that describe a cursor page beside items, as envelope_v2.go
// names a member that describes the page: changed_through, the caller's next cursor, and
// changed_complete, whether the read examined every issue up to the horizon. Every other page
// leaves both out.
type issueListPageV2 struct {
	logPage[issueListItemV2]
	ChangedThrough  *int64 `json:"changed_through,omitempty" description:"Present only on a page read with changed_after, which it is the caller's next cursor for: the last_event_id of the page's last item where the page filled; otherwise the largest last_event_id the read examined, or the commit-safe horizon where it examined every issue up to the horizon. The largest last_event_id of a page that changed_after did not order is no cursor."`
	ChangedComplete *bool  `json:"changed_complete,omitempty" description:"Present only on a page read with changed_after: true where the read examined every issue up to the commit-safe horizon (changed_through is then the horizon), so the caller waits for its next poll; false where more issues changed after changed_through, so the caller reads again from it at once."`
}

// newIssueListPageV2 builds an issueListPageV2 with a non-null items slice and total count.
func newIssueListPageV2(items []issueListItemV2, total int, query pageQuery) issueListPageV2 {
	if items == nil {
		items = []issueListItemV2{}
	}
	return issueListPageV2{
		logPage: logPage[issueListItemV2]{
			Items:  items,
			Total:  &total,
			Limit:  query.Limit,
			Offset: query.Offset,
		},
	}
}

// newChangedAfterPageV2 builds the page of a changed_after read: items in the order of
// last_event_id, then key, a null total (a count would read each issue changed after the cursor),
// and the cursor members, through and complete.
func newChangedAfterPageV2(items []issueListItemV2, query pageQuery, through int64, complete bool) issueListPageV2 {
	if items == nil {
		items = []issueListItemV2{}
	}
	return issueListPageV2{
		logPage:         logPage[issueListItemV2]{Items: items, Limit: query.Limit, Offset: query.Offset},
		ChangedThrough:  &through,
		ChangedComplete: &complete,
	}
}

// writeIssueListPageV2 writes page, every /api/v2 issue-list answer that can hold rows, with the
// tree of each item's components reason where its attachment touches none and the caller asked
// for the trees, as the /api/v1 listings carry it (shapeComponentsReasons).
func (s *server) writeIssueListPageV2(w http.ResponseWriter, r *http.Request, page issueListPageV2) {
	if reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r)); reader != nil {
		for index := range page.Items {
			componentsReasonOf(reader, &page.Items[index].IssueSummary)
		}
		reader.resolve()
	}
	WriteJSON(w, http.StatusOK, page)
}

// issueListRowV2 scans one /api/v2 listing row: issueSummaryRow followed by the issue's
// last_event_id (issue_last_event).
type issueListRowV2 struct {
	issueSummaryRow
	lastEventID *int64
}

func (r *issueListRowV2) targets(leading ...any) []any {
	return append(r.issueSummaryRow.targets(leading...), &r.lastEventID)
}

// resolve answers the row as an item, decoding each actor through actors, the page's cache.
func (r *issueListRowV2) resolve(actors actorDecodeCache) (issueListItemV2, error) {
	summary, err := r.resolveWith(actors)
	if err != nil {
		return issueListItemV2{}, err
	}
	return issueListItemV2{IssueSummary: summary, LastEventID: r.lastEventID}, nil
}

// v2IssueFilterSet names the subset of the /api/v2 issue list's own filters a statement text is
// built for: the sets that ancestor=, key= (with ref=, whose resolution joins the key set) and
// changed_after= start the read from, so the builder writes one arm-free text for each subset, and
// the plain set, which names none of them. ProjectScan is a read with neither ancestor= nor key=
// over one project: a changed_after read walks issue_last_event_project_last_event_id in place of
// issue_last_event_last_event_id, and a plain read (or a plain first page with continuation=true)
// reads its keys through issues_project_list_order in place of issues_list_order
// (issuePlainListingV2Query, issueContinuedListingV2Query, issuePlainIndexContinuedV2Query).
type v2IssueFilterSet struct {
	Ancestor     bool
	Key          bool
	ChangedAfter bool
	ProjectScan  bool
}

func (f v2IssueFilterSet) hasFilter() bool {
	return f.Ancestor || f.Key || f.ChangedAfter
}

// prefix names the set in a text's inventory name: its filters joined by underscores, plain for
// the set of none, and project last where it reads one project.
func (f v2IssueFilterSet) prefix() string {
	var parts []string
	if !f.hasFilter() {
		parts = append(parts, "plain")
	}
	for _, part := range []struct {
		set  bool
		name string
	}{{f.Ancestor, "ancestor"}, {f.Key, "key"}, {f.ChangedAfter, "changed_after"}, {f.ProjectScan, "project"}} {
		if part.set {
			parts = append(parts, part.name)
		}
	}
	return strings.Join(parts, "_")
}

// v2IssueFilterTerms names the terms of the priority= and advances= filters that a first page's
// key statement holds (issueContinuedListingV2Query), the ones its request's filters need and no
// other (dispatch://INFRA-7641/spec, "The first page's statements"): the list's order
// (issueListOrder) reads none of them. Priority is the priority filter's terms
// (issuePriorityFilterTermsV2WithAccess over the plain list, filter_priority over a set with
// ancestor= or key=), Advances the advances filter's (issueAdvancesStatedTerms and
// issueAdvancingTerms, filter_advances), and Own, beside Advances and over the plain list alone,
// issueAdvancesOriginatingTerms in place of issueAdvancingTerms, the arm that `?own=true` reads.
// A set with ancestor= or key= tests own= over the one term filter_advances (its own_ids beside
// its inherited_ids), which both arms read, so its forms have no Own.
type v2IssueFilterTerms struct {
	Priority bool
	Advances bool
	Own      bool
}

// v2IssueFilterTermsOf is the form of key statement whose terms a request needs, over a set of the
// list's own filters with or without ancestor= or key= (filtered): the priority terms where it
// names a level or none (namesPriority); the advances terms where it names an `advances` id or
// keyword (namesAdvances); and, over the plain list, the own= arm's in place of the other where own
// is sent beside them. own= alone filters nothing (issueListAdvancesUnfiltered) and needs no term.
func v2IssueFilterTermsOf(filtered, namesPriority, namesAdvances, own bool) v2IssueFilterTerms {
	return v2IssueFilterTerms{Priority: namesPriority, Advances: namesAdvances, Own: namesAdvances && own && !filtered}
}

// v2IssueFilterTermsForms are the forms of key statement the builder writes for a set: none, the
// priority terms, the advances terms and both, and over the plain list (filtered false) each
// form with the advances terms again with Own.
func v2IssueFilterTermsForms(filtered bool) []v2IssueFilterTerms {
	forms := []v2IssueFilterTerms{{}, {Priority: true}, {Advances: true}, {Priority: true, Advances: true}}
	if !filtered {
		forms = append(forms, v2IssueFilterTerms{Advances: true, Own: true}, v2IssueFilterTerms{Priority: true, Advances: true, Own: true})
	}
	return forms
}

// v2Order is the order a /api/v2 listing text reads its issues in (sort=): the zero value the
// lifecycle order of their status (issueListOrder), then every term of it reversed, then the one
// board order across every project (issuelist.SortRank) and its reverse.
type v2Order int

const (
	v2OrderStatus v2Order = iota
	v2OrderStatusReversed
	v2OrderRank
	v2OrderRankReversed
)

// v2Orders is every order a text is written in.
var v2Orders = []v2Order{v2OrderStatus, v2OrderStatusReversed, v2OrderRank, v2OrderRankReversed}

// v2OrderOf is the order sort= names.
func v2OrderOf(sort querySort) v2Order {
	switch {
	case sort.Field == issuelist.SortRank && sort.Descending:
		return v2OrderRankReversed
	case sort.Field == issuelist.SortRank:
		return v2OrderRank
	case sort.Descending:
		return v2OrderStatusReversed
	}
	return v2OrderStatus
}

// rank reports whether the order is the one board order, either way.
func (o v2Order) rank() bool { return o == v2OrderRank || o == v2OrderRankReversed }

// terms are the order by terms of o over the issue aliased `i`. The reverse of the status order
// reverses each of its terms, so a page of it reads issues_list_order backwards.
func (o v2Order) terms() string {
	switch o {
	case v2OrderStatusReversed:
		return issueStatusCase + ` desc, i.rank desc, i.created_at desc, i.key desc`
	case v2OrderRank, v2OrderRankReversed:
		return issuelist.Terms(issuelist.Keys{Sort: issuelist.SortRank, Descending: o == v2OrderRankReversed})
	}
	return issueListOrder
}

// name is o's part of a text's inventory name, none for the status order.
func (o v2Order) name() string {
	return [...]string{"", "_status_desc", "_rank", "_rank_desc"}[o]
}

// v2IssueListTextKey identifies one compiled statement text in v2IssueListTexts. examined is a
// changed_after set's second statement, which counts the issues its read examined
// (issueChangedAfterExaminedV2Query) and takes neither pinned nor routes. routes is the
// keys-and-routes read of a route_status request, every candidate's key and route in the list's
// order. A plain set's other texts are the page's keys (keys) and their count (count), and index
// marks the two of them (issuePlainIndexListingV2Query), and the index form of a plain first page's
// key statement (issuePlainIndexContinuedV2Query), that read only the columns the list's order
// indexes hold; a filtered set's other text is its page (paged). stored marks the plain keys and
// count that read priority= and advances= from priority_members and issue_resolved
// (issueChainFilterTermsV2Stored), drops those of them whose priority arm keeps each issue outside
// the stored rows the request does not ask for (priority_drop) rather than each issue inside the
// rows it asks for (priority_keys, prioritySideDrops), and counted the plain keys that count every
// issue the filters keep beside the page. order is the order of every text that has one: a count
// and a changed_after set's texts are written in the status order alone. A plain page in the one
// board order reads its keys straight from that order's index (issuePlainRankListingV2Query), each
// over every project (everyProject: the request names none) or the projects it names, and routed
// is such a page, and its count, that cuts route_status in SQL (routeStatusPredicate). continued
// is the key statement of a first page with continuation=true (dispatch://INFRA-7641), in its
// order, which reads the list's keys once: for the plain set across every project and over one
// project (ProjectScan), the index form, the stored form (stored and drops,
// issueStoredContinuedV2Query) and each form of the filter terms (terms, v2IssueFilterTermsForms),
// pinned or not, and for each set with ancestor= or key= each form of the filter terms, pinned or
// not, each answering the page's keys and the count and keeping the list where more keys stand
// than the page takes; and with routes its routes form, which reads the keys and routes of a
// route_status read's candidates and writes nothing (issueContinuedListingV2Query). keptKeys is
// the statement that keeps the keys a route_status read's roster chose
// (issueRouteStatusContinuedV2Query).
type v2IssueListTextKey struct {
	filters      v2IssueFilterSet
	order        v2Order
	pinned       bool
	routes       bool
	examined     bool
	count        bool
	index        bool
	stored       bool
	drops        bool
	counted      bool
	everyProject bool
	routed       bool
	continued    bool
	terms        v2IssueFilterTerms
	keptKeys     bool
}

func (k v2IssueListTextKey) name() string {
	if k.keptKeys {
		return "route_status_continued"
	}
	name := k.filters.prefix()
	if k.examined {
		return name + "_examined"
	}
	if k.everyProject {
		name += "_every_project"
	}
	if k.pinned {
		name += "_pinned"
	}
	if k.index {
		name += "_index"
	}
	if k.stored {
		name += "_stored"
	}
	if k.drops {
		name += "_drops"
	}
	if k.counted {
		name += "_counted"
	}
	if k.routed {
		name += "_routed"
	}
	switch {
	case k.continued:
		for _, part := range []struct {
			set  bool
			name string
		}{{k.terms.Priority, "_priority"}, {k.terms.Advances, "_advances"}, {k.terms.Own, "_own"}, {k.routes, "_routes"}} {
			if part.set {
				name += part.name
			}
		}
		name += "_continued"
	case k.routes:
		name += "_routes"
	case k.count:
		name += "_count"
	case !k.filters.hasFilter():
		name += "_keys"
	default:
		name += "_paged"
	}
	return name + k.order.name()
}

// issueListAccessFilterV2 is the reader's access over the issue aliased `i` in every /api/v2
// listing text but a plain index text: access.ProjectClause over $19, which binds
// access.VisibilityArgument(viewer), the parameter after the filters' (issuePlainFiltersV2).
var issueListAccessFilterV2 = access.ProjectClause("i.project_key", "$19")

// issueSeenV2 is the reader's test of the issue a /api/v2 listing text names as alias:
// access.ProjectClause over viewerParam, the viewer the text binds. A reader's view of a parent
// chain ends at the first issue this test rejects. The ancestor= walk stops there
// (issueFilteredStartTerms), a row whose parent it rejects answers no parent and reads as a root
// (parent_seen, issueKeyedSummaryTerms), a priority taken from that issue or from one above it
// reads as none, on each row and in the priority filter alike (refs.IssuePrioritySeenOpen,
// issuePriorityFilterTermsV2WithAccess), and parent= of it keeps nothing
// (issueListParentFilterV2).
func issueSeenV2(viewerParam string) func(alias string) string {
	return func(alias string) string { return access.ProjectClause(alias+".project_key", viewerParam) }
}

// issuePriorityFilterTermsV2WithAccess are the plain /api/v2 texts' priority terms, read top-down:
// `priority_descent` starts at each issue the reader may read whose own priority is a level the
// request named ($7), or any priority where it asked for none ($8), and steps into each child with
// no priority of its own that the reader may read (refs.IssueInheritingDescentSeen over $19).
// `priority_inherited` is its rows below a start, each with that start's priority: the issues with
// no priority of their own that resolve one for this reader, which the filter's arms test
// (issueListFilterTermsAfterParent), so priority= reads each row's priority as the row answers it.
// A level reads only the issues that resolve to it, where a climb from every issue with none of
// its own read every such issue of the projects named; none starts at every priority, since
// `priority_none` holds the issues of the projects named with no priority of their own that no
// descent reaches, which one anti-join collects and the none arm tests (issueListPriorityFilter).
// The read is gated on the request naming a priority at all: the clause holds no column, so a
// request that names none walks nothing. The descent passes into every project, since an issue
// takes the priority of an issue of another project above it, and the text's project arm keeps the
// rows of the projects named.
var issuePriorityFilterTermsV2WithAccess = refs.IssueInheritingDescentSeen("priority_descent", issueSeenV2("$19"), issuePriorityDescentSeedV2) + `, priority_inherited as (
		select key, level as priority from priority_descent where depth > 0
	), priority_none as (
		select i.key from issues i
		where $8::boolean and i.priority is null and ` + issueListProjectFilterV2 + ` and ` + issueListOpenFilter + `
		  and not exists (select 1 from priority_inherited p where p.key = i.key)
	)`

// issuePriorityDescentSeedV2 is the test of a seed of priority_descent: an issue whose own priority
// is a level the request named ($7), or any priority where it asked for none ($8).
const issuePriorityDescentSeedV2 = `(cardinality($7::smallint[]) > 0 or $8::boolean) and c.priority is not null and (c.priority = any($7::smallint[]) or $8::boolean)`

// The readers the stored texts tell apart (issueChainFilterTermsV2Stored), each decided once for
// the statement in its own snapshot by a subquery that names no column of its rows:
// v2ReaderSeesEveryProject, a reader who sees every project (access.EveryProjectClause), whose
// view of a chain is the whole chain, and a reader who may not read some project, whose cut roots
// (v2_cut_roots) are read from the smaller side: v2ReaderCutsFromHidden, whose hidden projects
// number fewer issues than its readable ones (projects.next_number, the count of the issues each
// project has numbered), reads the children of its hidden issues; v2ReaderCutsFromSeen, who may
// read fewer issues than it may not, reads the parents of the issues it may read. The size decides
// only which read is cheaper, since both find the same cut roots.
var (
	v2ReaderSeesEveryProject = access.EveryProjectClause("$19")
	v2ReaderHidesTheLesser   = `(select coalesce(sum(p.next_number) filter (where not ` + access.ProjectClause("p.key", "$19") + `), 0)
			<= coalesce(sum(p.next_number) filter (where ` + access.ProjectClause("p.key", "$19") + `), 0) from projects p)`
	v2ReaderCuts           = `not (` + v2ReaderSeesEveryProject + `)`
	v2ReaderCutsFromHidden = v2ReaderCuts + ` and ` + v2ReaderHidesTheLesser
	v2ReaderCutsFromSeen   = v2ReaderCuts + ` and not ` + v2ReaderHidesTheLesser
)

// v2ProjectsOfReader is the array of the projects the reader ($19) may read, or of those it may not
// where seen is false, which a statement reads once: an issue's project_key compared with it by
// `= any` is a key the planner can read issues_project_rank by.
func v2ProjectsOfReader(seen bool) string {
	test := access.ProjectClause("p.key", "$19")
	if !seen {
		test = `not ` + test
	}
	return `array(select p.key from projects p where ` + test + `)`
}

// issueAdvancesAskedV2 is the test of a row of priority_members aliased m that advances= reads: a
// priority the request named ($11), or any live one where it asked for none ($12) or any ($13),
// and none where it asked for neither. issueAdvancesOwnAskedV2 is own=true's ($15): the row's own
// relation to a priority it named, or to any live one where it asked for any. Each is one
// `m.priority_id = any(...)` over an array the statement reads once, so the plan made without the
// request's values still reads priority_members by its primary key, where a disjunction with $12
// and $13 left that plan reading every row of the table.
const (
	issueAdvancesAskedV2    = `m.priority_id = any(case when $12::boolean or $13::boolean then ` + livePriorityIDArray + ` else $11::text[] end)`
	issueAdvancesOwnAskedV2 = `$15::boolean and m.own and m.priority_id = any(case when $13::boolean then ` + livePriorityIDArray + ` else $11::text[] end)`
)

// livePriorityIDArray is the array of every live priority's id.
const livePriorityIDArray = `array(select p.id from priority_nodes p where p.kind = '` + prioritystore.KindPriority +
	`' and p.state = '` + prioritystore.StateLive + `')`

// issuePriorityAskedV2 is the test of a row of issue_resolved aliased r that priority= reads: a
// resolved priority at a level the request named ($7), or any where it asked for none ($8).
const issuePriorityAskedV2 = `(cardinality($7::smallint[]) > 0 or $8::boolean) and r.priority is not null and (r.priority = any($7::smallint[]) or $8::boolean)`

// v2CutRoots is the term v2_cut_roots of issueChainFilterTermsV2Stored: the reader's cut roots,
// read from the smaller side (v2ReaderCutsFromHidden, v2ReaderCutsFromSeen), answered by unnest
// over an array an init plan builds. The array is there for the planner's estimate, not the rows:
// Postgres sizes a term by its arms, which it overestimated about a hundredfold at ten times the
// data, and a recursive walk at ten times its seeds, so the walks from the cut roots and the joins
// over them hashed every row of issue_resolved; it sizes unnest of an array it cannot read at plan
// time at 10 rows, so the seeds join issue_resolved by key and the walks' own rows are hashed.
var v2CutRoots = `v2_cut_roots as (
		select unnest(array(
			select c.key
			from issues p ` + refs.IssueChildrenLateral("c", "p.key") + `
			where ` + v2ReaderCutsFromHidden + ` and p.project_key = any(` + v2ProjectsOfReader(false) + `)
			  and c.project_key = any(` + v2ProjectsOfReader(true) + `)
			union all
			select c.key
			from issues c
			join issues p on p.key = c.parent_key
			where ` + v2ReaderCutsFromSeen + ` and c.project_key = any(` + v2ProjectsOfReader(true) + `)
			  and p.project_key = any(` + v2ProjectsOfReader(false) + `)
		)) as key
	)`

// issueChainFilterTermsV2Stored are the stored texts' advances and priority terms, which a plain
// /api/v2 read sends once the fills of priority_members and issue_resolved read done
// (answerIssueListV2): `advancing` and `advances_originating`, which the stored texts' advances arm
// tests (issueListAdvancesFilterV2Stored, whose advances=none probes priority_members by each
// issue's key over the same arms in place of `advancing`), and the priority term the stored texts'
// priority arm tests (issuePlainStoredFilterArmsV2): `priority_keys`, every issue whose priority as
// the reader resolves it is one the request names, or none where it asks for none, or where drops
// `priority_drop`, every other issue (priorityStoredSideV2). Each is the answer of one of two
// reads, which the reader decides:
//
//   - v2ReaderSeesEveryProject: the stored rows. Such a reader's cut chain is the whole stored
//     chain, so priority_members (its live priorities, priorityMembersLive) and issue_resolved hold
//     what the walk answers it: the membership and its own and inherited flags are the descent's
//     and own=true's climb, and the resolved priority is the climb's, each to parentDepthCap links.
//   - v2ReaderCuts: the stored rows less those an issue the reader may not read cuts, found by a
//     walk down from the reader's cut roots alone (v2_cut_roots): the issues of a project it may
//     read whose parent is in a project it may not. Where an issue's chain to the issue its value
//     comes from stays among issues the reader may read, the stored value is the reader's. Where
//     it passes a hidden issue, the lowest hidden issue on it has a child on the chain the reader
//     may read, a cut root, and every issue from that child down to the issue holds no value of
//     its own, so the walk down from the cut root through issues with no value of their own, and
//     only those the reader may read, reaches the issue, which the cut leaves with none. An issue
//     that holds a value of its own stops the walk, and the stored answer below it stands, since
//     the reader may read that value. So priority_tainted holds the issues that resolve a priority
//     from beyond a cut, and advances_tainted each issue and priority whose nearest statement at or
//     above it lies beyond one; an issue that states a priority and carries it from above
//     originates it to the reader where it is a cut root or its parent is so reached. The walk
//     grows with the cut roots, not with the reader's projects, whose every issue a walk down from
//     their priorities would read. priority_keys reads issue_resolved once, joined to
//     priority_tainted, and keeps a row whose priority is its own or none where the request asks
//     for it, one carried from above and not cut where the request names it, and one cut where the
//     request asks for none, so the table is scanned once and only the walk's rows are hashed.
//     advancing tests advances_tainted as a conjunct of its own arm, which Postgres plans as a
//     hashed join against the walk's rows read once; under a disjunction it would be a subplan
//     that scans the walk again for each row.
//
// Each arm is gated by subqueries that name no column, so the planner makes them one-time filters
// and a statement reads one arm: the others, and the terms they alone read, read nothing.
func issueChainFilterTermsV2Stored(drops bool) string {
	return issueChainWalksV2Stored + `, ` + priorityStoredSideV2(drops)
}

// issueChainWalksV2Stored are issueChainFilterTermsV2Stored's terms before its priority term.
var issueChainWalksV2Stored = v2CutRoots + `, advances_tainted as (
		select c.key, m.priority_id as priority, 0 as depth
		from v2_cut_roots c
		join priority_members m on m.issue_key = c.key
		` + priorityMembersLive + `
		where ` + issueAdvancesAskedV2 + ` and not m.own
		union all
		select c.key, t.priority, t.depth + 1
		from advances_tainted t ` + refs.IssueChildrenLateral("c", "t.key") + `
		where t.depth < ` + parentDepthCapSQL + ` and c.project_key = any(` + v2ProjectsOfReader(true) + `)
		  and not exists (
			select 1 from priority_members s
			where s.priority_id = t.priority and s.issue_key = c.key and s.own
		  )
	), advancing as (
		select m.issue_key as key, m.priority_id = any($11::text[]) as named
		from priority_members m
		` + priorityMembersLive + `
		where ` + v2ReaderSeesEveryProject + ` and not $15::boolean and ` + issueAdvancesAskedV2 + `
		union all
		select m.issue_key, m.priority_id = any($11::text[])
		from priority_members m
		` + priorityMembersLive + `
		where ` + v2ReaderCuts + ` and not $15::boolean and ` + issueAdvancesAskedV2 + `
		  and not exists (select 1 from advances_tainted t where t.key = m.issue_key and t.priority = m.priority_id)
	), advances_originating as (
		select m.issue_key as key, m.priority_id = any($11::text[]) as named
		from priority_members m
		` + priorityMembersLive + `
		where ` + v2ReaderSeesEveryProject + ` and ` + issueAdvancesOwnAskedV2 + ` and not m.inherited
		union all
		select m.issue_key, m.priority_id = any($11::text[])
		from priority_members m
		` + priorityMembersLive + `
		where ` + v2ReaderCuts + ` and ` + issueAdvancesOwnAskedV2 + `
		  and (not m.inherited
		       or exists (select 1 from v2_cut_roots c where c.key = m.issue_key)
		       or exists (
			select 1 from issues p join advances_tainted t on t.key = p.parent_key
			where p.key = m.issue_key and t.priority = m.priority_id
		  ))
	), priority_tainted as (
		select c.key, 0 as depth
		from v2_cut_roots c
		join issue_resolved r on r.issue_key = c.key
		where r.priority_source is not null and ` + issuePriorityAskedV2 + `
		union all
		select c.key, t.depth + 1
		from priority_tainted t ` + refs.IssueChildrenLateral("c", "t.key") + `
		where c.priority is null and t.depth < ` + parentDepthCapSQL + ` and c.project_key = any(` + v2ProjectsOfReader(true) + `)
	)`

// issueListAdvancesFilterV2Stored is issueListAdvancesFilter for a stored text
// (issuePlainStoredFilterArmsV2), over issueChainWalksV2Stored's terms. Its advances=none arm ($12)
// probes priority_members by the key of each issue the scan keeps, in advancing's two arms, rather
// than testing the issue against advancing, which holds every live membership of every project:
// built and hashed for each read, that term cost about 70% of the read of the largest project's
// reader on ten times the data. The probe joins no live priority node, since with $12 set
// issueAdvancesAskedV2 keeps only the live priorities' ids. It tests a membership against
// advances_tainted by `not in`, which Postgres hashes once for every issue it probes, where a
// `not exists` there lets the generic plan rescan the walk's rows for each membership; neither
// side holds a null, so both keep the same rows. The named arm reads advancing only where the
// request names a priority or asks for all ($11, $13), a test of the arguments alone, which the
// plan made for advances=none's folds away, so that plan builds no advancing.
var issueListAdvancesFilterV2Stored = `((cardinality($11::text[]) = 0 and not $12::boolean and not $13::boolean)
		       or (not $15::boolean and (((cardinality($11::text[]) > 0 or $13::boolean)
		               and i.key in (select key from advancing where named or $13::boolean))
		           or ($12::boolean
		               and not exists (select 1 from priority_members m
		                   where m.issue_key = i.key and ` + v2ReaderSeesEveryProject + ` and ` + issueAdvancesAskedV2 + `)
		               and not exists (select 1 from priority_members m
		                   where m.issue_key = i.key and ` + v2ReaderCuts + ` and ` + issueAdvancesAskedV2 + `
		                     and (m.issue_key, m.priority_id) not in (select t.key, t.priority from advances_tainted t)))))
		       or ($15::boolean and i.key in (select key from advances_originating where named or $13::boolean)))`

// priorityStoredSideV2 is the stored texts' priority term: priority_keys, the stored rows of the
// issues whose priority as the reader resolves it the request asks for, or where drops
// priority_drop, every other stored row, whose test is priority_keys' read as not true. Once the
// fill of issue_resolved is done every issue has its row, since an issue's insert writes it at the
// commit, so an issue outside priority_drop is one inside priority_keys and both arms
// (issuePlainStoredFilterArmsV2) keep the same issues. They differ in the set the statement hashes
// and probes each issue against, which prioritySideDrops makes the smaller of the two.
func priorityStoredSideV2(drops bool) string {
	name, asked, cut := "priority_keys", priorityResolvedAskedV2, priorityCutAskedV2
	if drops {
		name, asked, cut = "priority_drop", "("+asked+") is not true", "("+cut+") is not true"
	}
	return name + ` as (
		select r.issue_key as key
		from issue_resolved r
		where ` + v2ReaderSeesEveryProject + ` and ` + asked + `
		union all
		select r.issue_key
		from issue_resolved r
		left join priority_tainted t on t.key = r.issue_key
		where ` + v2ReaderCuts + ` and (cardinality($7::smallint[]) > 0 or $8::boolean)
		  and ` + cut + `
	)`
}

// priorityResolvedAskedV2 is the test of a row of issue_resolved aliased r that priority= reads
// for a reader who sees the stored rows whole: its resolved priority is a level the request names
// ($7), or none where it asks for none ($8).
const priorityResolvedAskedV2 = `(r.priority = any($7::smallint[]) or ($8::boolean and r.priority is null))`

// priorityCutAskedV2 is the test of a row of issue_resolved aliased r, beside its row of
// priority_tainted aliased t, that priority= reads for a reader the cut rule applies to: an issue
// that resolves its priority from no other issue as priorityResolvedAskedV2 reads it, one that
// takes it from above and is not cut at the level it takes, and one that is cut as none.
const priorityCutAskedV2 = `case
			when r.priority_source is null then ` + priorityResolvedAskedV2 + `
			when t.key is null then r.priority = any($7::smallint[])
			else $8::boolean
		  end`

// issueAdvancesFilterTermsV2 are the plain /api/v2 texts' advances terms: issueAdvancesFilterTerms
// with the reader's test of an issue ($19, issueSeenV2), so advances= and own= read each row's
// relations as the row answers them (issueKeyedSummaryTerms): the descent starts only at an issue
// the reader may read and steps only into a child it may read, and own=true's climb stops at the
// first issue it may not read, so no relation stated at or above such an issue keeps a row,
// counts as carried from above, or keeps a row from advances=none.
var issueAdvancesFilterTermsV2 = issueAdvancesFilterTermsJoining(advancesLiveNow, issueSeenV2("$19"))

// issueListParentFilterV2 is /api/v2's parent arm ($3): the children of the issue $3 names where
// the reader may read it. A key of an issue the reader may not read keeps nothing, as a key of no
// issue keeps nothing, so the filter tells the reader nothing of what stands under that issue. The
// named issue's row (named_parent) is read once, by its key, and only where a parent is named: the
// arm holds no column of i, so its subquery runs at most once for the statement.
var issueListParentFilterV2 = `($3 = '' or i.parent_key = (select named_parent.key from issues named_parent where named_parent.key = $3 and ` +
	issueSeenV2("$19")("named_parent") + `))`

// issueListFiltersV2WithAccessParameters is the last parameter every /api/v2 listing text but a
// plain index text binds before its own: the viewer's ($19).
const issueListFiltersV2WithAccessParameters = issueListFiltersV2Parameters + 1

// issuePlainOneProjectFilterV2 is the project arm of a plain text over one project ($1 holds that
// one project): an equality, which puts project_key in an equivalence class with the project, so
// the planner drops the column from the list's order and reads issues_project_list_order
// (project_key, then the order) as one range in the list's order, the first page and a page past
// thousands of issues alike, on the plan made for the project and on the generic plan.
// issueListProjectFilterV2's `= any` makes no such class, so the order would still begin with
// project_key, which no index of issues holds in that place.
const issuePlainOneProjectFilterV2 = `i.project_key = ($1::text[])[1]`

// issuePlainFiltersV2 is the where clause of a plain /api/v2 text over `issues i`: the filters of
// GET /api/v2/issues (R1.3, R1.5), which are issueListFilters with the project a list ($1, any of
// the projects named, and the empty list every project, since the list across projects has no
// default one: issueListProjectFilterV2, or issuePlainOneProjectFilterV2 over one project), the
// parent's arm /api/v2's own (issueListParentFilterV2), and $4 and $18 the updated_at window
// [updated_from, updated_to) as $9 and $10 are closed_at's, then the reader's access ($19). $14 is
// the gate on the move read, which a plain text does not make, so it stands in
// issueMovedTypeGuard; $15 is `own`, and $16 and $17 the label filter's map, as in
// issueListFilters. key= and ref= are no arm of it: a request that names either reads a filtered
// text, which starts from the keys (issueFilteredStartTerms).
func issuePlainFiltersV2(oneProject bool) string {
	return `where ` + issuePlainProjectFilterV2(oneProject) + `
		  and ` + issuePlainFilterArmsV2
}

// issuePlainProjectFilterV2 is a plain text's project arm: issueListProjectFilterV2, or
// issuePlainOneProjectFilterV2 over one project.
func issuePlainProjectFilterV2(oneProject bool) string {
	if oneProject {
		return issuePlainOneProjectFilterV2
	}
	return issueListProjectFilterV2
}

// issuePlainFilterArmsV2 are issuePlainFiltersV2's arms after its project arm.
var issuePlainFilterArmsV2 = issueListStatusFilter + `
		  and ` + issueListParentFilterV2 + issueListFilterTermsAfterParentV2 + `
		  and ` + issueListUpdatedToFilter + `
		  and ` + issueListAccessFilterV2 + issueMovedTypeGuard

// issuePlainStoredFilterArmsV2 are issuePlainFilterArmsV2 for a stored text
// (issueChainFilterTermsV2Stored), whose priority arm tests the issue's key against
// priority_keys, or where drops against priority_drop (priorityStoredSideV2), the term computed
// once that resolves each issue's priority from issue_resolved, rather than the issue's own
// priority column. A request that names no filter but priority= or advances= then keeps no arm
// that names a column the list's indexes do not hold, so its count and its pages read
// issues_list_order or issues_project_list_order alone and probe the term's hash for each issue.
// The test stands inside the arm's disjunction, which Postgres keeps as a subplan it hashes, never
// a join it would choose by its estimates.
func issuePlainStoredFilterArmsV2(drops bool) string {
	return issuePlainStoredFilterArmsOver(drops, issueListWindowsOnRow)
}

// issuePlainStoredFilterArmsOver are issuePlainStoredFilterArmsV2 with windows' arms.
func issuePlainStoredFilterArmsOver(drops bool, windows issueListWindows) string {
	test := `i.key in (select key from priority_keys)`
	if drops {
		test = `i.key not in (select key from priority_drop)`
	}
	return issueListStatusFilter + `
		  and ` + issueListParentFilterV2 + `
		  and ` + windows.updatedFrom + `
		  and ` + issueListLabelFilterV2 + `
		  and ` + issueListOpenFilter + `
		  and ((cardinality($7::smallint[]) = 0 and not $8::boolean) or ` + test + `)
		  and ` + windows.closed + `
		  and ` + issueListAdvancesFilterV2Stored + `
		  and ` + windows.updatedTo + `
		  and ` + issueListAccessFilterV2 + issueMovedTypeGuard
}

// issueListWindows is the arms of the time windows a text tests: updated_from ($4) and
// updated_to ($18), and closed_from ($9) with closed_to ($10) in one arm, on the issue's own row
// (issueListWindowsOnRow), or in issue_list_times in a first page's key statement over the plain
// list (issueListWindowsSide).
type issueListWindows struct{ updatedFrom, updatedTo, closed string }

var issueListWindowsOnRow = issueListWindows{issueListUpdatedFromFilter, issueListUpdatedToFilter, issueListClosedFilter}

// issueMovedTypeGuard is an arm over $14 (moved=true, the gate on the move read, issueMovedJoin)
// for a text that binds $1 to $19 and reads no move: the plain texts and a filtered routes text.
// Postgres takes a parameter's type from the text it is named in, and refuses to prepare a text
// with a parameter it names nowhere, so the arm names it; it is always true, and the planner folds
// it away.
const issueMovedTypeGuard = "\n\t\t  and ($14::boolean or true)"

// issuePlainListingV2Query writes one text of a plain /api/v2 read (answerPlainIssueListV2), each
// over `issues i` with the read's filters and the reader's access (issuePlainFiltersV2), or for a
// pinned read over the reader's pins (issuePlainPinnedFromV2), and with the terms the priority and
// advances filters read (issueAdvancesFilterTermsV2, issuePriorityFilterTermsV2WithAccess, or
// issueChainFilterTermsV2Stored for k.stored), which a request that names neither leaves gated
// off: the keys of the page in the list's order (keys), which the plan made for an unpinned
// request's values reads through issues_list_order, or issues_project_list_order over one project
// (k.filters.ProjectScan), and stops at the page's offset and limit, and for k.counted each with
// the count of every issue the filters keep (`count(*) over ()`, taken before the page is cut, so
// the read passes over the issues once); the count of every issue the filters keep (count); or
// every such issue's key and route in the list's order (routes), whose route_status a request
// judges in Go. None reads an issue's summary or components. A text of k.index is
// issuePlainIndexListingV2Query's, and an unpinned page's keys in the one board order are
// issuePlainRankListingV2Query's. A count or a routes text of k.routed cuts route_status in SQL
// against the roster it binds after the filters (routeStatusPredicate), so its routes are those of
// the issues the roster keeps alone.
//
// Parameters: $1 to $19 as issuePlainFiltersV2 binds them, then the pinned login (if k.pinned) and
// the limit and the offset (keys), or the roster (a count or a routes text of k.routed).
func issuePlainListingV2Query(k v2IssueListTextKey) string {
	if k.order.rank() && !k.pinned && !k.count && !k.routes {
		return issuePlainRankListingV2Query(k)
	}
	if k.index {
		return issuePlainIndexListingV2Query(k)
	}
	param := nextParameters(issueListFiltersV2WithAccessParameters)
	from := `issues i
	` + issuePlainFiltersV2(k.filters.ProjectScan)
	if k.pinned {
		from = issuePlainPinnedFromV2(param(), k.filters.ProjectScan)
	}
	terms := issueAdvancesFilterTermsV2 + `, ` + issuePriorityFilterTermsV2WithAccess
	if k.stored {
		terms = issueChainFilterTermsV2Stored(k.drops)
		from = `issues i
	where ` + issuePlainProjectFilterV2(k.filters.ProjectScan) + `
		  and ` + issuePlainStoredFilterArmsV2(k.drops)
	}
	read := func(columns string) string {
		return `with recursive ` + terms + `
	select ` + columns + `
	from ` + from
	}
	switch {
	case k.count && k.routed:
		return read(`count(*)`) + `
		  and ` + routeStatusPredicate(issueListFiltersV2WithAccessParameters+1) + `
`
	case k.count:
		return read(`count(*)`) + `
`
	case k.routes && k.routed:
		return read(`i.key, i.route`) + `
		  and ` + routeStatusPredicate(issueListFiltersV2WithAccessParameters+1) + `
	order by ` + k.order.terms() + `
`
	case k.routes:
		return read(`i.key, i.route`) + `
	order by ` + k.order.terms() + `
`
	}
	columns := `i.key`
	if k.counted {
		columns = `i.key, count(*) over ()`
	}
	limit, offset := param(), param()
	return read(columns) + `
	order by ` + k.order.terms() + `
	limit ` + limit + ` offset ` + offset + `
`
}

// issuePlainIndexFiltersV2 is the where clause shared by the plain /api/v2 index texts
// (issuePlainIndexListingV2Query) and the index form of a first page's key statement
// (issuePlainIndexContinuedV2Query), over `issues i`: the project arm (issuePlainProjectFilterV2),
// the status filter ($2, issueListStatusFilter) and the reader's access over $3
// (access.ProjectClause). Every column it reads — project_key and status — is held by
// issues_list_order and issues_project_list_order.
func issuePlainIndexFiltersV2(oneProject bool) string {
	return `where ` + issuePlainProjectFilterV2(oneProject) + `
	  and ` + issueListStatusFilter + `
	  and ` + access.ProjectClause("i.project_key", "$3")
}

// issuePlainRankListingV2Query writes the keys of an unpinned plain /api/v2 page in the one board
// order (k.order), as the listings of /api/v1 in that order read theirs (rankListingTextsOf): its
// `page` reads issues straight from issues_rank_list_order, or issues_project_rank_order over one
// project, in that order, and stops at the page's limit. The project arm stays a condition of that
// scan: a test of no column, which the plan answers once, over every project (k.everyProject), an
// equality over one (k.filters.ProjectScan), and `= any` over the several a request names. Every
// other filter, the reader's access among them, is a test of each row behind OFFSET 0, so a
// generic plan, which multiplies the unknown selectivities of those filters down to one row, still
// reads the order's index to the page's limit instead of sorting every issue. Those filters are an
// index read's (k.index: the statuses and the reader's access, issuePlainIndexListingV2Query), a
// stored read's (issuePlainStoredFilterArmsV2), or the plain ones (issuePlainFilterArmsV2), and
// k.routed adds the route_status filter against the roster the text binds last
// (routeStatusPredicate). The page carries the order's columns, so the select sorts no more than
// the page's rows.
//
// Parameters: an index read's $1 to $3, or $1 to $19 as issuePlainFiltersV2 binds them; then the
// limit, the offset and the roster (k.routed).
func issuePlainRankListingV2Query(k v2IssueListTextKey) string {
	arm := `i.project_key = any($1::text[])`
	switch {
	case k.everyProject:
		arm = `cardinality($1::text[]) = 0`
	case k.filters.ProjectScan:
		arm = issuePlainOneProjectFilterV2
	}
	last, with := issueListFiltersV2WithAccessParameters, `with recursive `+issueAdvancesFilterTermsV2+`, `+issuePriorityFilterTermsV2WithAccess+`, `
	arms := issuePlainFilterArmsV2
	switch {
	case k.index:
		last, with = 3, `with `
		arms = issueListStatusFilter + `
		  and ` + access.ProjectClause("i.project_key", "$3")
	case k.stored:
		with = `with recursive ` + issueChainFilterTermsV2Stored(k.drops) + `, `
		arms = issuePlainStoredFilterArmsV2(k.drops)
	}
	if k.routed {
		arms += `
		  and ` + routeStatusPredicate(last+3)
	}
	return fmt.Sprintf(`%spage as materialized (
		select i.key, i.rank, i.created_at
		from issues i
		where (%s) and exists (select 1 where %s
		offset 0)
		order by %s
		limit $%d offset $%d
	)
	select i.key from page i
	order by %s
`, with, arm, arms, k.order.terms(), last+1, last+2, k.order.terms())
}

// issuePlainPinnedFromV2 is the FROM list and the where clause of a pinned plain /api/v2 text: the
// reader's pins, the rows of user_issue_state whose login is login's and that are pinned (a prefix
// of its primary key), each reading its issue through a lateral subquery of issues with `limit 1`,
// which holds the issue to the plain filters and the reader's access (issuePlainFiltersV2, over one
// project where oneProject says so) and answers the columns the list's order and the routes text
// read. Postgres never pulls such a subquery up into the join (refs.IssueChainTermByKey reads each
// parent so), so every plan reads the reader's pins and probes issues_pkey once for each, whatever
// it estimates of the issues the filters keep. The pinned join of the other listings
// (issuePinnedJoin) leaves the join to that estimate, which on the generic plan is one issue, since
// the filters' arms over parameters cannot fold away there: it ran a sequential scan of
// user_issue_state once for each issue the filters kept, where the plan made for the arguments
// hashed the pins. On seedListCorpus a priority's pinned issues of two projects read 37,623 shared
// buffers that way on the generic plan against 11,943 on the plan made for its arguments, and
// 13,188 on both this way (TestNoListingRequestReadsMoreOnTheGenericPlan).
func issuePlainPinnedFromV2(login string, oneProject bool) string {
	return `user_issue_state s
	cross join lateral (
		select i.key, i.status, i.rank, i.created_at, i.route
		from issues i
		` + issuePlainFiltersV2(oneProject) + `
		  and i.key = s.issue_key
		limit 1
	) i
	where s.login = ` + login + ` and s.pinned`
}

// issuePlainIndexListingV2Query writes the keys (keys) or the count (count) of a plain /api/v2 read
// whose only filters are the projects ($1) and the statuses ($2), pinned by nobody and with no
// route_status: the columns it reads, key, project_key, status, rank and created_at, are the ones
// issues_list_order and issues_project_list_order hold, so the planner reads them by an index-only
// scan on the generic plan too, where issuePlainListingV2Query's every other filter, which a
// generic plan cannot fold away, names columns no such index holds and leaves it a sequential scan
// and a sort of every issue. The reader's access is access.ProjectClause over $3.
//
// Parameters: $1 projects text[], $2 statuses text[], $3 viewer jsonb, then the limit and the
// offset (keys).
func issuePlainIndexListingV2Query(k v2IssueListTextKey) string {
	read := func(columns string) string {
		return `select ` + columns + `
	from issues i
	` + issuePlainIndexFiltersV2(k.filters.ProjectScan)
	}
	if k.count {
		return read(`count(*)`) + `
`
	}
	return read(`i.key`) + `
	order by ` + k.order.terms() + `
	limit $4 offset $5
`
}

// buildV2IssueListTexts writes every /api/v2 issue-list statement text, keyed by what the handler
// reads it by: for the plain set, across every project and over one, the keys, the count and the
// routes, pinned or not, the index keys and count, the stored keys and count, and the keys counted
// beside their page, plain or stored (issuePlainListingV2Query), each text with an order in every
// order but the keys counted beside their page, which the status order alone reads; the unpinned
// keys in the one board order over every project apart from those over the projects named, and the
// routed keys and count of that order; the routed routes in the status order, either way; plus the
// continued key statements, in every order: the index form (issuePlainIndexContinuedV2Query), each
// form of the filter terms and each with its routes form (issueContinuedListingV2Query); for each
// set of the list's own filters, the paged and the routes text, pinned or not, in every order, and
// its count, pinned or not, which a page that holds none of its issues reads; a changed_after set's
// texts, in the status order alone, with its examined count, and beside each set without
// changed_after its continued key statements and routes forms; and the statement that keeps a
// route_status read's kept keys, so the access inventory names them all.
func buildV2IssueListTexts() map[v2IssueListTextKey]string {
	texts := map[v2IssueListTextKey]string{}
	add := func(key v2IssueListTextKey) { texts[key] = issuePlainListingV2Query(key) }
	for _, plain := range []v2IssueFilterSet{{}, {ProjectScan: true}} {
		for _, key := range []v2IssueListTextKey{
			{}, {count: true}, {routes: true},
			{pinned: true}, {pinned: true, count: true}, {pinned: true, routes: true},
			{index: true}, {index: true, count: true},
			{stored: true}, {stored: true, count: true}, {stored: true, counted: true},
			{stored: true, drops: true}, {stored: true, drops: true, count: true}, {stored: true, drops: true, counted: true},
			{counted: true},
		} {
			key.filters = plain
			for _, order := range v2Orders {
				key.order = order
				switch {
				case (key.count || key.counted) && order != v2OrderStatus:
				case order.rank() && !key.pinned && !key.count && !key.routes:
					add(key)
					if !plain.ProjectScan {
						key.everyProject = true
						add(key)
						key.everyProject = false
					}
				default:
					add(key)
				}
			}
		}
		add(v2IssueListTextKey{filters: plain, count: true, routed: true})
		for _, order := range []v2Order{v2OrderRank, v2OrderRankReversed} {
			add(v2IssueListTextKey{filters: plain, order: order, routed: true})
			if !plain.ProjectScan {
				add(v2IssueListTextKey{filters: plain, order: order, routed: true, everyProject: true})
			}
		}
		for _, order := range v2Orders {
			texts[v2IssueListTextKey{filters: plain, order: order, continued: true, index: true}] = issuePlainIndexContinuedV2Query(plain.ProjectScan, order)
			for _, drops := range []bool{false, true} {
				texts[v2IssueListTextKey{filters: plain, order: order, continued: true, stored: true, drops: drops}] = issueStoredContinuedV2Query(plain.ProjectScan, order, drops)
			}
			for _, pinned := range []bool{false, true} {
				for _, routes := range []bool{false, true} {
					for _, terms := range v2IssueFilterTermsForms(false) {
						key := v2IssueListTextKey{filters: plain, order: order, pinned: pinned, routes: routes, continued: true, terms: terms}
						texts[key] = issueContinuedListingV2Query(plain, pinned, terms, routes, order)
					}
				}
			}
		}
		for _, order := range []v2Order{v2OrderStatus, v2OrderStatusReversed} {
			add(v2IssueListTextKey{filters: plain, order: order, routes: true, routed: true})
		}
	}
	sets := []v2IssueFilterSet{{ChangedAfter: true, ProjectScan: true}}
	for _, changedAfter := range []bool{false, true} {
		for _, ancestor := range []bool{false, true} {
			for _, key := range []bool{false, true} {
				if set := (v2IssueFilterSet{Ancestor: ancestor, Key: key, ChangedAfter: changedAfter}); set.hasFilter() {
					sets = append(sets, set)
				}
			}
		}
	}
	for _, set := range sets {
		if set.ChangedAfter {
			texts[v2IssueListTextKey{filters: set, examined: true}] = issueChangedAfterExaminedV2Query(set)
		}
		for _, pinned := range []bool{false, true} {
			if !set.ChangedAfter {
				texts[v2IssueListTextKey{filters: set, pinned: pinned, count: true}] = issueFilteredCountV2Query(set, pinned)
			}
			for _, routes := range []bool{false, true} {
				key := v2IssueListTextKey{filters: set, pinned: pinned, routes: routes}
				if set.ChangedAfter {
					texts[key] = issueChangedAfterListingV2Query(set, pinned, routes)
					continue
				}
				for _, order := range v2Orders {
					key.order = order
					texts[key] = issueFilteredListingV2Query(set, pinned, routes, order)
					for _, terms := range v2IssueFilterTermsForms(set.hasFilter()) {
						continued := v2IssueListTextKey{filters: set, order: order, pinned: pinned, routes: routes, continued: true, terms: terms}
						texts[continued] = issueContinuedListingV2Query(set, pinned, terms, routes, order)
					}
				}
			}
		}
	}
	texts[v2IssueListTextKey{continued: true, keptKeys: true}] = issueRouteStatusContinuedV2Query()
	return texts
}

// v2IssueListBuiltByKey is initialized as a package var, before any init or test var reads it.
var v2IssueListBuiltByKey = buildV2IssueListTexts()

// v2IssueListText is the text the builder wrote for key. A key it wrote none for is an error that
// names every field of the key, which the handler answers 500, so a read that asks for a text
// nobody built fails here rather than send Postgres an empty statement.
func v2IssueListText(key v2IssueListTextKey) (string, error) {
	text, ok := v2IssueListBuiltByKey[key]
	if !ok {
		return "", fmt.Errorf("the /api/v2 issue list has no text built for the key %+v", key)
	}
	return text, nil
}

// V2IssueListTexts returns every statement text the /api/v2 issue-list builder wrote, keyed by its
// inventory name (v2IssueListTextKey.name), so tests can hold every generated text to the access
// rule.
func (s *server) V2IssueListTexts() map[string]string {
	texts := make(map[string]string, len(v2IssueListBuiltByKey))
	for key, text := range v2IssueListBuiltByKey {
		texts[key.name()] = text
	}
	return texts
}

// issueFilteredCandidateColumns are the columns of an issue a filtered /api/v2 text carries from
// the set it starts from through its filters: each column a filter, the reader's access, the
// lifecycle order of the page and the route read take. A changed_after text carries the issue's
// last_event_id beside them, which its order takes, from issue_last_event.
const issueFilteredCandidateColumns = `key, project_key, parent_key, status, priority, rank, labels, repo, route, updated_at, created_at, closed_at`

// issueFilteredCandidateColumnsOf is issueFilteredCandidateColumns, each named as a column of alias.
func issueFilteredCandidateColumnsOf(alias string) string {
	return alias + "." + strings.ReplaceAll(issueFilteredCandidateColumns, ", ", ", "+alias+".")
}

// issueLastEventIDColumn is the last_event_id column of the issue aliased alias: the id of its
// newest event, read from issue_last_event by the issue's key, one probe of that table's primary
// key, and null where the issue has no row, which is an issue with no event.
func issueLastEventIDColumn(alias string) string {
	return `(select l.last_event_id from issue_last_event l where l.key = ` + alias + `.key) as last_event_id`
}

// issueFilteredRouteColumns are the columns `filtered` answers of each issue in a filtered /api/v2
// text's page or routes read, and in the routes form of a first page's key statement
// (issueContinuedListingV2Query): the key, the columns of issueListOrder and the route.
const issueFilteredRouteColumns = `i.key, i.status, i.rank, i.created_at, i.route`

// issueFilteredStartTerms writes the terms of the set a filtered /api/v2 text starts from in place
// of `issues i`, which end in `candidates`, and returns chainTerm, which writes each walk up the
// parent chains in the text: the walk named chain up the parent chains of the issues from names,
// each row marked seen_open while the reader may read every issue from the subject up to it
// (issueSeenV2 over viewerParam, the viewer the text binds). Under ancestor= it joins the walk's
// own rows (refs.IssueChainTermOver over ancestor_nodes), so a chain reads no issue outside the
// subtree and the anchor's own chain. Otherwise it reads each parent from issues by its key
// (refs.IssueChainTermByKey), so the walk of a page's subjects, or of the rows the filter chain
// tests, probes issues_pkey for their parents alone on every plan. A changed_after set's
// candidates carry each issue's last_event_id (issueLastEventIDColumn), read by the issue's key for
// the issues of the set alone. A set with neither ancestor= nor key= starts from no such term:
// terms is empty, and a changed_after text then walks issue_last_event itself
// (issueChangedCandidatesTerm). chain says whether the text climbs parent chains at all: a first
// page's key statement without the priority and advances terms climbs none, so under ancestor=
// it leaves out the anchor's chain and ancestor_nodes, and chainTerm is nil.
func issueFilteredStartTerms(f v2IssueFilterSet, anchorParam, keyParam, viewerParam string, chain bool) (terms string, chainTerm func(chain, from string) string) {
	seen := issueSeenV2(viewerParam)
	byKey := func(chain, from string) string {
		return refs.IssueChainTermByKey(chain, from, seen)
	}
	// lastEvent is the candidates' last_event_id column of the issue aliased alias, which a
	// changed_after set's candidates alone carry.
	lastEvent := func(alias string) string {
		if !f.ChangedAfter {
			return ""
		}
		return ",\n\t\t       " + issueLastEventIDColumn(alias)
	}
	switch {
	case f.Ancestor:
		candidateWhere := ""
		if f.Key {
			candidateWhere = fmt.Sprintf("\n\t\twhere w.key = any(%s::text[])", keyParam)
		}
		overAncestorNodes := func(chain, from string) string {
			return refs.IssueChainTermOver(chain, from, "ancestor_nodes", seen)
		}
		// ancestor_walk starts at depth 0 (the anchor itself by issues_pkey) and walks down
		// issues_parent_key to depth parentDepthCap, through issues the reader may read alone: an
		// anchor it may not read starts no walk, and a child it may not read is neither kept nor
		// walked below. ancestor_all keeps depth > 0 (the anchor is never answered). anchor_chain
		// climbs strictly above depth 0 (0 reads of issues for a root; 3 reads for an issue 3 below
		// its root), gated on ancestor_all being non-empty.
		walk := fmt.Sprintf(`ancestor_walk as (
		select %[3]s,
		       0 as depth
		from issues i
		where i.key = %[1]s and %[6]s
		union
		select %[4]s,
		       w.depth + 1
		from ancestor_walk w
		join issues c on c.parent_key = w.key
		where w.depth < %[2]s and c.key <> %[1]s and %[7]s
	), ancestor_all as materialized (
		select distinct on (w.key) %[5]s
		from ancestor_walk w
		where w.depth > 0
		order by w.key, w.depth
	)`, anchorParam, parentDepthCapSQL, issueFilteredCandidateColumnsOf("i"), issueFilteredCandidateColumnsOf("c"),
			issueFilteredCandidateColumns, seen("i"), seen("c"))
		candidates := fmt.Sprintf(`candidates as materialized (
		select %s%s
		from ancestor_all w%s
	)`, issueFilteredCandidateColumns, lastEvent("w"), candidateWhere)
		if !chain {
			return walk + `, ` + candidates, nil
		}
		return walk + `, ` + fmt.Sprintf(`anchor_chain as materialized (
		select p.key, p.parent_key, p.project_key, p.priority, p.repo, 1 as depth
		from ancestor_walk root
		join issues p on p.key = root.parent_key
		where root.depth = 0 and root.parent_key is not null and exists (select 1 from ancestor_all)
		union all
		select p.key, p.parent_key, p.project_key, p.priority, p.repo, a.depth + 1
		from anchor_chain a
		join issues p on p.key = a.parent_key
		where a.depth < %[1]s
	), ancestor_nodes as materialized (
		select distinct on (key) key, parent_key, project_key, priority, repo
		from (
			select key, parent_key, project_key, priority, repo from ancestor_walk
			union all
			select key, parent_key, project_key, priority, repo from anchor_chain
		) u
		order by key
	)`, parentDepthCapSQL) + `, ` + candidates, overAncestorNodes
	case f.Key:
		return fmt.Sprintf(`candidates as materialized (
		select %s%s
		from unnest(%s::text[]) as req(key)
		join issues i on i.key = req.key
	)`, issueFilteredCandidateColumnsOf("i"), lastEvent("i"), keyParam), byKey
	}
	return "", byKey
}

// issueFilteredMatchTerms writes base_matched, the filter chain (the walk chainTerm writes, from
// issueFilteredStartTerms) and filtered over from (a term of candidate rows aliased i):
// base_matched holds the row-local filters, the pinned join and the reader's access, and filtered
// tests priority= and advances= (with own=) on base_matched's own rows through their parent chains
// alone, as their reader reads them (the rows seen_open holds, refs.IssuePrioritySeenOpen and
// filter_advances_chain), never by the project-wide priority_descent or advancing terms;
// filtered answers filteredColumns. The chain is gated on either filter being active, so a request
// without priority= or advances= reads no chain for its filters. A routes text leaves out the move
// read (issueMovedJoin), so $14 (moved) stands as a constant guard to keep the parameter types
// ($1..$19) of the paged and the routes texts the same.
//
// priority and advances say which of the two filters' terms and arms the text holds: every text
// but a first page's key statement holds both, and a key statement those its request needs, at
// least one (issueContinuedListingV2Query); a filter left out holds its parameters to their types
// (issuePriorityTypeGuard, issueAdvancesTypeGuard).
//
// cursorOrder is the order of a cursor read (changedAfterOrderOf), in which from comes:
// base_matched keeps it, since a materialized term's scan is in order only where its own query
// orders it, and filtered is left for the page to inline, so the page reads base_matched, and
// through it from, in that order and stops at its limit. Without one, filtered is materialized,
// read whole by the page's sort and by its count.
func issueFilteredMatchTerms(from, pinnedJoin string, chainTerm func(chain, from string) string, routes bool, filteredColumns, cursorOrder string, priority, advances bool) string {
	materialized, ordered := " materialized", ""
	if cursorOrder != "" {
		materialized, ordered = "", "\n\t\torder by "+cursorOrder
	}
	baseMatched := `base_matched as materialized (
		select i.*
		from ` + from + pinnedJoin + `
		where ` + issueFilteredRowFilter(routes) + ordered + `
	)`

	filterChainSeed := `base_matched i where (` + issueFilterChainGate + `)`
	terms := []string{chainTerm("filter_chain", filterChainSeed)}
	var arms []string
	guards := ""
	if priority {
		terms = append(terms, `filter_priority_chain as (
		select c.start, c.key, c.parent_key, c.priority, c.depth
		from filter_chain c
		where `+refs.IssuePrioritySeenOpen+` and (cardinality($7::smallint[]) > 0 or $8::boolean)
	), filter_priority as (
		select c.start as key, max(c.priority) as priority
		from filter_priority_chain c
		where c.priority is not null
		group by c.start
	)`)
		arms = append(arms, `((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or i.priority = any($7::smallint[])
		       or i.key in (select key from filter_priority where priority = any($7::smallint[]))
		       or ($8::boolean and i.priority is null and i.key not in (select key from filter_priority)))`)
	} else {
		guards += issuePriorityTypeGuard
	}
	if advances {
		terms = append(terms, `filter_advances_chain as not materialized (
		select c.start collate "C" as start, c.key as issue_key, c.depth
		from filter_chain c
		where c.seen_open and (cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)
	), filter_advances_current as (
		`+prioritystore.AdvancesTupleRead(`, t.asserted`, `and t.from_id in (select issue_key from filter_advances_chain)`)+`
	), filter_advances as (
		select c.start as key,
		       coalesce(array_agg(distinct cu.to_id)
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as own_ids,
		       coalesce(array_agg(distinct cu.to_id)
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited_ids
		from filter_advances_chain c
		left join filter_advances_current cu on cu.from_id = c.issue_key
		left join `+prioritystore.AdvancesLiveJoin+`
		group by c.start
	)`)
		arms = append(arms, `((cardinality($11::text[]) = 0 and not $12::boolean and not $13::boolean)
		       or (not $15::boolean and (
		           i.key in (select key from filter_advances where own_ids && $11::text[] or inherited_ids && $11::text[])
		           or ($13::boolean and i.key in (select key from filter_advances where cardinality(own_ids) > 0 or cardinality(inherited_ids) > 0))
		           or ($12::boolean and i.key not in (select key from filter_advances where cardinality(own_ids) > 0 or cardinality(inherited_ids) > 0))
		       ))
		       or ($15::boolean and i.key in (
		           select fa.key from filter_advances fa
		           where exists (
		               select 1 from unnest(fa.own_ids) as p
		               where not (p = any(fa.inherited_ids))
		                 and ($13::boolean or p = any($11::text[]))
		           )
		       )))`)
	} else {
		guards += issueAdvancesTypeGuard
	}

	filtered := `filtered as` + materialized + ` (
		select ` + filteredColumns + `
		from base_matched i
		where ` + strings.Join(arms, "\n\t\t  and ") + guards + `
	)`
	return baseMatched + `, ` + strings.Join(terms, ", ") + `, ` + filtered
}

// issuePriorityTypeGuard and issueAdvancesTypeGuard hold the parameters of the priority filter
// ($7, $8) and of the advances filter ($11, $12, $13 and $15, own) to their types in a first page's
// key statement that holds none of that filter's terms: a constant arm, as issueMovedTypeGuard is,
// so every form of key statement binds the same parameter types ($1..$19) and one argument list
// binds them all.
const (
	issuePriorityTypeGuard = "\n\t\t  and ($7::smallint[] is null or $8::boolean or true)"
	issueAdvancesTypeGuard = "\n\t\t  and ($11::text[] is null or $12::boolean or $13::boolean or $15::boolean or true)"
)

// issueFilteredRowFilter is the filters of a filtered /api/v2 text that one issue row (aliased i)
// decides alone: the project (issueListProjectFilterV2), the reader's access ($19), the statuses,
// the parent, the windows, the labels and open, each the arm the plain texts read
// (issueListStatusFilter and those beside it, issueListParentFilterV2). base_matched holds its
// rows to it, and a changed_after page's walk counts the examined issues that pass it
// (issueChangedCandidatesTerm), so the two never disagree. A routes text leaves out the move read
// (issueMovedJoin), so $14 (moved) stands as a constant guard to keep the parameter types
// ($1..$19) of the paged and the routes texts the same.
func issueFilteredRowFilter(routes bool) string {
	return issueFilteredRowFilterOver(false, routes, issueListWindowsOnRow)
}

// issueFilteredRowFilterOver is issueFilteredRowFilter with a plain text's project arm
// (issuePlainProjectFilterV2) and windows' arms.
func issueFilteredRowFilterOver(oneProject, routes bool, windows issueListWindows) string {
	movedTypeGuard := ""
	if routes {
		movedTypeGuard = issueMovedTypeGuard
	}
	return issuePlainProjectFilterV2(oneProject) + `
		  and ` + issueListAccessFilterV2 + `
		  and ` + issueListStatusFilter + `
		  and ` + issueListParentFilterV2 + `
		  and ` + windows.updatedFrom + `
		  and ` + windows.updatedTo + `
		  and ` + issueListLabelFilterV2 + `
		  and ` + issueListOpenFilter + `
		  and ` + windows.closed + movedTypeGuard
}

// issueKeyedSummaryTerms are the terms that resolve each page item's inherited values (its
// `advances` relations, components, repository and priority) and its parent over the page's own
// parent chains, the walk named chain, every /api/v2 page's: each reads the rows of a relation for
// the issues of the walk alone, each by the issue's key, so no page reads the advances relations
// or the components of an issue outside its page and the issues above them (R7 of
// dispatch://INFRA-7548).
// The listing's terms of /api/v1 (issueAdvancesTermsOn, issueComponentsTermsOn) read the same rows
// through a semi-join to the walk, which the planner answers with a sequential scan of
// priority_tuples, issue_components and issue_component_members once they are small beside the
// walk: on production's corpus, for a page of 250, every row of each.
//
// advances answers prioritystore.AdvancesTermsJoining's rows over the same walk
// (prioritystore.AdvancesChainOf): the newest tuple of each pair an issue of the walk states
// (prioritystore.AdvancesTupleRead), read by a lateral for each row of the walk, which Postgres
// runs per row through priority_tuples_current's (from_kind, from_id, ...) prefix. comp_owner is
// issueComponentsOwnerTerms' owner, each row of the walk probing issue_components_pkey (the
// lateral's `limit 1`, which Postgres never pulls up into a join, holds it to the probe), and comp
// the owner's members, split as issueComponentsMemberArrays splits them, read for each owner by a
// lateral through issue_component_members_pkey, in the byte order the listing's components take
// (issueComponentsTermsWith). advances and comp are materialized, each read once for the page: the
// statement joins each to the page's items once, and inlined, a plan that put it inside its loop
// over the items ran it again for each item, on a changed_after page of 250 reading 26,270 rows of
// issue_component_members where the page's own owners hold 117.
//
// The priority, the advances and the parent are the reader's (refs.IssuePriorityTermsOnSeen,
// prioritystore.AdvancesChainSeenOf, parent_seen): an item whose priority comes from an issue the
// reader may not read, or from one above such an issue, answers none, an item answers no advances
// entry it inherits from such an issue, and an item whose parent the reader may not read answers
// no parent and reads as a root; what an item takes from the issues its reader may read below the
// first one it may not stays. Its repository and components need no test of the reader: their
// walks stop at the first parent of another project (in_project), and the reader reads projects
// whole, so they take nothing from an issue it may not read.
func issueKeyedSummaryTerms(chain string) string {
	return prioritystore.AdvancesChainSeenOf(chain) + `, advances as materialized (
		select c.start as issue_key,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth = 0), '{}') as ids,
		       coalesce(max(cu.seq) filter (where c.depth = 0), 0) as revision,
		       coalesce(array_agg(distinct cu.to_id collate "C" order by cu.to_id collate "C")
		                filter (where cu.asserted and live.id is not null and c.depth > 0), '{}') as inherited
		from advances_chain c
		left join lateral (
			` + prioritystore.AdvancesTupleRead(`, t.seq, t.asserted`, `and t.from_id = c.issue_key`) + `
		) cu on true
		left join ` + prioritystore.AdvancesLiveJoin + `
		group by c.start
	), ` + refs.IssueComponentChainOn(chain) + `, comp_owner as (
		select distinct on (c.start collate "C") c.start as key, c.key as owner_key, ic.mode, ic.reason
		from comp_chain c
		cross join lateral (
			select ic.mode, ic.reason from issue_components ic where ic.issue_key = c.key limit 1
		) ic
		order by c.start collate "C", c.depth
	), comp as materialized (
		select o.key, o.owner_key, o.mode, o.reason, cm.ids, cm.unknown
		from comp_owner o
		cross join lateral (
			select ` + issueComponentsMemberArrays + `
			from issue_component_members m
			` + issueComponentsModelJoin + `
			where m.issue_key = o.owner_key
		) cm
	), ` + refs.IssueRepoTermsOn(chain) + `, ` + refs.IssuePriorityTermsOnSeen(chain) + `, parent_seen as (
		select c.start as key, c.key as parent_key
		from ` + chain + ` c
		where c.depth = 1 and c.seen_open
	)`
}

// listingValuesSeenV2 are a /api/v2 page item's parent, resolved priority and repository columns
// (listingValues) as its reader reads them, over issueKeyedSummaryTerms; issueKeyedSummaryJoins
// attach what they read.
var listingValuesSeenV2 = listingValues{
	parent:          `parent_seen.parent_key`,
	priorityColumns: refs.IssuePriorityColumns,
	repoColumns:     refs.IssueRepoColumns,
}

// issueKeyedSummaryJoins resolve each /api/v2 page item's values beside its own columns, as
// issueSummaryJoins resolves a /api/v1 listing row's, each read by the item's key and held to what
// its reader ($19) may read: its blockers, its spec and its open asks each by a lateral of the item
// (issue_links_pkey, artifacts_one_primary, asks_open), each blocker's row read by its key for its
// project so blocked_by, and needs its copy, list only those the reader may read; its children's
// count, which counts only those the reader may read (issueProgressLateralV2); the terms of
// issueKeyedSummaryTerms, the reader's parent among them; and the move a moved= request asked for
// ($14, issueMovedJoin). A lateral that aggregates answers one row for an item with none, an empty
// array or 0, where the grouped read answers none and the columns' coalesce does the same, so the
// two answer alike. Each blocker's row is read through a lateral with `limit 1`, which Postgres
// never pulls up into a join (refs.IssueChainTermByKey), so it is one probe of issues_pkey on
// every plan; issue_links.target_key names an issue (its foreign key), so the probe drops no link.
var issueKeyedSummaryJoins = `left join lateral (
		select array_agg(l.target_key order by l.target_key) as keys
		from issue_links l
		cross join lateral (
			select blocker.project_key from issues blocker where blocker.key = l.target_key limit 1
		) b
		where l.issue_key = i.key and l.kind = 'blocked_by' and ` + issueSeenV2("$19")("b") + `
	) blockers on true
	left join lateral (
		select a.id::text as id
		from artifacts a
		where a.issue_key = i.key and a.is_primary
	) spec on true
	left join lateral (
		select count(*) as total
		from asks a
		where a.issue_key = i.key and a.state = 'open'
	) open_asks on true` + issueProgressLateralV2 + `
	` + issueListAdvancesJoin + `
	` + issueComponentsJoin + `
	` + refs.IssueRepoJoin + `
	` + refs.IssuePriorityJoin + `
	left join parent_seen on parent_seen.key = i.key
	` + issueMovedJoin

// issueProgressLateralV2 is issueProgressLateral for a /api/v2 page item: it counts the item's
// direct children the reader ($19) may read, over the same probe of issues_parent_key, so progress
// counts no issue the reader may not read.
var issueProgressLateralV2 = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c where c.parent_key = i.key and ` + issueSeenV2("$19")("c") + `
	) progress on true`

// issueFilteredSubjectsSeed is the FROM list the page's parent chains start from: the page's keys
// joined to the walk's own rows under ancestor=, so a chain reads no issue the walk did not, and to
// issues otherwise.
func issueFilteredSubjectsSeed(f v2IssueFilterSet) string {
	if f.Ancestor {
		return "subjects s join ancestor_nodes i on i.key = s.key"
	}
	return "subjects s join issues i on i.key = s.key"
}

// issueFilteredListingV2Query writes one arm-free /api/v2 listing statement for a non-empty subset
// of the starting filters `ancestor=` and `key=` (a changed_after set has its own,
// issueChangedAfterListingV2Query), pinned or not, either paged (full summaries with
// `last_event_id` and `total`) or routes-only (candidate keys and routes for two-step
// `route_status` filtering), each in order. A paged statement answers its page's rows alone, each
// carrying the total, so a page that holds no issue, such as one past the end, reads its total
// from issueFilteredCountV2Query and no summary of an issue outside the page.
//
// Parameters:
//
//	$1  projects text[]
//	$2  statuses text[]
//	$3  parent text
//	$4  updated_from timestamptz
//	$5  labels text[]
//	$6  open boolean
//	$7  priorities smallint[]
//	$8  unset_priority boolean
//	$9  closed_from timestamptz
//	$10 closed_to timestamptz
//	$11 advances text[]
//	$12 no_advances boolean
//	$13 any_advances boolean
//	$14 moved boolean
//	$15 own boolean
//	$16 labels_from text
//	$17 labels_to text
//	$18 updated_to timestamptz
//	$19 viewer jsonb (access.VisibilityArgument)
//	then in order: anchor text (if f.Ancestor), keys text[] (if f.Key),
//	login text (if pinned), limit int and offset int (if !routes).
func issueFilteredListingV2Query(f v2IssueFilterSet, pinned, routes bool, order v2Order) string {
	terms, chainTerm, param := issueFilteredTermsV2(f, pinned, routes)
	if routes {
		return issueFilteredRoutesText(terms, order)
	}

	const chain = "subjects_chain"
	limit, offset := param(), param()
	pageTerms := fmt.Sprintf(`page as (
		select i.key from filtered i
		order by %s
		limit %s offset %s
	)`, order.terms(), limit, offset)
	columns := "(select count(*) from filtered) as total,\n\t       " +
		issueSummaryColumns(issueAdvancesColumns, listingValuesSeenV2) + ",\n\t       " + issueLastEventIDColumn("i")

	return `with recursive ` + terms + `, ` + pageTerms + `, subjects as (
		select key from page
	), ` + chainTerm(chain, issueFilteredSubjectsSeed(f)) + `, ` + issueKeyedSummaryTerms(chain) + `
	select ` + columns + `
	from page join issues i on i.key = page.key
	` + issueKeyedSummaryJoins + `
	order by ` + order.terms() + `
`
}

// issueFilteredParameters names the parameters a filtered /api/v2 text binds after the viewer's
// ($19), in the order the paged text binds them: the anchor (if f.Ancestor), the keys (if f.Key)
// and the login of pinnedJoin, the join to the reader's pinned rows (if pinned, else ""). param
// names each parameter after them.
func issueFilteredParameters(f v2IssueFilterSet, pinned bool) (param func() string, anchorParam, keyParam, pinnedJoin string) {
	param = nextParameters(issueListFiltersV2WithAccessParameters)
	if f.Ancestor {
		anchorParam = param()
	}
	if f.Key {
		keyParam = param()
	}
	if pinned {
		pinnedJoin = issuePinnedJoin(param())
	}
	return param, anchorParam, keyParam, pinnedJoin
}

// issueFilteredRoutesText is the routes text of a filtered /api/v2 read whose terms end in
// `filtered`: the key and the route of each issue it keeps, in order, for a route_status read's
// roster to choose from.
func issueFilteredRoutesText(terms string, order v2Order) string {
	return `with recursive ` + terms + `
	select i.key, i.route
	from filtered i
	order by ` + order.terms() + `
`
}

// issueFilteredCountV2Query counts every issue a filtered /api/v2 read keeps (the filtered term of
// issueFilteredListingV2Query), for a page that holds none of them. Its parameters are those of
// that read's routes text.
func issueFilteredCountV2Query(f v2IssueFilterSet, pinned bool) string {
	terms, _, _ := issueFilteredTermsV2(f, pinned, true)
	return `with recursive ` + terms + `
	select count(*) from filtered
`
}

// issueFilteredTermsV2 writes the terms every filtered /api/v2 statement starts from: the
// candidates its starting filters name (issueFilteredStartTerms) and filtered, those the other
// filters and the reader's access keep (issueFilteredMatchTerms). It answers the term of the
// candidates' chain and the next parameter after those the terms bind.
func issueFilteredTermsV2(f v2IssueFilterSet, pinned, routes bool) (string, func(chain, from string) string, func() string) {
	param, anchorParam, keyParam, pinnedJoin := issueFilteredParameters(f, pinned)
	startTerms, chainTerm := issueFilteredStartTerms(f, anchorParam, keyParam, "$19", true)
	terms := startTerms + `, ` +
		issueFilteredMatchTerms("candidates i", pinnedJoin, chainTerm, routes, issueFilteredRouteColumns, "", true, true)
	return terms, chainTerm, param
}

// changedAfterExamined is how many issues one changed_after read examines at most, in the order of
// last_event_id, then key, whatever filters it combines (spec v11's rule): a filter that few
// changed issues match cannot make one read examine every change after the cursor.
const changedAfterExamined = 1000

// changedAfterSinceWait bounds how long a changed_after read waits for the commit-safe horizon to
// pass every event writer open at its start (sinceHorizon), before it reads at the horizon proven
// so far and leaves the rest to the next read from its changed_through. The wait is a writer's
// commit time: with commits at their usual time it is a few milliseconds, but a commit stall in
// Postgres (the lock a committing NOTIFY holds through its WAL flush) holds every such read for as
// long as the stall, up to this bound, while the read's own statements take tens of milliseconds.
// A bound of a second would put such a read past its read limit of 1 s at p99.
const changedAfterSinceWait = 200 * time.Millisecond

// changedAfterOrderOf is the order of a changed_after read over the row aliased alias, which
// carries an issue's key and the id of its newest event (last_event_id): that id, then the key, the
// order the index issue_last_event_last_event_id holds. The read orders so the issues aliased `i`
// from the walk of issue_last_event or from its candidates, the walk's entries of issue_last_event
// aliased `l` (issueChangedCandidatesTerm, whose one-project walk orders by the project first) and
// the page's items.
func changedAfterOrderOf(alias string) string {
	return alias + ".last_event_id, " + alias + ".key"
}

// issueFilterChainGate is true where a request names priority= or advances=, which a filtered text
// tests through the filter chain of its rows (issueFilteredMatchTerms).
const issueFilterChainGate = `cardinality($7::smallint[]) > 0 or $8::boolean or cardinality($11::text[]) > 0 or $12::boolean or $13::boolean`

// issueChangedCandidatesTerm writes changed_candidates, the at most changedAfterExamined issues a
// changed_after read examines: those with last_event_id above the cursor and not above the horizon,
// in changedAfterOrderOf's order. Under ancestor= or key= it keeps them from candidates, the set
// the read starts from, whose rows carry their last_event_id (issueFilteredStartTerms), so it
// reads no change of another issue.
//
// With neither, it walks issue_last_event one entry a step, each step the next entry after the one
// before (`order by ... limit 1`): over every project through its index
// issue_last_event_last_event_id, which holds changedAfterOrderOf's order, or for one project
// (f.ProjectScan, which answerChangedAfterIssueListV2 sets only where projectsParam holds one
// project) through issue_last_event_project_last_event_id. Where issueRows says the read tests the
// examined issues (the page statement and the routes read), each step joins the entry's issue by
// key, so the walk reads the rows of the examined issues alone, also one another filter rejects;
// the examined count tests no other filter and reads the entries alone. A step of one
// entry is a plan the planner serves with an index in its order, whatever it estimates of the
// range: a range read in one statement could be served by a bitmap scan and a sort, which reads
// every change after the cursor before the limit. The one-project step's scope is
// `l.project_key = any(...)` and its order l.project_key, then changedAfterOrderOf's. An equality
// on project_key would put the column in an equivalence class with the project, and the planner
// drops such a column from the order, so issue_last_event_last_event_id would hold the step's
// order too, and a generic plan, which does not know the project, could walk that index with the
// project as a filter and read every other project's entries between two of this one's. `= any`
// makes no equivalence class, so the project stays in the order, which
// issue_last_event_project_last_event_id (project_key, last_event_id, key) alone holds, and over
// its one project it keeps the entries the equality keeps. The walk ends at changedAfterExamined
// steps, at the horizon, or, where goOn is given, once goOn is false of the step before: a page's
// walk counts in `passed` the examined issues that pass passes (the filters a row decides alone)
// and stops once its page could be filled, so a dense page of 50 reads 50 entries.
//
// Every examined issue is one of a project the reader may read (access.ProjectClause over
// viewerParam, on issue_last_event.project_key in the walk and on the candidate's project in the
// set): an entry of another project is passed over before it is counted, so the at most
// changedAfterExamined issues a read examines, the largest last_event_id among them and so the
// cursor and changed_complete taken from them (changedAfterCursor) are the reader's own, and no
// changed_through names a change of an issue the reader may not read. A walk over every project
// for a reader who may read few of them reads past the others' entries between two of its own.
func issueChangedCandidatesTerm(f v2IssueFilterSet, projectsParam, viewerParam, cursorParam, horizonParam, passes, goOn string, issueRows bool) string {
	if f.Ancestor || f.Key {
		return fmt.Sprintf(`changed_candidates as materialized (
		select %s, i.last_event_id
		from candidates i
		where i.last_event_id > %s and i.last_event_id <= %s and %s
		order by %s
		limit %d
	)`, issueFilteredCandidateColumnsOf("i"), cursorParam, horizonParam, access.ProjectClause("i.project_key", viewerParam),
			changedAfterOrderOf("i"), changedAfterExamined)
	}
	scope, order := "", changedAfterOrderOf("l")
	if f.ProjectScan {
		scope = " and l.project_key = any(" + projectsParam + "::text[])"
		order = "l.project_key, " + order
	}
	if passes == "" {
		passes = "false"
	}
	stop := ""
	if goOn != "" {
		stop = "\n\t\t  and (" + goOn + ")"
	}
	step := func(after string) string {
		entry := `select l.key, l.last_event_id
			from issue_last_event l
			where ` + after + ` and l.last_event_id <= ` + horizonParam + scope + `
			  and ` + access.ProjectClause("l.project_key", viewerParam) + `
			order by ` + order + `
			limit 1`
		if !issueRows {
			return entry
		}
		return `select ` + issueFilteredCandidateColumnsOf("i") + `, l.last_event_id
			from (` + entry + `) l
			join issues i on i.key = l.key`
	}
	return `changed_candidates as (
		select i.*, 1 as examined, (case when ` + passes + ` then 1 else 0 end) as passed
		from (` + step("l.last_event_id > "+cursorParam) + `) i
		union all
		select i.*, w.examined + 1, w.passed + (case when ` + passes + ` then 1 else 0 end)
		from changed_candidates w
		cross join lateral (` + step("(l.last_event_id, l.key) > (w.last_event_id, w.key)") + `) i
		where w.examined < ` + strconv.Itoa(changedAfterExamined) + stop + `
	)`
}

// issueChangedAfterListingV2Query writes one changed_after statement for f, pinned or not: paged,
// the page statement, which reads changed_candidates in its order and stops once limit issues pass
// every other filter and the reader's access or once changedAfterExamined are examined, whichever
// comes first, and computes nothing over the examined (no count, no aggregate), then reads the
// summaries of the page's items alone; or routes, the keys-and-routes read of a route_status
// request, every candidate of the examined that the other filters and the reader's access keep,
// in changedAfterOrderOf's order, whose page the roster's reach chooses in Go. Where priority= or
// advances= is given, the walk examines on to changedAfterExamined, since the filter chain decides
// those.
//
// Parameters: $1 to $19 as issueFilteredListingV2Query's; then in order anchor text (if
// f.Ancestor), keys text[] (if f.Key), the cursor bigint, the horizon bigint, login text (if
// pinned) and limit int (if !routes). A changed_after read takes no offset.
func issueChangedAfterListingV2Query(f v2IssueFilterSet, pinned, routes bool) string {
	param := nextParameters(issueListFiltersV2WithAccessParameters)
	anchorParam, keyParam := "", ""
	if f.Ancestor {
		anchorParam = param()
	}
	if f.Key {
		keyParam = param()
	}
	cursorParam, horizonParam := param(), param()
	pinnedJoin, pinnedPasses := "", ""
	if pinned {
		login := param()
		pinnedJoin = issuePinnedJoin(login)
		pinnedPasses = "\n\t\t  and exists (select 1 from user_issue_state s where s.issue_key = i.key and s.login = " + login + " and s.pinned)"
	}
	limitParam, passes, goOn := "", "", ""
	if !routes {
		limitParam = param()
		passes = "(" + issueFilteredRowFilter(false) + pinnedPasses + ")"
		goOn = "w.passed < " + limitParam + " or " + issueFilterChainGate
	}
	startTerms, chainTerm := issueFilteredStartTerms(f, anchorParam, keyParam, "$19", true)
	order := changedAfterOrderOf("i")
	terms := issueChangedCandidatesTerm(f, "$1", "$19", cursorParam, horizonParam, passes, goOn, true) + `, ` +
		issueFilteredMatchTerms("changed_candidates i", pinnedJoin, chainTerm, routes, "i.key, i.route, i.last_event_id", order, true, true)
	if startTerms != "" {
		terms = startTerms + `, ` + terms
	}

	if routes {
		return `with recursive ` + terms + `
	select i.key, i.route, i.last_event_id
	from filtered i
	order by ` + order + `
`
	}

	const chain = "subjects_chain"
	return `with recursive ` + terms + `, page as (
		select i.key, i.last_event_id from filtered i
		order by ` + order + `
		limit ` + limitParam + `
	), subjects as (
		select key from page
	), ` + chainTerm(chain, issueFilteredSubjectsSeed(f)) + `, ` + issueKeyedSummaryTerms(chain) + `
	select ` + issueSummaryColumns(issueAdvancesColumns, listingValuesSeenV2) + `,
	       page.last_event_id
	from page join issues i on i.key = page.key
	` + issueKeyedSummaryJoins + `
	order by ` + changedAfterOrderOf("page") + `
`
}

// issueChangedAfterExaminedV2Query writes the second statement of a changed_after read whose page
// did not fill: it counts the issues the read examined (changed_candidates, at most
// changedAfterExamined entries of issue_last_event, which it reads alone, or rows of the set the
// read starts from) and takes their largest last_event_id, from which changed_through and
// changed_complete come (changedAfterCursor). It runs in the page statement's transaction, so both
// read one snapshot.
//
// Parameters, in order: anchor text (if f.Ancestor), the viewer jsonb, whose access cuts the
// ancestor= walk and decides which issues the read examines (issueChangedCandidatesTerm), as in the
// page statement, keys text[] (if f.Key), projects text[] (if f.ProjectScan, which holds the one
// project), the cursor bigint and the horizon bigint.
func issueChangedAfterExaminedV2Query(f v2IssueFilterSet) string {
	param := nextParameters(0)
	anchorParam, keyParam, projectsParam := "", "", ""
	if f.Ancestor {
		anchorParam = param()
	}
	viewerParam := param()
	if f.Key {
		keyParam = param()
	}
	if f.ProjectScan {
		projectsParam = param()
	}
	cursorParam, horizonParam := param(), param()
	startTerms, _ := issueFilteredStartTerms(f, anchorParam, keyParam, viewerParam, true)
	terms := issueChangedCandidatesTerm(f, projectsParam, viewerParam, cursorParam, horizonParam, "", "", false)
	if startTerms != "" {
		terms = startTerms + `, ` + terms
	}
	return `with recursive ` + terms + `
	select count(*), coalesce(max(i.last_event_id), 0)
	from changed_candidates i
`
}

// v2IssueRouteCandidate is one candidate row read by the first step of a `route_status` listing
// beside a new /api/v2 filter: its key and route alone, already ordered in `issueListOrder`, and
// under changed_after its last_event_id, in changedAfterOrderOf's order.
type v2IssueRouteCandidate struct {
	key         string
	route       *string
	lastEventID int64
}

// dedupeTrimmedKeys trims each raw key and returns each non-empty key once in stable order.
func dedupeTrimmedKeys(raw []string) []string {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, entry := range raw {
		k := strings.TrimSpace(entry)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
}

// intersectKeySlices keeps keys present in both slices, preserving a's order.
func intersectKeySlices(a, b []string) []string {
	inB := make(map[string]struct{}, len(b))
	for _, k := range b {
		inB[k] = struct{}{}
	}
	out := make([]string, 0, min(len(a), len(b)))
	for _, k := range a {
		if _, ok := inB[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

// scanIssueSummariesV2 runs an unpaged /api/v2 listing query (plain list with route_status), or a
// changed_after page statement, whose rows lead with no total, through q, and returns its rows
// with the rows closed, each actor decoded once for the page (actorDecodeCache).
func scanIssueSummariesV2(ctx context.Context, q queryer, listQuery string, arguments []any) ([]issueListItemV2, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	issues := []issueListItemV2{}
	actors := make(actorDecodeCache)
	var row issueListRowV2
	targets := row.targets()
	for rows.Next() {
		row = issueListRowV2{}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		issue, err := row.resolve(actors)
		if err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	return issues, rows.Err()
}

// scanIssuePageV2 runs a paged /api/v2 listing query through q and returns the page's rows and
// the total count each row carries, 0 where the page holds no row, each actor decoded once for the
// page (actorDecodeCache).
func scanIssuePageV2(ctx context.Context, q queryer, listQuery string, arguments []any) ([]issueListItemV2, int, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	issues := []issueListItemV2{}
	actors := make(actorDecodeCache)
	total := 0
	var row issueListRowV2
	targets := row.targets(&total)
	for rows.Next() {
		row = issueListRowV2{}
		if err := rows.Scan(targets...); err != nil {
			return nil, 0, err
		}
		issue, err := row.resolve(actors)
		if err != nil {
			return nil, 0, err
		}
		issues = append(issues, issue)
	}
	return issues, total, rows.Err()
}

// scanIssueRouteCandidatesV2 reads candidate keys and routes for two-step route_status filtering
// beside a new /api/v2 filter through q, with each candidate's last_event_id where changedAfter
// says the text answers it.
func scanIssueRouteCandidatesV2(ctx context.Context, q queryer, listQuery string, arguments []any, changedAfter bool) ([]v2IssueRouteCandidate, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, err
	}
	return collectIssueRouteCandidatesV2(rows, changedAfter)
}

// collectIssueRouteCandidatesV2 reads every row of rows as a candidate's key and route, and its
// last_event_id where changedAfter says the text answers it, and closes rows.
func collectIssueRouteCandidatesV2(rows pgx.Rows, changedAfter bool) ([]v2IssueRouteCandidate, error) {
	defer rows.Close()
	candidates := []v2IssueRouteCandidate{}
	for rows.Next() {
		var cand v2IssueRouteCandidate
		targets := []any{&cand.key, &cand.route}
		if changedAfter {
			targets = append(targets, &cand.lastEventID)
		}
		if err := rows.Scan(targets...); err != nil {
			return nil, err
		}
		candidates = append(candidates, cand)
	}
	return candidates, rows.Err()
}

// resolveRosterForListing loads the Envoy route roster for a listing of either version that holds
// at least one routed issue, refusing 503 when a judged route_status filter cannot be evaluated.
func (s *server) resolveRosterForListing(w http.ResponseWriter, r *http.Request, routeStatus string) (routeRoster, bool) {
	roster, err := s.readListingRoster(r.Context(), routeStatus)
	if !s.admitListingRoster(w, r, roster, err, routeStatus) {
		return routeRoster{}, false
	}
	return roster, true
}

// readListingRoster reads the roster a listing judges its routes by. A filter for a judged state
// cannot be cut from an answer it could not read, so under one a failed read of the stored answer
// is the database's failure and is answered as one (readRouteRoster), and only a listener that did
// not answer is the listener's; any other listing only shows its routes, and reads every route
// unknown rather than fail (routeRosterOrUnknown).
func (s *server) readListingRoster(ctx context.Context, routeStatus string) (routeRoster, error) {
	if routeStatus != "" && routeStatus != model.RouteUnknown {
		return s.readRouteRoster(ctx)
	}
	return s.routeRosterOrUnknown(ctx), nil
}

// listingRosterJudges reports whether roster, which readListingRoster read with err, judges the
// routes of a listing filtered by routeStatus: it was read, and it is answered where routeStatus is
// a judged state.
func listingRosterJudges(roster routeRoster, err error, routeStatus string) bool {
	return err == nil && (routeStatus == "" || routeStatus == model.RouteUnknown || roster.answered)
}

// admitListingRoster answers whether roster, which readListingRoster read with err, judges the
// listing's routes (listingRosterJudges), and otherwise answers the request's refusal and false.
func (s *server) admitListingRoster(w http.ResponseWriter, r *http.Request, roster routeRoster, err error, routeStatus string) bool {
	switch {
	case listingRosterJudges(roster, err, routeStatus):
		return true
	case err != nil:
		s.writeHandlerError(w, r, err)
		return false
	case roster.reason == model.RouteReasonRefilling:
		// No route can be judged, so a filter for a judged state refuses rather than answer
		// a list that would read as "every route reaches someone" (or "nobody's does").
		writeEnvoyRefilling(w, r, roster.retryAfter)
		return false
	}
	// A read whose own client left while it waited on the shared roster fetch is answered the same
	// 503, but its line says 499: the client's leaving is no fault of the listener's
	// (accesslog.ClosedByClient; readRouteRoster wraps the request's context error).
	accesslog.ClosedByClient(w, roster.err)
	writeError(w, r, apicode.EnvoyUnavailable,
		"the Envoy listener did not answer, so Dispatch cannot tell which routes reach a live session; route_status=unknown lists the routed issues")
	return false
}

// enrichIssueListV2 attaches Envoy route reach to every item where any item is routed.
func (s *server) enrichIssueListV2(w http.ResponseWriter, r *http.Request, items []issueListItemV2) ([]issueListItemV2, bool) {
	if !slices.ContainsFunc(items, func(item issueListItemV2) bool { return item.Route != nil }) {
		return items, true
	}
	roster, ok := s.resolveRosterForListing(w, r, "")
	if !ok {
		return nil, false
	}
	for i := range items {
		items[i].IssueRouteReach = roster.reach(items[i].Route)
	}
	return items, true
}

// v2IssueListRead is one /api/v2 issue-list request with at least one of the list's own filters,
// or a first page with continuation=true of the plain list, as its texts bind it: the set of
// filters its texts are built for, the order it reads (a changed_after read's is always the status
// order, its texts' own being last_event_id's), the parameters $1 to $19 every such text but an
// index key statement binds first (common, issueFilteredListingV2Query's), and what the texts bind
// after or in place of them (projects and statuses for the index key statement).
type v2IssueListRead struct {
	filters v2IssueFilterSet
	order   v2Order
	// continued is the key of the key statement's text of a first page with continuation=true
	// (answerIssueListV2): the index form, the stored form, or the form of the filter terms its
	// filters need (v2IssueFilterTermsOf), or that form's routes form under route_status.
	continued   v2IssueListTextKey
	common      []any
	anchor      string
	keys        []string
	projects    []string
	statuses    []string
	viewer      []byte
	moved       bool
	pinned      bool
	login       string
	routeStatus string
	page        pageQuery
	// noProjectSeen is a changed_after read whose project= names only projects its reader may
	// not see (answerIssueListV2), which answers as a read of a project with no change.
	noProjectSeen bool
}

// text is the builder's text of read's filters, pinned or not, paged or routes, in its order
// (v2IssueListText).
func (read v2IssueListRead) text(routes bool) (string, error) {
	return v2IssueListText(v2IssueListTextKey{filters: read.filters, order: read.order, pinned: read.pinned, routes: routes})
}

// countText is the builder's text of the count of read's filters, pinned or not, which a page that
// holds none of its issues reads (issueFilteredCountV2Query), with the routes text's parameters.
func (read v2IssueListRead) countText() (string, error) {
	return v2IssueListText(v2IssueListTextKey{filters: read.filters, pinned: read.pinned, count: true})
}

// arguments are the parameters of read's paged or routes text: common, then the anchor, the keys,
// a changed_after read's cursor and horizon, the pinned login, and the page: limit and offset, or
// under changed_after the limit alone; a routes text takes no page.
func (read v2IssueListRead) arguments(routes bool, cursor, horizon int64) []any {
	arguments := slices.Grow(slices.Clone(read.common), 6)
	if read.filters.Ancestor {
		arguments = append(arguments, read.anchor)
	}
	if read.filters.Key {
		arguments = append(arguments, read.keys)
	}
	if read.filters.ChangedAfter {
		arguments = append(arguments, cursor, horizon)
	}
	if read.pinned {
		arguments = append(arguments, read.login)
	}
	switch {
	case routes:
	case read.filters.ChangedAfter:
		arguments = append(arguments, read.page.Limit)
	default:
		arguments = append(arguments, read.page.Limit, read.page.Offset)
	}
	return arguments
}

// indexContinuedArguments are the parameters of the index form of a first page's key statement
// (issuePlainIndexContinuedV2Query): projects ($1), statuses ($2), viewer ($3), the page's limit
// ($4) and row's five continuation parameters ($5 to $9).
func (read v2IssueListRead) indexContinuedArguments(row issueContinuationRow) []any {
	return append([]any{read.projects, read.statuses, read.viewer, read.page.Limit}, row.arguments()...)
}

// examinedArguments are the parameters of read's examined text (issueChangedAfterExaminedV2Query).
func (read v2IssueListRead) examinedArguments(cursor, horizon int64) []any {
	arguments := make([]any, 0, 6)
	if read.filters.Ancestor {
		arguments = append(arguments, read.anchor)
	}
	arguments = append(arguments, read.viewer)
	if read.filters.Key {
		arguments = append(arguments, read.keys)
	}
	if read.filters.ProjectScan {
		arguments = append(arguments, read.projects)
	}
	return append(arguments, cursor, horizon)
}

// readPageSummaries reads, through q, the summaries of pageKeys alone, which a read has already
// chosen under every filter and the reader's access, viewer: the plain page's keys
// (answerPlainIssueListV2), and the page a route_status read keeps (readRouteStatusSummaries). It
// reads them through the key-set text, whose summary reads each relation by the page's keys
// (issueKeyedSummaryTerms), in order, the order the page was chosen in; that text holds the access
// clause again, so every statement enforces it. moved asks for each item's move (moved=true). A
// first page with continuation=true reads its items by the keys its key statement answered
// (readContinuedFirstPage), and a later page its kept keys (answerLaterIssueListV2), each through
// it, and puts them back in the kept order (inKeptOrder).
func readPageSummaries(ctx context.Context, q queryer, viewer []byte, moved bool, pageKeys []string, order v2Order) ([]issueListItemV2, error) {
	text, err := v2IssueListText(v2IssueListTextKey{filters: v2IssueFilterSet{Key: true}, order: order})
	if err != nil {
		return nil, err
	}
	arguments := []any{
		[]string{}, []string{}, "",
		(*time.Time)(nil), []string{}, false,
		[]int16{}, false,
		(*time.Time)(nil), (*time.Time)(nil),
		[]string{}, false, false,
		moved, false, "", "",
		(*time.Time)(nil),
		viewer,
		pageKeys,
		len(pageKeys), 0,
	}
	items, _, err := scanIssuePageV2(ctx, q, text, arguments)
	return items, err
}

// readRouteStatusSummaries reads through tx, the transaction in which a route_status read chose
// listed, the summaries of listed's keys alone (readPageSummaries), so the page answers the
// snapshot its candidates were read in.
func (s *server) readRouteStatusSummaries(ctx context.Context, tx pgx.Tx, listed []v2IssueRouteCandidate, viewer []byte, moved bool, order v2Order) ([]issueListItemV2, error) {
	keys := make([]string, len(listed))
	for index, candidate := range listed {
		keys[index] = candidate.key
	}
	if s.routeStatusBeforeSummaries != nil {
		s.routeStatusBeforeSummaries()
	}
	return readPageSummaries(ctx, tx, viewer, moved, keys, order)
}

// routedCandidate reports whether candidate has a route, which only a roster can judge.
func routedCandidate(candidate v2IssueRouteCandidate) bool { return candidate.route != nil }

// keptRouteCandidates keeps, in their order, the candidates whose route stands in routeStatus by
// roster's reach, at most limit of them where limit is above 0.
func keptRouteCandidates(candidates []v2IssueRouteCandidate, roster routeRoster, routeStatus string, limit int) []v2IssueRouteCandidate {
	kept := make([]v2IssueRouteCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if limit > 0 && len(kept) == limit {
			break
		}
		reach := roster.reach(candidate.route)
		if reach.RouteStatus != nil && *reach.RouteStatus == routeStatus {
			kept = append(kept, candidate)
		}
	}
	return kept
}

// routeCandidateKeys are the keys of candidates, in their order.
func routeCandidateKeys(candidates []v2IssueRouteCandidate) []string {
	keys := make([]string, len(candidates))
	for index, candidate := range candidates {
		keys[index] = candidate.key
	}
	return keys
}

// readRouteStatusPage reads the page of a /api/v2 issue-list read filtered by routeStatus, with
// each item's reach from the roster that judged it; false means it has answered the request's error
// or refusal. The roster comes first, outside any transaction: it is the listener's state, not a
// row a snapshot holds, and a read of its stored answer inside a transaction would take a second
// connection of the pool while the transaction holds one (store.ErrNestedAcquire). A handler that
// read the roster already passes it as fetched, with that read's error. Then one transaction of
// inSnapshot reads the candidates (candidatesOf: the key and the route of every issue the other
// filters and the reader's access keep), and page cuts the page from them, reads its summaries
// alone (readRouteStatusSummaries) and keeps what the family's answer holds, so the whole answer
// reads one snapshot.
//
// The roster is judged as resolveRosterForListing judges it only where a candidate has a route: a
// roster that cannot judge a judged routeStatus refuses the read (admitListingRoster) once the
// transaction has ended, and a read whose candidates are all unrouted is answered without it. A
// read whose client left while its read of the roster waited is refused at once, with no
// transaction: nobody reads the answer, and its line says the client left
// (accesslog.ClosedByClient).
func (s *server) readRouteStatusPage(
	w http.ResponseWriter, r *http.Request, routeStatus string, fetched *routeRoster, fetchErr error,
	inSnapshot func(ctx context.Context, read func(tx pgx.Tx) error) error,
	candidatesOf func(tx pgx.Tx) ([]v2IssueRouteCandidate, error),
	page func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster routeRoster) ([]issueListItemV2, error),
) ([]issueListItemV2, bool) {
	ctx := r.Context()
	var roster routeRoster
	var rosterErr error
	if fetched != nil {
		roster, rosterErr = *fetched, fetchErr
	} else {
		roster, rosterErr = s.readListingRoster(ctx, routeStatus)
	}
	judges := listingRosterJudges(roster, rosterErr, routeStatus)
	if !judges && ctx.Err() != nil {
		s.admitListingRoster(w, r, roster, rosterErr, routeStatus)
		return nil, false
	}
	var items []issueListItemV2
	unjudged := false
	err := inSnapshot(ctx, func(tx pgx.Tx) error {
		candidates, err := candidatesOf(tx)
		if err != nil {
			return err
		}
		if !judges && slices.ContainsFunc(candidates, routedCandidate) {
			unjudged = true
			return nil
		}
		items, err = page(tx, candidates, roster)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	if unjudged {
		s.admitListingRoster(w, r, roster, rosterErr, routeStatus)
		return nil, false
	}
	for i := range items {
		items[i].IssueRouteReach = roster.reach(items[i].Route)
	}
	return items, true
}

// answerFilteredIssueListV2 runs a /api/v2 issue-list read with at least one new starting filter
// (ancestor=, key=, or ref= resolved to a key set) and no changed_after. Without route_status it
// reads its page, whose rows carry the total, and for a page past offset 0 that holds no issue
// its count, in one snapshot (readOneSnapshot): an empty first page counts 0, as limit is at least
// 1. With route_status (readRouteStatusPage) it keeps the candidates whose route stands in
// read.routeStatus (keptRouteCandidates) and takes the total and the page from what it kept, so its
// total counts the issues its page is cut from.
func (s *server) answerFilteredIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead) {
	ctx := r.Context()
	if read.routeStatus == "" {
		var items []issueListItemV2
		var total int
		err := pgx.BeginTxFunc(ctx, s.deps.Store.Pool, readOneSnapshot, func(tx pgx.Tx) error {
			text, err := read.text(false)
			if err != nil {
				return err
			}
			if items, total, err = scanIssuePageV2(ctx, tx, text, read.arguments(false, 0, 0)); err != nil || len(items) > 0 || read.page.Offset == 0 {
				return err
			}
			countText, err := read.countText()
			if err != nil {
				return err
			}
			return tx.QueryRow(ctx, countText, read.arguments(true, 0, 0)...).Scan(&total)
		})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		items, ok := s.enrichIssueListV2(w, r, items)
		if !ok {
			return
		}
		s.writeIssueListPageV2(w, r, newIssueListPageV2(items, total, read.page))
		return
	}

	var total int
	items, ok := s.readRouteStatusPage(w, r, read.routeStatus, nil, nil, s.inReadSnapshot,
		func(tx pgx.Tx) ([]v2IssueRouteCandidate, error) {
			routesText, err := read.text(true)
			if err != nil {
				return nil, err
			}
			return scanIssueRouteCandidatesV2(ctx, tx, routesText, read.arguments(true, 0, 0), false)
		},
		func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster routeRoster) ([]issueListItemV2, error) {
			kept := keptRouteCandidates(candidates, roster, read.routeStatus, 0)
			total = len(kept)
			listed := pageOf(kept, read.page).Items
			if len(listed) == 0 {
				return nil, nil
			}
			return s.readRouteStatusSummaries(ctx, tx, listed, read.viewer, read.moved, read.order)
		})
	if !ok {
		return
	}
	s.writeIssueListPageV2(w, r, newIssueListPageV2(items, total, read.page))
}

// readOneSnapshot are the options of a /api/v2 issue list's transaction, `repeatable read, read
// only`, so every statement of the read sees one snapshot.
var readOneSnapshot = pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}

// inReadSnapshot runs read in one transaction of readOneSnapshot: the transaction of a filtered or
// changed_after route_status read (readRouteStatusPage).
func (s *server) inReadSnapshot(ctx context.Context, read func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.deps.Store.Pool, readOneSnapshot, read)
}

// plainReadWorkMem is the work_mem of a plain /api/v2 read's transaction (inPlainReadSnapshot). It
// must hold in hash_mem, work_mem times hash_mem_multiplier, every key set the read's texts test an
// issue against by `in` or `not in` inside a disjunction: priority_keys or priority_drop, advancing
// and advances_originating of the stored texts, and priority_inherited, priority_none and advancing
// of the walking terms. Postgres hashes such a subplan only while the set's estimated rows, at
// their width, fit there, and otherwise reads the set again for each issue it tests. No priority
// set holds more than the stored rows of issue_resolved: on Production's corpus an estimate of
// 37,036 rows of 32 bytes, 1.19 MB, which grows with the issues to 11.1 MB at 163,710
// (issuelistseed.Tenfold). A read hashes about that many only where Postgres holds no statistics
// of issue_resolved, since prioritySideDrops otherwise reads the smaller side. advancing for
// advances=none is 0.64 MB on Production's corpus and 5.7 MB at 163,710. 32 MB holds the largest
// about three times over at a hash_mem_multiplier of 1; a reading at the size the list must answer
// at is what resizes it. It bounds each sort and hash of the read, each of which holds no more
// than the read's own rows, not the read as a whole.
// TestPriorityAndAdvancesReadEachKeySetOnceNotOncePerIssue holds it at ten times the data.
const plainReadWorkMem = "32MB"

// inPlainReadSnapshot runs read in one transaction of readOneSnapshot whose statements Postgres
// plans for their own values (plan_cache_mode = force_custom_plan, local to the transaction),
// whatever plan_cache_mode the connection runs: the transaction of a plain /api/v2 read
// (answerPlainIssueListV2, answerPlainRouteStatusListV2). Its texts carry an arm for each filter
// the list takes, and only a plan made for the request's values folds away the arms of the filters
// it does not name; a generic plan tests every arm on every issue it scans and reads each scanned
// issue's heap tuple for the columns those arms name. On Tenfold the count of open=true took 121 ms
// on its custom plan and 166 ms on the generic one, the keys of open=true's first page 3 and
// 204 ms, and the generic plans of a deep page of priority= or advances= 316 to 691 ms, where
// planning a filter text took about 4 ms and the page's summaries about 13.
// TestNoListingRequestReadsMoreOnTheGenericPlan holds the setting: on a connection that forces the
// generic plan, these reads still run plans made for their values. Its work_mem is
// plainReadWorkMem, local to the transaction too.
func (s *server) inPlainReadSnapshot(ctx context.Context, read func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.deps.Store.Pool, readOneSnapshot, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('plan_cache_mode', 'force_custom_plan', true), set_config('work_mem', '`+plainReadWorkMem+`', true)`); err != nil {
			return err
		}
		return read(tx)
	})
}

// v2PlainRead is one /api/v2 issue-list request with none of ancestor=, key= and changed_after=, as
// its texts bind it (issuePlainListingV2Query): the texts it reads (texts, whose
// filters.ProjectScan, order, pinned, index, stored, counted, everyProject and routed it sets, each
// read choosing its count or its routes), the parameters $1 to $19 every text but an index text
// binds first (common), and what the texts bind after or in place of them. A routed read cuts
// route_status in SQL against listed, the roster it read before its statements, whose argument
// (roster, routeStatusArgumentOf) its keys and its count, or its routes, bind last, and fills each
// row's reach from that roster. An unpinned route_status read keeps the roster it read (fetched)
// and that read's error (fetchErr), which a read the roster cannot cut judges its candidates by.
type v2PlainRead struct {
	texts       v2IssueListTextKey
	common      []any
	projects    []string
	statuses    []string
	viewer      []byte
	login       string
	moved       bool
	routeStatus string
	page        pageQuery
	listed      *routeRoster
	roster      []byte
	fetched     *routeRoster
	fetchErr    error
}

// text is the builder's text of read's count, of its routes, or with neither of its keys
// (v2IssueListText). The count of keys counted beside their page is the plain count
// (issuePlainListingV2Query), and every count and routes text is written over the projects named,
// the count in the status order.
func (read v2PlainRead) text(count, routes bool) (string, error) {
	key := read.texts
	key.count, key.routes = count, routes
	if count || routes {
		key.everyProject = false
	}
	if count {
		key.counted, key.order = false, v2OrderStatus
	}
	return v2IssueListText(key)
}

// arguments are the parameters of read's keys (page), count or routes text: an index text's
// projects, statuses and viewer, any other's common and the pinned login, then the keys' limit and
// offset, then a routed read's roster.
func (read v2PlainRead) arguments(page bool) []any {
	var arguments []any
	if read.texts.index {
		arguments = []any{read.projects, read.statuses, read.viewer}
	} else {
		arguments = slices.Grow(slices.Clone(read.common), 4)
		if read.texts.pinned {
			arguments = append(arguments, read.login)
		}
	}
	if page {
		arguments = append(arguments, read.page.Limit, read.page.Offset)
	}
	if read.texts.routed {
		arguments = append(arguments, read.roster)
	}
	return arguments
}

// answerPlainIssueListV2 answers a /api/v2 issue-list request with none of ancestor=, key= and
// changed_after= in one transaction of inPlainReadSnapshot, so its reads see one snapshot and its
// total counts the issues its page is cut from (R7 of dispatch://INFRA-7548). It reads the page's
// keys in its order, through issues_list_order, or issues_project_list_order for one project (or
// that order's index, issuePlainRankListingV2Query), stopping at the page's offset and limit; then
// their count, which reads no summary and no component; then the summaries of the page's keys
// alone (readPageSummaries). Keys counted beside their page (read.texts.counted) carry the count
// on each row, and only a page that holds no issue, such as one past the end, reads the count
// apart. Its route reach is the roster's, read after the transaction where an item is routed
// (enrichIssueListV2), or for a routed read the roster that judged its route_status. Any other
// route_status request is answerPlainRouteStatusListV2's.
func (s *server) answerPlainIssueListV2(w http.ResponseWriter, r *http.Request, read v2PlainRead) {
	if read.routeStatus != "" {
		s.answerPlainRouteStatusListV2(w, r, read)
		return
	}
	ctx := r.Context()
	var items []issueListItemV2
	var total int
	err := s.inPlainReadSnapshot(ctx, func(tx pgx.Tx) error {
		keysText, err := read.text(false, false)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, keysText, read.arguments(true)...)
		if err != nil {
			return err
		}
		var keys []string
		if read.texts.counted {
			keys, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
				var key string
				err := row.Scan(&key, &total)
				return key, err
			})
		} else {
			keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			return err
		}
		if !read.texts.counted || len(keys) == 0 {
			countText, err := read.text(true, false)
			if err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, countText, read.arguments(false)...).Scan(&total); err != nil {
				return err
			}
		}
		if len(keys) == 0 {
			return nil
		}
		items, err = readPageSummaries(ctx, tx, read.viewer, read.moved, keys, read.texts.order)
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if read.listed != nil {
		for i := range items {
			items[i].IssueRouteReach = read.listed.reach(items[i].Route)
		}
	} else {
		var ok bool
		if items, ok = s.enrichIssueListV2(w, r, items); !ok {
			return
		}
	}
	s.writeIssueListPageV2(w, r, newIssueListPageV2(items, total, read.page))
}

// answerPlainRouteStatusListV2 answers a plain /api/v2 issue-list request with route_status in one
// transaction of inPlainReadSnapshot (readRouteStatusPage): its candidates come in the list's
// order with no summary (the routes text), and it takes the total and the page from those whose
// route stands in read.routeStatus (keptRouteCandidates). A routed read's routes text cuts
// route_status in SQL against the roster the handler read before it (read.fetched), so its
// candidates are the kept issues alone; an unpinned read the roster cannot cut judges its
// candidates by that same read, and a pinned read reads the roster itself.
func (s *server) answerPlainRouteStatusListV2(w http.ResponseWriter, r *http.Request, read v2PlainRead) {
	ctx := r.Context()
	var total int
	items, ok := s.readRouteStatusPage(w, r, read.routeStatus, read.fetched, read.fetchErr, s.inPlainReadSnapshot,
		func(tx pgx.Tx) ([]v2IssueRouteCandidate, error) {
			routesText, err := read.text(false, true)
			if err != nil {
				return nil, err
			}
			return scanIssueRouteCandidatesV2(ctx, tx, routesText, read.arguments(false), false)
		},
		func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster routeRoster) ([]issueListItemV2, error) {
			kept := candidates
			if !read.texts.routed {
				kept = keptRouteCandidates(candidates, roster, read.routeStatus, 0)
			}
			total = len(kept)
			listed := pageOf(kept, read.page).Items
			if len(listed) == 0 {
				return nil, nil
			}
			return s.readRouteStatusSummaries(ctx, tx, listed, read.viewer, read.moved, read.texts.order)
		})
	if !ok {
		return
	}
	s.writeIssueListPageV2(w, r, newIssueListPageV2(items, total, read.page))
}

// changedAfterCursor is a changed_after page's cursor members where its page did not fill, from
// the count of the issues the read examined and their largest last_event_id
// (issueChangedAfterExaminedV2Query): complete, through the horizon, where the read ran out of
// issues at or below the horizon before it examined changedAfterExamined, or where the largest it
// examined is the horizon's own; otherwise not complete, through the largest it examined.
func changedAfterCursor(examined, largest, horizon int64) (through int64, complete bool) {
	if examined < changedAfterExamined || largest >= horizon {
		return horizon, true
	}
	return largest, false
}

// writeChangedAfterPageV2 answers a changed_after page (newChangedAfterPageV2) through
// writeIssueListPageV2 and, while it is not complete, adds Link: <its next target>; rel="next"
// (changedAfterNextLink) with Header().Add, so a Link value another layer set stays beside it.
func (s *server) writeChangedAfterPageV2(w http.ResponseWriter, r *http.Request, items []issueListItemV2, query pageQuery, through int64, complete bool) {
	if !complete {
		w.Header().Add("Link", changedAfterNextLink(r, through))
	}
	s.writeIssueListPageV2(w, r, newChangedAfterPageV2(items, query, through, complete))
}

// answerChangedAfterIssueListV2 runs a changed_after read from cursor (the cursor's contract,
// spec v8 to v11). It reads the commit-safe horizon H first (sinceHorizon, waiting at most
// changedAfterSinceWait for the event writes open at its start), so no statement examines an
// issue above it, and answers a cursor at or above H, a key set left empty, or a project= of no
// project the reader may see, with no item, changed_through H and changed_complete true. The page
// statement and, where the page did not fill, the examined count run in one `repeatable read,
// read only` transaction, so both read one snapshot. A page that filled answers its last item's
// last_event_id as changed_through, complete only when that is H; any other answers
// changedAfterCursor. total is null: a count would read each issue changed after the cursor.
// A page that is not complete links its next cursor (writeChangedAfterPageV2), and writes no
// continuation: a changed_after read keeps its own cursor (dispatch://INFRA-7641/spec R1).
//
// With route_status (readRouteStatusPage), the roster is read after the horizon. The candidates
// are those of the examined that the other filters and the reader's access keep, each with its
// last_event_id; the first page of them whose route stands in read.routeStatus is kept
// (keptRouteCandidates), the examined count runs where they do not fill the page, and the items
// are answered in the candidates' order, changedAfterOrderOf's. So changed_through and each item's
// last_event_id read the snapshot the candidates were cut from below H.
func (s *server) answerChangedAfterIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead, cursor int64) {
	ctx := r.Context()
	horizon, err := s.sinceHorizon(ctx, changedAfterSinceWait)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if cursor >= horizon || (read.filters.Key && len(read.keys) == 0) || read.noProjectSeen {
		s.writeChangedAfterPageV2(w, r, nil, read.page, horizon, true)
		return
	}
	if !read.filters.Ancestor && !read.filters.Key && len(read.projects) == 1 {
		read.filters.ProjectScan = true
	}
	examinedText, err := v2IssueListText(v2IssueListTextKey{filters: read.filters, examined: true})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	readExamined := func(tx pgx.Tx) (through int64, complete bool, err error) {
		var examined, largest int64
		if err := tx.QueryRow(ctx, examinedText, read.examinedArguments(cursor, horizon)...).Scan(&examined, &largest); err != nil {
			return 0, false, err
		}
		through, complete = changedAfterCursor(examined, largest, horizon)
		return through, complete, nil
	}

	if read.routeStatus == "" {
		var items []issueListItemV2
		var through int64
		var complete bool
		err := pgx.BeginTxFunc(ctx, s.deps.Store.Pool, readOneSnapshot, func(tx pgx.Tx) error {
			text, err := read.text(false)
			if err != nil {
				return err
			}
			if items, err = scanIssueSummariesV2(ctx, tx, text, read.arguments(false, cursor, horizon)); err != nil {
				return err
			}
			if len(items) == read.page.Limit {
				through = *items[len(items)-1].LastEventID
				complete = through >= horizon
				return nil
			}
			through, complete, err = readExamined(tx)
			return err
		})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		items, ok := s.enrichIssueListV2(w, r, items)
		if !ok {
			return
		}
		s.writeChangedAfterPageV2(w, r, items, read.page, through, complete)
		return
	}

	var through int64
	var complete bool
	items, ok := s.readRouteStatusPage(w, r, read.routeStatus, nil, nil, s.inReadSnapshot,
		func(tx pgx.Tx) ([]v2IssueRouteCandidate, error) {
			routesText, err := read.text(true)
			if err != nil {
				return nil, err
			}
			return scanIssueRouteCandidatesV2(ctx, tx, routesText, read.arguments(true, cursor, horizon), true)
		},
		func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster routeRoster) ([]issueListItemV2, error) {
			kept := keptRouteCandidates(candidates, roster, read.routeStatus, read.page.Limit)
			var err error
			if len(kept) == read.page.Limit {
				through = kept[len(kept)-1].lastEventID
				complete = through >= horizon
			} else if through, complete, err = readExamined(tx); err != nil {
				return nil, err
			}
			if len(kept) == 0 {
				return nil, nil
			}
			items, err := s.readRouteStatusSummaries(ctx, tx, kept, read.viewer, read.moved, v2OrderStatus)
			if err != nil {
				return nil, err
			}
			position := make(map[string]int, len(kept))
			for index, candidate := range kept {
				position[candidate.key] = index
			}
			slices.SortFunc(items, func(a, b issueListItemV2) int { return position[a.Key] - position[b.Key] })
			return items, nil
		})
	if !ok {
		return
	}
	s.writeChangedAfterPageV2(w, r, items, read.page, through, complete)
}

// checkV2KeyBound enforces the raw-occurrence bound on repeated `key=` parameters.
func checkV2KeyBound(raw []string) error {
	if len(raw) > contracts.MaxIssuePageLimit {
		return errorf(apicode.InvalidQuery, "key names %d issues; it names at most %d", len(raw), contracts.MaxIssuePageLimit)
	}
	return nil
}
