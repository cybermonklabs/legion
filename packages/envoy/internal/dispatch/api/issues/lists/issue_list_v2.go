package lists

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type issueListItemV2 struct {
	displaymodel.IssueSummary
	model.IssueEligibility
	LastEventID *int64                   `json:"last_event_id"`
	Steps       *[]model.StepRecord      `json:"steps,omitempty"`
	StepCount   *int                     `json:"step_count,omitempty"`
	PlanFacts   *legionkit.PlanFactsRead `json:"plan_facts,omitempty"`
	CheckIn     json.RawMessage          `json:"check_in,omitempty"`
}

type IssueListPageV2 struct {
	core.LogPage[issueListItemV2] `dispatch:"private"`
	Next                          *string `json:"next" description:"The address of the next page, to be sent as it stands, or null on the last page and with limit=0. On a page read with changed_after it is null where changed_complete is true."`
	ChangedThrough                *int64  `json:"changed_through,omitempty" description:"Present only on a page read with changed_after, which it is the caller's next cursor for: the last_event_id of the page's last item where the page filled; otherwise the largest last_event_id the read examined, or the commit-safe horizon where it examined every issue up to the horizon. The largest last_event_id of a page that changed_after did not order is no cursor."`
	ChangedComplete               *bool   `json:"changed_complete,omitempty" description:"Present only on a page read with changed_after: true where the read examined every issue up to the commit-safe horizon (changed_through is then the horizon), so the caller waits for its next poll; false where more issues changed after changed_through, so the caller reads again from it at once."`
}

func newIssueListPageV2(items []issueListItemV2, total int, query core.PageQuery, next *string) IssueListPageV2 {
	if items == nil {
		items = []issueListItemV2{}
	}
	return IssueListPageV2{
		LogPage: core.LogPage[issueListItemV2]{
			Items:  items,
			Total:  &total,
			Limit:  query.Limit,
			Offset: query.Offset,
		},
		Next: next,
	}
}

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

func (s *Server) writeIssueListPageV2(w http.ResponseWriter, r *http.Request, page IssueListPageV2, include apiissues.IssueListIncludes, link string) {
	if include.BillingOwner && !include.InSnapshot() {
		if err := readIssueBillingOwners(r.Context(), s.Deps.Store.Pool, page.Items); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	for index := range page.Items {
		core.WithholdPriorities(r.Context(), &page.Items[index].Advances, &page.Items[index].AdvancesRevision)
	}
	if link != "" {
		w.Header().Add("Link", link)
		target, _, _ := strings.Cut(strings.TrimPrefix(link, "<"), ">")
		page.Next = &target
	}
	if reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r)); reader != nil {
		for index := range page.Items {
			ComponentsReasonOf(reader, &page.Items[index].IssueSummary)
		}
		reader.Resolve()
	}
	if !include.PlanFacts {
		routing.WriteJSON(w, http.StatusOK, page)
		return
	}
	texttrees.ShapeBuilt(texttrees.Wanted(r), func(reader *texttrees.Reader) {
		for index := range page.Items {
			if facts := page.Items[index].PlanFacts; facts != nil {
				facts.ReadTrees(reader)
			}
		}
	})
	core.WriteTreesJSON(w, r, page)
}

const issueListViewerArgument = 18

func issueListSnapshotViewer(r *http.Request, tx pgx.Tx) (context.Context, model.Viewer, error) {
	ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
	if err != nil {
		return ctx, model.Viewer{}, err
	}
	if project := r.PathValue("key"); project != "" && !viewer.Reads(project) {
		return ctx, model.Viewer{}, core.ErrProjectNotFound()
	}
	return ctx, viewer, nil
}

func listedIssueSnapshotViewer(r *http.Request, tx pgx.Tx, include apiissues.IssueListIncludes, common []any, argument *[]byte) (context.Context, model.Viewer, error) {
	if !include.InSnapshot() {
		return r.Context(), model.Viewer{}, nil
	}
	ctx, viewer, err := issueListSnapshotViewer(r, tx)
	if err != nil {
		return ctx, model.Viewer{}, err
	}
	*argument = access.VisibilityArgument(viewer)
	common[issueListViewerArgument] = *argument
	return ctx, viewer, nil
}

