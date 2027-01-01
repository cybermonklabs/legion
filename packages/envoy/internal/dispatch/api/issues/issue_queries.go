package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/issuelist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/issuetree"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/prioritystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

type ListingText struct {
	keys, page, count, needsRoster string
}

type listingTextPair struct {
	every, pinned ListingText
}

func (texts listingTextPair) pick(pinned bool) ListingText {
	if pinned {
		return texts.pinned
	}
	return texts.every
}

type listingTexts struct {
	now, routed       listingTextPair
	atCut, pagedAtCut string
}

var (
	listingTextsV1, listingTextsV1Limited       = listingTextsV1Of(issueListProjectFilter, false), listingTextsV1Of(issueListProjectFilter, true)
	listingProjectsV1, listingProjectsV1Limited = listingTextsV1Of(core.IssueListProjectsFilter, false), listingTextsV1Of(core.IssueListProjectsFilter, true)
)

func listingTextsV1Of(projectFilter string, limited bool) listingTexts {
	return listingTextsOf(projectFilter, IssueListOrder, func(filters string) string { return filters }, limited)
}

func textsForViewer[T any](ctx context.Context, everyRow, limited T) (texts T, viewerArgument []any) {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return everyRow, nil
	}
	return limited, []any{string(access.VisibilityArgument(viewer))}
}

func listingTextsOf(projectFilter, order string, pageFilters func(filters string) string, limited bool) listingTexts {
	parameters, childSeen := issueListFiltersParameters, ""
	in := func(filters string) string { return strings.Replace(filters, issueListProjectFilter, projectFilter, 1) }
	if limited {
		parameters++
		viewer, every := "$"+strconv.Itoa(parameters), in
		childSeen = issuekit.IssueChildSeen(viewer)
		in = func(filters string) string {
			return replaceTerm(every(filters), issueListParentFilter, issueListParentFilterLimited(viewer)) +
				"\n\t\t  and " + access.ProjectClause("i.project_key", viewer)
		}
	}
	filters, filtersAtCut := in(issueListStoredFilters), in(issueListFiltersAtCut)
	pinnedJoin := IssuePinnedJoin("$" + strconv.Itoa(parameters+1))
	text := func(filters, pinnedJoin string, parameters int) ListingText {
		return listingTextOf(filters, pageFilters(filters), pinnedJoin, order, parameters)
	}
	routed := func(pinnedJoin string, parameter int) ListingText {
		return text(filters+"\n\t\t  and "+RouteStatusPredicate(parameter), pinnedJoin, parameter)
	}
	return listingTexts{
		now: listingTextPair{
			every:  text(filters, "", parameters),
			pinned: text(filters, pinnedJoin, parameters+1),
		},
		routed: listingTextPair{
			every:  routed("", parameters+1),
			pinned: routed(pinnedJoin, parameters+2),
		},
		atCut:      listingQueryAtCut(filtersAtCut, projectFilter, childSeen, order, parameters, false),
		pagedAtCut: listingQueryAtCut(filtersAtCut, projectFilter, childSeen, order, parameters, true),
	}
}

func replaceTerm(statement, term, limited string) string {
	if strings.Count(statement, term) != 1 {
		panic("api: a listing for a caller who may not see every issue does not hold once the term it narrows: " + term)
	}
	return strings.Replace(statement, term, limited, 1)
}

func listingTextOf(filters, pageFilters, pinnedJoin, order string, parameters int) ListingText {
	read := func(columns, filters string) string {
		return `with recursive ` + issueAdvancesFilterTermsStored + `
	select ` + columns + `
	from issues i` + pinnedJoin + `
	` + filters + IssueMovedTypeGuard
	}
	ordered := `
	order by ` + order
	param := NextParameters(parameters)
	return ListingText{
		keys: read(`i.key`, filters) + ordered,
		page: read(`i.key`, pageFilters) + ordered + `
	limit ` + param() + ` offset ` + param(),
		count: read(`count(*)`, filters),
		needsRoster: `select exists (` + read(`1`, filters+`
		  and (i.route is not null or i.claimed_by->>'kind' = 'session')`) + `)`,
	}
}

func listingQueryAtCut(filters, projectFilter, childSeen, order string, parameters int, paged bool) string {
	param := NextParameters(parameters)
	cut := param() + `::timestamptz`
	rows := asof.IssueRowsAtCut(cut, listingChangedAtCut)
	listed, pageTerms, inPage, total := "matched", "", "", ""
	if paged {
		listed, inPage = "listed", `, listed.in_page`
		total = "(select count(*) from matched) as total, i.in_page,\n\t       "
		pageTerms = fmt.Sprintf(`, page as (
		select i.key from matched i
		order by %s
		limit %s offset %s
	), listed as (
		select p.key, true as in_page from page p
		union all
		select (select m.key from matched m limit 1), false where not exists (select 1 from page)
	)`, order, param(), param())
	}
	reads := listingReadsAtCut
	return `with recursive ` + reads.filterTerms + `, ` + listingChangedTermAtCut(cut, projectFilter, `$4::timestamptz is not null`, listingClosedAskedAtCut) + `, ` + issuePriorityFilterTermsAtCut(rows, cut, projectFilter) + `, matched as (
		select i.key, i.status, i.rank, i.created_at
		from ` + rows + ` i
		` + filters + `
	)` + pageTerms + `, built as (
		select ` + issueListRowColumns + inPage + `
		from ` + listed + ` cross join lateral (select one.* from issues one where one.key = ` + listed + `.key offset 0) i
	), subjects as (
		select key from built
	), ` + reads.walk + reads.advancesTerms + `, ` + reads.valueTerms + `
	select ` + total + IssueSummaryColumns(issuekit.IssueAdvancesColumns, reads.values) + `
	from built i
	` + issueSummaryJoins(reads.values, issuekit.IssueProgressLateralOf(true, childSeen), IssueMovedJoin) + `
	order by ` + order + `
`
}

var listingValuesWalked = ListingValues{
	Parent:          `i.parent_key`,
	PriorityColumns: refs.IssuePriorityColumns,
	RepoColumns:     refs.IssueRepoColumns,
	RankRevision:    store.StoredIssueRankRevision("i.key"),
	Joins: core.IssueComponentsJoin + `
	` + refs.IssueRepoJoin + `
	` + refs.IssuePriorityJoin,
}

type listingReads struct {
	filterTerms, advancesTerms, walk, valueTerms string
	values                                       ListingValues
}

const listingChainAtCut = "subjects_chain"

var listingReadsAtCut = listingReads{
	filterTerms:   issuekit.PrioritiesLiveAtCutTerm + `, ` + issueAdvancesFilterTermsAtCut,
	advancesTerms: issueAdvancesTermsOn(listingChainAtCut, issuekit.IssueAdvancesLiveAtCut),
	walk:          refs.IssueChainTermByKey(listingChainAtCut, "built i", nil) + `, `,
	valueTerms: issueComponentsTermsAtCutOn(listingChainAtCut) + `, ` + refs.IssueRepoTermsOn(listingChainAtCut) + `, ` +
		refs.IssuePriorityTermsOn(listingChainAtCut),
	values: listingValuesWalked,
}

const issueListRowColumns = `i.key, i.project_key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
		       i.repo, i.due_date, i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at,
		       i.claimed_by, i.claimed_at, i.tasks_done, i.tasks_total, i.closed_at`

const issueListFilters = `where ` + issueListProjectFilter + issueListFilterTerms

var issueListStoredFilters = strings.Replace(issueListFilters, IssueListPriorityFilter, issueListPriorityFilterStored, 1)

var issueListFiltersAtCut = strings.Replace(issueListFilters, IssueListOpenFilter, issueListOpenFilterAtCut, 1)

const issueListFiltersParameters = 17

const issueListFilterTerms = `
		  and ` + IssueListStatusFilter + `
		  and ` + issueListParentFilter + IssueListFilterTermsAfterParent

const (
	issueListPriorityFilterStored = `((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or exists (select 1 from issue_resolved r where r.issue_key = i.key and ` + PriorityResolvedAskedV2 + `))`
)

const (
	issueListProjectFilter = `($1 = '' or i.project_key = $1)`

	issueListOpenFilterAtCut = `(not $6::boolean or i.open)`
)

const (
	issueListParentFilter = `($3 = '' or i.parent_key = $3)`
)

func issueListParentFilterLimited(viewer string) string {
	return `($3 = '' or (i.parent_key = $3 and ` + access.ProjectClause(access.KeyProjectSQL("$3"), viewer) + `))`
}

func issueAdvancesTermsOn(chain, live string) string {
	return prioritystore.AdvancesTermsJoining(prioritystore.AdvancesChainOf(chain), live)
}

