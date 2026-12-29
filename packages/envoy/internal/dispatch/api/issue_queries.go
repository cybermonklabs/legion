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
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/issuelist"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func issueStatusOrderSQL(column string, placeOutside bool) string {
	var order strings.Builder
	order.WriteString("case " + column)
	for index, status := range model.IssueStatuses {
		fmt.Fprintf(&order, "\n\t\twhen '%s' then %d", status, index+1)
	}
	if placeOutside {
		fmt.Fprintf(&order, "\n\t\telse %d", issueStatusOutsidePlace)
	}
	order.WriteString("\n\t\tend")
	return order.String()
}

var issueStatusOutsidePlace = len(model.IssueStatuses) + 1

var issueStatusCase = issueStatusOrderSQL("i.status", false)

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

var listingTextsV1, listingTextsV1Limited = listingTextsV1Of(false), listingTextsV1Of(true)

func listingTextsV1Of(limited bool) listingTexts {
	return listingTextsOf(issueListProjectFilter, issueListOrder, func(filters string) string { return filters }, limited)
}

func textsForViewer[T any](ctx context.Context, everyRow, limited T) T {
	if access.SeesEveryRow(viewerFrom(ctx)) {
		return everyRow
	}
	return limited
}

func listingTextsOf(projectFilter, order string, pageFilters func(filters string) string, limited bool) listingTexts {
	in := func(filters string) string { return strings.Replace(filters, issueListProjectFilter, projectFilter, 1) }
	filters, filtersAtCut := in(issueListStoredFilters), in(issueListFiltersAtCut)
	if limited {
		filters = replaceTerm(filters, issueListParentFilter, issueListParentFilterLimited)
		filtersAtCut = replaceTerm(filtersAtCut, issueListParentFilter, issueListParentFilterLimited)
	}
	text := func(filters, pinnedJoin string, parameters int) listingText {
		return listingTextOf(filters, pageFilters(filters), pinnedJoin, order, parameters)
	}
	routed := func(pinnedJoin string, parameter int) listingText {
		return text(filters+"\n\t\t  and "+routeStatusPredicate(parameter), pinnedJoin, parameter)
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
		atCut:      listingQueryAtCut(filtersAtCut, projectFilter, order, false, limited),
		pagedAtCut: listingQueryAtCut(filtersAtCut, projectFilter, order, true, limited),
	}
}

var issuePinnedJoinV1 = issuePinnedJoin("$" + strconv.Itoa(issueListFiltersParameters+1))

func listingTextOf(filters, pageFilters, pinnedJoin, order string, parameters int) listingText {
	read := func(columns, filters string) string {
		return `with recursive ` + issueAdvancesFilterTermsStored + `
	select ` + columns + `
	from issues i` + pinnedJoin + `
	` + filters + issueMovedTypeGuard
	}
	ordered := `
	order by ` + order
	param := nextParameters(parameters)
	return listingText{
		keys: read(`i.key`, filters) + ordered,
		page: read(`i.key`, pageFilters) + ordered + `
	limit ` + param() + ` offset ` + param(),
		count: read(`count(*)`, filters),
		needsRoster: `select exists (` + read(`1`, filters+`
		  and (i.route is not null or i.claimed_by->>'kind' = 'session')`) + `)`,
	}
}

func listingQueryAtCut(filters, projectFilter, order string, paged, limited bool) string {
	param := nextParameters(issueListFiltersParameters)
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
	reads := listingReadsAtCut("filtered i", rows, projectFilter, limited)
	return `with recursive ` + reads.filterTerms + `, ` + issuePriorityFilterTermsOver(rows, projectFilter, issueListOpenFilterAtCut, limited) + `, matched as (
		select i.key, i.status, i.rank, i.created_at
		from ` + rows + ` i
		` + filters + `
	)` + pageTerms + `, filtered as (
		select ` + issueListRowColumns + inPage + `
		from ` + listed + ` cross join lateral (select one.* from issues one where one.key = ` + listed + `.key offset 0) i
	), ` + issueSummaryRead("filtered", "filtered i", total+issueSummaryColumns(issueAdvancesColumns, reads.values), reads,
		issueSummaryJoins(reads.values, issueProgressLateralAtCut, issueMovedJoin)) + `
	order by ` + order + `
`
}

func replaceTerm(statement, term, limited string) string {
	if strings.Count(statement, term) != 1 {
		panic("api: a listing for a caller who may not see every issue does not hold once the term it narrows: " + term)
	}
	return strings.Replace(statement, term, limited, 1)
}

func issueSummaryRead(rows, from, columns string, reads listingReads, joins string) string {
	return `subjects as (
		select key from ` + rows + `
	), ` + reads.walk + reads.advancesTerms + `, ` + reads.valueTerms + `
	select ` + columns + `
	from ` + from + `
	` + joins
}

type listingValues struct {
	parent, priorityColumns, repoColumns, joins string
}

var listingValuesWalked = listingValues{
	parent:          `i.parent_key`,
	priorityColumns: refs.IssuePriorityColumns,
	repoColumns:     refs.IssueRepoColumns,
	joins: issueComponentsJoin + `
	` + refs.IssueRepoJoin + `
	` + refs.IssuePriorityJoin,
}

func issuePinnedJoin(login string) string {
	return "\n\t\tjoin user_issue_state s on s.issue_key = i.key and s.login = " + login + " and s.pinned"
}

func nextParameters(last int) func() string {
	return func() string {
		last++
		return "$" + strconv.Itoa(last)
	}
}

type listingReads struct {
	filterTerms, advancesTerms, walk, valueTerms string
	values                                       listingValues
}

func issueInheritedValuesTerm(name, subjects string) string {
	return name + ` as materialized (
		select * from dispatch_issue_inherited_values(array(` + subjects + `), ` + asof.CutArgument + `)
	)`
}

func issueInheritedValuesTermsOn(chain, live string) string {
	return refs.BelowHiddenParentTerm("values_cut", chain) + `, ` +
		prioritystore.AdvancesTermsNamed("values_advances", prioritystore.AdvancesChainOf(chain), live) + `, ` +
		refs.IssuePriorityTermsNamed("values_priority", chain) + `, inherited_values as materialized (
		select v.issue_key, v.priority, v.priority_source, v.ids, v.revision, v.inherited
		from values_cut cut
		cross join lateral dispatch_issue_inherited_values(cut.starts, ` + asof.CutArgument + `) v
		where cut.starts is not null
		union all
		select a.issue_key collate "default", p.priority, p.source, a.ids, a.revision, a.inherited
		from values_advances a
		left join values_priority p on p.key = a.issue_key collate "default"
		where not exists (
			select 1 from values_cut cut cross join unnest(cut.starts) as below(key)
			where below.key = a.issue_key collate "default"
		)
	)`
}

