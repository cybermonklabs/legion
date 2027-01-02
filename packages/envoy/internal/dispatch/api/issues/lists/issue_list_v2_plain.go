package lists

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var issuePriorityFilterTermsV2 = refs.IssueInheritingLevelDescent("priority_descent", issuePriorityDescentSeedV2) + `, priority_inherited as (
		select key, level as priority from priority_descent where depth > 0
	), priority_none as (
		select i.key from issues i
		where $8::boolean and i.priority is null and ` + issueListProjectFilterV2 + ` and ` + IssueListOpenFilter + `
		  and not exists (select 1 from priority_inherited p where p.key = i.key)
	)`

const issuePriorityDescentSeedV2 = `(cardinality($7::smallint[]) > 0 or $8::boolean) and c.priority is not null and (c.priority = any($7::smallint[]) or $8::boolean)`

var issueAdvancesFilterTermsV2 = issueAdvancesFilterTermsJoining(advancesLiveNow, issueSeenV2("$19"))

func issuePlainFiltersV2(oneProject bool) string {
	return `where ` + issuePlainProjectFilterV2(oneProject) + `
		  and ` + issuePlainFilterArmsV2
}

var issuePlainFilterArmsV2 = IssueListStatusFilter + `
		  and ` + issueListParentFilterV2 + IssueListFilterTermsAfterParent + `
		  and ` + issueListUpdatedToFilter + `
		  and ` + issueListAccessFilterV2 + issueBoardFilterArmsV2 + IssueMovedTypeGuard

func issuePlainStoredFilterArmsV2(drops bool) string {
	return issuePlainStoredFilterArmsOver(drops, issueListArmsOnRow)
}

func issuePlainListingV2Query(k v2IssueListTextKey) string {
	if k.order.ofColumns() && !k.pinned && !k.count && !k.routes {
		return issuePlainColumnListingV2Query(k)
	}
	if k.index {
		return issuePlainIndexListingV2Query(k)
	}
	last := issueListFiltersV2WithAccessParameters
	from := `issues i
	` + issuePlainFiltersV2(k.filters.ProjectScan)
	if k.pinned {
		last++
		from = issuePlainPinnedFromV2(fmt.Sprintf("$%d", last), k.filters.ProjectScan)
	}
	terms := issueAdvancesFilterTermsV2 + `, ` + issuePriorityFilterTermsV2
	if k.stored {
		terms = issueChainFilterTermsV2Stored(k.drops)
		from = `issues i
	where ` + issuePlainProjectFilterV2(k.filters.ProjectScan) + `
		  and ` + issuePlainStoredFilterArmsV2(k.drops)
	}
	selected := func(columns string) string {
		return `select ` + columns + `
	from ` + from
	}
	read := func(columns string) string {
		return `with recursive ` + terms + `
	` + selected(columns)
	}
	switch {
	case k.count && k.routed:
		return read(`count(*)`) + `
		  and ` + RouteStatusPredicate(issueListFiltersV2WithAccessParameters+1) + `
`
	case k.count:
		return read(`count(*)`) + `
`
	case k.routes && k.routed:
		return read(`i.key, i.route, `+k.order.place()) + `
		  and ` + RouteStatusPredicate(issueListFiltersV2WithAccessParameters+1) + `
	order by ` + k.order.terms() + `
`
	case k.routes:
		return read(`i.key, i.route, `+k.order.place()) + `
	order by ` + k.order.terms() + `
`
	}
	return `with recursive ` + terms + `
	` + k.pageOf(selected, last+1)
}

func (k v2IssueListTextKey) pageOf(read func(columns string) string, fetch int) string {
	columns, total, behind := k.order.columns(), "", ""
	if k.counted {
		columns, total = columns+`, count(*) over () as total`, `, i.total`
	}
	if k.behind {
		behind = `
	  and ` + k.order.keyset().After(fetch+2)
	}
	return fmt.Sprintf(`select i.key, %s%s
	from (
	%s%s
	order by %s
	limit $%d offset $%d
	) i
	order by %s
`, k.order.place(), total, read(columns), behind, k.order.terms(), fetch, fetch+1, k.order.terms())
}