var issueAdvancesFilterTermsAtCut = IssueAdvancesFilterTermsWalking(`priorities_live_at_cut n on n.id = newest.to_id`, true, nil)

var issueAdvancesFilterTermsStored = `advances_originating as (
		select m.issue_key as key, bool_or(m.priority_id = any($11::text[])) as named
		from priority_members m
		` + PriorityMembersLive + `
		where $15::boolean and not $13::boolean and m.own and not m.inherited and m.priority_id = any($11::text[])
		group by m.issue_key
		union all
		select m.issue_key, bool_or(m.priority_id = any($11::text[]))
		from priority_members m
		` + PriorityMembersLive + `
		where $15::boolean and $13::boolean and m.own and not m.inherited
		group by m.issue_key
	), advancing as (
		select m.issue_key as key, true as named
		from priority_members m
		` + PriorityMembersLive + `
		where not $15::boolean and cardinality($11::text[]) > 0 and m.priority_id = any($11::text[])
		union all
		select m.issue_key, false
		from priority_members m
		` + PriorityMembersLive + `
		where not $15::boolean and ($12::boolean or $13::boolean) and m.priority_id <> all($11::text[])
	)`

const listingChangedAtCut = "changed_issues"

const listingClosedAskedAtCut = `($9::timestamptz is not null or $10::timestamptz is not null)`

func listingChangedTermAtCut(cut, projectFilter, updatedAsked, closedAsked string) string {
	const byPriority = `(cardinality($7::smallint[]) > 0 or $8::boolean)`
	return listingChangedAtCut + ` as materialized (
		select i.key, i.project_key, i.status, i.rank, i.created_at,
		       case when $5::text[] <> '{}' then i.labels else '{}' end as labels,
		       case when ` + byPriority + ` then i.priority end as priority,
		       case when ` + byPriority + ` or $3 <> '' then i.parent_key end as parent_key,
		       case when ` + updatedAsked + ` then i.updated_at end as updated_at,
		       case when $6::boolean then i.closed_at is null end as open,
		       case when ` + closedAsked + ` then i.closed_at end as closed_at
		from issues i
		where ` + asof.IssuesChangedAfter("i", cut) + ` and ` + projectFilter + `
	)`
}

func issuePriorityFilterTermsAtCut(rows, cut, projectFilter string) string {
	return `priority_candidates as (
		select i.key, i.parent_key, i.priority from ` + rows + ` i
		where (cardinality($7::smallint[]) > 0 or $8::boolean) and i.priority is null
		  and ` + projectFilter + ` and ` + issueListOpenFilterAtCut + `
	), ` + refs.IssuePriorityTermsOverRows("priority_candidates", "priority_inherited",
		`join public.issues present_parent on present_parent.key = c.parent_key`+
			asof.IssueThen("present_parent", cut, "p", "key", "parent_key", "priority")) + `, priority_none as (
		select s.key from priority_candidates s
		where $8::boolean and not exists (select 1 from priority_inherited p where p.key = s.key)
	)`
}

const issueSummaryPrimaryArtifactJoin = `left join lateral (
		select a.id::text as id
		from artifacts a
		where a.issue_key = i.key and a.is_primary
		limit 1
	) spec on true`

func issueSummaryJoins(values ListingValues, progress, moved string) string {
	return issueSubjectsJoins + `
	` + progress + `
	` + IssueListAdvancesJoin + `
	` + values.Joins + `
	` + moved
}

var issueSubjectsJoins = `left join (
		select l.issue_key, array_agg(l.target_key order by l.target_key) as keys
		from issue_links l
		where l.kind = 'blocked_by' and l.issue_key in (select key from subjects)
		group by l.issue_key
	) blockers on blockers.issue_key = i.key
	` + issueSummaryPrimaryArtifactJoin + `
	left join lateral (
		select count(*) as total
		from ` + askrows.Unchecked(askrows.IssueKey, askrows.RowOpen) + ` a
		where a.issue_key = i.key and a.row_open
	) open_asks on true`

func (s *Server) listIssues(w http.ResponseWriter, r *http.Request) {
	core.DeclareReadBoundAtCut(w, r, issueListingAtCutReadBound)
	if refuseListingFilterAtCut(w, r) {
		return
	}
	query := r.URL.Query()
	order := strings.TrimSpace(query.Get("order"))
	if order != "" && order != issuelist.SortStatus && order != issuelist.SortRank {
		core.WriteError(w, r, apicode.InvalidQuery, "order must be status or rank")
		return
	}
	page, pageErr := parseIssuePage(query)
	cut, atCut := asof.CutFrom(r.Context())
	streamed := pageErr == nil && page == nil && !atCut
	pinned := query.Get("pinned") == "true"
	login := ""
	if pinned {
		if streamed {
			httpanswer.DeclareReadBound(w, s.IssueStreamReadBound())
		}
		actor, ok := s.ActingPersonWithCredential(w, r)
		if !ok {
			return
		}
		login = actor.ID
	}
	projects := core.ParseRepeatedIssueFilter(query["project"])
	statuses := ParseStatusFilter(query["status"])
	parent := strings.TrimSpace(query.Get("parent"))
	apiform.WarnLoneCR(r.Context(), "label", query["label"]...)
	labels, err := issuekit.NormalizeLabels(query["label"], LabelFilterLimit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for index, label := range labels {
		labels[index] = issuekit.LabelKey(label)
	}
	labelsFrom, labelsTo := LabelFoldMap(labels)
	var updatedSince *time.Time
	if query.Has("updated_since") {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(query.Get("updated_since")))
		if err != nil {
			core.WriteError(w, r, apicode.InvalidUpdatedSince, "updated_since must be an RFC3339 timestamp")
			return
		}
		updatedSince = &parsed
	}
	var closedSince *time.Time
	if query.Has("closed_since") {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(query.Get("closed_since")))
		if err != nil {
			core.WriteError(w, r, apicode.InvalidClosedSince, "closed_since must be an RFC3339 timestamp")
			return
		}
		closedSince = &parsed
	}
	var closedBefore *time.Time
	if query.Has("closed_before") {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(query.Get("closed_before")))
		if err != nil {
			core.WriteError(w, r, apicode.InvalidClosedBefore, "closed_before must be an RFC3339 timestamp")
			return
		}
		closedBefore = &parsed
	}
	if closedSince != nil && closedBefore != nil && !closedSince.Before(*closedBefore) {
		core.WriteError(w, r, apicode.InvalidClosedWindow, "closed_since must be before closed_before")
		return
	}
	priorities, unsetPriority, err := ParsePriorityFilter(query["priority"])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	advances, noAdvances, anyAdvances, err := ParseAdvancesFilter(query["advances"])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	accesslog.NoteAdvancesForm(r.Context(), len(advances), noAdvances || anyAdvances)
	routeStatus, err := parseRouteStatusFilter(query.Get("route_status"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if pageErr != nil {
		s.WriteHandlerError(w, r, pageErr)
		return
	}
	open := query.Get("open") == "true" || routeStatus != ""
	moved := query.Get("moved") == "true"
	own := query.Get("own") == "true"
	var project any = ""
	everyRow, limited := listingTextsV1, listingTextsV1Limited
	switch len(projects) {
	case 0:
		if order == issuelist.SortRank {
			everyRow, limited = rankListingsV1, rankListingsV1Limited
		}
	case 1:
		project = projects[0]
		if order == issuelist.SortRank {
			everyRow, limited = rankProjectListingsV1, rankProjectListingsV1Limited
		}
	default:
		project = projects
		everyRow, limited = listingProjectsV1, listingProjectsV1Limited
		if order == issuelist.SortRank {
			everyRow, limited = rankProjectsListingsV1, rankProjectsListingsV1Limited
		}
	}
	texts, viewerArgument := textsForViewer(r.Context(), everyRow, limited)
	arguments := []any{project, statuses, parent, store.MicrosecondCeiling(updatedSince), labels, open, priorities, unsetPriority,
		store.MicrosecondCeiling(closedSince), store.MicrosecondCeiling(closedBefore), advances, noAdvances, anyAdvances, moved, own,
		labelsFrom, labelsTo}
	arguments = append(arguments, viewerArgument...)
	if pinned {
		arguments = append(arguments, login)
	}
	deadline := time.Now().Add(s.IssueStreamBound())
	if streamed {
		httpanswer.DeclareReadBound(w, s.IssueStreamReadBound())
	}
	if priority, onePriority := priorityPageRequest(query, advances, noAdvances, anyAdvances); onePriority && s.servesPriorityPage(r.Context()) {
		if page == nil {
			listing, viewerArgument := textsForViewer(r.Context(), priorityListings, priorityListingsLimited)
			s.streamIssues(w, r, deadline, listing.keys, append([]any{priority, open}, viewerArgument...), false, nil)
			return
		}
		s.listPriorityPage(w, r, priority, open, page)
		return
	}
	if page != nil && page.after != nil {
		refusal := priorityPageAfterRefused
		if atCut {
			refusal = priorityPageAfterAtCut
		}
		core.WriteError(w, r, apicode.InvalidQuery, refusal)
		return
	}
	read := texts.now.pick(pinned)
	var roster *core.RouteRoster
	if routeStatus != "" {
		bounded := r
		if streamed {
			ctx, cancel := context.WithDeadline(r.Context(), deadline)
			defer cancel()
			bounded = r.WithContext(ctx)
		}
		judged, argument, ok := s.routeStatusRoster(w, bounded, routeStatus, read, arguments)
		if !ok {
			return
		}
		read, roster, arguments = texts.routed.pick(pinned), &judged, append(arguments, argument)
	}
	if streamed {
		s.streamIssues(w, r, deadline, read.keys, arguments, moved, roster)
		return
	}
	var issues []displaymodel.IssueSummary
	total := 0
	switch {
	case !atCut:
		issues, total, err = s.ReadIssuePage(r.Context(), read, arguments, page, moved)
	case page != nil:
		issues, total, err = s.ScanIssuePage(r.Context(), texts.pagedAtCut, append(arguments, cut.Time(), page.limit, page.offset))
	default:
		issues, err = s.ScanIssueSummaries(r.Context(), texts.atCut, append(arguments, cut.Time()))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !s.FinishIssueListing(w, r, issues, page != nil, roster) {
		return
	}
	s.ShapeComponentsReasons(r, issues)
	if page == nil {
		routing.WriteJSON(w, http.StatusOK, issues)
		return
	}
	routing.WriteJSON(w, http.StatusOK, page.holding(issues, total))
}

func (s *Server) FinishIssueListing(w http.ResponseWriter, r *http.Request, issues []displaymodel.IssueSummary, paged bool, roster *core.RouteRoster) bool {
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		prefix := ""
		if paged {
			prefix = "/issues"
		}
		listed := make([]*displaymodel.IssueSummary, len(issues))
		for index := range issues {
			listed[index] = &issues[index]
		}
		if err := s.issueSummariesAtTheCut(r.Context(), listed, asof.ElementsOf(prefix)); err != nil {
			s.WriteHandlerError(w, r, err)
			return false
		}
	} else if issueSummariesNeedRoster(issues) {
		if roster == nil {
			current := s.RouteRosterOrUnknown(r.Context())
			roster = &current
		}
		now := s.Clock().Now()
		for index := range issues {
			roster.Judge(&issues[index], now)
		}
	}
	projectIssueSummaries(r.Context(), issues)
	return true
}

func (s *Server) ShapeComponentsReasons(r *http.Request, rows []displaymodel.IssueSummary) {
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range rows {
		ComponentsReasonOf(reader, &rows[index])
	}
	reader.Resolve()
}

func issueSummariesNeedRoster(issues []displaymodel.IssueSummary) bool {
	for index := range issues {
		if issues[index].Route != nil || issues[index].Claim != nil && issues[index].Claim.Actor.Kind == "session" {
			return true
		}
	}
	return false
}

func appendJSONStringPtr(out []byte, p *string) []byte {
	if p == nil {
		return append(out, "null"...)
	}
	return appendJSONString(out, *p)
}

func appendJSONIntPtr(out []byte, p *int) []byte {
	if p == nil {
		return append(out, "null"...)
	}
	return strconv.AppendInt(out, int64(*p), 10)
}

func appendJSONStringSlice(out []byte, items []string) []byte {
	if items == nil {
		return append(out, "null"...)
	}
	out = append(out, '[')
	for i, item := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = appendJSONString(out, item)
	}
	return append(out, ']')
}