func issuePriorityValuesTerm(values, resolved string) string {
	return resolved + ` as (
		select issue_key as key, priority, priority_source as source from ` + values + `
		where priority is not null
	)`
}

func issueAdvancesValuesTerm(values string, byteOrder bool) string {
	key := `issue_key`
	if byteOrder {
		key = `issue_key collate "C" as issue_key`
	}
	return `advances as (
		select ` + key + `, ids, revision, inherited from ` + values + `
	)`
}

func listingReadsAtCut(seed, rows, projectFilter string, limited bool) listingReads {
	const chain = "subjects_chain"
	reads := listingReads{
		filterTerms:   prioritiesLiveAtCutTerm + `, ` + issueAdvancesFilterTermsWalking(advancesLiveAtCut, true, nil, rows, projectFilter, limited),
		advancesTerms: issueAdvancesTermsOn(chain, issueAdvancesLiveAtCut),
		walk:          refs.IssueChainTermByKey(chain, seed, nil) + `, `,
		values:        listingValuesWalked,
	}
	priorityTerms := refs.IssuePriorityTermsOn(chain)
	if limited {
		reads.walk += issueInheritedValuesTermsOn(chain, issueAdvancesLiveAtCut) + `, `
		reads.advancesTerms = issueAdvancesValuesTerm("inherited_values", true)
		priorityTerms = issuePriorityValuesTerm("inherited_values", "priority_resolved")
	}
	reads.valueTerms = issueComponentsTermsAtCutOn(chain) + `, ` + refs.IssueRepoTermsOn(chain) + `, ` + priorityTerms
	return reads
}

const issueListRowColumns = `i.key, i.project_key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
		       i.repo, i.due_date, i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at,
		       i.claimed_by, i.claimed_at, i.tasks_done, i.tasks_total, i.closed_at`

const issueListFilters = `where ` + issueListProjectFilter + issueListFilterTerms

var issueListStoredFilters = strings.Replace(issueListFilters, issueListPriorityFilter, issueListPriorityFilterStored, 1)

var issueListFiltersAtCut = strings.Replace(issueListFilters, issueListOpenFilter, issueListOpenFilterAtCut, 1)

const issueListFiltersParameters = 17

const (
	issueListParentFilterLimited = `($3 = '' or (i.parent_key = $3 and exists (select 1 from issues parent_filter where parent_filter.key = $3)))`
)

const issueListFilterTerms = `
		  and ` + issueListStatusFilter + `
		  and ` + issueListParentFilter + issueListFilterTermsAfterParent

const issueListFilterTermsAfterParent = `
		  and ` + issueListUpdatedFromFilter + `
		  and ` + issueListLabelFilter + `
		  and ` + issueListOpenFilter + `
		  and ` + issueListPriorityFilter + `
		  and ` + issueListClosedFilter + `
		  and ` + issueListAdvancesFilter

const (
	issueListPriorityFilter = `((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or i.priority = any($7::smallint[])
		       or i.key in (select key from priority_inherited where priority = any($7::smallint[]))
		       or i.key in (select key from priority_none))`
	issueListPriorityFilterStored = `((cardinality($7::smallint[]) = 0 and not $8::boolean)
		       or exists (select 1 from issue_resolved r where r.issue_key = i.key and ` + priorityResolvedAskedV2 + `))`
	issueListAdvancesFilter = `((cardinality($11::text[]) = 0 and not $12::boolean and not $13::boolean)
		       or (not $15::boolean and (i.key in (select key from advancing where named or $13::boolean)
		           or ($12::boolean and i.key not in (select key from advancing))))
		       or ($15::boolean and i.key in (select key from advances_originating where named or $13::boolean)))`
)

const issueListFiltersV2Parameters = 18

const (
	issueListProjectFilter   = `($1 = '' or i.project_key = $1)`
	issueListProjectFilterV2 = `(cardinality($1::text[]) = 0 or i.project_key = any($1::text[]))`
	issueListOpenFilter      = `(not $6::boolean or i.closed_at is null)`
	issueListOpenFilterAtCut = `(not $6::boolean or i.open)`
)

const (
	issueListStatusFilter      = `(cardinality($2::text[]) = 0 or i.status = any($2::text[]))`
	issueListParentFilter      = `($3 = '' or i.parent_key = $3)`
	issueListUpdatedFromFilter = `($4::timestamptz is null or i.updated_at >= $4)`
	issueListClosedFilter      = `($9::timestamptz is null or i.closed_at >= $9)
		  and ($10::timestamptz is null or i.closed_at < $10)`
	issueListUpdatedToFilter = `($18::timestamptz is null or i.updated_at < $18)`
)

const issueListLabelFilter = `($5::text[] = '{}' or (cardinality(i.labels) > 0 and translate(i.labels::text, $16::text, $17::text)::text[] @> $5))`

var issueListOrder = issueStatusCase + `, i.rank asc, i.created_at asc, i.key asc`

const issueClaimColumns = `i.claimed_by, i.claimed_at`

const issueProgressColumns = `i.tasks_done, i.tasks_total, coalesce(progress.children_done, 0), coalesce(progress.children_total, 0)`

const issueProgressColumnsUnread = `null::integer, null::integer, 0::bigint, 0::bigint`

