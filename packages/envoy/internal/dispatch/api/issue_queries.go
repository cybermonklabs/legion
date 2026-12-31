package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type listingText struct {
	keys, page, count, needsRoster string
}

type listingTextPair struct {
	every, pinned listingText
}

func (texts listingTextPair) pick(pinned bool) listingText {
	if pinned {
		return texts.pinned
	}
	return texts.every
}

type listingTexts struct {
	now, routed       listingTextPair
	atCut, pagedAtCut string
}

var listingTextsV1 = listingTextsOf(issueListProjectFilter, core.IssueListOrder, func(filters string) string { return filters })

func listingTextsOf(projectFilter, order string, pageFilters func(filters string) string) listingTexts {
	in := func(filters string) string { return strings.Replace(filters, issueListProjectFilter, projectFilter, 1) }
	filters, filtersAtCut := in(issueListStoredFilters), in(issueListFiltersAtCut)
	text := func(filters, pinnedJoin string, parameters int) listingText {
		return listingTextOf(filters, pageFilters(filters), pinnedJoin, order, parameters)
	}
	routed := func(pinnedJoin string, parameter int) listingText {
		return text(filters+"\n\t\t  and "+core.RouteStatusPredicate(parameter), pinnedJoin, parameter)
	}
	return listingTexts{
		now: listingTextPair{
			every:  text(filters, "", issueListFiltersParameters),
			pinned: text(filters, issuePinnedJoinV1, issueListFiltersParameters+1),
		},
		routed: listingTextPair{
			every:  routed("", issueListFiltersParameters+1),
			pinned: routed(issuePinnedJoinV1, issueListFiltersParameters+2),
		},
		atCut:      listingQueryAtCut(filtersAtCut, projectFilter, order, false),
		pagedAtCut: listingQueryAtCut(filtersAtCut, projectFilter, order, true),
	}
}

var issuePinnedJoinV1 = core.IssuePinnedJoin("$" + strconv.Itoa(issueListFiltersParameters+1))

func listingTextOf(filters, pageFilters, pinnedJoin, order string, parameters int) listingText {
	read := func(columns, filters string) string {
		return `with recursive ` + issueAdvancesFilterTermsStored + `
	select ` + columns + `
	from issues i` + pinnedJoin + `
	` + filters + core.IssueMovedTypeGuard
	}
	ordered := `
	order by ` + order
	param := core.NextParameters(parameters)
	return listingText{
		keys: read(`i.key`, filters) + ordered,
		page: read(`i.key`, pageFilters) + ordered + `
	limit ` + param() + ` offset ` + param(),
		count: read(`count(*)`, filters),
		needsRoster: `select exists (` + read(`1`, filters+`
		  and (i.route is not null or i.claimed_by->>'kind' = 'session')`) + `)`,
	}
}

func listingQueryAtCut(filters, projectFilter, order string, paged bool) string {
	param := core.NextParameters(issueListFiltersParameters)
	rows := asof.IssueRowsAtCut(param() + `::timestamptz`)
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
	reads := listingReadsAtCut("filtered i")
	return `with recursive ` + reads.filterTerms + `, ` + issuePriorityFilterTermsAtCut(rows, projectFilter) + `, matched as (
		select i.key, i.status, i.rank, i.created_at
		from ` + rows + ` i
		` + filters + `
	)` + pageTerms + `, filtered as (
		select ` + issueListRowColumns + inPage + `
		from ` + listed + ` cross join lateral (select one.* from issues one where one.key = ` + listed + `.key offset 0) i
	), ` + issueSummaryRead("filtered", "filtered i", total+core.IssueSummaryColumns(core.IssueAdvancesColumns, reads.values), reads,
		issueSummaryJoins(reads.values, core.IssueProgressLateralAtCut, core.IssueMovedJoin)) + `
	order by ` + order + `
`
}

func issueSummaryRead(rows, from, columns string, reads listingReads, joins string) string {
	return `subjects as (
		select key from ` + rows + `
	), ` + reads.walk + reads.advancesTerms + `, ` + reads.valueTerms + `
	select ` + columns + `
	from ` + from + `
	` + joins
}

var listingValuesWalked = core.ListingValues{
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
	values                                       core.ListingValues
}