func appendActorJSON(out []byte, actor *model.Actor) []byte {
	if actor == nil {
		return append(out, "null"...)
	}
	out = append(out, `{"kind":`...)
	out = appendJSONString(out, actor.Kind)
	out = append(out, `,"id":`...)
	out = appendJSONString(out, actor.ID)
	if actor.Origin != nil {
		out = append(out, `,"origin":{`...)
		o := actor.Origin
		first := true
		writeField := func(name, val string) {
			if val == "" {
				return
			}
			if !first {
				out = append(out, ',')
			}
			first = false
			out = append(out, name...)
			out = appendJSONString(out, val)
		}
		writeField(`"host":`, o.Host)
		writeField(`"machine":`, o.Machine)
		writeField(`"cwd":`, o.Cwd)
		writeField(`"tmux":`, o.Tmux)
		writeField(`"pane":`, o.Pane)
		writeField(`"session_title":`, o.SessionTitle)
		out = append(out, '}')
	}
	if actor.Owner != nil {
		out = append(out, `,"owner":`...)
		out = appendJSONString(out, *actor.Owner)
	}
	if actor.Service != nil {
		out = append(out, `,"service":`...)
		out = appendJSONString(out, *actor.Service)
	}
	if actor.Project != nil {
		out = append(out, `,"project":`...)
		out = appendJSONString(out, *actor.Project)
	}
	if actor.Act != nil {
		out = append(out, `,"act":{`...)
		a := actor.Act
		first := true
		comma := func() {
			if !first {
				out = append(out, ',')
			}
			first = false
		}
		if a.Session != "" {
			comma()
			out = append(out, `"session":`...)
			out = appendJSONString(out, a.Session)
		}
		if a.SessionProven {
			comma()
			out = append(out, `"session_proven":true`...)
		}
		if a.TokenID != "" {
			comma()
			out = append(out, `"token_id":`...)
			out = appendJSONString(out, a.TokenID)
		}
		if a.TokenName != "" {
			comma()
			out = append(out, `"token_name":`...)
			out = appendJSONString(out, a.TokenName)
		}
		if len(a.Scopes) > 0 {
			comma()
			out = append(out, `"scopes":`...)
			out = appendJSONStringSlice(out, a.Scopes)
		}
		if a.Agent != "" {
			comma()
			out = append(out, `"agent":`...)
			out = appendJSONString(out, a.Agent)
		}
		if a.Run != "" {
			comma()
			out = append(out, `"run":`...)
			out = appendJSONString(out, a.Run)
		}
		out = append(out, '}')
	}
	if actor.Proven {
		out = append(out, `,"proven":true`...)
	}
	return append(out, '}')
}

func appendProgressCountJSON(out []byte, p *model.ProgressCount) []byte {
	if p == nil {
		return append(out, "null"...)
	}
	out = append(out, `{"done":`...)
	out = strconv.AppendInt(out, int64(p.Done), 10)
	out = append(out, `,"total":`...)
	out = strconv.AppendInt(out, int64(p.Total), 10)
	return append(out, '}')
}