const issueProgressLateral = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from issues c where c.parent_key = i.key
	) progress on true`

var issueProgressLateralAtCut = `
	left join lateral (
		select count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from ` + issueCandidateChildren(`i.key`, `c.status`, `c`) + `
	) progress on true`

func issueCandidates(candidates string) string {
	return `(select distinct n.issue_key as candidate_key from (` + candidates + `) n) candidate`
}

func issueCandidateChildren(parent, columns, alias string) string {
	return issueCandidates(asof.IssuesNamingParent(parent)) + `
		cross join lateral (select ` + columns + ` from issues c where c.key = candidate.candidate_key and c.parent_key = ` + parent + ` offset 0) ` + alias
}

const issueAdvancesColumns = `coalesce(advances.ids, '{}'), coalesce(advances.revision, 0), coalesce(advances.inherited, '{}')`

var issueAdvancesTerms = prioritystore.AdvancesTermsJoining(issueAdvancesWalk, prioritystore.AdvancesLiveJoin)

var issueAdvancesTermsAtCut = prioritystore.AdvancesTermsJoining(issueAdvancesWalk, issueAdvancesLiveAtCut)

const issueAdvancesLiveAtCut = `priorities_live_at_cut live on live.id = cu.to_id`

var issueAdvancesWalk = `advances_chain as (
		select s.key as start, s.key as issue_key, 0 as depth
		from subjects s
		union all
		select c.start, p.parent_key, c.depth + 1
		from advances_chain c join issues p on p.key = c.issue_key
		where p.parent_key is not null and c.depth < ` + parentDepthCapSQL + `
	)`

func issueAdvancesTermsOn(chain, live string) string {
	return prioritystore.AdvancesTermsJoining(prioritystore.AdvancesChainOf(chain), live)
}

const priorityMembersLive = `join priority_nodes live on live.kind = '` + prioritystore.KindPriority + `' and live.id = m.priority_id
			and live.state = '` + prioritystore.StateLive + `'`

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

const issueAdvancesJoin = `left join advances on advances.issue_key = i.key`

const issueListAdvancesJoin = issueAdvancesJoin + ` collate "C"`

const advancesLiveNow = `priority_nodes n on n.kind = '` + prioritystore.KindPriority + `' and n.id = newest.to_id
			and n.state = '` + prioritystore.StateLive + `'`

const advancesLiveAtCut = `priorities_live_at_cut n on n.id = newest.to_id`

func issueAdvancesFilterTermsWalking(live string, atCut bool, seen func(alias string) string, rows, projectFilter string, limited bool) string {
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
	advancing := `advances_spread as (
		select s.key, s.named, 0 as depth from advances_stated s` + seedJoin + ` where not $15::boolean and (s.named or $12::boolean or $13::boolean)` + seedSeen + `
		union all
		select c.key, a.named, a.depth + 1
		from advances_spread a ` + children + `
		where a.depth < ` + parentDepthCapSQL + childSeen + `
	), advancing as (
		select key, bool_or(named) as named from advances_spread group by key
	)`
	origins := advancesOriginTerms("advances_relations", "advances_origin_keys", seen)
	if limited {
		advancing = `advances_candidates as (
		select i.key from ` + rows + ` i where (cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)
			and not $15::boolean and ` + projectFilter + ` and ` + issueListOpenFilterAtCut + `
	), advancing as (
		select c.issue_key as key, (c.ids || c.inherited) && $11::text[] as named
		from dispatch_issue_inherited_values(array(select key from advances_candidates), ` + asof.CutArgument + `) c
		where cardinality(c.ids) > 0 or cardinality(c.inherited) > 0
	)`
		origins = inheritedAdvancesOriginTerms("advances_origin_keys")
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
	), ` + advancing + `, advances_origin_keys as (
		select key from advances_stated where $15::boolean and (named or $13::boolean)
	), ` + origins + `, advances_originating as (
		select key, bool_or(priority = any($11::text[])) as named
		from advances_origins
		group by key
	)`
}

