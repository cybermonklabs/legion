package lists

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

func newChangedAfterPageV2(items []issueListItemV2, query core.PageQuery, through int64, complete bool) IssueListPageV2 {
	if items == nil {
		items = []issueListItemV2{}
	}
	return IssueListPageV2{
		LogPage:         core.LogPage[issueListItemV2]{Items: items, Limit: query.Limit, Offset: query.Offset},
		ChangedThrough:  &through,
		ChangedComplete: &complete,
	}
}

const changedAfterExamined = 1000

const changedAfterSinceWait = 200 * time.Millisecond

func changedAfterOrderOf(alias string) string {
	return alias + ".last_event_id, " + alias + ".key"
}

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

func issueChangedAfterListingV2Query(f v2IssueFilterSet, pinned, routes bool) string {
	param := NextParameters(issueListFiltersV2WithAccessParameters)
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
		pinnedJoin = IssuePinnedJoin(login)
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
	select ` + issueSummaryColumnsV2 + `,
	       page.last_event_id
	from page join issues i on i.key = page.key
	` + issueKeyedSummaryJoins + `
	order by ` + changedAfterOrderOf("page") + `
`
}

func issueChangedAfterExaminedV2Query(f v2IssueFilterSet) string {
	param := NextParameters(0)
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

func scanIssueSummariesV2(ctx context.Context, q core.Queryer, listQuery string, arguments []any) ([]issueListItemV2, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	issues := []issueListItemV2{}
	actors := make(issuekit.ActorDecodeCache)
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

func scanChangedRouteCandidatesV2(ctx context.Context, q core.Queryer, listQuery string, arguments []any) ([]v2IssueRouteCandidate, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (v2IssueRouteCandidate, error) {
		var candidate v2IssueRouteCandidate
		err := row.Scan(&candidate.key, &candidate.route, &candidate.lastEventID)
		return candidate, err
	})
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

func changedAfterCursor(examined, largest, horizon int64) (through int64, complete bool) {
	if examined < changedAfterExamined || largest >= horizon {
		return horizon, true
	}
	return largest, false
}

func (s *Server) writeChangedAfterPageV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead, items []issueListItemV2, through int64, complete bool) {
	var link string
	if !complete {
		link = changedAfterNextLink(r, through)
	}
	s.writeIssueListPageV2(w, r, newChangedAfterPageV2(items, read.page, through, complete), read.include, link)
}

func (s *Server) answerChangedAfterIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead, cursor int64, restrictAdvances func()) {
	ctx := r.Context()
	horizon, _, err := s.SinceHorizon(ctx, changedAfterSinceWait)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	noProjectSeen := false
	empty := func() bool { return cursor >= horizon || noProjectSeen || read.filters.Key && len(read.keys) == 0 }
	snapshotViewer := func(tx pgx.Tx) (context.Context, error) {
		snapshotCtx, viewer, err := read.snapshotViewer(r, tx)
		if err != nil {
			return snapshotCtx, err
		}
		ctx = snapshotCtx
		if !viewer.Open {
			restrictAdvances()
		}
		if len(read.projects) > 0 && !viewer.All {
			read.projects = slices.DeleteFunc(slices.Clone(read.projects), func(project string) bool { return !viewer.Reads(project) })
			read.common[0] = read.projects
			noProjectSeen = len(read.projects) == 0
		}
		read.filters.ProjectScan = !read.filters.Ancestor && !read.filters.Key && len(read.projects) == 1
		return ctx, nil
	}
	readExamined := func(tx pgx.Tx) (through int64, complete bool, err error) {
		if empty() {
			return horizon, true, nil
		}
		examinedText, err := v2IssueListText(v2IssueListTextKey{filters: read.filters, examined: true})
		if err != nil {
			return 0, false, err
		}
		var examined, largest int64
		if err := tx.QueryRow(ctx, examinedText, read.examinedArguments(cursor, horizon)...).Scan(&examined, &largest); err != nil {
			return 0, false, err
		}
		through, complete = changedAfterCursor(examined, largest, horizon)
		return through, complete, nil
	}

	if read.routeStatus == "" || cursor >= horizon {
		var items []issueListItemV2
		var through int64
		var complete bool
		err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			if _, err := snapshotViewer(tx); err != nil {
				return err
			}
			if empty() {
				through, complete = horizon, true
				return nil
			}
			text, err := read.text(false)
			if err != nil {
				return err
			}
			if items, err = scanIssueSummariesV2(ctx, tx, text, read.arguments(false, cursor, horizon)); err != nil {
				return err
			}
			if err := s.addListedIssueFields(ctx, tx, items, apiissues.IssueListIncludes{CheckIn: read.include.CheckIn}); err != nil {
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
		if err == nil {
			err = s.enrichIssueListV2(ctx, items, read.known)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.writeChangedAfterPageV2(w, r.WithContext(ctx), read, items, through, complete)
		return
	}

	var through int64
	var complete bool
	items, ok := s.readRouteStatusPage(w, r, read.routeStatus, read.known, nil, s.Deps.Store.Pool.InSnapshot,
		snapshotViewer,
		func(tx pgx.Tx, _ core.RouteRoster, _ bool) ([]v2IssueRouteCandidate, error) {
			if empty() {
				return nil, nil
			}
			routesText, err := read.text(true)
			if err != nil {
				return nil, err
			}
			return scanChangedRouteCandidatesV2(ctx, tx, routesText, read.arguments(true, cursor, horizon))
		},
		func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster core.RouteRoster) ([]issueListItemV2, error) {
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
			return items, s.addListedIssueFields(ctx, tx, items, apiissues.IssueListIncludes{CheckIn: read.include.CheckIn})
		})
	if !ok {
		return
	}
	s.writeChangedAfterPageV2(w, r.WithContext(ctx), read, items, through, complete)
}
