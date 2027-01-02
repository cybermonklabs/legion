package lists

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const issueFilteredCandidateColumns = `key, project_key, parent_key, status, priority, rank, labels, repo, route, updated_at, created_at, closed_at, title, claimed_by, last_seq`

func issueFilteredCandidateColumnsOf(alias string) string {
	return alias + "." + strings.ReplaceAll(issueFilteredCandidateColumns, ", ", ", "+alias+".")
}

func issueLastEventIDColumn(alias string) string {
	return `(select l.last_event_id from issue_last_event l where l.key = ` + alias + `.key) as last_event_id`
}

const issueFilteredRouteColumns = apiissues.IssueOrderedColumns + `, i.route`

func issueFilteredStartTerms(f v2IssueFilterSet, anchorParam, keyParam, viewerParam string, chain bool) (terms string, chainTerm func(chain, from string) string) {
	seen := issueSeenV2(viewerParam)
	byKey := func(chain, from string) string {
		return refs.IssueChainTermByKey(chain, from, seen)
	}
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
	)`, anchorParam, core.ParentDepthCapSQL, issueFilteredCandidateColumnsOf("i"), issueFilteredCandidateColumnsOf("c"),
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
	)`, core.ParentDepthCapSQL) + `, ` + candidates, overAncestorNodes
	case f.Key:
		return fmt.Sprintf(`candidates as materialized (
		select %s%s
		from unnest(%s::text[]) as req(key)
		join issues i on i.key = req.key
	)`, issueFilteredCandidateColumnsOf("i"), lastEvent("i"), keyParam), byKey
	}
	return "", byKey
}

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
		where c.priority_open and (cardinality($7::smallint[]) > 0 or $8::boolean)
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

const (
	issuePriorityTypeGuard = "\n\t\t  and ($7::smallint[] is null or $8::boolean or true)"
	issueAdvancesTypeGuard = "\n\t\t  and ($11::text[] is null or $12::boolean or $13::boolean or $15::boolean or true)"
)

func issueFilteredRowFilter(routes bool) string {
	return issueFilteredRowFilterOver(false, routes, issueListArmsOnRow)
}

func issueFilteredRowFilterOver(oneProject, routes bool, arms issueListArms) string {
	movedTypeGuard := ""
	if routes {
		movedTypeGuard = IssueMovedTypeGuard
	}
	return issuePlainProjectFilterV2(oneProject) + `
		  and ` + issueListAccessFilterV2 + `
		  and ` + IssueListStatusFilter + `
		  and ` + issueListParentFilterV2 + `
		  and ` + arms.updatedFrom + `
		  and ` + arms.updatedTo + `
		  and ` + issueListLabelFilter + `
		  and ` + IssueListOpenFilter + `
		  and ` + arms.closed + arms.board + movedTypeGuard
}

func issueKeyedSummaryTerms(chain string) string {
	return issueKeyedSummaryTermsReading(chain, prioritystore.AdvancesLiveJoin, issueKeyedComponentTerms(chain))
}

func issueKeyedComponentTerms(chain string) string {
	return refs.IssueComponentChainOn(chain) + `, comp_owner as (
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
			select ` + core.IssueComponentsMemberArrays + `
			from issue_component_members m
			` + core.IssueComponentsModelJoin + `
			where m.issue_key = o.owner_key
		) cm
	)`
}