var issueAdvancesFilterTermsStored = `advances_originating as (
		select m.issue_key as key, bool_or(m.priority_id = any($11::text[])) as named
		from priority_members m
		` + priorityMembersLive + `
		where $15::boolean and not $13::boolean and m.own and not m.inherited and m.priority_id = any($11::text[])
		group by m.issue_key
		union all
		select m.issue_key, bool_or(m.priority_id = any($11::text[]))
		from priority_members m
		` + priorityMembersLive + `
		where $15::boolean and $13::boolean and m.own and not m.inherited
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
		where p.parent_key is not null and a.depth < ` + parentDepthCapSQL + stepSeen + `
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

func inheritedAdvancesOriginTerms(keys string) string {
	return `advances_origins as (
		select c.issue_key as key, unnest(c.origins) as priority
		from dispatch_issue_inherited_values(array(select key from ` + keys + `), ` + asof.CutArgument + `) c
	)`
}

func issuePriorityFilterTermsOver(rows, projectFilter, openFilter string, limited bool) string {
	resolved := refs.IssuePriorityTermsOfRows("priority_candidates", "priority_inherited")
	if limited {
		resolved = refs.IssuePriorityReadTermsOfRows("priority_candidates", "priority_inherited")
	}
	return `priority_candidates as (
		select i.key, i.parent_key, i.priority from ` + rows + ` i
		where (cardinality($7::smallint[]) > 0 or $8::boolean) and i.priority is null
		  and ` + projectFilter + ` and ` + openFilter + `
	), ` + resolved + `, priority_none as (
		select s.key from priority_candidates s
		where $8::boolean and not exists (select 1 from priority_inherited p where p.key = s.key)
	)`
}

func issueSummaryColumns(advances string, values listingValues) string {
	return `i.key, i.title, i.status, i.priority, i.rank, i.labels, ` + values.parent + `,
	       coalesce(blockers.keys, '{}'),
	       ` + advances + `,
	       ` + issueMovedColumns + `,
	       ` + values.priorityColumns + `,
	       i.assignee, i.route, i.updated_at, i.last_seq, ` + store.IssueRankRevisionOf("i.key") + `, coalesce(blockers.unmet, '{}'), i.created_by, i.created_at,
	       coalesce(spec.id, ''),
	       ` + issueClaimColumns + `,
	       case when i.closed_at is null then coalesce(open_asks.total, 0) else 0 end,
	       ` + issueProgressColumns + `,
	       ` + issueComponentsColumns + `,
	       ` + values.repoColumns + `,
	       to_char(i.due_date, 'YYYY-MM-DD'),
	       i.closed_at, ` + cancelledCloseSequence
}

const cancelledCloseSequence = `case when i.status = 'done' then coalesce((
	select case when e.payload #>> '{close,disposition}' = 'cancelled' then e.seq else 0 end
	from events e where e.issue_key = i.key and e.type = 'issue.closed' and e.seq <= i.last_seq
	order by e.seq desc limit 1
), 0) else 0 end`

const issueMovedColumns = `moved.created_at, moved.actor`

var issueMovedJoin = issueMovedJoinWhere("$14")

func issueMovedJoinWhere(moved string) string {
	return backlogMoveLateral("i", moved+`::boolean and i.status in (`+store.QuoteLiterals(priorityBacklogStatuses)+`)`)
}

const issueSummaryPrimaryArtifactJoin = `left join (
		select a.issue_key, a.id::text as id
		from artifacts a
		where a.is_primary
	) spec on spec.issue_key = i.key`

func pageBlockerTerms(issueKeyIn string) string {
	return `page_links as materialized (
		select l.issue_key, l.target_key
		from issue_links l
		where l.kind = 'blocked_by' and ` + issueKeyIn + `
	), page_targets as materialized (
		select t.key, t.status, t.parent_key,
		       t_delivery.integrations, t_delivery.qualified, t_delivery.owed, t_delivery.close_disposition
		from issues t` + store.IssueBlockerDecisionJoin("t") + `
		where t.key = any(array(select target_key from page_links))
	)`
}

var issueSummaryBlockersJoin = `left join (
		with ` + pageBlockerTerms(`l.issue_key in (select key from subjects)`) + `
		select judged.issue_key, judged.keys, ` +
	store.UnseenBlockersHold("judged.unmet", "judged.unseen", "judged.issue_key", asof.CutArgument) + ` as unmet
		from (
			select pl.issue_key, array_agg(pl.target_key order by pl.target_key) as keys,
			       issue_unmet_blockers(jsonb_object_agg(pl.target_key, ` +
	store.IssueBlockerFact("pt", "pt", "pl.issue_key") + `) filter (where pt.key is not null)) as unmet,
			       bool_or(pt.key is null) as unseen
			from page_links pl
			left join page_targets pt on pt.key = pl.target_key
			group by pl.issue_key
		) judged
	) blockers on blockers.issue_key = i.key`

func issueSummaryJoins(values listingValues, progress, moved string) string {
	return issueSubjectsJoins + `
	` + progress + `
	` + issueListAdvancesJoin + `
	` + values.joins + `
	` + moved
}

var issueSubjectsJoins = issueSummaryBlockersJoin + `
	` + issueSummaryPrimaryArtifactJoin + `
	left join (
		select a.issue_key, count(*) as total
		from asks a
		where a.state = 'open' and a.issue_key in (select key from subjects)
		group by a.issue_key
	) open_asks on open_asks.issue_key = i.key`

const (
	maxRepoLabel16      = len(repoLabelPrefix) + 39 + 1 + 100
	unsetPriorityFilter = "none"
	noAdvancesFilter    = "none"
	anyAdvancesFilter   = "any"
)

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

type claimScan struct {
	actor []byte
	at    *time.Time
}

func (c *claimScan) targets() []any { return []any{&c.actor, &c.at} }

func (c *claimScan) resolve(key string) (*model.IssueClaim, error) {
	return c.resolveWith(key, nil)
}

func (c *claimScan) resolveWith(key string, actors actorDecodeCache) (*model.IssueClaim, error) {
	if len(c.actor) == 0 || c.at == nil {
		return nil, nil
	}
	actor, err := actors.decode(c.actor)
	if err != nil {
		return nil, fmt.Errorf("decode issue %s claim actor: %w", key, err)
	}
	claim := model.IssueClaim{At: *c.at}
	if actor != nil {
		claim.Actor = *actor
	}
	return &claim, nil
}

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

type advancesScan struct {
	ids       []string
	revision  int64
	inherited []string
}

func (a *advancesScan) targets() []any { return []any{&a.ids, &a.revision, &a.inherited} }

func (a *advancesScan) resolve() []model.IssueAdvance {
	if len(a.ids) > 1 {
		slices.Sort(a.ids)
	}
	if len(a.inherited) > 1 {
		slices.Sort(a.inherited)
	}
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

func labelKey(label string) string {
	return strings.Map(leastFold, label)
}

func leastFold(r rune) rune {
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return least
}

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

func normalizeIssueLabels(values []string) ([]string, error) {
	return normalizeLabels(values, callerLabelLimit)
}

type labelLimit func(key string) (units int, counted bool)

func callerLabelLimit(string) (int, bool) {
	return contracts.IssueLabelMax, true
}

func labelFilterLimit(key string) (int, bool) {
	if strings.HasPrefix(key, repoLabelPrefix) {
		return maxRepoLabel16, true
	}
	return contracts.IssueLabelMax, true
}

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
		if length := text.Units16(label); length == 0 || (units > 0 && length > units) {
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

func (s *server) listIssues(w http.ResponseWriter, r *http.Request) {
	if refuseListingFilterAtCut(w, r) {
		return
	}
	query := r.URL.Query()
	order := strings.TrimSpace(query.Get("order"))
	if order != "" && order != issuelist.SortStatus && order != issuelist.SortRank {
		writeError(w, r, apicode.InvalidQuery, "order must be status or rank")
		return
	}
	pinned := query.Get("pinned") == "true"
	login := ""
	if pinned {
		actor, ok := s.actingPersonWithCredential(w, r)
		if !ok {
			return
		}
		login = actor.ID
	}
	project := strings.TrimSpace(query.Get("project"))
	statuses := parseStatusFilter(query["status"])
	parent := strings.TrimSpace(query.Get("parent"))
	warnOfALoneCR(r, "label", query["label"]...)
	labels, err := normalizeLabels(query["label"], labelFilterLimit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for index, label := range labels {
		labels[index] = labelKey(label)
	}
	labelsFrom, labelsTo := labelFoldMap(labels)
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
	accesslog.NoteAdvancesForm(r.Context(), len(advances), noAdvances || anyAdvances)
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
			listing := textsForViewer(r.Context(), priorityListings, priorityListingsLimited)
			s.streamIssues(w, r, deadline, listing.keys, []any{priority, open}, false, nil)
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
		writeError(w, r, apicode.InvalidQuery, refusal)
		return
	}
	everyRow, limited := listingTextsV1, listingTextsV1Limited
	switch {
	case order == issuelist.SortRank && project == "":
		everyRow, limited = rankListingsV1, rankListingsV1Limited
	case order == issuelist.SortRank:
		everyRow, limited = rankProjectListingsV1, rankProjectListingsV1Limited
	}
	texts := textsForViewer(r.Context(), everyRow, limited)
	read := texts.now.pick(pinned)
	streamed := page == nil && !atCut
	var roster *routeRoster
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
		s.writeHandlerError(w, r, err)
		return
	}
	if !s.finishIssueListing(w, r, issues, page != nil, roster) {
		return
	}
	s.shapeComponentsReasons(r, issues)
	if page == nil {
		WriteJSON(w, http.StatusOK, issues)
		return
	}
	WriteJSON(w, http.StatusOK, page.holding(issues, total))
}

func (s *server) finishIssueListing(w http.ResponseWriter, r *http.Request, issues []displaymodel.IssueSummary, paged bool, roster *routeRoster) bool {
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		prefix := ""
		if paged {
			prefix = "/issues"
		}
		if err := s.issueSummariesAtTheCut(r.Context(), issues, prefix); err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		if err := projectIssueSummariesAtTheCut(r.Context(), s.deps.Store.Pool, issues); err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		return true
	}
	if issueSummariesNeedRoster(issues) {
		if roster == nil {
			current := s.routeRosterOrUnknown(r.Context())
			roster = &current
		}
		now := s.clock().Now()
		for index := range issues {
			roster.judge(&issues[index], now)
		}
	}
	return true
}

func (s *server) shapeComponentsReasons(r *http.Request, rows []displaymodel.IssueSummary) {
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	for index := range rows {
		componentsReasonOf(reader, &rows[index])
	}
	reader.resolve()
}

func componentsReasonOf(reader *displayTreeReader, issue *displaymodel.IssueSummary) {
	if issue.Components.Mode == "none" {
		reader.textOf(&issue.ComponentsReasonTree, issue.Components.Reason)
	}
}

type actorDecodeCache map[string]*model.Actor

func (c actorDecodeCache) decode(raw []byte) (*model.Actor, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if c != nil {
		if cached, ok := c[string(raw)]; ok {
			return cloneActor(cached), nil
		}
	}
	var decoded *model.Actor
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	if c != nil {
		c[string(raw)] = decoded
	}
	return cloneActor(decoded), nil
}

type ownedActor struct {
	actor  model.Actor
	origin model.ActorOrigin
	act    model.ActorAct
}

func cloneActor(src *model.Actor) *model.Actor {
	if src == nil {
		return nil
	}
	buf := &ownedActor{actor: *src}
	if src.Origin != nil {
		buf.origin = *src.Origin
		buf.actor.Origin = &buf.origin
	}
	if src.Owner != nil {
		owner := *src.Owner
		buf.actor.Owner = &owner
	}
	if src.Service != nil {
		service := *src.Service
		buf.actor.Service = &service
	}
	if src.Project != nil {
		project := *src.Project
		buf.actor.Project = &project
	}
	if src.Act != nil {
		buf.act = *src.Act
		if src.Act.Scopes != nil {
			buf.act.Scopes = slices.Clone(src.Act.Scopes)
		}
		buf.actor.Act = &buf.act
	}
	if src.Credential != nil {
		credential := *src.Credential
		credential.Scopes = slices.Clone(src.Credential.Scopes)
		credential.Projects = slices.Clone(src.Credential.Projects)
		if src.Credential.CI != nil {
			run := *src.Credential.CI
			credential.CI = &run
		}
		buf.actor.Credential = &credential
	}
	if src.Viewer != nil {
		viewer := *src.Viewer
		viewer.Sees = slices.Clone(src.Viewer.Sees)
		viewer.Lists = slices.Clone(src.Viewer.Lists)
		buf.actor.Viewer = &viewer
	}
	return &buf.actor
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
	if issue.Eligible != nil {
		w.out = append(w.out, `,"eligible":`...)
		w.out = strconv.AppendBool(w.out, *issue.Eligible)
	}
	if issue.UnmetBlockers != nil {
		w.out = append(w.out, `,"unmet_blockers":`...)
		w.out = appendJSONStringSlice(w.out, issue.UnmetBlockers)
	}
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

type issueSummaryRow struct {
	issue      displaymodel.IssueSummary
	createdBy  []byte
	movedBy    []byte
	unmet      []*string
	advances   advancesScan
	claim      claimScan
	progress   progressScan
	components componentsScan
	repo       repoScan
}

func (r *issueSummaryRow) targets(leading ...any) []any {
	targets := append(leading, &r.issue.Key, &r.issue.Title, &r.issue.Status, &r.issue.Priority, &r.issue.Rank, &r.issue.Labels, &r.issue.Parent, &r.issue.BlockedBy)
	targets = append(targets, r.advances.targets()...)
	targets = append(targets, &r.issue.MovedAt, &r.movedBy, &r.issue.ResolvedPriority, &r.issue.PriorityFrom)
	targets = append(targets, &r.issue.Assignee, &r.issue.Route, &r.issue.UpdatedAt, &r.issue.LastSeq, &r.issue.RankRevision, &r.unmet, &r.createdBy, &r.issue.CreatedAt, &r.issue.PrimaryArtifactID)
	targets = append(targets, r.claim.targets()...)
	targets = append(targets, &r.issue.OpenAsks)
	targets = append(targets, r.progress.targets()...)
	targets = append(targets, r.components.targets()...)
	targets = append(targets, r.repo.targets()...)
	return append(targets, &r.issue.DueDate, &r.issue.ClosedAt, &r.issue.CancelledCloseSeq)
}

// summaryEligibility answers whether any blocker holds the issue, and the unmet blockers its
// reader sees: a null in their place is what the reader does not see and what holds the issue
// (store.UnseenBlockersHold), and is named to nobody.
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

func (r *issueSummaryRow) resolveWith(actors actorDecodeCache) (displaymodel.IssueSummary, error) {
	issue := r.issue
	model.NormalizeIssueDependencies(&issue.BlockedBy, &issue.Needs)
	issue.IssueEligibility = summaryEligibility(r.unmet)
	var err error
	if issue.CreatedBy, err = actors.decode(r.createdBy); err != nil {
		return displaymodel.IssueSummary{}, fmt.Errorf("decode issue %s created_by actor: %w", issue.Key, err)
	}
	if issue.MovedBy, err = actors.decode(r.movedBy); err != nil {
		return displaymodel.IssueSummary{}, fmt.Errorf("decode issue %s moved_by actor: %w", issue.Key, err)
	}
	if issue.Repo, issue.ResolvedRepo, err = r.repo.resolve(issue.Key); err != nil {
		return displaymodel.IssueSummary{}, err
	}
	claim, err := r.claim.resolveWith(issue.Key, actors)
	if err != nil {
		return displaymodel.IssueSummary{}, err
	}
	issue.Claim = claim
	issue.Advances = r.advances.resolve()
	issue.AdvancesRevision = r.advances.revision
	issue.Progress = r.progress.resolve()
	issue.Components = r.components.resolve(issue.Key)
	return issue, nil
}

func (s *server) queryListingAtCut(ctx context.Context, listQuery string, arguments []any, scan func(pgx.Rows) error) error {
	batch := &pgx.Batch{}
	queueLocalSetting(batch, "plan_cache_mode", "force_custom_plan")
	queueLocalSetting(batch, "enable_material", "off")
	batch.Queue(listQuery, arguments...).Query(scan)
	return s.deps.Store.Pool.SendBatch(ctx, batch).Close()
}

func (s *server) scanIssueSummaries(ctx context.Context, listQuery string, arguments []any) ([]displaymodel.IssueSummary, error) {
	issues := []displaymodel.IssueSummary{}
	err := s.queryListingAtCut(ctx, listQuery, arguments, func(rows pgx.Rows) error {
		actors := make(actorDecodeCache)
		var row issueSummaryRow
		targets := row.targets()
		for rows.Next() {
			row = issueSummaryRow{}
			if err := rows.Scan(targets...); err != nil {
				return err
			}
			issue, err := row.resolveWith(actors)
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
		actors := make(actorDecodeCache)
		var row issueSummaryRow
		var inPage bool
		targets := row.targets(&total, &inPage)
		for rows.Next() {
			row = issueSummaryRow{}
			if err := rows.Scan(targets...); err != nil {
				return err
			}
			if !inPage {
				continue
			}
			issue, err := row.resolveWith(actors)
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
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	var shape readShape
	parts := everyIssueReadPart
	for _, option := range []struct {
		key, value string
		apply      func()
	}{
		{"referenced_by_count", "none", func() { parts.referencedByCount = false }},
		{"artifacts", "documents", func() { parts.documentsOnly = true }},
		{"versions", "latest", func() { parts.artifacts = issueArtifactsWithLatest }},
	} {
		given, err := singleReadForm(query[option.key], option.key, option.value)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if given {
			option.apply()
			shape.members = append(shape.members, readShapeMember{option.key, option.value})
		}
	}
	noteReadShape(r.Context(), shape)
	trees := wantsDisplayTrees(r)
	read, err := s.readIssue(r.Context(), who, r.PathValue("key"), trees, parts)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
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

func singleReadForm(values []string, key, value string) (bool, error) {
	switch {
	case len(values) == 0:
		return false, nil
	case len(values) == 1 && values[0] == value:
		return true, nil
	}
	return false, errorf(apicode.InvalidQuery, "%s must be given once, as %s", key, value)
}

type issueDetail struct {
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
	PullRequest          *issuePullRequest               `json:"pull_request,omitzero"`
	ApprovalGate         []displaymodel.ApprovalGateLine `json:"approval_gate,omitempty"`
	CommentCount         int                             `json:"comment_count,omitempty"`
	Artifacts            []artifactRead                  `json:"artifacts"`
	ArtifactCount        *int                            `json:"artifact_count,omitempty"`
	OpenAsks             []issueOpenAsk                  `json:"open_asks"`
	Children             []model.IssueChild              `json:"children"`
	DesignGates          []issueDesignGate               `json:"design_gates"`
	ReferencedByCount    *int                            `json:"referenced_by_count"`
	ComponentsReasonTree displaymodel.DisplayTree        `json:"components_reason_tree,omitempty"`
}

type issuePullRequest struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state" enum:"open,merged,closed"`
	URL    string `json:"url"`
}