func listingReadsAtCut(seed string) listingReads {
	const chain = "subjects_chain"
	return listingReads{
		filterTerms:   core.PrioritiesLiveAtCutTerm + `, ` + issueAdvancesFilterTermsAtCut,
		advancesTerms: issueAdvancesTermsOn(chain, core.IssueAdvancesLiveAtCut),
		walk:          refs.IssueChainTermByKey(chain, seed, nil) + `, `,
		valueTerms:    issueComponentsTermsAtCutOn(chain) + `, ` + refs.IssueRepoTermsOn(chain) + `, ` + refs.IssuePriorityTermsOn(chain),
		values:        listingValuesWalked,
	}
}

const issueListRowColumns = `i.key, i.project_key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
		       i.repo, i.due_date, i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at,
		       i.claimed_by, i.claimed_at, i.tasks_done, i.tasks_total, i.closed_at`

const issueListFilters = `where ` + issueListProjectFilter + issueListFilterTerms

var issueListStoredFilters = strings.Replace(issueListFilters, core.IssueListPriorityFilter, issueListPriorityFilterStored, 1)

var issueListFiltersAtCut = strings.Replace(issueListFilters, core.IssueListOpenFilter, issueListOpenFilterAtCut, 1)

const issueListFiltersParameters = 17

const issueListFilterTerms = `
		  and ` + core.IssueListStatusFilter + `
		  and ` + issueListParentFilter + core.IssueListFilterTermsAfterParent

const (
	issueListPriorityFilterStored = `((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or exists (select 1 from issue_resolved r where r.issue_key = i.key and ` + core.PriorityResolvedAskedV2 + `))`
)

const (
	issueListProjectFilter = `($1 = '' or i.project_key = $1)`

	issueListOpenFilterAtCut = `(not $6::boolean or i.open)`
)

const (
	issueListParentFilter = `($3 = '' or i.parent_key = $3)`
)

func issueAdvancesTermsOn(chain, live string) string {
	return prioritystore.AdvancesTermsJoining(prioritystore.AdvancesChainOf(chain), live)
}

var issueAdvancesFilterTermsAtCut = core.IssueAdvancesFilterTermsWalking(`priorities_live_at_cut n on n.id = newest.to_id`, true, nil)

var issueAdvancesFilterTermsStored = `advances_originating as (
		select m.issue_key as key, bool_or(m.priority_id = any($11::text[])) as named
		from priority_members m
		` + core.PriorityMembersLive + `
		where $15::boolean and not $13::boolean and m.own and not m.inherited and m.priority_id = any($11::text[])
		group by m.issue_key
		union all
		select m.issue_key, bool_or(m.priority_id = any($11::text[]))
		from priority_members m
		` + core.PriorityMembersLive + `
		where $15::boolean and $13::boolean and m.own and not m.inherited
		group by m.issue_key
	), advancing as (
		select m.issue_key as key, true as named
		from priority_members m
		` + core.PriorityMembersLive + `
		where not $15::boolean and cardinality($11::text[]) > 0 and m.priority_id = any($11::text[])
		union all
		select m.issue_key, false
		from priority_members m
		` + core.PriorityMembersLive + `
		where not $15::boolean and ($12::boolean or $13::boolean) and m.priority_id <> all($11::text[])
	)`

func issuePriorityFilterTermsAtCut(rows, projectFilter string) string {
	return `priority_candidates as (
		select i.key from ` + rows + ` i
		where (cardinality($7::smallint[]) > 0 or $8::boolean) and i.priority is null
		  and ` + projectFilter + ` and ` + issueListOpenFilterAtCut + `
	), ` + refs.IssuePriorityTermsOver("priority_candidates", "priority_inherited") + `, priority_none as (
		select s.key from priority_candidates s
		where $8::boolean and not exists (select 1 from priority_inherited p where p.key = s.key)
	)`
}

const issueSummaryPrimaryArtifactJoin = `left join (
		select a.issue_key, a.id::text as id
		from artifacts a
		where a.is_primary
	) spec on spec.issue_key = i.key`