func (s *Server) addListedIssueFields(ctx context.Context, tx pgx.Tx, items []issueListItemV2, include apiissues.IssueListIncludes) error {
	if include.CheckIn {
		if err := s.fillIssueListCheckIns(ctx, tx, items); err != nil {
			return err
		}
	}
	if !include.InSnapshot() || len(items) == 0 {
		return nil
	}
	if _, held := core.ViewerFrom(ctx); !held {
		return core.ErrNoRequestViewer
	}
	keys := make([]string, len(items))
	for index, item := range items {
		keys[index] = item.Key
	}
	projects := core.SeenProjects(ctx, nil)
	if include.Steps {
		read, err := issuesFirstStepRecords(ctx, tx, keys, routing.MaxListLimit, projects)
		if err != nil {
			return fmt.Errorf("read the steps of the listed issues: %w", err)
		}
		for index := range items {
			if first, seen := read[items[index].Key]; seen {
				items[index].Steps, items[index].StepCount = &first.Records, &first.Runs
			}
		}
	}
	if include.PlanFacts {
		facts, err := apiissues.IssuesPlanFacts(ctx, tx, keys, projects)
		if err != nil {
			return fmt.Errorf("read the plan facts of the listed issues: %w", err)
		}
		for index := range items {
			items[index].PlanFacts = facts[items[index].Key]
		}
	}
	if include.BillingOwner {
		return readIssueBillingOwners(ctx, tx, items)
	}
	return nil
}

func readIssueBillingOwners(ctx context.Context, q store.Queryer, issues []issueListItemV2) error {
	if len(issues) == 0 {
		return nil
	}
	keys := make([]string, len(issues))
	byKey := make(map[string]*displaymodel.IssueSummary, len(issues))
	for index := range issues {
		issue := &issues[index].IssueSummary
		issue.BillingOwnerEmail = new(*string)
		keys[index], byKey[issue.Key] = issue.Key, issue
	}
	rows, err := q.Query(ctx, `
		select i.key, coalesce(i.assignee, p.default_assignee)
		from issues i join projects p on p.key = i.project_key
		where i.key = any($1::text[]) and p.visibility = 'public'`, keys)
	if err != nil {
		return err
	}
	var key string
	var email *string
	_, err = pgx.ForEachRow(rows, []any{&key, &email}, func() error {
		*byKey[key].BillingOwnerEmail = email
		return nil
	})
	return err
}

type issueListRowV2 struct {
	IssueSummaryRow `dispatch:"private"`
	unmet           []*string
	lastEventID     *int64
}

func (r *issueListRowV2) targets(leading ...any) []any {
	return append(r.IssueSummaryRow.Targets(leading...), &r.unmet, &r.lastEventID)
}

func (r *issueListRowV2) resolve(actors issuekit.ActorDecodeCache) (issueListItemV2, error) {
	summary, err := r.ResolveWith(actors)
	if err != nil {
		return issueListItemV2{}, err
	}
	return issueListItemV2{IssueSummary: summary, IssueEligibility: summaryEligibility(r.unmet), LastEventID: r.lastEventID}, nil
}

type v2IssueFilterSet struct {
	Ancestor     bool
	Key          bool
	ChangedAfter bool
	ProjectScan  bool
}

func (f v2IssueFilterSet) hasFilter() bool {
	return f.Ancestor || f.Key || f.ChangedAfter
}

type v2IssueFilterTerms struct {
	Priority bool
	Advances bool
}

var v2IssueFilterTermsForms = []v2IssueFilterTerms{{}, {Priority: true}, {Advances: true}, {Priority: true, Advances: true}}

type v2IssueListTextKey struct {
	filters      v2IssueFilterSet
	order        v2Order
	pinned       bool
	routes       bool
	examined     bool
	count        bool
	index        bool
	board        bool
	stored       bool
	drops        bool
	counted      bool
	everyProject bool
	routed       bool
	continued    bool
	terms        v2IssueFilterTerms
	keptKeys     bool
	behind       bool
}

var issueListAccessFilterV2 = access.ProjectClause("i.project_key", "$19")

func issueSeenV2(viewerParam string) func(alias string) string {
	return func(alias string) string { return access.ProjectClause(alias+".project_key", viewerParam) }
}

func issueKeySeenV2(key, viewerParam string) string {
	return access.ProjectClause(access.KeyProjectSQL(key), viewerParam)
}