func issueKeyedSummaryTermsReading(chain, live, components string) string {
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
		left join ` + live + `
		group by c.start
	), ` + components + `, ` + refs.IssueRepoTermsOn(chain) + `, ` + refs.IssuePriorityTermsOn(chain) + `, parent_seen as (
		select c.start as key, c.key as parent_key
		from ` + chain + ` c
		where c.depth = 1 and c.seen_open
	)`
}

var listingValuesSeenV2 = ListingValues{
	Parent:          `parent_seen.parent_key`,
	PriorityColumns: refs.IssuePriorityResolved + `, case when ` + issueKeySeenV2(refs.IssuePrioritySource, "$19") + ` then ` + refs.IssuePrioritySource + ` end`,
	RepoColumns:     refs.IssueRepoColumns,
	RankRevision:    store.IssueRankRevisionColumn("i.key"),
}

var issueSummaryColumnsV2 = issueSummaryColumnsV2Of(listingValuesSeenV2)

func issueSummaryColumnsV2Of(values ListingValues) string {
	return IssueSummaryColumns(issuekit.IssueAdvancesColumns, values) + `,
	       coalesce(blockers.unmet, '{}')`
}

func pageBlockerTerms(issueKeyIn, targetColumns string) string {
	return `page_links as materialized (
		select l.issue_key, l.target_key
		from issue_links l
		where l.kind = 'blocked_by' and ` + issueKeyIn + `
	), page_targets as materialized (
		select t.key, t.status, t.parent_key,
		       t_delivery.integrations, t_delivery.qualified, t_delivery.owed, t_delivery.close_disposition` + targetColumns + `
		from issues t` + store.IssueBlockerDecisionJoin("t", "array(select target_key from page_links)") + `
		where t.key = any(array(select target_key from page_links))
	)`
}

var issueKeyedSummaryJoins = issueKeyedSummaryJoinsReading(issueProgressLateralV2, store.IssueRankRevisionJoin("i.key", "subjects"))

func issueKeyedSummaryJoinsReading(progress, revisions string) string {
	return `left join (
		with ` + pageBlockerTerms(`l.issue_key = any(array(select key from subjects))`, `, `+issueSeenV2("$19")("t")+` as seen`) + `, unmet_links as materialized (
			select u.link
			from unnest(issue_unmet_blockers((
				select jsonb_object_agg(pl.issue_key || ' ' || pl.target_key, ` + store.IssueBlockerFact("pt", "pt", "pl.issue_key") + `)
				from page_links pl
				join page_targets pt on pt.key = pl.target_key
			))) as u(link)
		), page_blockers as materialized (
			select pl.issue_key,
			       array_agg(pl.target_key order by pl.target_key) filter (where pt.seen) as keys,
			       coalesce(array_agg(pl.target_key order by pl.target_key) filter (where pt.seen and u.link is not null), '{}')
			         || case when bool_or(pt.seen is not true and u.link is not null) then array[null::text] else '{}' end as unmet
			from page_links pl
			join page_targets pt on pt.key = pl.target_key
			left join unmet_links u on u.link = pl.issue_key || ' ' || pl.target_key
			group by pl.issue_key
		)
		select issue_key, keys, unmet from page_blockers
	) blockers on blockers.issue_key = i.key
	left join lateral (
		select a.id::text as id
		from artifacts a
		where a.issue_key = i.key and a.is_primary
	) spec on true
	left join lateral (
		select count(*) as total
		from ` + askrows.Judged(askrows.IssueKey, askrows.RowOpen) + ` a
		where a.issue_key = i.key and a.row_open
	) open_asks on true` + progress + `
	` + IssueListAdvancesJoin + `
	` + core.IssueComponentsJoin + `
	` + refs.IssueRepoJoin + `
	` + refs.IssuePriorityJoin + `
	left join parent_seen on parent_seen.key = i.key
	` + revisions + `
	` + IssueMovedJoin
}

var issueProgressLateralV2 = issuekit.IssueProgressLateralOf(false, issuekit.IssueChildSeen("$19"))

func issueFilteredSubjectsSeed(f v2IssueFilterSet) string {
	if f.Ancestor {
		return "subjects s join ancestor_nodes i on i.key = s.key"
	}
	return "subjects s join issues i on i.key = s.key"
}

func issueFilteredListingV2Query(k v2IssueListTextKey) string {
	terms, chainTerm, last := issueFilteredTermsV2(k.filters, k.pinned, k.routes)
	if k.routes {
		return issueFilteredRoutesText(terms, k.order)
	}

	const chain = "subjects_chain"
	behind := ""
	if k.behind {
		behind = `
		where ` + k.order.keyset().After(last+3)
	}
	pageTerms := fmt.Sprintf(`listed as materialized (
		select %[6]s
		from filtered i%[2]s
		order by %[3]s
		limit $%[4]d offset $%[5]d
	), page as (
		select i.key, %[1]s as place from listed i
		order by %[3]s
		limit $%[4]d::bigint - 1
	)`, k.order.place(), behind, k.order.terms(), last+1, last+2, k.order.columns())
	columns := fmt.Sprintf("(select count(*) from filtered) as total,\n\t       (select count(*) from listed) = $%d as more,\n\t       page.place,\n\t       ", last+1) +
		issueSummaryColumnsV2 + ",\n\t       " + issueLastEventIDColumn("i")

	return `with recursive ` + terms + `, ` + pageTerms + `, subjects as (
		select key from page
	), ` + chainTerm(chain, issueFilteredSubjectsSeed(k.filters)) + `, ` + issueKeyedSummaryTerms(chain) + `
	select ` + columns + `
	from page join issues i on i.key = page.key
	` + issueKeyedSummaryJoins + `
	order by ` + k.order.terms() + `
