package lists

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/labelfold"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	return listingTextsOf(projectFilter, apiissues.IssueListOrder, func(filters string) string { return filters }, limited)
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
	changed := listingChangedTermAtCut(cut, projectFilter, `$4::timestamptz is not null`, apiissues.ListingClosedAskedAtCut)
	reads := listingReadsAtCut
	filterTerms := reads.filterTerms + `, ` + changed + `, ` + issuePriorityFilterTermsAtCut(rows, cut, projectFilter)
	if childSeen != "" {
		reads = listingReadsAtCutLimited
		filterTerms = changed + `, ` + inheritedFilterTermsAtCut(rows, projectFilter)
	}
	return `with recursive ` + filterTerms + `, matched as (
		select i.key, i.status, i.rank, i.created_at
		from ` + rows + ` i
		` + filters + `
	)` + pageTerms + `, built as (
		select ` + issueListRowColumns + inPage + `
		from ` + listed + ` cross join lateral (select one.* from issues one where one.key = ` + listed + `.key offset 0) i
	), subjects as (
		select key from built
	), ` + reads.walk + reads.advancesTerms + `, ` + reads.valueTerms + `, open_asks_at_cut as materialized (
		` + asof.OpenAsksOfIssues(`select key from subjects`, cut) + `
	), progress_at_cut as materialized (
		select named.parent_key, count(*) filter (where c.status = 'done') as children_done, count(*) as children_total
		from (
			` + asof.IssuesNamingParents(`select key from subjects`, cut) + `
		) named
		cross join lateral (select c.status from issues c where c.key = named.candidate_key and c.parent_key = named.parent_key` + childSeen + ` offset 0) c
		group by named.parent_key
	)
	select ` + total + IssueSummaryColumns(issuekit.IssueAdvancesColumns, reads.values) + `
	from built i
	` + issueSummaryJoins(reads.values, `left join open_asks_at_cut open_asks on open_asks.issue_key = i.key`,
		`left join progress_at_cut progress on progress.parent_key = i.key`, IssueMovedJoin) + `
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

var listingReadsAtCutLimited = listingReads{
	advancesTerms: inheritedValuesTerm("subject_values", `select array_agg(s.key) as keys from subjects s`) + `, advances as (
		select issue_key, ids, revision, inherited from subject_values
	)`,
	walk: listingReadsAtCut.walk,
	valueTerms: issueComponentsTermsAtCutOn(listingChainAtCut) + `, ` + refs.IssueRepoTermsOn(listingChainAtCut) + `, priority_resolved as (
		select issue_key as key, priority, priority_source as source from subject_values
	)`,
	values: listingValuesWalked,
}

func inheritedValuesTerm(term, asked string) string {
	return term + ` as materialized (
		select inherited.*
		from (` + asked + `) asked
		cross join lateral dispatch_issue_inherited_values(asked.keys, ` + store.CutArgument + `) inherited
		where asked.keys is not null
	)`
}

const issueListRowColumns = `i.key, i.project_key, i.title, i.status, i.priority, i.rank, i.labels, i.parent_key,
		       i.repo, i.due_date, i.assignee, i.route, i.updated_at, i.last_seq, i.created_by, i.created_at,
		       i.claimed_by, i.claimed_at, i.tasks_done, i.tasks_total, i.closed_at`

var issueListFilters = `where ` + issueListProjectFilter + issueListFilterTerms

var issueListStoredFilters = strings.Replace(issueListFilters, IssueListPriorityFilter, issueListPriorityFilterStored, 1)

var issueListFiltersAtCut = strings.Replace(issueListFilters, IssueListOpenFilter, issueListOpenFilterAtCut, 1)

const issueListFiltersParameters = 17

var issueListFilterTerms = `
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

func inheritedFilterTermsAtCut(rows, projectFilter string) string {
	return inheritedValuesTerm("filter_values", `
			select array_agg(i.key) as keys from `+rows+` i
			where (cardinality($7::smallint[]) > 0 or $8::boolean or cardinality($11::text[]) > 0 or $12::boolean or $13::boolean)
			  and `+projectFilter+` and `+issueListOpenFilterAtCut) + `, priority_inherited as (
		select issue_key as key, priority from filter_values where priority is not null
	), priority_none as (
		select issue_key as key from filter_values where $8::boolean and priority is null
	), advancing as (
		select issue_key as key, (ids || inherited) && $11::text[] as named
		from filter_values where not $15::boolean and (ids || inherited) <> '{}'
	), advances_originating as (
		select issue_key as key, origins && $11::text[] as named
		from filter_values where $15::boolean and origins <> '{}'
	)`
}

const issueSummaryPrimaryArtifactJoin = `left join lateral (
		select a.id::text as id
		from artifacts a
		where a.issue_key = i.key and a.is_primary
		limit 1
	) spec on true`

func issueSummaryJoins(values ListingValues, openAsks, progress, moved string) string {
	return issueSubjectsJoins + `
	` + openAsks + `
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
	` + issueSummaryPrimaryArtifactJoin

//carry:part issue_list.go

//carry:part issue_list_rows.go

//carry:part issue_read.go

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

var IssueListFilterTermsAfterParent = `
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

var issueListLabelFilter = `($5::text[] = '{}' or ` + labelfold.CarriesEvery("i.labels", "$5", "$16::text", "$17::text") + `)`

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
	return apiissues.BacklogMoveLateral("i", moved+`::boolean and i.status in (`+store.QuoteLiterals(apiissues.PriorityBacklogStatuses)+`)`)
}

//carry:part issue_list.go

//carry:part issue_list_rows.go

//carry:part issue_read.go