type issueReadParts struct {
	artifacts     issueArtifactsRead
	documentsOnly bool

	progress bool

	blocks, openAsks, children, commentCount, designGates, referencedByCount, pullRequest, approvalGate bool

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
	artifacts: issueArtifactsWithVersions, progress: true, blocks: true, planNeeds: true, openAsks: true, children: true,
	commentCount: true, designGates: true, referencedByCount: true, pullRequest: true, approvalGate: true,
}

type issueRead struct {
	issue             model.Issue
	progress          model.IssueProgress
	blocks            []string
	planNeeds         *[]model.IssuePlanNeed
	planNeededBy      *[]model.IssuePlanNeed
	artifacts         []model.Artifact
	heads             map[string]artifactHead
	artifactCount     int
	versionCounts     map[string]int
	asks              []model.Ask
	replies           map[string]model.AskLastReply
	children          []model.IssueChild
	commentCount      int
	designGates       []issueDesignGate
	gatedSteps        []string
	referencedByCount int
	pullRequest       *issuePullRequest
}

func (s *server) readIssue(ctx context.Context, who model.Actor, key string, trees bool, requested issueReadParts) (issueDetail, error) {
	parts, err := s.readIssueParts(ctx, who, key, requested)
	if err != nil {
		return issueDetail{}, err
	}
	read := issueDetail{
		Issue: parts.issue, Blocks: parts.blocks, PlanNeeds: parts.planNeeds, PlanNeededBy: parts.planNeededBy,
		Progress: parts.progress, PullRequest: parts.pullRequest,
		CommentCount: parts.commentCount, Children: parts.children, DesignGates: parts.designGates,
		ApprovalGate: issueApprovalGate(parts.issue, parts.gatedSteps, parts.artifacts),
	}
	if requested.referencedByCount {
		read.ReferencedByCount = &parts.referencedByCount
	}
	if requested.documentsOnly {
		read.ArtifactCount = &parts.artifactCount
	}
	reader := s.readDisplayTrees(ctx, trees)
	registerApprovalGateTrees(reader, read.ApprovalGate)
	read.Artifacts = artifactReadsWithVersionCounts(ctx, parts.artifacts, parts.versionCounts, reader)
	read.OpenAsks = issueOpenAsksOf(parts.asks, parts.replies, reader)
	if read.Issue.Components.Mode == "none" {
		reader.textOf(&read.ComponentsReasonTree, read.Issue.Components.Reason)
	}
	reader.resolve()
	return read, nil
}