var issuePriorityFilterTermsV2 = refs.IssueInheritingLevelDescent("priority_descent", issuePriorityDescentSeedV2) + `, priority_inherited as (
		select key, level as priority from priority_descent where depth > 0
	), priority_none as (
		select i.key from issues i
		where $8::boolean and i.priority is null and ` + issueListProjectFilterV2 + ` and ` + IssueListOpenFilter + `
		  and not exists (select 1 from priority_inherited p where p.key = i.key)
	)`

const issuePriorityDescentSeedV2 = `(cardinality($7::smallint[]) > 0 or $8::boolean) and c.priority is not null and (c.priority = any($7::smallint[]) or $8::boolean)`

var (
	v2ReaderSeesEveryProject = access.EveryProjectClause("$19")
	v2ReaderCuts             = `not (` + v2ReaderSeesEveryProject + `)`
)

func v2ProjectsOfReader(seen bool) string {
	test := access.ProjectClause("p.key", "$19")
	if !seen {
		test = `not ` + test
	}
	return `array(select p.key from projects p where ` + test + `)`
}

const (
	issueAdvancesAskedV2    = `m.priority_id = any(case when $12::boolean or $13::boolean then ` + livePriorityIDArray + ` else $11::text[] end)`
	issueAdvancesOwnAskedV2 = `$15::boolean and m.own and m.priority_id = any(case when $13::boolean then ` + livePriorityIDArray + ` else $11::text[] end)`
)

const livePriorityIDArray = `array(select p.id from priority_nodes p where p.kind = '` + prioritystore.KindPriority +
	`' and p.state = '` + prioritystore.StateLive + `')`

var v2CutRoots = `v2_cut_roots as (
		select unnest(array(
			select c.key
			from issues c
			where ` + v2ReaderCuts + ` and ` + issueCrossParentSQL("c") + `
			  and ` + issueSeenV2("$19")("c") + ` and not ` + issueKeySeenV2("c.parent_key", "$19") + `
		)) as key
	)`

func issueCrossParentSQL(alias string) string {
	return access.KeyProjectSQL(alias+`.parent_key`) + ` <> ` + alias + `.project_key`
}

func issueChainFilterTermsV2Stored(drops bool) string {
	return issueChainWalksV2Stored + `, ` + priorityStoredSideV2(drops)
}

var issueChainWalksV2Stored = v2CutRoots + `, advances_tainted as (
		select c.key, m.priority_id as priority, 0 as depth
		from v2_cut_roots c
		join priority_members m on m.issue_key = c.key
		` + PriorityMembersLive + `
		where ` + issueAdvancesAskedV2 + ` and not m.own
		union all
		select c.key, t.priority, t.depth + 1
		from advances_tainted t ` + refs.IssueChildrenLateral("c", "t.key") + `
		where t.depth < ` + core.ParentDepthCapSQL + ` and c.project_key = any(` + v2ProjectsOfReader(true) + `)
		  and not exists (
			select 1 from priority_members s
			where s.priority_id = t.priority and s.issue_key = c.key and s.own
		  )
	), advancing as (
		select m.issue_key as key, m.priority_id = any($11::text[]) as named
		from priority_members m
		` + PriorityMembersLive + `
		where ` + v2ReaderSeesEveryProject + ` and not $15::boolean and ` + issueAdvancesAskedV2 + `
		union all
		select m.issue_key, m.priority_id = any($11::text[])
		from priority_members m
		` + PriorityMembersLive + `
		where ` + v2ReaderCuts + ` and not $15::boolean and ` + issueAdvancesAskedV2 + `
		  and not exists (select 1 from advances_tainted t where t.key = m.issue_key and t.priority = m.priority_id)
	), advances_originating as (
		select m.issue_key as key, m.priority_id = any($11::text[]) as named
		from priority_members m
		` + PriorityMembersLive + `
		where ` + v2ReaderSeesEveryProject + ` and ` + issueAdvancesOwnAskedV2 + ` and not m.inherited
		union all
		select m.issue_key, m.priority_id = any($11::text[])
		from priority_members m
		` + PriorityMembersLive + `
		where ` + v2ReaderCuts + ` and ` + issueAdvancesOwnAskedV2 + `
		  and (not m.inherited
		       or exists (select 1 from v2_cut_roots c where c.key = m.issue_key)
		       or exists (
			select 1 from issues p join advances_tainted t on t.key = p.parent_key
			where p.key = m.issue_key and t.priority = m.priority_id
		  ))
	)`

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