func writeIssueSummaryJSON(w *entryJSON, issue *displaymodel.IssueSummary) {
	w.out = append(w.out, `{"key":`...)
	w.out = appendJSONString(w.out, issue.Key)
	w.out = append(w.out, `,"title":`...)
	w.out = appendJSONString(w.out, issue.Title)
	w.out = append(w.out, `,"status":`...)
	w.out = appendJSONString(w.out, issue.Status)
	w.out = append(w.out, `,"priority":`...)
	w.out = appendJSONIntPtr(w.out, issue.Priority)
	w.out = append(w.out, `,"resolved_priority":`...)
	w.out = appendJSONIntPtr(w.out, issue.ResolvedPriority)
	w.out = append(w.out, `,"priority_from":`...)
	w.out = appendJSONStringPtr(w.out, issue.PriorityFrom)
	w.out = append(w.out, `,"rank":`...)
	w.out = appendJSONString(w.out, issue.Rank)
	w.out = append(w.out, `,"labels":`...)
	w.out = appendJSONStringSlice(w.out, issue.Labels)
	w.out = append(w.out, `,"parent":`...)
	w.out = appendJSONStringPtr(w.out, issue.Parent)
	w.out = append(w.out, `,"blocked_by":`...)
	w.out = appendJSONStringSlice(w.out, issue.BlockedBy)
	w.out = append(w.out, `,"needs":`...)
	w.out = appendJSONStringSlice(w.out, issue.Needs)
	w.out = append(w.out, `,"advances":`...)
	if issue.Advances == nil {
		w.out = append(w.out, "null"...)
	} else {
		w.out = append(w.out, '[')
		for i, adv := range issue.Advances {
			if i > 0 {
				w.out = append(w.out, ',')
			}
			w.out = append(w.out, `{"id":`...)
			w.out = appendJSONString(w.out, adv.ID)
			if adv.Inherited {
				w.out = append(w.out, `,"inherited":true}`...)
			} else {
				w.out = append(w.out, `,"inherited":false}`...)
			}
		}
		w.out = append(w.out, ']')
	}
	w.out = append(w.out, `,"advances_revision":`...)
	w.out = strconv.AppendInt(w.out, issue.AdvancesRevision, 10)
	if issue.MovedAt != nil {
		w.out = append(w.out, `,"moved_at":`...)
		w.time(*issue.MovedAt)
	}
	if issue.MovedBy != nil {
		w.out = append(w.out, `,"moved_by":`...)
		w.out = appendActorJSON(w.out, issue.MovedBy)
	}
	w.out = append(w.out, `,"assignee":`...)
	w.out = appendJSONStringPtr(w.out, issue.Assignee)
	w.out = append(w.out, `,"claim":`...)
	if issue.Claim == nil {
		w.out = append(w.out, "null"...)
	} else {
		w.out = append(w.out, `{"actor":`...)
		w.out = appendActorJSON(w.out, &issue.Claim.Actor)
		w.out = append(w.out, `,"at":`...)
		w.time(issue.Claim.At)
		w.out = append(w.out, '}')
	}
	if claim := issue.ClaimLiveness; claim != nil {
		w.out = append(w.out, `,"claim_liveness":{"holder_state":`...)
		w.out = appendJSONStringPtr(w.out, claim.HolderState)
		w.out = append(w.out, `,"last_seen":`...)
		if claim.LastSeen != nil {
			w.time(*claim.LastSeen)
		} else {
			w.out = append(w.out, "null"...)
		}
		w.out = append(w.out, `,"takeable_at":`...)
		if claim.TakeableAt != nil {
			w.time(*claim.TakeableAt)
		} else {
			w.out = append(w.out, "null"...)
		}
		w.out = append(w.out, '}')
	}
	w.out = append(w.out, `,"components":{"mode":`...)
	w.out = appendJSONString(w.out, issue.Components.Mode)
	w.out = append(w.out, `,"ids":`...)
	w.out = appendJSONStringSlice(w.out, issue.Components.IDs)
	w.out = append(w.out, `,"unknown":`...)
	w.out = appendJSONStringSlice(w.out, issue.Components.Unknown)
	w.out = append(w.out, `,"reason":`...)
	w.out = appendJSONStringPtr(w.out, issue.Components.Reason)
	w.out = append(w.out, `,"inherited_from":`...)
	w.out = appendJSONStringPtr(w.out, issue.Components.InheritedFrom)
	w.out = append(w.out, `},"route":`...)
	w.out = appendJSONStringPtr(w.out, issue.Route)
	w.out = append(w.out, `,"repo":`...)
	w.out = appendJSONStringPtr(w.out, issue.Repo)
	w.out = append(w.out, `,"resolved_repo":`...)
	w.out = appendJSONStringPtr(w.out, issue.ResolvedRepo)
	w.out = append(w.out, `,"due_date":`...)
	w.out = appendJSONStringPtr(w.out, issue.DueDate)
	w.out = append(w.out, `,"route_status":`...)
	w.out = appendJSONStringPtr(w.out, issue.RouteStatus)
	w.out = append(w.out, `,"route_holder":`...)
	w.out = appendJSONStringPtr(w.out, issue.RouteHolder)
	w.out = append(w.out, `,"route_status_reason":`...)
	w.out = appendJSONStringPtr(w.out, issue.RouteStatusReason)
	w.out = append(w.out, `,"created_by":`...)
	w.out = appendActorJSON(w.out, issue.CreatedBy)
	w.out = append(w.out, `,"created_at":`...)
	w.time(issue.CreatedAt)
	w.out = append(w.out, `,"updated_at":`...)
	w.time(issue.UpdatedAt)
	w.out = append(w.out, `,"closed_at":`...)
	w.moment(issue.ClosedAt)
	if issue.CancelledCloseSeq > 0 {
		w.out = append(w.out, `,"cancelled_close_seq":`...)
		w.out = strconv.AppendInt(w.out, issue.CancelledCloseSeq, 10)
	}
	w.out = append(w.out, `,"last_seq":`...)
	w.out = strconv.AppendInt(w.out, int64(issue.LastSeq), 10)
	if issue.RankRevision != nil {
		w.out = append(w.out, `,"rank_revision":`...)
		w.out = strconv.AppendInt(w.out, *issue.RankRevision, 10)
	}
	w.out = append(w.out, `,"primary_artifact_id":`...)
	w.out = appendJSONString(w.out, issue.PrimaryArtifactID)
	w.out = append(w.out, `,"open_asks":`...)
	w.out = strconv.AppendInt(w.out, int64(issue.OpenAsks), 10)
	w.out = append(w.out, `,"progress":{"tasks":`...)
	w.out = appendProgressCountJSON(w.out, issue.Progress.Tasks)
	w.out = append(w.out, `,"children":`...)
	w.out = appendProgressCountJSON(w.out, issue.Progress.Children)
	w.out = append(w.out, '}')
	if issue.BillingOwnerEmail != nil {
		w.out = append(w.out, `,"billing_owner_email":`...)
		w.out = appendJSONStringPtr(w.out, *issue.BillingOwnerEmail)
	}
	if len(issue.ComponentsReasonTree) > 0 {
		tree, err := json.Marshal(issue.ComponentsReasonTree)
		if err != nil {
			w.err = err
			return
		}
		w.out = append(w.out, `,"components_reason_tree":`...)
		w.out = append(w.out, tree...)
	}
	w.out = append(w.out, '}')
}

func (s *Server) QueryListingAtCut(ctx context.Context, listQuery string, arguments []any, scan func(pgx.Rows) error) error {
	batch := &pgx.Batch{}
	store.QueueLocalSetting(batch, "plan_cache_mode", "force_custom_plan")
	store.QueueLocalSetting(batch, "enable_material", "off")
	batch.Queue(listQuery, arguments...).Query(scan)
	return s.Deps.Store.Pool.SendBatch(ctx, batch).Close()
}