func (s *server) readIssueParts(ctx context.Context, who model.Actor, key string, parts issueReadParts) (issueRead, error) {
	var read issueRead
	var links []model.ExternalLink
	issueCounts := map[string]int{}
	missing := false
	_, atCut := asof.CutFrom(ctx)

	first := &pgx.Batch{}
	boundIssueReadAtCut(ctx, first)
	query, arguments := issueRowReadQuery(ctx, key, parts.progress)
	first.Queue(query, arguments...).QueryRow(func(row pgx.Row) error {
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
	switch {
	case parts.blocks && !atCut:
		first.Queue(issueBlocksAndPlanNeedsStatement, []string{key}, parts.planNeeds).QueryRow(func(row pgx.Row) error {
			var needs, neededBy []workflowstore.QualifiedNeedEdge
			if err := row.Scan(&read.blocks, &needs, &neededBy); err != nil {
				return err
			}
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
		statement := issueArtifactsStatement
		if parts.documentsOnly {
			statement = issueDocumentsStatement
			first.Queue(issueArtifactCountStatement, key).QueryRow(func(row pgx.Row) error {
				return row.Scan(&read.artifactCount)
			})
		}
		first.Queue(statement, key).Query(func(rows pgx.Rows) error {
			scanned, err := collectArtifacts(rows)
			read.artifacts = scanned
			return err
		})
	}
	if parts.openAsks {
		first.Queue(readerIssueAsksQueryOpen, key, refs.VisibilityArg(who)).Query(func(rows pgx.Rows) error {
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
		queueLocalSetting(first, "plan_cache_mode", "force_custom_plan")
		queueLocalSetting(first, "work_mem", "8MB")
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
	var projection issueKeyProjection
	projection.issue(&read.issue)
	projection.lists = append(projection.lists, &read.blocks)
	projection.children = &read.children
	if err := projection.apply(ctx, s.deps.Store.Pool, false); err != nil {
		return issueRead{}, err
	}
	read.issue.ExternalLinks = links
	read.referencedByCount = issueCounts[read.issue.Key]
	if err := withoutUnseenPlanNeeds(ctx, s.deps.Store.Pool, read.planNeeds, read.planNeededBy); err != nil {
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
	listed := artifactPointers(read.artifacts)
	var applyArtifacts func()
	switch artifacts {
	case issueArtifactsWithHeads:
		read.heads = make(map[string]artifactHead, len(listed))
		applyArtifacts = queueArtifactHeads(ctx, batch, listed, read.heads)
	case issueArtifactsWithLatest:
		read.versionCounts = make(map[string]int, len(listed))
		applyArtifacts = queueLatestArtifactDetails(ctx, batch, listed, read.versionCounts)
	default:
		applyArtifacts = queueArtifactDetails(ctx, batch, listed)
	}
	applyAsks := queueAskReadDetails(ctx, batch, who, askReadPointers(read.asks))
	applyChildPlanNeeds := func() error { return nil }
	if childPlanNeeds && len(read.children) > 0 {
		applyChildPlanNeeds = queueChildPlanNeeds(ctx, s.deps.Store.Pool, batch, read.children)
	}
	if batch.Len() == 0 {
		return nil
	}
	if err := s.deps.Store.Pool.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	applyArtifacts()
	if err := applyAsks(); err != nil {
		return err
	}
	return applyChildPlanNeeds()
}

type issueOpenAsk struct {
	shapedAsk
	LastReply *model.AskLastReply `json:"last_reply"`
}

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

func (s *server) loadIssue(ctx context.Context, q store.Queryer, key string) (model.Issue, error) {
	issue, _, err := s.loadIssueWithProgress(ctx, q, key)
	return issue, err
}

func (s *server) loadIssues(ctx context.Context, q store.Queryer, keys []string) (map[string]model.Issue, error) {
	issues := make(map[string]model.Issue, len(keys))
	err := readIssueRows(ctx, q, issueRowsStatement, keys, func(issue model.Issue) { issues[issue.Key] = issue })
	return issues, err
}

func loadIssueEventPayloads(ctx context.Context, q store.Queryer, keys []string) (map[string]model.IssueEventPayload, error) {
	payloads := make(map[string]model.IssueEventPayload, len(keys))
	var ancestors []string
	err := readIssueRows(ctx, q, issueEventRowsStatement, keys, func(issue model.Issue) {
		payload := model.NewIssueEventPayload(issue, model.ReferenceChanges{})
		payload.Ancestors = ancestors
		if payload.Ancestors == nil {
			payload.Ancestors = []string{}
		}
		payloads[issue.Key] = payload
	}, &ancestors)
	return payloads, err
}

func readIssueRows(ctx context.Context, q store.Queryer, statement string, keys []string, each func(model.Issue), extra ...any) error {
	if len(keys) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, statement, keys)
	if err != nil {
		return err
	}
	defer rows.Close()
	var links []byte
	columns := append([]any{&links}, extra...)
	for rows.Next() {
		issue, _, err := scanIssueRow(rows, columns...)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(links, &issue.ExternalLinks); err != nil {
			return fmt.Errorf("decode the external links of %s: %w", issue.Key, err)
		}
		each(issue)
	}
	return rows.Err()
}

var issueRowStatement = issueRowCTEsStart + issueRowSelect(`select $1::text as key`, ``, `i.key = $1`, issueAdvancesTerms, issueComponentsTerms, ``, false)

var issueRowWithProgressStatement = issueRowCTEsStart + issueRowSelect(`select $1::text as key`, ``, `i.key = $1`, issueAdvancesTerms, issueComponentsTerms, issueProgressLateral, false)

var issueRowAdvancesTermsAtCut = prioritiesLiveAtCutTerm + `,
		` + issueAdvancesTermsAtCut

var (
	issueRowStatementAtCut             = issueRowCTEsStart + issueRowSelect(`select $1::text as key`, ``, `i.key = $1`, issueRowAdvancesTermsAtCut, issueComponentsTermsAtCut, ``, true)
	issueRowWithProgressStatementAtCut = issueRowCTEsStart + issueRowSelect(`select $1::text as key`, ``, `i.key = $1`, issueRowAdvancesTermsAtCut, issueComponentsTermsAtCut, issueProgressLateralAtCut, true)
)

var (
	issueRowVisible                  = issueRowCTEsStart + issueRowSelectWithInheritance(`select $1::text as key`, ``, `i.key = $1`, issueComponentsTerms, ``, false)
	issueRowWithProgressVisible      = issueRowCTEsStart + issueRowSelectWithInheritance(`select $1::text as key`, ``, `i.key = $1`, issueComponentsTerms, issueProgressLateral, false)
	issueRowVisibleAtCut             = issueRowCTEsStart + issueRowSelectWithInheritance(`select $1::text as key`, ``, `i.key = $1`, issueComponentsTermsAtCut, ``, true)
	issueRowWithProgressVisibleAtCut = issueRowCTEsStart + issueRowSelectWithInheritance(`select $1::text as key`, ``, `i.key = $1`, issueComponentsTermsAtCut, issueProgressLateralAtCut, true)
)

func issueRowReadQuery(ctx context.Context, key string, progress bool) (string, []any) {
	viewer := viewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return issueRowStatementAt(ctx, progress), []any{key}
	}
	_, atCut := asof.CutFrom(ctx)
	query := issueRowVisible
	switch {
	case atCut && progress:
		query = issueRowWithProgressVisibleAtCut
	case atCut:
		query = issueRowVisibleAtCut
	case progress:
		query = issueRowWithProgressVisible
	}
	return query, []any{key}
}

func issueRowStatementAt(ctx context.Context, progress bool) string {
	_, atCut := asof.CutFrom(ctx)
	switch {
	case atCut && progress:
		return issueRowWithProgressStatementAtCut
	case atCut:
		return issueRowStatementAtCut
	case progress:
		return issueRowWithProgressStatement
	}
	return issueRowStatement
}

var issueRowsStatement = issueRowCTEsStart + issueRowSelect(`select unnest($1::text[]) as key`, `,
		       `+issueRowLinksColumn, `i.key = any($1::text[])`, issueAdvancesTerms, issueComponentsTerms, issueProgressLateral, false)

var issueEventRowsStatement = issueRowCTEsStart + issueRowSelect(`select unnest($1::text[]) as key`, `,
		       `+issueRowLinksColumn+`,
		       `+refs.IssueAncestorsTerm("i.parent_key"), `i.key = any($1::text[])`, issueAdvancesTerms, issueComponentsTerms, issueProgressLateral, false)

const issueRowLinksColumn = `coalesce((select json_agg(json_build_object('url', l.url, 'kind', l.kind) order by l.url)
		                 from issue_external_links l where l.issue_key = i.key), '[]')`

func issueRowSelect(subjects, links, where, advances, components, progress string, atCut bool) string {
	return issueRowSelectOver(subjects, links, where, advances, components, progress, "", issueRowCTEsEnd, atCut)
}

func issueRowSelectWithInheritance(subjects, links, where, components, progress string, atCut bool) string {
	chain := issueInheritedValuesTerm("read_inherited", `select i.key from subjects s join issues i on i.key = s.key`) + `, `
	values := `, ` + refs.IssueRepoTerms + `, ` + issuePriorityValuesTerm("read_inherited", "priority_resolved")
	return issueRowSelectOver(subjects, links, where, issueAdvancesValuesTerm("read_inherited", false), components, progress, chain, values, atCut)
}

func issueRowSelectOver(subjects, links, where, advances, components, progress, chain, values string, atCut bool) string {
	progressColumns := issueProgressColumnsUnread
	if progress != "" {
		progressColumns = issueProgressColumns
	}
	return subjects + `),
		` + chain + advances + `,
		` + components + values + issueRowColumns(atCut) + progressColumns +
		issueRowColumnsAfterProgress + links + issueRowFrom + progress + issueRowJoins + where + "\n\t"
}

const issueRowCTEsStart = `
		with recursive subjects as (`

var issueRowCTEsEnd = `,
		` + refs.IssueRepoTerms + `,
		` + refs.IssuePriorityTerms

const issueRowColumnsBeforeParent = `
		select i.key, i.project_key, i.number, i.title, i.status, i.priority, i.rank, i.labels, `

var issueRowColumnsAfterParent = `,
		       coalesce((select array_agg(l.target_key order by l.target_key) from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'), '{}'),
		       ` + issueAdvancesColumns + `,
		       `

const issueRowColumnsAfterPriority = `,
		       i.assignee, i.route, i.created_by, i.created_at, i.updated_at, i.closed_at,
		       coalesce((select a.id::text from artifacts a where a.issue_key = i.key and a.is_primary), ''),
		       `

var issueRowColumnsAfterDecisions = `), ''), -- kept for one release: compat-objects
		       i.last_seq, ` + store.IssueRankRevisionOf("i.key") + `, ` + store.RequestUnmetBlockersOf("i.key", asof.CutArgument) + `, ` + issueClaimColumns + `,
		       `

func issueRowColumns(atCut bool) string {
	return issueRowColumnsBeforeParent + "i.parent_key" + issueRowColumnsAfterParent + refs.IssuePriorityColumns + issueRowColumnsAfterPriority +
		issueRowRoleDocument(model.ArtifactRoleVerification, atCut) + `,
		       ` + issueRowRoleDocument(model.ArtifactRolePlan, atCut) + `,
		       coalesce((select a.id::text ` + refs.DecisionsDocumentOf("i.key", atCut) + issueRowColumnsAfterDecisions
}

func issueRowRoleDocument(role string, atCut bool) string {
	document := roleDocumentFrom("a", "", "i.key", role) + roleHolderFirst
	if atCut {
		document = ` from artifacts a where a.issue_key = i.key and ` + inboxsql.DocumentRolePredicate("a", role)
	}
	return `coalesce((select a.id::text` + document + `), '')`
}

var issueRowLiveColumns = issueRowColumns(false)

var issueRowColumnsAfterProgress = `,
		       ` + issueComponentsColumns + `,
		       ` + refs.IssueRepoColumns + `, to_char(i.due_date, 'YYYY-MM-DD'), ` + cancelledCloseSequence

const issueRowFrom = `
		from issues i
		`

var issueRowJoins = `
		` + issueAdvancesJoin + `
		` + issueComponentsJoin + `
		` + refs.IssueRepoJoin + `
		` + refs.IssuePriorityJoin + `
		where `

const issueExternalLinksStatement = `select url, kind from issue_external_links where issue_key = $1 order by url`

var issueBlocksStatement = issueBlocksSelect(`issue_links where target_key = $1 and kind = 'blocked_by'`)

var issueBlocksStatementAtCut = issueBlocksSelect(issueCandidates(asof.IssuesNamingBlocker(`$1`)) + `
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

const issuePullRequestStatement = `
		select repo, number, state, url from pull_request_heads
		where issue_key = $1
		order by case state when 'open' then 0 when 'merged' then 1 else 2 end, ` + delivery.NewestMergeFirst + `
		limit 1
	`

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

func scanIssueRow(row pgx.Row, extra ...any) (model.Issue, model.IssueProgress, error) {
	var issue model.Issue
	var createdBy []byte
	var components componentsScan
	var claim claimScan
	var progress progressScan
	var repo repoScan
	var advances advancesScan
	var unmet []*string
	targets := []any{
		&issue.Key, &issue.Project, &issue.Number, &issue.Title, &issue.Status, &issue.Priority, &issue.Rank, &issue.Labels,
		&issue.Parent, &issue.BlockedBy,
	}
	targets = append(targets, advances.targets()...)
	targets = append(targets, &issue.ResolvedPriority, &issue.PriorityFrom)
	targets = append(targets,
		&issue.Assignee, &issue.Route, &createdBy, &issue.CreatedAt, &issue.UpdatedAt, &issue.ClosedAt,
		&issue.PrimaryArtifactID, &issue.VerificationArtifactID, &issue.PlanArtifactID, &issue.DecisionsArtifactID, &issue.LastSeq, &issue.RankRevision,
		&unmet,
	)
	targets = append(targets, claim.targets()...)
	targets = append(targets, progress.targets()...)
	targets = append(targets, components.targets()...)
	targets = append(targets, repo.targets()...)
	targets = append(targets, &issue.DueDate, &issue.CancelledCloseSeq)
	if err := row.Scan(append(targets, extra...)...); err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	own, resolvedRepo, err := repo.resolve(issue.Key)
	if err != nil {
		return model.Issue{}, model.IssueProgress{}, err
	}
	issue.Repo, issue.ResolvedRepo = own, resolvedRepo
	model.NormalizeIssueDependencies(&issue.BlockedBy, &issue.Needs)
	issue.IssueEligibility = summaryEligibility(unmet)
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

func (s *server) loadIssueWithProgress(ctx context.Context, q store.Queryer, key string) (model.Issue, model.IssueProgress, error) {
	var row pgx.Row
	if _, atCut := asof.CutFrom(ctx); atCut {
		row = q.QueryRow(ctx, issueRowWithProgressStatementAtCut, key)
	} else {
		row = q.QueryRow(ctx, issueRowWithProgressStatement, key)
	}
	issue, progress, err := scanIssueRow(row)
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

var issueChildrenStatement = issueChildrenSelect(`issues where parent_key = $1`, `subtree s
			join lateral (
				select key, status, updated_at
				from issues where parent_key = s.key
				offset 0
			) i on true`,
	`issues i join rollup r on r.root = i.key`, `where i.parent_key = $1 `)

var issueChildrenStatementAtCut = issueChildrenSelect(
	issueCandidateChildren(`$1`, `c.key, c.status, c.updated_at`, `c`),
	`subtree s
			cross join lateral `+issueCandidateChildren(`s.key`, `c.key, c.status, c.updated_at`, `i`),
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
		       blockers.keys, blockers.details,
		       ` + issueClaimColumns + `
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
		var claim claimScan
		targets := []any{&child.Key, &child.Title, &child.Status,
			&child.SubtreeDone, &child.SubtreeTotal, &child.ActiveAt, &links, &child.Needs, &blockers}
		if err := rows.Scan(append(targets, claim.targets()...)...); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(links, &child.ExternalLinks); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(blockers, &child.Blockers); err != nil {
			return nil, fmt.Errorf("decode issue %s blockers: %w", child.Key, err)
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

const issueDesignGatesStatement = `
		select step, artifact_id, holds from design_gates where issue = $1
		  and step = any($2::text[]) -- kept for one release: design-gate-rows
		order by array_position($2::text[], step)
	`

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