func priorityStoredSideV2(drops bool) string {
	name := "priority_keys"
	asked := PriorityResolvedAskedV2
	if drops {
		name, asked = "priority_drop", "("+asked+") is not true"
	}
	return name + ` as (
		select r.issue_key as key
		from issue_resolved r
		where ` + asked + `
	)`
}

const PriorityResolvedAskedV2 = `(r.priority = any($7::smallint[]) or ($8::boolean and r.priority is null))`

var issueAdvancesFilterTermsV2 = issueAdvancesFilterTermsJoining(advancesLiveNow, issueSeenV2("$19"))

var issueListParentFilterV2 = `($3 = '' or i.parent_key = (select named_parent.key from issues named_parent where named_parent.key = $3 and ` +
	issueSeenV2("$19")("named_parent") + `))`

const issueBoardFiltersV2Parameters = 6

const issueListFiltersV2WithAccessParameters = issueListFiltersV2Parameters + 1 + issueBoardFiltersV2Parameters

func issueQArmV2(q, viewer string, walk bool) string {
	needle := `(select lower(` + q + ` collate "und-x-icu"))`
	matched := `case when strpos(q_fold.key_folded, ` + needle + `) > 0 or strpos(q_fold.title_folded, ` + needle + `) > 0
		      then (cardinality($1::text[]) = 0 or q_fold.project_key = any($1::text[])) and ` + access.ProjectClause("q_fold.project_key", viewer) + `
		      else false end`
	if walk {
		return `(` + q + `::text = '' or i.key in (
		    select q_fold.key from issue_folds q_fold
		    where ` + matched + `
		  ))`
	}
	return `(` + q + `::text = '' or exists (
		    select 1 from issue_folds q_fold
		    where q_fold.key = i.key and ` + matched + `
		  ))`
}

var issueBoardOpenAsksArmV2 = `(not $21::boolean or (i.closed_at is null and exists (
		    select 1 from ` + askrows.Judged(askrows.IssueKey, askrows.RowOpen) + ` board_ask where board_ask.issue_key = i.key and board_ask.row_open
		  )))`

var issueBoardFilterArmsV2 = `
		  and ` + issueQArmV2("$20", "$19", false) + `
		  and ` + issueBoardOpenAsksArmV2 + `
		  and ($22::text is null or i.last_seq > coalesce((
		    select mark.last_read_seq from user_issue_state mark
		    where mark.issue_key = i.key and mark.login = $22
		  ), 0))
		  and ` + issueBoardRootsArmV2("$23", "$19") + `
		  and ($24::text[] is null or i.claimed_by is null
		    or (i.claimed_by->>'kind' = 'session' and not (i.claimed_by->>'id' = any($24::text[]))))
		  and (not $25::boolean or i.claimed_by is null)`

const issuePlainOneProjectFilterV2 = `i.project_key = ($1::text[])[1]`

func issuePlainFiltersV2(oneProject bool) string {
	return `where ` + issuePlainProjectFilterV2(oneProject) + `
		  and ` + issuePlainFilterArmsV2
}

func issuePlainProjectFilterV2(oneProject bool) string {
	if oneProject {
		return issuePlainOneProjectFilterV2
	}
	return issueListProjectFilterV2
}

var issuePlainFilterArmsV2 = IssueListStatusFilter + `
		  and ` + issueListParentFilterV2 + IssueListFilterTermsAfterParent + `
		  and ` + issueListUpdatedToFilter + `
		  and ` + issueListAccessFilterV2 + issueBoardFilterArmsV2 + IssueMovedTypeGuard

func issuePlainStoredFilterArmsV2(drops bool) string {
	return issuePlainStoredFilterArmsOver(drops, issueListArmsOnRow)
}

func issuePlainStoredFilterArmsOver(drops bool, arms issueListArms) string {
	test := `i.key in (select key from priority_keys)`
	if drops {
		test = `i.key not in (select key from priority_drop)`
	}
	return IssueListStatusFilter + `
		  and ` + issueListParentFilterV2 + `
		  and ` + arms.updatedFrom + `
		  and ` + issueListLabelFilter + `
		  and ` + IssueListOpenFilter + `
		  and ((cardinality($7::smallint[]) = 0 and not $8::boolean) or ` + test + `)
		  and ` + arms.closed + `
		  and ` + issueListAdvancesFilterV2Stored + `
		  and ` + arms.updatedTo + `
		  and ` + issueListAccessFilterV2 + arms.board + IssueMovedTypeGuard
}