func (s *Server) ScanIssueSummaries(ctx context.Context, listQuery string, arguments []any) ([]displaymodel.IssueSummary, error) {
	issues := []displaymodel.IssueSummary{}
	err := s.QueryListingAtCut(ctx, listQuery, arguments, func(rows pgx.Rows) error {
		actors := make(issuekit.ActorDecodeCache)
		var row IssueSummaryRow
		targets := row.Targets()
		for rows.Next() {
			row = IssueSummaryRow{}
			if err := rows.Scan(targets...); err != nil {
				return err
			}
			issue, err := row.ResolveWith(actors)
			if err != nil {
				return err
			}
			issues = append(issues, issue)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return issues, nil
}

func (s *Server) ScanIssuePage(ctx context.Context, listQuery string, arguments []any) ([]displaymodel.IssueSummary, int, error) {
	issues := []displaymodel.IssueSummary{}
	total := 0
	err := s.QueryListingAtCut(ctx, listQuery, arguments, func(rows pgx.Rows) error {
		actors := make(issuekit.ActorDecodeCache)
		var row IssueSummaryRow
		var inPage bool
		targets := row.Targets(&total, &inPage)
		for rows.Next() {
			row = IssueSummaryRow{}
			if err := rows.Scan(targets...); err != nil {
				return err
			}
			if !inPage {
				continue
			}
			issue, err := row.ResolveWith(actors)
			if err != nil {
				return err
			}
			issues = append(issues, issue)
		}
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return issues, total, nil
}

func (s *Server) getIssue(w http.ResponseWriter, r *http.Request) {
	if !core.DeclareReadBoundAtCut(w, r, IssueReadAtCutReadBound) {
		httpanswer.DeclareReadBound(w, IssueReadReadBound)
	}
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	var shape core.ReadShape
	parts := everyIssueReadPart
	for _, option := range []struct {
		key, value string
		apply      func()
	}{
		{"referenced_by_count", "none", func() { parts.ReferencedByCount = false }},
		{"artifacts", "documents", func() { parts.documentsOnly = true }},
		{"versions", "latest", func() { parts.Artifacts = issueArtifactsWithLatest }},
	} {
		given, err := issuekit.SingleReadForm(query[option.key], option.key, option.value)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if given {
			option.apply()
			shape.Members = append(shape.Members, core.ReadShapeMember{Name: option.key, Value: option.value})
		}
	}
	core.NoteReadShape(r.Context(), shape)
	trees := texttrees.Wanted(r)
	read, err := s.ReadIssue(r.Context(), who, r.PathValue("key"), trees, parts)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		if err := s.issueAtTheCut(r.Context(), &read, trees); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else if read.Route != nil || IssueClaimSession(read.Claim) != "" {
		roster := s.RouteRosterOrUnknown(r.Context())
		read.IssueRouteReach = roster.Reach(read.Route)
		read.IssueClaimLiveness = roster.ClaimLiveness(read.Claim, time.Now())
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

type IssueReadParts struct {
	Artifacts     issueArtifactsRead `json:"-" dispatch:"private"`
	documentsOnly bool

	Progress bool `json:"-" dispatch:"private"`

	Blocks, openAsks, Children, CommentCount, ConversationNodes, DesignGates, ReferencedByCount, PullRequest, ApprovalGate bool `json:"-" dispatch:"private"`

	// planNeeds reads the issue's stored qualified plan needs; blocks also reads the needs into it.
	PlanNeeds bool `json:"-" dispatch:"private"`
}

type issueArtifactsRead int

const (
	IssueArtifactsUnread issueArtifactsRead = iota
	issueArtifactsWithVersions
	IssueArtifactsWithHeads
	issueArtifactsWithLatest
)

var everyIssueReadPart = IssueReadParts{
	Artifacts: issueArtifactsWithVersions, Progress: true, Blocks: true, PlanNeeds: true, openAsks: true, Children: true,
	CommentCount: true, ConversationNodes: true, DesignGates: true, ReferencedByCount: true, PullRequest: true, ApprovalGate: true,
}

type IssueRead struct {
	Issue             model.Issue                         `json:"-" dispatch:"private"`
	Progress          model.IssueProgress                 `json:"-" dispatch:"private"`
	Blocks            []string                            `json:"-" dispatch:"private"`
	PlanNeeds         *[]model.IssuePlanNeed              `json:"-" dispatch:"private"`
	PlanNeededBy      *[]model.IssuePlanNeed              `json:"-" dispatch:"private"`
	Artifacts         []model.Artifact                    `json:"-" dispatch:"private"`
	Heads             map[string]documentkit.ArtifactHead `json:"-" dispatch:"private"`
	artifactCount     int
	versionCounts     map[string]int
	asks              *asks.Answer
	Children          []model.IssueChild     `json:"-" dispatch:"private"`
	CommentCount      int                    `json:"-" dispatch:"private"`
	ConversationNodes *bool                  `json:"-" dispatch:"private"`
	DesignGates       []core.IssueDesignGate `json:"-" dispatch:"private"`
	gatedSteps        []string
	ReferencedByCount int               `json:"-" dispatch:"private"`
	PullRequest       *IssuePullRequest `json:"-" dispatch:"private"`
}

func (s *Server) ReadIssue(ctx context.Context, who model.Actor, key string, trees bool, requested IssueReadParts) (IssueDetail, error) {
	parts, err := s.ReadIssueParts(ctx, who, key, requested)
	if err != nil {
		return IssueDetail{}, err
	}
	read := IssueDetail{
		Issue: parts.Issue, Blocks: parts.Blocks, PlanNeeds: parts.PlanNeeds, PlanNeededBy: parts.PlanNeededBy,
		Progress: parts.Progress, PullRequest: parts.PullRequest,
		CommentCount: parts.CommentCount, ConversationNodes: parts.ConversationNodes, Children: parts.Children, DesignGates: parts.DesignGates,
		ApprovalGate: parts.ApprovalGate(),
	}
	if requested.ReferencedByCount {
		read.ReferencedByCount = &parts.ReferencedByCount
	}
	if requested.documentsOnly {
		read.ArtifactCount = &parts.artifactCount
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	documentkit.RegisterApprovalGateTrees(reader, read.ApprovalGate)
	read.Artifacts = documentkit.ArtifactReadsWithVersionCounts(ctx, parts.Artifacts, parts.versionCounts, reader)
	read.OpenAsks = issueOpenAsksOf(parts.asks.Asks, reader)
	if read.Issue.Components.Mode == "none" {
		reader.TextOf(&read.ComponentsReasonTree, read.Issue.Components.Reason)
	}
	reader.Resolve()
	return read, nil
}

func (s *Server) ReadIssueParts(ctx context.Context, who model.Actor, key string, parts IssueReadParts) (IssueRead, error) {
	if parts.ApprovalGate && parts.Artifacts == IssueArtifactsUnread {
		parts.Artifacts = IssueArtifactsWithHeads
	}
	read := IssueRead{asks: &asks.Answer{}}
	var links []model.ExternalLink
	issueCounts := map[string]int{}
	missing := false
	_, atCut := asof.CutFrom(ctx)

	first := &pgx.Batch{}
	boundIssueReadAtCut(ctx, first)
	form, arguments := issueRowReadForm(ctx, key, parts.Progress)
	first.Queue(issuekit.IssueRowStatements[form], arguments...).QueryRow(func(row pgx.Row) error {
		issue, progress, err := form.Scan(row)
		if errors.Is(err, pgx.ErrNoRows) {
			missing = true
			return nil
		}
		read.Issue, read.Progress = issue, progress
		return err
	})
	first.Queue(issuekit.IssueExternalLinksStatement, key).Query(func(rows pgx.Rows) error {
		scanned, err := issuekit.ScanExternalLinks(rows)
		links = scanned
		return err
	})
	switch {
	case parts.Blocks && !atCut:
		first.Queue(issueBlocksAndPlanNeedsStatement, []string{key}, parts.PlanNeeds).QueryRow(func(row pgx.Row) error {
			var needs, neededBy []workflowstore.QualifiedNeedEdge
			if err := row.Scan(&read.Blocks, &needs, &neededBy); err != nil {
				return err
			}
			if parts.PlanNeeds {
				outgoing := planNeedsOf(needs)
				read.PlanNeeds = &outgoing
			}
			incoming := planNeededByOf(neededBy)
			read.PlanNeededBy = &incoming
			return nil
		})
	case parts.Blocks:
		first.Queue(issueBlocksStatementAtCut, key).QueryRow(func(row pgx.Row) error {
			return row.Scan(&read.Blocks)
		})
	case parts.PlanNeeds && !atCut:
		first.Queue(workflowstore.QualifiedNeedsOfStatement, []string{key}).Query(func(rows pgx.Rows) error {
			edges, err := workflowstore.ScanQualifiedNeedEdges(rows)
			needs := planNeedsOf(edges)
			read.PlanNeeds = &needs
			return err
		})
	}
	if parts.Artifacts != IssueArtifactsUnread {
		statement := documentkit.IssueArtifactsStatement
		if parts.documentsOnly {
			statement = issueDocumentsStatement
			first.Queue(issueArtifactCountStatement, key).QueryRow(func(row pgx.Row) error {
				return row.Scan(&read.artifactCount)
			})
		}
		first.Queue(statement, key).Query(func(rows pgx.Rows) error {
			scanned, err := documentkit.CollectArtifacts(rows)
			read.Artifacts = scanned
			return err
		})
	}
	if parts.openAsks {
		var err error
		if read.asks, err = s.AskReads().Queue(ctx, first, asks.Reader{Who: who}, asks.OfIssue(key, asks.StateOpen, nil)); err != nil {
			return IssueRead{}, err
		}
	}
	if parts.Children {
		statement, arguments := issueChildrenRead(ctx, key)
		first.Queue(statement, arguments...).Query(func(rows pgx.Rows) error {
			scanned, err := scanIssueChildren(rows)
			read.Children = scanned
			return err
		})
	}
	if parts.PullRequest && !atCut {
		first.Queue(issuePullRequestStatement, key).QueryRow(func(row pgx.Row) error {
			pullRequest, err := scanIssuePullRequest(row)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			read.PullRequest = pullRequest
			return err
		})
	}
	if parts.DesignGates && !atCut {
		first.Queue(core.IssueDesignGatesStatement, key, model.GatedStepsKnown).Query(func(rows pgx.Rows) error {
			scanned, err := core.ScanIssueDesignGates(rows)
			read.DesignGates = scanned
			return err
		})
	}
	if parts.ApprovalGate {
		first.Queue(issueGatedStepsStatement, key).Query(func(rows pgx.Rows) error {
			steps, err := scanIssueGatedSteps(rows)
			read.gatedSteps = steps
			return err
		})
	}
	switch {
	case parts.ConversationNodes && !atCut:
		viewer, held := core.ViewerFrom(ctx)
		if !held {
			viewer = *model.ServerViewer
		}
		first.Queue(issueCommentCountAndConversationNodesStatement, key, refs.VisibilityArg(who), access.VisibilityArgument(viewer)).QueryRow(func(row pgx.Row) error {
			var held bool
			if err := row.Scan(&read.CommentCount, &held); err != nil {
				return err
			}
			read.ConversationNodes = &held
			return nil
		})
	case parts.CommentCount:
		first.Queue(issueCommentCountStatement, key).QueryRow(func(row pgx.Row) error {
			return row.Scan(&read.CommentCount)
		})
	}
	if parts.ReferencedByCount && !atCut {
		store.QueueLocalSetting(first, "plan_cache_mode", "force_custom_plan")
		store.QueueLocalSetting(first, "work_mem", "8MB")
		if err := refs.QueueBacklinkCounts(ctx, first, who, "issue", []string{key}, nil, issueCounts); err != nil {
			return IssueRead{}, err
		}
	}
	if err := s.Deps.Store.Pool.SendBatch(ctx, first).Close(); err != nil {
		return IssueRead{}, err
	}
	if missing {
		return IssueRead{}, pgx.ErrNoRows
	}
	read.Issue.ExternalLinks = links
	core.WithholdPriorities(ctx, &read.Issue.Advances, &read.Issue.AdvancesRevision)
	read.ReferencedByCount = issueCounts[read.Issue.Key]
	projection := core.IssueKeyProjection{
		Lists:    []*[]string{&read.Issue.BlockedBy, &read.Issue.Needs, &read.Issue.UnmetBlockers, &read.Blocks},
		Children: &read.Children,
	}
	if err := projection.Apply(ctx, s.Deps.Store.Pool, false); err != nil {
		return IssueRead{}, err
	}
	if err := withoutUnseenPlanNeeds(ctx, s.Deps.Store.Pool, read.PlanNeeds, read.PlanNeededBy); err != nil {
		return IssueRead{}, err
	}

	if err := s.readIssueDetails(ctx, who, &read, parts.Artifacts, parts.Children && !atCut); err != nil {
		return IssueRead{}, err
	}
	return read, nil
}

const issueReadAtCutStatementTimeout = 140 * time.Second

func boundIssueReadAtCut(ctx context.Context, b *pgx.Batch) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		b.Queue(store.StatementTimeoutSetting(issueReadAtCutStatementTimeout))
	}
}

// readIssueDetails reads, in one batch, the details of what the first batch listed: the
// artifacts' versions or heads, the asks' details, and, where childPlanNeeds is set, the stored
// qualified plan needs of the children.
func (s *Server) readIssueDetails(ctx context.Context, who model.Actor, read *IssueRead, artifacts issueArtifactsRead, childPlanNeeds bool) error {
	batch := &pgx.Batch{}
	listed := documentkit.ArtifactPointers(read.Artifacts)
	var applyArtifacts func()
	switch artifacts {
	case IssueArtifactsWithHeads:
		read.Heads = make(map[string]documentkit.ArtifactHead, len(listed))
		applyArtifacts = documentkit.QueueArtifactHeads(ctx, batch, listed, read.Heads)
	case issueArtifactsWithLatest:
		read.versionCounts = make(map[string]int, len(listed))
		applyArtifacts = documentkit.QueueLatestArtifactDetails(ctx, batch, listed, read.versionCounts)
	default:
		applyArtifacts = core.QueueArtifactDetails(ctx, batch, listed)
	}
	applyAsks := s.AskReads().QueueBeside(ctx, batch, who, read.asks)
	applyChildPlanNeeds := func() error { return nil }
	if childPlanNeeds && len(read.Children) > 0 {
		applyChildPlanNeeds = queueChildPlanNeeds(ctx, s.Deps.Store.Pool, batch, read.Children)
	}
	if batch.Len() == 0 {
		return nil
	}
	if err := s.Deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	applyArtifacts()
	if err := applyAsks(); err != nil {
		return err
	}
	return applyChildPlanNeeds()
}

func issueOpenAsksOf(listed []asks.Shown, reader *texttrees.Reader) []IssueOpenAsk {
	openAsks := make([]IssueOpenAsk, len(listed))
	for index, read := range listed {
		openAsks[index].ShapedAsk.Ask, openAsks[index].LastReply = read.Wire(), read.LastReply
		reader.ShapeAsk(&openAsks[index].ShapedAsk)
	}
	return openAsks
}

func issueRowReadForm(ctx context.Context, key string, progress bool) (issuekit.IssueRowForm, []any) {
	form, arguments := issuekit.IssueRowFormAt(ctx, progress), []any{key}
	if core.JudgeCalls(ctx) {
		form.Eligibility = false
	}
	if viewer, held := core.ViewerFrom(ctx); held && !access.SeesEveryRow(viewer) {
		form.Visible = true
		arguments = append(arguments, access.VisibilityArgument(viewer))
	}
	return form, arguments
}

var issueBlocksStatementAtCut = issueBlocksSelect(issuekit.IssueCandidates(asof.IssuesNamingBlocker(`$1`)) + `
		cross join lateral (
			select l.issue_key from issue_links l
			where l.issue_key = candidate.candidate_key and l.target_key = $1 and l.kind = 'blocked_by' offset 0
		) l`)

var issueBlocksAndPlanNeedsStatement = `
	select (` + issueBlocksSelect(`issue_links where target_key = ($1::text[])[1] and kind = 'blocked_by'`) + `),
	       case when $2::boolean then ` + issuePlanNeedEdgesJSON(workflowstore.QualifiedNeedsOfStatement) + ` else '[]'::jsonb end,
	       ` + issuePlanNeedEdgesJSON(workflowstore.QualifiedNeedsIntoStatement)

func issuePlanNeedEdgesJSON(statement string) string {
	return `(select coalesce(jsonb_agg(to_jsonb(edge) order by waiter collate "C", target collate "C", task collate "C", reference collate "C"), '[]'::jsonb)
		from (` + statement + `) edge)`
}

func issueBlocksSelect(from string) string {
	return `
		select coalesce(array_agg(issue_key order by issue_key), '{}')
		from ` + from + `
	`
}

const issueCommentCountStatement = `select count(*) from comments where issue_key = $1`

var issueCommentCountAndConversationNodesStatement = `select (` + issueCommentCountStatement + `), ` + issuetree.ConversationHoldsNodeSQL

const issuePullRequestStatement = `
		select repo, number, state, url from pull_request_heads
		where issue_key = $1
		order by case state when 'open' then 0 when 'merged' then 1 else 2 end, ` + delivery.NewestMergeFirst + `
		limit 1
	`

func scanIssuePullRequest(row pgx.Row) (*IssuePullRequest, error) {
	var pullRequest IssuePullRequest
	if err := row.Scan(&pullRequest.Repo, &pullRequest.Number, &pullRequest.State, &pullRequest.URL); err != nil {
		return nil, err
	}
	if pullRequest.URL == "" {
		pullRequest.URL = "https://github.com/" + pullRequest.Repo + "/pull/" + strconv.Itoa(pullRequest.Number)
	}
	return &pullRequest, nil
}

var (
	issueChildrenStatement          = issueChildrenNow(``)
	issueChildrenStatementAtCut     = issueChildrenAtCut(``)
	seenIssueChildrenStatement      = issueChildrenNow(` and ` + access.ProjectClause("project_key", "$2"))
	seenIssueChildrenStatementAtCut = issueChildrenAtCut(` and ` + access.ProjectClause("c.project_key", "$2"))
)

func issueChildrenNow(seen string) string {
	return issueChildrenSelect(`issues where parent_key = $1`+seen, `subtree s
			join lateral (
				select key, status, updated_at
				from issues where parent_key = s.key`+seen+`
				offset 0
			) i on true`,
		`issues i join rollup r on r.root = i.key`, `where i.parent_key = $1 `)
}

func issueChildrenAtCut(seen string) string {
	return issueChildrenSelect(
		issuekit.IssueCandidateChildren(`$1`, `c.key, c.status, c.updated_at`, `c`, seen),
		`subtree s
			cross join lateral `+issuekit.IssueCandidateChildren(`s.key`, `c.key, c.status, c.updated_at`, `i`, seen),
		`rollup r
		cross join lateral (select c.key, c.title, c.status, c.claimed_by, c.claimed_at from issues c where c.key = r.root and c.parent_key = $1 offset 0) i`,
		``)
}

func issueChildrenRead(ctx context.Context, key string) (string, []any) {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return core.HeldStatement(ctx, issueChildrenStatementAtCut, seenIssueChildrenStatementAtCut, key)
	}
	return core.HeldStatement(ctx, issueChildrenStatement, seenIssueChildrenStatement, key)
}

func issueChildrenSelect(children, step, answers, answered string) string {
	return `
		with recursive subtree as (
			select key as root, key, 1 as depth, status, updated_at from ` + children + `
			union
			select s.root, i.key, s.depth + 1, i.status, i.updated_at
			from ` + step + `
			where s.depth < ` + core.ParentDepthCapSQL + `
		), rollup as (
			select s.root,
			       count(distinct s.key) as total,
			       count(distinct s.key) filter (where s.status = 'done') as done,
			       max(s.updated_at) as active_at
			from subtree s
			group by s.root
		)
		select i.key, i.title, i.status, r.done, r.total, r.active_at,
		       ` + issuekit.IssueRowLinksColumn + `,
		       blockers.keys, blockers.details,
		       ` + issuekit.IssueClaimColumns + `
		from ` + answers + `
		left join lateral (
			select array_agg(l.target_key order by l.target_key) as keys,
			       coalesce(json_agg(json_build_object('key', b.key, 'title', b.title, 'status', b.status)
			                         order by b.key) filter (where b.key is not null), '[]') as details
			from issue_links l
			left join lateral (
				select b.key, b.title, b.status from issues b
				where b.key = l.target_key offset 0
			) b on true
			where l.issue_key = i.key and l.kind = 'blocked_by'
		) blockers on true
		` + answered + `order by i.key
	`
}

func scanIssueChildren(rows pgx.Rows) ([]model.IssueChild, error) {
	children := []model.IssueChild{}
	for rows.Next() {
		var child model.IssueChild
		var links, blockers []byte
		var claim issuekit.ClaimScan
		targets := []any{&child.Key, &child.Title, &child.Status,
			&child.SubtreeDone, &child.SubtreeTotal, &child.ActiveAt, &links, &child.Needs, &blockers}
		if err := rows.Scan(append(targets, claim.Targets()...)...); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(links, &child.ExternalLinks); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(blockers, &child.Blockers); err != nil {
			return nil, fmt.Errorf("decode issue %s blockers: %w", child.Key, err)
		}
		claimed, err := claim.Resolve(child.Key)
		if err != nil {
			return nil, err
		}
		child.Claim = claimed
		children = append(children, child)
	}
	return children, rows.Err()
}

type ListingValues struct {
	Parent, PriorityColumns, RepoColumns, RankRevision, Joins string `json:"-" dispatch:"private"`
}

func IssuePinnedJoin(login string) string {
	return "\n\t\tjoin user_issue_state s on s.issue_key = i.key and s.login = " + login + " and s.pinned"
}

func NextParameters(last int) func() string {
	return func() string {
		last++
		return "$" + strconv.Itoa(last)
	}
}

const IssueListFilterTermsAfterParent = `
		  and ` + issueListUpdatedFromFilter + `
		  and ` + issueListLabelFilter + `
		  and ` + IssueListOpenFilter + `
		  and ` + IssueListPriorityFilter + `
		  and ` + issueListClosedFilter + `
		  and ` + issueListAdvancesFilter

const (
	IssueListPriorityFilter = `((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or i.priority = any($7::smallint[])
		       or i.key in (select key from priority_inherited where priority = any($7::smallint[]))
		       or i.key in (select key from priority_none))`

	issueListAdvancesFilter = `((cardinality($11::text[]) = 0 and not $12::boolean and not $13::boolean)
		       or (not $15::boolean and (i.key in (select key from advancing where named or $13::boolean)
		           or ($12::boolean and i.key not in (select key from advancing))))
		       or ($15::boolean and i.key in (select key from advances_originating where named or $13::boolean)))`
)

const issueListFiltersV2Parameters = 18

const (
	issueListProjectFilterV2 = core.IssueListProjectsFilter
	IssueListOpenFilter      = `(not $6::boolean or i.closed_at is null)`
)

const (
	IssueListStatusFilter = `(cardinality($2::text[]) = 0 or i.status = any($2::text[]))`

	issueListUpdatedFromFilter = `($4::timestamptz is null or i.updated_at >= $4)`
	issueListClosedFilter      = `($9::timestamptz is null or i.closed_at >= $9)
		  and ($10::timestamptz is null or i.closed_at < $10)`
	issueListUpdatedToFilter = `($18::timestamptz is null or i.updated_at < $18)`
)

const issueListLabelFilter = `($5::text[] = '{}' or (cardinality(i.labels) > 0 and translate(i.labels::text, $16::text, $17::text)::text[] @> $5))`

var IssueListOrder = issuekit.IssueStatusCase + `, i.rank asc, i.created_at asc, i.key asc`

const PriorityMembersLive = `join priority_nodes live on live.kind = '` + prioritystore.KindPriority + `' and live.id = m.priority_id
			and live.state = '` + prioritystore.StateLive + `'`

const IssueListAdvancesJoin = issuekit.IssueAdvancesJoin + ` collate "C"`

const advancesLiveNow = `priority_nodes n on n.kind = '` + prioritystore.KindPriority + `' and n.id = newest.to_id
			and n.state = '` + prioritystore.StateLive + `'`

func issueAdvancesFilterTermsJoining(live string, seen func(alias string) string) string {
	return IssueAdvancesFilterTermsWalking(live, false, seen)
}

func IssueAdvancesFilterTermsWalking(live string, atCut bool, seen func(alias string) string) string {
	seedJoin, seedSeen, childSeen := "", "", ""
	narrow := `and (cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)`
	if seen != nil {
		seedJoin, seedSeen, childSeen = ` join issues si on si.key = s.key`, ` and `+seen("si"), ` and `+seen("c")
		narrow = `and (t.to_id = any($11::text[]) or $12::boolean or $13::boolean)`
	}
	children := refs.IssueChildrenLateral("c", "a.key")
	if atCut {
		children = `join issues c on c.parent_key = a.key`
	}
	return `advances_relations as (
		select newest.from_id as key, newest.to_id as priority
		from (
			` + prioritystore.AdvancesTupleRead(`, t.asserted`, narrow) + `
		) newest
		join ` + live + `
		where newest.asserted
	), advances_stated as (
		select key, bool_or(priority = any($11::text[])) as named
		from advances_relations
		group by key
	), advances_spread as (
		select s.key, s.named, 0 as depth from advances_stated s` + seedJoin + ` where not $15::boolean and (s.named or $12::boolean or $13::boolean)` + seedSeen + `
		union all
		select c.key, a.named, a.depth + 1
		from advances_spread a ` + children + `
		where a.depth < ` + core.ParentDepthCapSQL + childSeen + `
	), advancing as (
		select key, bool_or(named) as named from advances_spread group by key
	), advances_origin_keys as (
		select key from advances_stated where $15::boolean and (named or $13::boolean)
	), ` + advancesOriginTerms("advances_relations", "advances_origin_keys", seen) + `, advances_originating as (
		select key, bool_or(priority = any($11::text[])) as named
		from advances_origins
		group by key
	)`
}

func advancesOriginTerms(relations, keys string, seen func(alias string) string) string {
	stepSeen, aboveSeen, upJoin, upWhere := "", "", ` and up.priority = r.priority`, ""
	if seen != nil {
		stepSeen = ` and ` + seen("p")
		aboveSeen = `
				join issues ua on ua.key = a.above and ` + seen("ua")
		upJoin, upWhere = "", upJoin
	}
	return `advances_above as (
		select k.key, i.parent_key as above, 1 as depth
		from ` + keys + ` k join issues i on i.key = k.key
		where i.parent_key is not null
		union all
		select a.key, p.parent_key, a.depth + 1
		from advances_above a join issues p on p.key = a.above
		where p.parent_key is not null and a.depth < ` + core.ParentDepthCapSQL + stepSeen + `
	), advances_origins as (
		select r.key, r.priority
		from ` + relations + ` r
		where r.key in (select key from ` + keys + `)
			and not exists (
				select 1
				from advances_above a
				join ` + relations + ` up on up.key = a.above` + upJoin + aboveSeen + `
				where a.key = r.key` + upWhere + `
			)
	)`
}

func IssueSummaryColumns(advances string, values ListingValues) string {
	return `i.key, i.title, i.status, i.priority, i.rank, i.labels, ` + values.Parent + `,
	       coalesce(blockers.keys, '{}'),
	       ` + advances + `,
	       ` + IssueMovedColumns + `,
	       ` + values.PriorityColumns + `,
	       i.assignee, i.route, i.updated_at, i.last_seq, ` + values.RankRevision + `, i.created_by, i.created_at,
	       coalesce(spec.id, ''),
	       ` + issuekit.IssueClaimColumns + `,
	       case when i.closed_at is null then coalesce(open_asks.total, 0) else 0 end,
	       ` + issuekit.IssueProgressColumns + `,
	       ` + issuekit.IssueComponentsColumns + `,
	       ` + values.RepoColumns + `,
	       to_char(i.due_date, 'YYYY-MM-DD'),
	       i.closed_at, ` + issuekit.CancelledCloseSequence
}

const IssueMovedColumns = `moved.created_at, moved.actor`

var IssueMovedJoin = IssueMovedJoinWhere("$14")

func IssueMovedJoinWhere(moved string) string {
	return BacklogMoveLateral("i", moved+`::boolean and i.status in (`+store.QuoteLiterals(PriorityBacklogStatuses)+`)`)
}

const (
	maxRepoLabel16      = len(issuekit.RepoLabelPrefix) + 39 + 1 + 100
	unsetPriorityFilter = "none"
	NoAdvancesFilter    = "none"
	AnyAdvancesFilter   = "any"
)

func ParseStatusFilter(values []string) []string {
	return core.ParseRepeatedIssueFilter(values)
}

func ParsePriorityFilter(values []string) (priorities []int16, unset bool, err error) {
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
			return nil, false, core.Errorf(apicode.InvalidPriority, "priority filter values must be 0 to 3 or %s, got %q", unsetPriorityFilter, raw)
		}
	}
	return priorities, unset, nil
}

func namesEveryPriorityLevel(priorities []int16) bool {
	for level := int16(0); level <= 3; level++ {
		if !slices.Contains(priorities, level) {
			return false
		}
	}
	return true
}

func ParseAdvancesFilter(values []string) (ids []string, none, some bool, err error) {
	ids = []string{}
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		switch value {
		case NoAdvancesFilter:
			none = true
		case AnyAdvancesFilter:
			some = true
		case "":
			return nil, false, false, core.Errorf(apicode.InvalidAdvances,
				"advances filter values must be a priority id, %s or %s, got %q", NoAdvancesFilter, AnyAdvancesFilter, raw)
		default:
			ids = append(ids, value)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), none, some, nil
}

// AdvancesFilterWithoutPriorities is an advances filter for a reader to whom no issue names a priority: one for issues
// without a priority lets every issue through, and any other matches none. ParseAdvancesFilter refuses a blank value, so
// the blank id stands for no priority.
func AdvancesFilterWithoutPriorities(ids []string, none, some, own bool) ([]string, bool, bool) {
	switch {
	case len(ids) == 0 && !none && !some, none && !own:
		return []string{}, false, false
	default:
		return []string{""}, false, false
	}
}

func LabelFoldMap(labels []string) (from, to string) {
	var fromRunes, toRunes strings.Builder
	seen := make(map[rune]struct{})
	for _, label := range labels {
		for _, r := range label {
			if _, added := seen[r]; added {
				continue
			}
			least := issuekit.LeastFold(r)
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

func LabelFilterLimit(key string) (int, bool) {
	if strings.HasPrefix(key, issuekit.RepoLabelPrefix) {
		return maxRepoLabel16, true
	}
	return contracts.IssueLabelMax, true
}

func ComponentsReasonOf(reader *texttrees.Reader, issue *displaymodel.IssueSummary) {
	if issue.Components.Mode == "none" {
		reader.TextOf(&issue.ComponentsReasonTree, issue.Components.Reason)
	}
}

type IssueSummaryRow struct {
	Issue      displaymodel.IssueSummary `json:"-" dispatch:"private"`
	CreatedBy  []byte                    `json:"-" dispatch:"private"`
	MovedBy    []byte                    `json:"-" dispatch:"private"`
	Advances   issuekit.AdvancesScan     `json:"-" dispatch:"private"`
	Claim      issuekit.ClaimScan        `json:"-" dispatch:"private"`
	Progress   issuekit.ProgressScan     `json:"-" dispatch:"private"`
	Components issuekit.ComponentsScan   `json:"-" dispatch:"private"`
	Repo       core.RepoScan             `json:"-" dispatch:"private"`
}

func (r *IssueSummaryRow) Targets(leading ...any) []any {
	targets := append(leading, &r.Issue.Key, &r.Issue.Title, &r.Issue.Status, &r.Issue.Priority, &r.Issue.Rank, &r.Issue.Labels, &r.Issue.Parent, &r.Issue.BlockedBy)
	targets = append(targets, r.Advances.Targets()...)
	targets = append(targets, &r.Issue.MovedAt, &r.MovedBy, &r.Issue.ResolvedPriority, &r.Issue.PriorityFrom)
	targets = append(targets, &r.Issue.Assignee, &r.Issue.Route, &r.Issue.UpdatedAt, &r.Issue.LastSeq, &r.Issue.RankRevision, &r.CreatedBy, &r.Issue.CreatedAt, &r.Issue.PrimaryArtifactID)
	targets = append(targets, r.Claim.Targets()...)
	targets = append(targets, &r.Issue.OpenAsks)
	targets = append(targets, r.Progress.Targets()...)
	targets = append(targets, r.Components.Targets()...)
	targets = append(targets, r.Repo.Targets()...)
	return append(targets, &r.Issue.DueDate, &r.Issue.ClosedAt, &r.Issue.CancelledCloseSeq)
}

// summaryEligibility answers whether any blocker holds the issue, and the unmet blockers its
// reader sees: a null among them is an unmet blocker the reader does not see
// (issueKeyedSummaryJoins), which holds the issue and is named to nobody.
func summaryEligibility(unmet []*string) model.IssueEligibility {
	seen := make([]string, 0, len(unmet))
	for _, key := range unmet {
		if key != nil {
			seen = append(seen, *key)
		}
	}
	eligibility := model.NewIssueEligibility(seen)
	eligible := len(unmet) == 0
	eligibility.Eligible = &eligible
	return eligibility
}

func (r *IssueSummaryRow) ResolveWith(actors issuekit.ActorDecodeCache) (displaymodel.IssueSummary, error) {
	issue := r.Issue
	model.NormalizeIssueDependencies(&issue.BlockedBy, &issue.Needs)
	var err error
	if issue.CreatedBy, err = actors.Decode(r.CreatedBy); err != nil {
		return displaymodel.IssueSummary{}, fmt.Errorf("decode issue %s created_by actor: %w", issue.Key, err)
	}
	if issue.MovedBy, err = actors.Decode(r.MovedBy); err != nil {
		return displaymodel.IssueSummary{}, fmt.Errorf("decode issue %s moved_by actor: %w", issue.Key, err)
	}
	if issue.Repo, issue.ResolvedRepo, err = r.Repo.Resolve(issue.Key); err != nil {
		return displaymodel.IssueSummary{}, err
	}
	claim, err := r.Claim.ResolveWith(issue.Key, actors)
	if err != nil {
		return displaymodel.IssueSummary{}, err
	}
	issue.Claim = claim
	issue.Advances = r.Advances.Resolve()
	issue.AdvancesRevision = r.Advances.Revision
	issue.Progress = r.Progress.Resolve()
	issue.Components = r.Components.Resolve(issue.Key)
	return issue, nil
}

type IssueDetail struct {
	model.Issue
	Blocks []string `json:"blocks,omitzero"`
	// PlanNeeds is the issue's stored qualified plan needs into other issues and PlanNeededBy the
	// other issues' stored qualified plan needs into it, each as model.IssuePlanNeed names them and
	// in the order workflowstore.QualifiedNeedsOf and QualifiedNeedsInto answer them, less those
	// whose far-end issue the caller cannot see; nil, and left out, where the read read none.
	PlanNeeds    *[]model.IssuePlanNeed `json:"plan_needs,omitempty"`
	PlanNeededBy *[]model.IssuePlanNeed `json:"plan_needed_by,omitempty"`
	model.IssueRouteReach
	model.IssueClaimLiveness
	Progress             model.IssueProgress             `json:"progress"`
	PullRequest          *IssuePullRequest               `json:"pull_request,omitzero"`
	ApprovalGate         []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	CommentCount         int                             `json:"comment_count,omitempty"`
	ConversationNodes    *bool                           `json:"conversation_nodes,omitempty"`
	Artifacts            []documentkit.ArtifactRead      `json:"artifacts"`
	ArtifactCount        *int                            `json:"artifact_count,omitempty"`
	OpenAsks             []IssueOpenAsk                  `json:"open_asks"`
	Children             []model.IssueChild              `json:"children"`
	DesignGates          []core.IssueDesignGate          `json:"design_gates"`
	ReferencedByCount    *int                            `json:"referenced_by_count"`
	ComponentsReasonTree displaymodel.DisplayTree        `json:"components_reason_tree,omitempty"`
}

type IssuePullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state" enum:"open,merged,closed"`
	URL    string `json:"url"`
}

type IssueOpenAsk struct {
	displaymodel.ShapedAsk
	LastReply *model.AskLastReply `json:"last_reply"`
}