func issuePlainIndexFiltersV2(oneProject bool) string {
	return `where ` + issuePlainProjectFilterV2(oneProject) + `
	  and ` + IssueListStatusFilter + `
	  and ` + access.ProjectClause("i.project_key", "$3")
}

func issuePlainColumnListingV2Query(k v2IssueListTextKey) string {
	arm := `i.project_key = any($1::text[])`
	switch {
	case k.everyProject:
		arm = `cardinality($1::text[]) = 0`
	case k.filters.ProjectScan:
		arm = issuePlainOneProjectFilterV2
	}
	last, with := issueListFiltersV2WithAccessParameters, `with recursive `+issueAdvancesFilterTermsV2+`, `+issuePriorityFilterTermsV2+`, `
	arms := issuePlainFilterArmsV2
	switch {
	case k.index:
		last, with = 3, `with `
		arms = IssueListStatusFilter + `
		  and ` + access.ProjectClause("i.project_key", "$3")
	case k.stored:
		with = `with recursive ` + issueChainFilterTermsV2Stored(k.drops) + `, `
		arms = issuePlainStoredFilterArmsV2(k.drops)
	}
	place := last + 3
	if k.routed {
		arms += `
		  and ` + RouteStatusPredicate(place)
		place++
	}
	if k.behind {
		arm += ` and ` + k.order.keyset().After(place)
	}
	return fmt.Sprintf(`%spage as materialized (
		select %s
		from issues i
		where (%s) and exists (select 1 where %s
		offset 0)
		order by %s
		limit $%d offset $%d
	)
	select i.key, %s from page i
	order by %s
`, with, k.order.columns(), arm, arms, k.order.terms(), last+1, last+2, k.order.place(), k.order.terms())
}

func issuePlainPinnedFromV2(login string, oneProject bool) string {
	return `user_issue_state s
	cross join lateral (
		select ` + issueFilteredRouteColumns + `
		from issues i
		` + issuePlainFiltersV2(oneProject) + `
		  and i.key = s.issue_key
		limit 1
	) i
	where s.login = ` + login + ` and s.pinned`
}

func issuePlainIndexListingV2Query(k v2IssueListTextKey) string {
	board, fetch := "", 4
	if k.board {
		board, fetch = issueBoardIndexArmsV2, 9
	}
	read := func(columns string) string {
		return `select ` + columns + `
	from issues i
	` + issuePlainIndexFiltersV2(k.filters.ProjectScan) + board
	}
	if k.count {
		return read(`count(*)`) + `
`
	}
	return k.pageOf(read, fetch)
}

func issueBoardRootsArmV2(roots, viewer string) string {
	return `(not ` + roots + `::boolean or i.parent_key is null or not ` + issueKeySeenV2(`i.parent_key`, viewer) + `)`
}

var issueBoardIndexArmsV2 = issueBoardWalkArmsV2("$3", "$4", "$5", "$6", "$7", "$8")

func issueBoardWalkArmsV2(viewer, roots, holders, unclaimed, login, q string) string {
	return `
	  and ` + issueBoardRootsArmV2(roots, viewer) + `
	  and (` + holders + `::text[] is null or i.key not in (
	    select claimed.key from issues claimed
	    where claimed.claimed_by is not null
	      and (claimed.claimed_by->>'kind' = 'session' and not (claimed.claimed_by->>'id' = any(` + holders + `::text[]))) is not true
	  ))
	  and (not ` + unclaimed + `::boolean or i.key not in (select claimed.key from issues claimed where claimed.claimed_by is not null))
	  and (` + login + `::text is null or i.key not in (
	    select read_mark.issue_key from user_issue_state read_mark
	    where read_mark.login = ` + login + `
	      and read_mark.last_read_seq >= (select read_issue.last_seq from issues read_issue where read_issue.key = read_mark.issue_key)
	  ) and i.key not in (select never.key from issues_never_appended never))
	  and ` + issueQArmV2(q, viewer, true)
}