func issueSummaryJoins(values core.ListingValues, progress, moved string) string {
	return issueSubjectsJoins + `
	` + progress + `
	` + core.IssueListAdvancesJoin + `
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
	left join (
		select a.issue_key, count(*) as total
		from ` + askrows.Unchecked(askrows.IssueKey, askrows.RowOpen) + ` a
		where a.row_open and a.issue_key in (select key from subjects)
		group by a.issue_key
	) open_asks on open_asks.issue_key = i.key`

func (s *server) listIssues(w http.ResponseWriter, r *http.Request) {
	if refuseListingFilterAtCut(w, r) {
		return
	}
	query := r.URL.Query()
	order := strings.TrimSpace(query.Get("order"))
	if order != "" && order != issuelist.SortStatus && order != issuelist.SortRank {
		core.WriteError(w, r, apicode.InvalidQuery, "order must be status or rank")
		return
	}
	pinned := query.Get("pinned") == "true"
	login := ""
	if pinned {
		actor, ok := s.ActingPersonWithCredential(w, r)
		if !ok {
			return
		}
		login = actor.ID
	}
	project := strings.TrimSpace(query.Get("project"))
	statuses := core.ParseStatusFilter(query["status"])
	parent := strings.TrimSpace(query.Get("parent"))
	apiform.WarnLoneCR(r.Context(), "label", query["label"]...)
	labels, err := core.NormalizeLabels(query["label"], core.LabelFilterLimit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	for index, label := range labels {
		labels[index] = core.LabelKey(label)
	}
	labelsFrom, labelsTo := core.LabelFoldMap(labels)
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
	priorities, unsetPriority, err := core.ParsePriorityFilter(query["priority"])
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	advances, noAdvances, anyAdvances, err := core.ParseAdvancesFilter(query["advances"])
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
	page, err := parseIssuePage(query)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	open := query.Get("open") == "true" || routeStatus != ""
	moved := query.Get("moved") == "true"
	own := query.Get("own") == "true"
	arguments := []any{project, statuses, parent, store.MicrosecondCeiling(updatedSince), labels, open, priorities, unsetPriority,
		store.MicrosecondCeiling(closedSince), store.MicrosecondCeiling(closedBefore), advances, noAdvances, anyAdvances, moved, own,
		labelsFrom, labelsTo}
	if pinned {
		arguments = append(arguments, login)
	}
	cut, atCut := asof.CutFrom(r.Context())
	deadline := time.Now().Add(s.issueStreamBound())
	if priority, onePriority := priorityPageRequest(query, advances, noAdvances, anyAdvances); onePriority && s.servesPriorityPage(r.Context()) {
		if page == nil {
			s.streamIssues(w, r, deadline, priorityListings.keys, []any{priority, open}, false, nil)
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
	texts := listingTextsV1
	switch {
	case order == issuelist.SortRank && project == "":
		texts = rankListingsV1
	case order == issuelist.SortRank:
		texts = rankProjectListingsV1
	}
	read := texts.now.pick(pinned)
	streamed := page == nil && !atCut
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
		issues, total, err = s.readIssuePage(r.Context(), read, arguments, page, moved)
	case page != nil:
		issues, total, err = s.scanIssuePage(r.Context(), texts.pagedAtCut, append(arguments, cut.Time(), page.limit, page.offset))
	default:
		issues, err = s.scanIssueSummaries(r.Context(), texts.atCut, append(arguments, cut.Time()))
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !s.finishIssueListing(w, r, issues, page != nil, roster) {
		return
	}
	s.shapeComponentsReasons(r, issues)
	if page == nil {
		core.WriteJSON(w, http.StatusOK, issues)
		return
	}
	core.WriteJSON(w, http.StatusOK, page.holding(issues, total))
}

func (s *server) finishIssueListing(w http.ResponseWriter, r *http.Request, issues []displaymodel.IssueSummary, paged bool, roster *core.RouteRoster) bool {
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		prefix := ""
		if paged {
			prefix = "/issues"
		}
		if err := s.issueSummariesAtTheCut(r.Context(), issues, prefix); err != nil {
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

func (s *server) shapeComponentsReasons(r *http.Request, rows []displaymodel.IssueSummary) {
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range rows {
		core.ComponentsReasonOf(reader, &rows[index])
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

func (s *server) queryListingAtCut(ctx context.Context, listQuery string, arguments []any, scan func(pgx.Rows) error) error {
	batch := &pgx.Batch{}
	store.QueueLocalSetting(batch, "plan_cache_mode", "force_custom_plan")
	store.QueueLocalSetting(batch, "enable_material", "off")
	batch.Queue(listQuery, arguments...).Query(scan)
	return s.Deps.Store.Pool.SendBatch(ctx, batch).Close()
}

func (s *server) scanIssueSummaries(ctx context.Context, listQuery string, arguments []any) ([]displaymodel.IssueSummary, error) {
	issues := []displaymodel.IssueSummary{}
	err := s.queryListingAtCut(ctx, listQuery, arguments, func(rows pgx.Rows) error {
		actors := make(core.ActorDecodeCache)
		var row core.IssueSummaryRow
		targets := row.Targets()
		for rows.Next() {
			row = core.IssueSummaryRow{}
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

func (s *server) scanIssuePage(ctx context.Context, listQuery string, arguments []any) ([]displaymodel.IssueSummary, int, error) {
	issues := []displaymodel.IssueSummary{}
	total := 0
	err := s.queryListingAtCut(ctx, listQuery, arguments, func(rows pgx.Rows) error {
		actors := make(core.ActorDecodeCache)
		var row core.IssueSummaryRow
		var inPage bool
		targets := row.Targets(&total, &inPage)
		for rows.Next() {
			row = core.IssueSummaryRow{}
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

func (s *server) getIssue(w http.ResponseWriter, r *http.Request) {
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
		{"referenced_by_count", "none", func() { parts.referencedByCount = false }},
		{"artifacts", "documents", func() { parts.documentsOnly = true }},
		{"versions", "latest", func() { parts.artifacts = issueArtifactsWithLatest }},
	} {
		given, err := core.SingleReadForm(query[option.key], option.key, option.value)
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
	read, err := s.readIssue(r.Context(), who, r.PathValue("key"), trees, parts)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		if err := s.issueAtTheCut(r.Context(), &read, trees); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	} else if read.Route != nil || issueClaimSession(read.Claim) != "" {
		roster := s.RouteRosterOrUnknown(r.Context())
		read.IssueRouteReach = roster.Reach(read.Route)
		read.IssueClaimLiveness = roster.ClaimLiveness(read.Claim, time.Now())
	}
	core.WriteJSON(w, http.StatusOK, read)
}

type issueReadParts struct {
	artifacts     issueArtifactsRead
	documentsOnly bool

	progress, relations bool

	blocks, openAsks, children, commentCount, conversationNodes, designGates, referencedByCount, pullRequest, approvalGate bool

	// planNeeds reads the issue's stored qualified plan needs; blocks also reads the needs into it.
	planNeeds bool
}

type issueArtifactsRead int

const (
	issueArtifactsUnread issueArtifactsRead = iota
	issueArtifactsWithVersions
	issueArtifactsWithHeads
	issueArtifactsWithLatest
)

var everyIssueReadPart = issueReadParts{
	artifacts: issueArtifactsWithVersions, progress: true, relations: true, blocks: true, planNeeds: true, openAsks: true, children: true,
	commentCount: true, conversationNodes: true, designGates: true, referencedByCount: true, pullRequest: true, approvalGate: true,
}

type issueRead struct {
	issue             model.Issue
	progress          model.IssueProgress
	blocks            []string
	planNeeds         *[]model.IssuePlanNeed
	planNeededBy      *[]model.IssuePlanNeed
	relations         issueRelationRead
	artifacts         []model.Artifact
	heads             map[string]core.ArtifactHead
	artifactCount     int
	versionCounts     map[string]int
	asks              *asks.Answer
	children          []model.IssueChild
	commentCount      int
	conversationNodes *bool
	designGates       []core.IssueDesignGate
	gatedSteps        []string
	referencedByCount int
	pullRequest       *core.IssuePullRequest
}

type issueRelationRead struct {
	duplicate, filedFrom, filedKind   string
	duplicateTitle, filedFromSource   *string
	filedFromEdited, filedFromDeleted *time.Time
	filedFromDeletedBy                *model.Actor
}

func (s *server) readIssue(ctx context.Context, who model.Actor, key string, trees bool, requested issueReadParts) (core.IssueDetail, error) {
	parts, err := s.readIssueParts(ctx, who, key, requested)
	if err != nil {
		return core.IssueDetail{}, err
	}
	read := core.IssueDetail{
		Issue: parts.issue, Blocks: parts.blocks, PlanNeeds: parts.planNeeds, PlanNeededBy: parts.planNeededBy,
		Progress: parts.progress, PullRequest: parts.pullRequest,
		DuplicateOf: parts.relations.duplicate, DuplicateOfTitle: parts.relations.duplicateTitle,
		FiledFrom: parts.relations.filedFrom, FiledFromLine: filedFromPreview(parts.relations.filedKind, parts.relations.filedFromSource),
		FiledFromEditedAt: parts.relations.filedFromEdited, FiledFromDeletedAt: parts.relations.filedFromDeleted,
		FiledFromDeletedBy: parts.relations.filedFromDeletedBy,
		CommentCount: parts.commentCount, ConversationNodes: parts.conversationNodes, Children: parts.children, DesignGates: parts.designGates,
		ApprovalGate: issueApprovalGate(parts.issue, parts.gatedSteps, parts.artifacts),
	}
	if requested.referencedByCount {
		read.ReferencedByCount = &parts.referencedByCount
	}
	if requested.documentsOnly {
		read.ArtifactCount = &parts.artifactCount
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	core.RegisterApprovalGateTrees(reader, read.ApprovalGate)
	read.Artifacts = core.ArtifactReadsWithVersionCounts(ctx, parts.artifacts, parts.versionCounts, reader)
	read.OpenAsks = issueOpenAsksOf(parts.asks.Asks, reader)
	if read.Issue.Components.Mode == "none" {
		reader.TextOf(&read.ComponentsReasonTree, read.Issue.Components.Reason)
	}
	reader.Resolve()
	return read, nil
}

const filedFromPreviewLimit = 4096

func filedFromPreview(kind string, source *string) *string {
	if source == nil {
		return nil
	}
	doc := pmdoc.ReadForDisplay(*source, texttrees.ModeOfKind(kind))
	if !keepFirstWordedBlock(doc) {
		blank := ""
		return &blank
	}
	for budget := filedFromPreviewLimit; ; budget /= 2 {
		markdown, err := pmdoc.Render(doc)
		line := strings.TrimSuffix(markdown, "\n")
		if err == nil && line != "" && len(line) <= filedFromPreviewLimit {
			return &line
		}
		if budget == 0 {
			return nil
		}
		remaining := budget
		clipFiledFromText(doc, &remaining)
		if strings.TrimSpace(pmdoc.TextContent(doc)) == "" {
			return nil
		}
	}
}

func clipFiledFromText(node *pmdoc.Node, remaining *int) {
	for index, child := range node.Children {
		if *remaining == 0 {
			node.Children = node.Children[:index]
			return
		}
		if child.Type == "text" {
			prefix, shortened := text.HeadBytes(child.Text, *remaining)
			if prefix == "" {
				*remaining = 0
				node.Children = node.Children[:index]
				return
			}
			child.Text = prefix
			*remaining -= len(prefix)
			if shortened {
				*remaining = 0
			}
		} else if len(child.Children) == 0 {
			*remaining -= 1
		} else {
			clipFiledFromText(child, remaining)
		}
	}
}

func keepFirstWordedBlock(parent *pmdoc.Node) bool {
	for index, block := range parent.Children {
		if strings.TrimSpace(pmdoc.TextContent(block)) == "" {
			continue
		}
		switch block.Type {
		case "blockquote", "bullet_list", "list_item", "ordered_list":
			keepFirstWordedBlock(block)
		}
		if parent.Type == "ordered_list" && index > 0 {
			attrs, _ := parent.Attrs.Core.(pmdoc.OrderedListAttrs)
			attrs.Order = pmdoc.Some(attrs.Order.Or(1) + float64(index))
			parent.Attrs.Core = attrs
		}
		parent.Children = []*pmdoc.Node{block}
		return true
	}
	return false
}

func (s *server) readIssueParts(ctx context.Context, who model.Actor, key string, parts issueReadParts) (issueRead, error) {
	read := issueRead{asks: &asks.Answer{}}
	var links []model.ExternalLink
	issueCounts := map[string]int{}
	missing := false
	_, atCut := asof.CutFrom(ctx)

	first := &pgx.Batch{}
	boundIssueReadAtCut(ctx, first)
	form, arguments := issueRowReadForm(ctx, key, parts.progress)
	first.Queue(core.IssueRowStatements[form], arguments...).QueryRow(func(row pgx.Row) error {
		issue, progress, err := form.Scan(row)
		if errors.Is(err, pgx.ErrNoRows) {
			missing = true
			return nil
		}
		read.issue, read.progress = issue, progress
		return err
	})
	first.Queue(core.IssueExternalLinksStatement, key).Query(func(rows pgx.Rows) error {
		scanned, err := core.ScanExternalLinks(rows)
		links = scanned
		return err
	})
	switch {
	case parts.blocks && !atCut:
		viewer, held := core.ViewerFrom(ctx)
		if !held || access.SeesEveryRow(viewer) {
			viewer = model.Viewer{All: true}
		}
		first.Queue(issuePropertiesStatement, []string{key}, parts.planNeeds, refs.VisibilityArg(who), access.VisibilityArgument(viewer), parts.relations).QueryRow(func(row pgx.Row) error {
			var needs, neededBy []workflowstore.QualifiedNeedEdge
			var deletedBy []byte
			relations := &read.relations
			if err := row.Scan(&read.blocks, &needs, &neededBy, &relations.duplicate, &relations.duplicateTitle,
				&relations.filedFrom, &relations.filedKind, &relations.filedFromSource, &relations.filedFromEdited, &relations.filedFromDeleted, &deletedBy); err != nil {
				return err
			}
			deletedAt, actor, err := model.DeletedPostMark(relations.filedFromDeleted, deletedBy)
			if err != nil {
				return err
			}
			relations.filedFromDeleted, relations.filedFromDeletedBy = deletedAt, actor
			if parts.planNeeds {
				outgoing := planNeedsOf(needs)
				read.planNeeds = &outgoing
			}
			incoming := planNeededByOf(neededBy)
			read.planNeededBy = &incoming
			return nil
		})
	case parts.blocks:
		first.Queue(issueBlocksStatementAtCut, key).QueryRow(func(row pgx.Row) error {
			return row.Scan(&read.blocks)
		})
	case parts.planNeeds && !atCut:
		first.Queue(workflowstore.QualifiedNeedsOfStatement, []string{key}).Query(func(rows pgx.Rows) error {
			edges, err := workflowstore.ScanQualifiedNeedEdges(rows)
			needs := planNeedsOf(edges)
			read.planNeeds = &needs
			return err
		})
	}
	if parts.artifacts != issueArtifactsUnread {
		statement := core.IssueArtifactsStatement
		if parts.documentsOnly {
			statement = issueDocumentsStatement
			first.Queue(issueArtifactCountStatement, key).QueryRow(func(row pgx.Row) error {
				return row.Scan(&read.artifactCount)
			})
		}
		first.Queue(statement, key).Query(func(rows pgx.Rows) error {
			scanned, err := core.CollectArtifacts(rows)
			read.artifacts = scanned
			return err
		})
	}
	if parts.openAsks {
		var err error
		if read.asks, err = s.AskReads().Queue(ctx, first, asks.Reader{Who: who}, asks.OfIssue(key, asks.StateOpen, nil)); err != nil {
			return issueRead{}, err
		}
	}
	if parts.children {
		first.Queue(issueChildrenStatementAt(ctx), key).Query(func(rows pgx.Rows) error {
			scanned, err := scanIssueChildren(rows)
			read.children = scanned
			return err
		})
	}
	if parts.pullRequest && !atCut {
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
		first.Queue(core.IssueDesignGatesStatement, key, model.GatedStepsKnown).Query(func(rows pgx.Rows) error {
			scanned, err := core.ScanIssueDesignGates(rows)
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
	switch {
	case parts.conversationNodes && !atCut:
		viewer, held := core.ViewerFrom(ctx)
		if !held {
			viewer = *model.ServerViewer
		}
		first.Queue(issueCommentCountAndConversationNodesStatement, key, refs.VisibilityArg(who), access.VisibilityArgument(viewer)).QueryRow(func(row pgx.Row) error {
			var held bool
			if err := row.Scan(&read.commentCount, &held); err != nil {
				return err
			}
			read.conversationNodes = &held
			return nil
		})
	case parts.commentCount:
		first.Queue(issueCommentCountStatement, key).QueryRow(func(row pgx.Row) error {
			return row.Scan(&read.commentCount)
		})
	}
	if parts.referencedByCount && !atCut {
		store.QueueLocalSetting(first, "plan_cache_mode", "force_custom_plan")
		store.QueueLocalSetting(first, "work_mem", "8MB")
		if err := refs.QueueBacklinkCounts(ctx, first, who, "issue", []string{key}, nil, issueCounts); err != nil {
			return issueRead{}, err
		}
	}
	if err := s.Deps.Store.Pool.SendBatch(ctx, first).Close(); err != nil {
		return issueRead{}, err
	}
	if missing {
		return issueRead{}, pgx.ErrNoRows
	}
	read.issue.ExternalLinks = links
	read.referencedByCount = issueCounts[read.issue.Key]
	if err := core.HideUnseenIssueKeys(ctx, s.Deps.Store.Pool, []*[]string{&read.issue.UnmetBlockers, &read.blocks}); err != nil {
		return issueRead{}, err
	}
	if err := withoutUnseenPlanNeeds(ctx, s.Deps.Store.Pool, read.planNeeds, read.planNeededBy); err != nil {
		return issueRead{}, err
	}

	if err := s.readIssueDetails(ctx, who, &read, parts.artifacts, parts.children && !atCut); err != nil {
		return issueRead{}, err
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
func (s *server) readIssueDetails(ctx context.Context, who model.Actor, read *issueRead, artifacts issueArtifactsRead, childPlanNeeds bool) error {
	batch := &pgx.Batch{}
	listed := core.ArtifactPointers(read.artifacts)
	var applyArtifacts func()
	switch artifacts {
	case issueArtifactsWithHeads:
		read.heads = make(map[string]core.ArtifactHead, len(listed))
		applyArtifacts = core.QueueArtifactHeads(ctx, batch, listed, read.heads)
	case issueArtifactsWithLatest:
		read.versionCounts = make(map[string]int, len(listed))
		applyArtifacts = core.QueueLatestArtifactDetails(ctx, batch, listed, read.versionCounts)
	default:
		applyArtifacts = core.QueueArtifactDetails(ctx, batch, listed)
	}
	applyAsks := s.AskReads().QueueBeside(ctx, batch, who, read.asks)
	applyChildPlanNeeds := func() error { return nil }
	if childPlanNeeds && len(read.children) > 0 {
		applyChildPlanNeeds = queueChildPlanNeeds(ctx, s.Deps.Store.Pool, batch, read.children)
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

func issueOpenAsksOf(listed []asks.Shown, reader *texttrees.Reader) []core.IssueOpenAsk {
	openAsks := make([]core.IssueOpenAsk, len(listed))
	for index, read := range listed {
		openAsks[index].ShapedAsk.Ask, openAsks[index].LastReply = read.Wire(), read.LastReply
		reader.ShapeAsk(&openAsks[index].ShapedAsk)
	}
	return openAsks
}

func issueRowReadForm(ctx context.Context, key string, progress bool) (core.IssueRowForm, []any) {
	form, arguments := core.IssueRowFormAt(ctx, progress), []any{key}
	if viewer, held := core.ViewerFrom(ctx); held && !access.SeesEveryRow(viewer) {
		form.Visible = true
		arguments = append(arguments, access.VisibilityArgument(viewer))
	}
	return form, arguments
}

var issueBlocksStatement = issueBlocksSelect(`issue_links where target_key = $1 and kind = 'blocked_by'`)

var issueBlocksStatementAtCut = issueBlocksSelect(core.IssueCandidates(asof.IssuesNamingBlocker(`$1`)) + `
		cross join lateral (
			select l.issue_key from issue_links l
			where l.issue_key = candidate.candidate_key and l.target_key = $1 and l.kind = 'blocked_by' offset 0
		) l`)

var issuePropertiesStatement = `
	with current_links as (
		` + graphstore.CurrentTupleRead(`t.kind, t.to_kind, t.to_id`, `t.kind, t.to_kind, t.to_id, t.asserted`,
	`t.from_kind = 'issue' and t.from_id = ($1::text[])[1] and t.kind in ('duplicate_of', 'filed_from') and t.to_kind <> 'value' and $5::boolean`) + `
	), visible_links as (
		select link.kind, link.to_kind, link.to_id, ` + store.CanonicalUUID("link.to_id") + ` as item_id
		from current_links link
		join graph_nodes target on target.kind = link.to_kind and target.id = link.to_id
		where link.asserted and target.state <> 'gone'
		  and ` + refs.VisibleRow("target", "$3") + `
		  and ` + access.ProjectClause("target.project_key", "$4") + `
	), filed_item as (
		select 'dispatch://' || coalesce(a.issue_key, c.issue_key, m.issue_key, d.project_key || '/artifact/' || d.slug)
			|| '/' || link.to_kind || '/' || link.to_id as ref,
			link.to_kind,
			case when c.deleted_at is null and m.deleted_at is null then
				coalesce(a.question, ` + refs.StatusCommentBodySQL("c.body", "c.author", "$4") + `, m.body)
			end as source,
			case when c.deleted_at is null and m.deleted_at is null then coalesce(a.edited_at, c.edited_at, m.edited_at) end as edited_at,
			coalesce(c.deleted_at, m.deleted_at) as deleted_at,
			coalesce(c.deleted_by, m.deleted_by) as deleted_by
		from visible_links link
		left join ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Question, askrows.EditedAt) + ` a
			on link.to_kind = 'ask' and a.id = link.item_id and ` + access.ItemClause("a", "$4") + `
		left join comments c on link.to_kind = 'comment' and c.id = link.item_id and ` + access.ItemClause("c", "$4") + `
		left join messages m on link.to_kind = 'message' and m.id = link.item_id and ` + access.MessageClause("m", "$4") + `
		left join artifacts d on d.id = coalesce(a.artifact_id, c.artifact_id)
		where link.kind = 'filed_from'
	)
	select (` + issueBlocksSelect(`issue_links where target_key = ($1::text[])[1] and kind = 'blocked_by'`) + `),
		case when $2::boolean then ` + issuePlanNeedEdgesJSON(workflowstore.QualifiedNeedsOfStatement) + ` else '[]'::jsonb end,
		` + issuePlanNeedEdgesJSON(workflowstore.QualifiedNeedsIntoStatement) + `,
		coalesce((select to_id from visible_links where kind = 'duplicate_of' and to_kind = 'issue'), ''),
		(select i.title from visible_links link join issues i on i.key = link.to_id
		 where link.kind = 'duplicate_of' and link.to_kind = 'issue' and ` + access.ProjectClause("i.project_key", "$4") + `),
		coalesce((select ref from filed_item), ''),
		coalesce((select to_kind from filed_item where ref is not null), ''),
		(select source from filed_item where ref is not null),
		(select edited_at from filed_item where ref is not null),
		(select deleted_at from filed_item where ref is not null),
		(select deleted_by from filed_item where ref is not null)`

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

func scanIssuePullRequest(row pgx.Row) (*core.IssuePullRequest, error) {
	var pullRequest core.IssuePullRequest
	if err := row.Scan(&pullRequest.Repo, &pullRequest.Number, &pullRequest.State, &pullRequest.URL); err != nil {
		return nil, err
	}
	if pullRequest.URL == "" {
		pullRequest.URL = "https://github.com/" + pullRequest.Repo + "/pull/" + strconv.Itoa(pullRequest.Number)
	}
	return &pullRequest, nil
}

var issueChildrenStatement = issueChildrenSelect(`issues where parent_key = $1`, `subtree s
			join lateral (
				select key, status, updated_at
				from issues where parent_key = s.key
				offset 0
			) i on true`,
	`issues i join rollup r on r.root = i.key`, `where i.parent_key = $1 `)

var issueChildrenStatementAtCut = issueChildrenSelect(
	core.IssueCandidateChildren(`$1`, `c.key, c.status, c.updated_at`, `c`),
	`subtree s
			cross join lateral `+core.IssueCandidateChildren(`s.key`, `c.key, c.status, c.updated_at`, `i`),
	`rollup r
		cross join lateral (select c.key, c.title, c.status, c.claimed_by, c.claimed_at from issues c where c.key = r.root and c.parent_key = $1 offset 0) i`,
	``)

func issueChildrenStatementAt(ctx context.Context) string {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return issueChildrenStatementAtCut
	}
	return issueChildrenStatement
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
		       ` + core.IssueRowLinksColumn + `,
		       blockers.keys, blockers.details,
		       ` + core.IssueClaimColumns + `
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
		var claim core.ClaimScan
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