`
}

func issueFilteredParameters(f v2IssueFilterSet, pinned bool) (param func() string, anchorParam, keyParam, pinnedJoin string) {
	param = NextParameters(issueListFiltersV2WithAccessParameters)
	if f.Ancestor {
		anchorParam = param()
	}
	if f.Key {
		keyParam = param()
	}
	if pinned {
		pinnedJoin = IssuePinnedJoin(param())
	}
	return param, anchorParam, keyParam, pinnedJoin
}

func issueFilteredRoutesText(terms string, order v2Order) string {
	return `with recursive ` + terms + `
	select i.key, i.route, ` + order.place() + `
	from filtered i
	order by ` + order.terms() + `
`
}

func issueFilteredCountV2Query(f v2IssueFilterSet, pinned bool) string {
	terms, _, _ := issueFilteredTermsV2(f, pinned, true)
	return `with recursive ` + terms + `
	select count(*) from filtered
`
}

func issueFilteredTermsV2(f v2IssueFilterSet, pinned, routes bool) (terms string, chainTerm func(chain, from string) string, last int) {
	_, anchorParam, keyParam, pinnedJoin := issueFilteredParameters(f, pinned)
	startTerms, chainTerm := issueFilteredStartTerms(f, anchorParam, keyParam, "$19", true)
	terms = startTerms + `, ` +
		issueFilteredMatchTerms("candidates i", pinnedJoin, chainTerm, routes, issueFilteredRouteColumns, "", true, true)
	last = issueListFiltersV2WithAccessParameters
	for _, taken := range []bool{f.Ancestor, f.Key, pinned} {
		if taken {
			last++
		}
	}
	return terms, chainTerm, last
}

const issueFilterChainGate = `cardinality($7::smallint[]) > 0 or $8::boolean or cardinality($11::text[]) > 0 or $12::boolean or $13::boolean`

type v2IssueListRead struct {
	filters       v2IssueFilterSet
	order         v2Order
	continued     v2IssueListTextKey
	common        []any
	anchor        string
	keys          []string
	ref           *string
	projects      []string
	statuses      []string
	viewer        []byte
	moved         bool
	pinned        bool
	login         string
	routeStatus   string
	page          core.PageQuery
	window        keyset.Page
	noProjectSeen bool
	known         *core.RouteRoster
	include       apiissues.IssueListIncludes
}

func (read *v2IssueListRead) snapshotViewer(r *http.Request, tx pgx.Tx) (context.Context, model.Viewer, error) {
	ctx, viewer, err := listedIssueSnapshotViewer(r, tx, read.include, read.common, &read.viewer)
	if err != nil || read.ref == nil {
		return ctx, viewer, err
	}
	keys, err := issuekit.IssueRefKeysOn(ctx, tx, *read.ref)
	if err != nil {
		return ctx, model.Viewer{}, err
	}
	keys = slices.DeleteFunc(keys, func(key string) bool { return !viewer.Reads(core.LegionProjectOf(key)) })
	if read.keys != nil {
		keys = intersectKeySlices(read.keys, keys)
	}
	read.keys = keys
	return ctx, viewer, nil
}

func (read v2IssueListRead) text(routes bool) (string, error) {
	return v2IssueListText(v2IssueListTextKey{
		filters: read.filters, order: read.order, pinned: read.pinned, routes: routes, behind: !routes && read.window.After != nil,
	})
}

func (read v2IssueListRead) countText() (string, error) {
	return v2IssueListText(v2IssueListTextKey{filters: read.filters, pinned: read.pinned, count: true})
}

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
		arguments = append(arguments, read.window.Fetch(), read.page.Offset)
		arguments = append(arguments, read.order.keyset().Arguments(read.window.After)...)
	}
	return arguments
}

func (read v2IssueListRead) indexContinuedArguments(row issueContinuationRow) []any {
	return append([]any{read.projects, read.statuses, read.viewer, read.page.Limit}, row.arguments()...)
}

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

func readPageSummaries(ctx context.Context, q core.Queryer, viewer []byte, moved bool, pageKeys []string, order v2Order) ([]issueListItemV2, error) {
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
		"", false, (*string)(nil), false, []string(nil), false,
		pageKeys,
		len(pageKeys) + 1, 0,
	}
	page, err := scanIssuePageV2(ctx, q, text, arguments, order)
	return page.items, err
}

func (s *Server) readRouteStatusSummaries(ctx context.Context, tx pgx.Tx, listed []v2IssueRouteCandidate, viewer []byte, moved bool, order v2Order) ([]issueListItemV2, error) {
	keys := make([]string, len(listed))
	for index, candidate := range listed {
		keys[index] = candidate.key
	}
	s.Hooks.BeforeRouteStatusSummaries()
	return readPageSummaries(ctx, tx, viewer, moved, keys, order)
}

func routedCandidate(candidate v2IssueRouteCandidate) bool { return candidate.route != nil }

func keptRouteCandidates(candidates []v2IssueRouteCandidate, roster core.RouteRoster, routeStatus string, limit int) []v2IssueRouteCandidate {
	kept := make([]v2IssueRouteCandidate, 0, len(candidates))
	for _, candidate := range candidates {
		if limit > 0 && len(kept) == limit {
			break
		}
		reach := roster.Reach(candidate.route)
		if reach.RouteStatus != nil && *reach.RouteStatus == routeStatus {
			kept = append(kept, candidate)
		}
	}
	return kept
}

func routeCandidateKeys(candidates []v2IssueRouteCandidate) []string {
	keys := make([]string, len(candidates))
	for index, candidate := range candidates {
		keys[index] = candidate.key
	}
	return keys
}

func (s *Server) readRouteStatusPage(
	w http.ResponseWriter, r *http.Request, routeStatus string, fetched *core.RouteRoster, fetchErr error,
	inSnapshot func(ctx context.Context, read func(tx pgx.Tx) error) error,
	candidatesOf func(tx pgx.Tx) ([]v2IssueRouteCandidate, error),
	page func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster core.RouteRoster) ([]issueListItemV2, error),
) ([]issueListItemV2, bool) {
	ctx := r.Context()
	var roster core.RouteRoster
	var rosterErr error
	if fetched != nil {
		roster, rosterErr = *fetched, fetchErr
	} else {
		roster, rosterErr = s.ReadListingRoster(ctx, routeStatus)
	}
	judges := ListingRosterJudges(roster, rosterErr, routeStatus)
	if !judges && ctx.Err() != nil {
		s.AdmitListingRoster(w, r, roster, rosterErr, routeStatus)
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
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if unjudged {
		s.AdmitListingRoster(w, r, roster, rosterErr, routeStatus)
		return nil, false
	}
	now := s.Clock().Now()
	for i := range items {
		roster.Judge(&items[i].IssueSummary, now)
	}
	return items, true
}

func (s *Server) answerFilteredIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead) {
	ctx := r.Context()
	var next *string
	if read.routeStatus == "" {
		var items []issueListItemV2
		var total int
		err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			var err error
			ctx, _, err = read.snapshotViewer(r, tx)
			if err != nil {
				return err
			}
			if read.page.Limit > 0 {
				text, err := read.text(false)
				if err != nil {
					return err
				}
				page, err := scanIssuePageV2(ctx, tx, text, read.arguments(false, 0, 0), read.order)
				if err != nil {
					return err
				}
				items, total = page.items, page.total
				_, next = keyset.Cut(read.window, page.places, placeItself)
			}
			if len(items) == 0 && (read.page.Limit == 0 || read.page.Offset != 0 || read.window.After != nil) {
				countText, err := read.countText()
				if err != nil {
					return err
				}
				return tx.QueryRow(ctx, countText, read.arguments(true, 0, 0)...).Scan(&total)
			}
			return s.addListedIssueFields(ctx, tx, items, read.include)
		})
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.enrichIssueListV2(ctx, items, read.known)
		s.writeIssueListPageV2(w, r.WithContext(ctx), newIssueListPageV2(items, total, read.page, next), read.include, "")
		return
	}

	var total int
	items, ok := s.readRouteStatusPage(w, r, read.routeStatus, read.known, nil, s.Deps.Store.Pool.InSnapshot,
		func(tx pgx.Tx) ([]v2IssueRouteCandidate, error) {
			var err error
			ctx, _, err = read.snapshotViewer(r, tx)
			if err != nil {
				return nil, err
			}
			routesText, err := read.text(true)
			if err != nil {
				return nil, err
			}
			return scanIssueRouteCandidatesV2(ctx, tx, routesText, read.arguments(true, 0, 0), read.order)
		},
		func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster core.RouteRoster) ([]issueListItemV2, error) {
			kept := keptRouteCandidates(candidates, roster, read.routeStatus, 0)
			total = len(kept)
			var listed []v2IssueRouteCandidate
			listed, next = cutRouteCandidates(read.window, read.page.Offset, kept)
			if len(listed) == 0 {
				return nil, nil
			}
			items, err := s.readRouteStatusSummaries(ctx, tx, listed, read.viewer, read.moved, read.order)
			if err != nil {
				return nil, err
			}
			return items, s.addListedIssueFields(ctx, tx, items, read.include)
		})
	if !ok {
		return
	}
	s.writeIssueListPageV2(w, r.WithContext(ctx), newIssueListPageV2(items, total, read.page, next), read.include, "")
}