func scanPlacedKeysV2(ctx context.Context, q core.Queryer, keysQuery string, arguments []any, order v2Order, counted bool) (keys []v2PlacedKey, total int, err error) {
	rows, err := q.Query(ctx, keysQuery, arguments...)
	if err != nil {
		return nil, 0, err
	}
	keys, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (v2PlacedKey, error) {
		var placed v2PlacedKey
		var values []*string
		targets := []any{&placed.key, &values}
		if counted {
			targets = append(targets, &total)
		}
		if err := row.Scan(targets...); err != nil {
			return v2PlacedKey{}, err
		}
		var err error
		placed.place, err = order.keyset().ReadPlace(values)
		return placed, err
	})
	return keys, total, err
}

const plainReadWorkMem = "32MB"

const PlainReadSettings = `select set_config('plan_cache_mode', 'force_custom_plan', true), set_config('work_mem', '` + plainReadWorkMem + `', true)`

func (s *Server) InPlainReadSnapshot(ctx context.Context, read func(tx pgx.Tx) error) error {
	return s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, PlainReadSettings); err != nil {
			return err
		}
		return read(tx)
	})
}

type v2PlainRead struct {
	texts       v2IssueListTextKey
	common      []any
	projects    []string
	statuses    []string
	viewer      []byte
	login       string
	board       []any
	moved       bool
	routeStatus string
	page        core.PageQuery
	window      keyset.Page
	listed      *core.RouteRoster
	roster      []byte
	fetched     *core.RouteRoster
	fetchErr    error
	include     apiissues.IssueListIncludes

	restrictAdvances func([]any)
}

func (read v2PlainRead) text(count, routes bool) (string, error) {
	key := read.texts
	key.count, key.routes = count, routes
	if count || routes {
		key.everyProject = false
	}
	if count {
		key.counted, key.order = false, v2OrderStatus
	}
	if !count && !routes && read.window.After != nil {
		key.counted, key.behind = false, true
	}
	return v2IssueListText(key)
}

func (read v2PlainRead) arguments(page bool) []any {
	var arguments []any
	if read.texts.index {
		arguments = append([]any{read.projects, read.statuses, read.viewer}, read.board...)
	} else {
		arguments = slices.Grow(slices.Clone(read.common), 4)
		if read.texts.pinned {
			arguments = append(arguments, read.login)
		}
	}
	if page {
		arguments = append(arguments, read.window.Fetch(), read.page.Offset)
	}
	if read.texts.routed {
		arguments = append(arguments, read.roster)
	}
	if page {
		arguments = append(arguments, read.texts.order.keyset().Arguments(read.window.After)...)
	}
	return arguments
}

func (read *v2PlainRead) snapshotViewer(r *http.Request, tx pgx.Tx) (context.Context, error) {
	if !read.include.InSnapshot() && read.routeStatus == "" && read.restrictAdvances == nil {
		return r.Context(), nil
	}
	ctx, viewer, err := listedIssueSnapshotViewer(r, tx, read.common, &read.viewer, read.restrictAdvances)
	if err != nil {
		return ctx, err
	}
	if len(read.projects) == 0 && !viewer.All && len(viewer.Sees) == 1 {
		read.projects = slices.Clone(viewer.Sees)
		read.common[0] = read.projects
		read.texts.filters.ProjectScan = true
		read.texts.everyProject = false
	}
	return ctx, nil
}

func (read *v2PlainRead) useRouteRoster(roster core.RouteRoster) error {
	argument, err := RouteStatusArgumentOf(roster, read.routeStatus)
	if err != nil {
		return err
	}
	read.listed, read.roster = &roster, argument
	return nil
}