type issueListArms struct{ updatedFrom, updatedTo, closed, board string }

var issueListArmsOnRow = issueListArms{issueListUpdatedFromFilter, issueListUpdatedToFilter, issueListClosedFilter, issueBoardFilterArmsV2}

const IssueMovedTypeGuard = "\n\t\t  and ($14::boolean or true)"

//carry:part issue_list_v2_plain.go

func buildV2IssueListTexts() map[v2IssueListTextKey]string {
	texts := map[v2IssueListTextKey]string{}
	add := func(key v2IssueListTextKey) {
		texts[key] = issuePlainListingV2Query(key)
		if !key.count && !key.routes && !key.counted {
			key.behind = true
			texts[key] = issuePlainListingV2Query(key)
		}
	}
	for _, plain := range []v2IssueFilterSet{{}, {ProjectScan: true}} {
		for _, key := range []v2IssueListTextKey{
			{}, {count: true}, {routes: true},
			{pinned: true}, {pinned: true, count: true}, {pinned: true, routes: true},
			{index: true}, {index: true, count: true}, {index: true, board: true}, {index: true, board: true, count: true}, {index: true, board: true, counted: true},
			{stored: true}, {stored: true, count: true}, {stored: true, counted: true},
			{stored: true, drops: true}, {stored: true, drops: true, count: true}, {stored: true, drops: true, counted: true},
			{counted: true},
		} {
			key.filters = plain
			for _, order := range v2Orders {
				key.order = order
				switch {
				case (key.count || key.counted) && order != v2OrderStatus:
				case key.board && order.ofColumns():
				case order.ofColumns() && !key.pinned && !key.count && !key.routes:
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
		for _, order := range v2Orders {
			if !order.ofColumns() {
				add(v2IssueListTextKey{filters: plain, order: order, routes: true, routed: true})
				continue
			}
			add(v2IssueListTextKey{filters: plain, order: order, routed: true})
			if !plain.ProjectScan {
				add(v2IssueListTextKey{filters: plain, order: order, routed: true, everyProject: true})
			}
		}
		for _, order := range v2Orders {
			texts[v2IssueListTextKey{filters: plain, order: order, continued: true, index: true}] = issuePlainIndexContinuedV2Query(plain.ProjectScan, order)
			for _, pinned := range []bool{false, true} {
				for _, routes := range []bool{false, true} {
					for _, drops := range []bool{false, true} {
						key := v2IssueListTextKey{filters: plain, order: order, pinned: pinned, routes: routes, continued: true, stored: true, drops: drops}
						texts[key] = issueStoredContinuedV2Query(plain.ProjectScan, pinned, order, drops, routes)
					}
					key := v2IssueListTextKey{filters: plain, order: order, pinned: pinned, routes: routes, continued: true}
					texts[key] = issueContinuedListingV2Query(plain, pinned, v2IssueFilterTerms{}, routes, order)
				}
			}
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
					key.order, key.behind = order, false
					texts[key] = issueFilteredListingV2Query(key)
					if !routes {
						key.behind = true
						texts[key] = issueFilteredListingV2Query(key)
					}
					for _, terms := range v2IssueFilterTermsForms {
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

var V2IssueListBuiltByKey = buildV2IssueListTexts()

func v2IssueListText(key v2IssueListTextKey) (string, error) {
	text, ok := V2IssueListBuiltByKey[key]
	if !ok {
		return "", fmt.Errorf("the /api/v2 issue list has no text built for the key %+v", key)
	}
	return text, nil
}

//carry:part issue_list_v2_filtered.go

//carry:part issue_list_v2_changed_after.go

//carry:part issue_list_v2_filtered.go

//carry:part issue_list_v2_changed_after.go

type v2IssueRouteCandidate struct {
	key         string
	route       *string
	place       keyset.Place
	lastEventID int64
}

func placeOfCandidate(candidate v2IssueRouteCandidate) keyset.Place { return candidate.place }

func cutRouteCandidates(window keyset.Page, offset int, kept []v2IssueRouteCandidate) ([]v2IssueRouteCandidate, *string) {
	if window.After != nil {
		return keyset.Sort(window, kept, placeOfCandidate)
	}
	rest := kept[min(offset, len(kept)):]
	return keyset.Cut(window, rest[:min(window.Fetch(), len(rest))], placeOfCandidate)
}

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

type v2FilteredPage struct {
	items  []issueListItemV2
	places []keyset.Place
	total  int
}

func scanIssuePageV2(ctx context.Context, q core.Queryer, listQuery string, arguments []any, order v2Order) (v2FilteredPage, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return v2FilteredPage{}, err
	}
	defer rows.Close()
	page := v2FilteredPage{items: []issueListItemV2{}}
	actors := make(issuekit.ActorDecodeCache)
	more := false
	var values []*string
	var row issueListRowV2
	targets := row.targets(&page.total, &more, &values)
	for rows.Next() {
		row = issueListRowV2{}
		if err := rows.Scan(targets...); err != nil {
			return v2FilteredPage{}, err
		}
		issue, err := row.resolve(actors)
		if err != nil {
			return v2FilteredPage{}, err
		}
		place, err := order.keyset().ReadPlace(values)
		if err != nil {
			return v2FilteredPage{}, err
		}
		page.items, page.places = append(page.items, issue), append(page.places, place)
	}
	if more {
		page.places = append(page.places, nil)
	}
	return page, rows.Err()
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

func scanIssueRouteCandidatesV2(ctx context.Context, q core.Queryer, listQuery string, arguments []any, order v2Order) ([]v2IssueRouteCandidate, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return nil, err
	}
	return collectIssueRouteCandidatesV2(rows, order)
}

func collectIssueRouteCandidatesV2(rows pgx.Rows, order v2Order) ([]v2IssueRouteCandidate, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (v2IssueRouteCandidate, error) {
		var candidate v2IssueRouteCandidate
		var values []*string
		if err := row.Scan(&candidate.key, &candidate.route, &values); err != nil {
			return v2IssueRouteCandidate{}, err
		}
		var err error
		candidate.place, err = order.keyset().ReadPlace(values)
		return candidate, err
	})
}

//carry:part issue_list_v2_changed_after.go

func (s *Server) ReadListingRoster(ctx context.Context, routeStatus string) (core.RouteRoster, error) {
	if routeStatus != "" && routeStatus != model.RouteUnknown {
		return s.ReadRouteRosterOnArrival(ctx)
	}
	return s.RouteRosterOrUnknown(ctx), nil
}

func ListingRosterJudges(roster core.RouteRoster, err error, routeStatus string) bool {
	return err == nil && (routeStatus == "" || routeStatus == model.RouteUnknown || roster.Answered)
}

func (s *Server) AdmitListingRoster(w http.ResponseWriter, r *http.Request, roster core.RouteRoster, err error, routeStatus string) bool {
	switch {
	case ListingRosterJudges(roster, err, routeStatus):
		return true
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return false
	case roster.Reason == model.RouteReasonRefilling:
		core.WriteEnvoyRefilling(w, r, roster.RetryAfter)
		return false
	}
	accesslog.ClosedByClient(w, roster.Err)
	core.WriteError(w, r, apicode.EnvoyUnavailable,
		"the Envoy listener did not answer, so Dispatch cannot tell which routes reach a live session; route_status=unknown lists the routed issues")
	return false
}

func (s *Server) enrichIssueListV2(ctx context.Context, items []issueListItemV2, known *core.RouteRoster) {
	if !slices.ContainsFunc(items, func(item issueListItemV2) bool {
		return item.Route != nil || item.Claim != nil && item.Claim.Actor.Kind == "session"
	}) {
		return
	}
	var roster core.RouteRoster
	if known != nil {
		roster = *known
	} else {
		roster = s.RouteRosterOrUnknown(ctx)
	}
	now := s.Clock().Now()
	for i := range items {
		roster.Judge(&items[i].IssueSummary, now)
	}
}

//carry:part issue_list_v2_filtered.go

//carry:part issue_list_v2_plain.go

//carry:part issue_list_v2_changed_after.go

func checkV2KeyBound(raw []string) error {
	if len(raw) > contracts.MaxIssuePageLimit {
		return core.Errorf(apicode.InvalidQuery, "key names %d issues; it names at most %d", len(raw), contracts.MaxIssuePageLimit)
	}
	return nil
}