func (s *Server) answerPlainIssueListV2(w http.ResponseWriter, r *http.Request, read v2PlainRead) {
	if read.routeStatus != "" && !(read.texts.routed && read.texts.order.ofColumns()) {
		s.answerPlainRouteStatusListV2(w, r, read)
		return
	}
	ctx := r.Context()
	var items []issueListItemV2
	var total int
	var next *string
	err := s.InPlainReadSnapshot(ctx, func(tx pgx.Tx) error {
		var err error
		ctx, err = read.snapshotViewer(r, tx)
		if err != nil {
			return err
		}
		if read.routeStatus != "" {
			roster, err := s.listingRosterIn(ctx, tx, *read.fetched, read.fetchErr, read.routeStatus)
			if err != nil {
				return err
			}
			if err := read.useRouteRoster(roster); err != nil {
				return err
			}
		}
		first := read.window.After == nil
		counted := read.texts.counted && first
		var placed []v2PlacedKey
		if read.page.Limit > 0 {
			keysText, err := read.text(false, false)
			if err != nil {
				return err
			}
			if placed, total, err = scanPlacedKeysV2(ctx, tx, keysText, read.arguments(true), read.texts.order, counted); err != nil {
				return err
			}
		}
		switch {
		case first && read.page.Offset == 0 && len(placed) < read.window.Fetch():
			total = len(placed)
		case !counted || len(placed) == 0:
			countText, err := read.text(true, false)
			if err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, countText, read.arguments(false)...).Scan(&total); err != nil {
				return err
			}
		}
		if len(placed) == 0 {
			return nil
		}
		placed, next = keyset.Cut(read.window, placed, placeOfKey)
		keys := make([]string, len(placed))
		for index, listed := range placed {
			keys[index] = listed.key
		}
		items, err = readPageSummaries(ctx, tx, read.viewer, read.moved, keys, read.texts.order)
		if err != nil {
			return err
		}
		return s.addListedIssueFields(ctx, tx, items, read.include)
	})
	if err == nil {
		err = s.enrichIssueListV2(ctx, items, read.listed)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.writeIssueListPageV2(w, r.WithContext(ctx), newIssueListPageV2(items, total, read.page, next), read.include, "")
}

func (s *Server) answerPlainRouteStatusListV2(w http.ResponseWriter, r *http.Request, read v2PlainRead) {
	ctx := r.Context()
	var total int
	var next *string
	items, ok := s.readRouteStatusPage(w, r, read.routeStatus, read.fetched, read.fetchErr, s.InPlainReadSnapshot,
		func(tx pgx.Tx) (context.Context, error) {
			var err error
			ctx, err = read.snapshotViewer(r, tx)
			return ctx, err
		},
		func(tx pgx.Tx, roster core.RouteRoster, judges bool) ([]v2IssueRouteCandidate, error) {
			read.texts.routed = read.texts.routed && judges
			if read.texts.routed {
				if err := read.useRouteRoster(roster); err != nil {
					return nil, err
				}
			}
			routesText, err := read.text(false, true)
			if err != nil {
				return nil, err
			}
			return scanIssueRouteCandidatesV2(ctx, tx, routesText, read.arguments(false), read.texts.order)
		},
		func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster core.RouteRoster) ([]issueListItemV2, error) {
			kept := candidates
			if !read.texts.routed {
				kept = keptRouteCandidates(candidates, roster, read.routeStatus, 0)
			}
			total = len(kept)
			var listed []v2IssueRouteCandidate
			listed, next = cutRouteCandidates(read.window, read.page.Offset, kept)
			if len(listed) == 0 {
				return nil, nil
			}
			items, err := s.readRouteStatusSummaries(ctx, tx, listed, read.viewer, read.moved, read.texts.order)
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
