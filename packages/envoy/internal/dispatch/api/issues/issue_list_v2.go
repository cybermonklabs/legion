package issues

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
	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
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
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueListItemV2 struct {
	displaymodel.IssueSummary
	model.IssueEligibility
	LastEventID *int64                   `json:"last_event_id"`
	Steps       *[]model.StepRecord      `json:"steps,omitempty"`
	StepCount   *int                     `json:"step_count,omitempty"`
	PlanFacts   *legionkit.PlanFactsRead `json:"plan_facts,omitempty"`
}

type IssueListPageV2 struct {
	core.LogPage[issueListItemV2] `dispatch:"private"`
	Next                          *string `json:"next" description:"The address of the next page, to be sent as it stands, or null on the last page and with limit=0. On a page read with changed_after it is null where changed_complete is true."`
	ChangedThrough                *int64  `json:"changed_through,omitempty" description:"Present only on a page read with changed_after, which it is the caller's next cursor for: the last_event_id of the page's last item where the page filled; otherwise the largest last_event_id the read examined, or the commit-safe horizon where it examined every issue up to the horizon. The largest last_event_id of a page that changed_after did not order is no cursor."`
	ChangedComplete               *bool   `json:"changed_complete,omitempty" description:"Present only on a page read with changed_after: true where the read examined every issue up to the commit-safe horizon (changed_through is then the horizon), so the caller waits for its next poll; false where more issues changed after changed_through, so the caller reads again from it at once."`
}

func newIssueListPageV2(items []issueListItemV2, total int, page keyset.Page, next *string) IssueListPageV2 {
	if items == nil {
		items = []issueListItemV2{}
	}
	return IssueListPageV2{
		LogPage: core.LogPage[issueListItemV2]{
			Items:  items,
			Total:  &total,
			Limit:  page.Limit,
			Offset: page.Offset,
		},
		Next: next,
	}
}

func newChangedAfterPageV2(items []issueListItemV2, page keyset.Page, through int64, complete bool) IssueListPageV2 {
	if items == nil {
		items = []issueListItemV2{}
	}
	return IssueListPageV2{
		LogPage:         core.LogPage[issueListItemV2]{Items: items, Limit: page.Limit, Offset: page.Offset},
		ChangedThrough:  &through,
		ChangedComplete: &complete,
	}
}

type issueListIncludes struct {
	steps        bool
	planFacts    bool
	billingOwner bool
}

func issueListIncludesOf(named []string) issueListIncludes {
	return issueListIncludes{
		steps:        slices.Contains(named, "steps"),
		planFacts:    slices.Contains(named, "plan_facts"),
		billingOwner: slices.Contains(named, "billing_owner_email"),
	}
}

func (s *Server) writeIssueListPageV2(w http.ResponseWriter, r *http.Request, page IssueListPageV2, include issueListIncludes, next string) {
	for index := range page.Items {
		core.WithholdPriorities(r.Context(), &page.Items[index].Advances, &page.Items[index].AdvancesRevision)
	}
	if next != "" {
		w.Header().Add("Link", continuation.NextLink(next))
		page.Next = &next
	}
	if reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r)); reader != nil {
		for index := range page.Items {
			ComponentsReasonOf(reader, &page.Items[index].IssueSummary)
		}
		reader.Resolve()
	}
	if !include.planFacts {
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

const (
	issueListAdvancesArgument = 10
	issueListOwnArgument      = 14
	issueListViewerArgument   = 18
)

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

func issueListArgumentsSeenBy(common []any, viewer model.Viewer) []byte {
	argument := access.VisibilityArgument(viewer)
	common[issueListViewerArgument] = argument
	if !viewer.Open {
		advances := common[issueListAdvancesArgument : issueListAdvancesArgument+3]
		advances[0], advances[1], advances[2] = AdvancesFilterWithoutPriorities(
			advances[0].([]string), advances[1].(bool), advances[2].(bool), common[issueListOwnArgument].(bool)), false, false
	}
	return argument
}

func (s *Server) hideUnseenSessionsIn(ctx context.Context, tx pgx.Tx, roster *core.RouteRoster) error {
	if roster == nil {
		return nil
	}
	seen, err := s.HideUnseenSessions(ctx, tx, *roster)
	if err != nil {
		return err
	}
	*roster = seen
	return nil
}

func addListedIssueFields(ctx context.Context, tx pgx.Tx, items []issueListItemV2, include issueListIncludes) error {
	if len(items) == 0 {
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
	if include.steps {
		read, err := issuesFirstStepRecords(ctx, tx, keys, routing.MaxListLimit, projects)
		if err != nil {
			return fmt.Errorf("read the steps of the listed issues: %w", err)
		}
		for index := range items {
			if first, seen := read[items[index].Key]; seen {
				items[index].Steps, items[index].StepCount = &first.records, &first.runs
			}
		}
	}
	if include.planFacts {
		facts, err := issuesPlanFacts(ctx, tx, keys, projects)
		if err != nil {
			return fmt.Errorf("read the plan facts of the listed issues: %w", err)
		}
		for index := range items {
			items[index].PlanFacts = facts[items[index].Key]
		}
	}
	if include.billingOwner {
		return readIssueBillingOwners(ctx, tx, items)
	}
	return nil
}

func issuesPlanFacts(ctx context.Context, tx pgx.Tx, keys, visibleProjects []string) (map[string]*legionkit.PlanFactsRead, error) {
	if _, err := tx.Exec(ctx, store.LocalSettingSQL, "plan_cache_mode", "force_custom_plan"); err != nil {
		return nil, err
	}
	plans, err := workflowstore.PlansOfIssues(ctx, tx, keys, visibleProjects)
	if err != nil {
		return nil, err
	}
	facts, err := legionkit.PlanFactsOf(ctx, tx, plans)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]*legionkit.PlanFactsRead, len(plans))
	for index, issue := range plans {
		byKey[issue.Issue] = legionkit.NewPlanFactsRead(facts[index])
	}
	return byKey, nil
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

const issueFilteredCandidateColumns = `key, project_key, parent_key, status, priority, rank, labels, repo, route, updated_at, created_at, closed_at, title, claimed_by, last_seq`

func issueFilteredCandidateColumnsOf(alias string) string {
	return alias + "." + strings.ReplaceAll(issueFilteredCandidateColumns, ", ", ", "+alias+".")
}

func issueLastEventIDColumn(alias string) string {
	return `(select l.last_event_id from issue_last_event l where l.key = ` + alias + `.key) as last_event_id`
}

const issueOrderedColumns = `i.key, i.status, i.rank, i.created_at, i.closed_at`

const issueFilteredRouteColumns = issueOrderedColumns + `, i.route`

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

const changedAfterExamined = 1000

const changedAfterSinceWait = 200 * time.Millisecond

func changedAfterOrderOf(alias string) string {
	return alias + ".last_event_id, " + alias + ".key"
}

const issueFilterChainGate = `cardinality($7::smallint[]) > 0 or $8::boolean or cardinality($11::text[]) > 0 or $12::boolean or $13::boolean`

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

type v2IssueRouteCandidate struct {
	key         string
	route       *string
	place       keyset.Place
	lastEventID int64
}

func placeOfCandidate(candidate v2IssueRouteCandidate) keyset.Place { return candidate.place }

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
	items   []issueListItemV2
	last    keyset.Place
	follows bool
	total   int
}

func scanIssuePageV2(ctx context.Context, q core.Queryer, listQuery string, arguments []any, order v2Order) (v2FilteredPage, error) {
	rows, err := q.Query(ctx, listQuery, arguments...)
	if err != nil {
		return v2FilteredPage{}, err
	}
	defer rows.Close()
	page := v2FilteredPage{items: []issueListItemV2{}}
	actors := make(issuekit.ActorDecodeCache)
	var values []*string
	var row issueListRowV2
	targets := row.targets(&page.total, &page.follows, &values)
	for rows.Next() {
		row = issueListRowV2{}
		if err := rows.Scan(targets...); err != nil {
			return v2FilteredPage{}, err
		}
		issue, err := row.resolve(actors)
		if err != nil {
			return v2FilteredPage{}, err
		}
		if page.last, err = order.keyset().ReadPlace(values); err != nil {
			return v2FilteredPage{}, err
		}
		page.items = append(page.items, issue)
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

func (s *Server) ReadListingRoster(ctx context.Context, routeStatus string) (core.RouteRoster, error) {
	if routeStatus != "" && routeStatus != model.RouteUnknown {
		return s.ReadRouteRosterOnArrival(ctx)
	}
	return s.RouteRosterOrUnknown(ctx), nil
}

func (s *Server) wholeListingRoster(ctx context.Context, routeStatus string) (core.RouteRoster, error) {
	roster, err := s.WholeRouteRosterOnArrival(ctx)
	if routeStatus == model.RouteUnknown {
		return core.RouteRosterOrUnknown(ctx, roster, err), nil
	}
	return roster, err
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
	page          keyset.Page
	noProjectSeen bool
	known         *core.RouteRoster
	include       issueListIncludes
}

func (read *v2IssueListRead) snapshotViewer(s *Server, r *http.Request, tx pgx.Tx) (context.Context, model.Viewer, error) {
	ctx, viewer, err := issueListSnapshotViewer(r, tx)
	if err != nil {
		return ctx, viewer, err
	}
	read.viewer = issueListArgumentsSeenBy(read.common, viewer)
	if read.filters.ChangedAfter {
		if len(read.projects) > 0 && !viewer.All {
			read.projects = slices.DeleteFunc(slices.Clone(read.projects), func(project string) bool { return !viewer.Reads(project) })
			read.noProjectSeen = len(read.projects) == 0
			read.common[0] = read.projects
		}
		read.filters.ProjectScan = !read.filters.Ancestor && !read.filters.Key && len(read.projects) == 1
	}
	if read.ref != nil {
		keys, err := issuekit.IssueRefKeysOn(ctx, tx, *read.ref)
		if err != nil {
			return ctx, viewer, err
		}
		keys = slices.DeleteFunc(keys, func(key string) bool { return !viewer.Reads(core.LegionProjectOf(key)) })
		if read.keys != nil {
			keys = intersectKeySlices(read.keys, keys)
		}
		read.keys = keys
	}
	return ctx, viewer, s.hideUnseenSessionsIn(ctx, tx, read.known)
}

func (read v2IssueListRead) holdsNothing() bool {
	return read.noProjectSeen || read.filters.Key && len(read.keys) == 0
}

func (read v2IssueListRead) text(routes bool) (string, error) {
	return v2IssueListText(v2IssueListTextKey{
		filters: read.filters, order: read.order, pinned: read.pinned, routes: routes, behind: !routes && read.page.After != nil,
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
		arguments = append(arguments, read.page.Fetch(), read.page.Offset)
		arguments = append(arguments, read.order.keyset().Arguments(read.page.After)...)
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
	viewerOf func(tx pgx.Tx) (context.Context, error),
	candidatesOf func(tx pgx.Tx) ([]v2IssueRouteCandidate, error),
	page func(tx pgx.Tx, candidates []v2IssueRouteCandidate, roster core.RouteRoster) ([]issueListItemV2, error),
) ([]issueListItemV2, bool) {
	ctx := r.Context()
	roster, rosterErr := fetched, fetchErr
	if roster == nil {
		own, err := s.wholeListingRoster(ctx, routeStatus)
		roster, rosterErr = &own, err
	}
	judges := ListingRosterJudges(*roster, rosterErr, routeStatus)
	if !judges && ctx.Err() != nil {
		s.AdmitListingRoster(w, r, *roster, rosterErr, routeStatus)
		return nil, false
	}
	var items []issueListItemV2
	unjudged := false
	err := inSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, err := viewerOf(tx)
		if err != nil {
			return err
		}
		if fetched == nil {
			if err := s.hideUnseenSessionsIn(ctx, tx, roster); err != nil {
				return err
			}
		}
		candidates, err := candidatesOf(tx)
		if err != nil {
			return err
		}
		if !judges && slices.ContainsFunc(candidates, routedCandidate) {
			unjudged = true
			return nil
		}
		items, err = page(tx, candidates, *roster)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if unjudged {
		s.AdmitListingRoster(w, r, *roster, rosterErr, routeStatus)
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
			if ctx, _, err = read.snapshotViewer(s, r, tx); err != nil || read.holdsNothing() {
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
				next = read.page.Next(page.last, page.follows)
			}
			if len(items) == 0 && (read.page.Limit == 0 || read.page.Offset != 0 || read.page.After != nil) {
				countText, err := read.countText()
				if err != nil {
					return err
				}
				return tx.QueryRow(ctx, countText, read.arguments(true, 0, 0)...).Scan(&total)
			}
			return addListedIssueFields(ctx, tx, items, read.include)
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
		func(tx pgx.Tx) (context.Context, error) {
			var err error
			ctx, _, err = read.snapshotViewer(s, r, tx)
			return ctx, err
		},
		func(tx pgx.Tx) ([]v2IssueRouteCandidate, error) {
			if read.holdsNothing() {
				return nil, nil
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
			listed, next = keyset.Sort(read.page, kept, placeOfCandidate)
			if len(listed) == 0 {
				return nil, nil
			}
			items, err := s.readRouteStatusSummaries(ctx, tx, listed, read.viewer, read.moved, read.order)
			if err != nil {
				return nil, err
			}
			return items, addListedIssueFields(ctx, tx, items, read.include)
		})
	if !ok {
		return
	}
	s.writeIssueListPageV2(w, r.WithContext(ctx), newIssueListPageV2(items, total, read.page, next), read.include, "")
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
	page        keyset.Page
	listed      *core.RouteRoster
	roster      []byte
	fetched     *core.RouteRoster
	fetchErr    error
	include     issueListIncludes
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
	if !count && !routes && read.page.After != nil {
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
		arguments = append(arguments, read.page.Fetch(), read.page.Offset)
	}
	if read.texts.routed {
		arguments = append(arguments, read.roster)
	}
	if page {
		arguments = append(arguments, read.texts.order.keyset().Arguments(read.page.After)...)
	}
	return arguments
}

func (read *v2PlainRead) snapshotViewer(s *Server, r *http.Request, tx pgx.Tx) (context.Context, error) {
	ctx, viewer, err := issueListSnapshotViewer(r, tx)
	if err != nil {
		return ctx, err
	}
	read.viewer = issueListArgumentsSeenBy(read.common, viewer)
	if len(read.projects) == 0 && !viewer.All && len(viewer.Sees) == 1 {
		read.projects = slices.Clone(viewer.Sees)
		read.common[0] = read.projects
		read.texts.filters.ProjectScan = true
		read.texts.everyProject = false
	}
	if err := s.hideUnseenSessionsIn(ctx, tx, read.listed); err != nil {
		return ctx, err
	}
	if read.texts.routed {
		read.roster, err = RouteStatusArgumentOf(*read.listed, read.routeStatus)
	}
	return ctx, err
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
		if ctx, err = read.snapshotViewer(s, r, tx); err != nil {
			return err
		}
		first := read.page.After == nil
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
		case first && read.page.Offset == 0 && len(placed) < read.page.Fetch():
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
		placed, next = keyset.Cut(read.page, placed, placeOfKey)
		keys := make([]string, len(placed))
		for index, listed := range placed {
			keys[index] = listed.key
		}
		items, err = readPageSummaries(ctx, tx, read.viewer, read.moved, keys, read.texts.order)
		if err != nil {
			return err
		}
		return addListedIssueFields(ctx, tx, items, read.include)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if read.listed != nil {
		now := s.Clock().Now()
		for i := range items {
			read.listed.Judge(&items[i].IssueSummary, now)
		}
	} else {
		s.enrichIssueListV2(ctx, items, nil)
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
			ctx, err = read.snapshotViewer(s, r, tx)
			return ctx, err
		},
		func(tx pgx.Tx) ([]v2IssueRouteCandidate, error) {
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
			listed, next = keyset.Sort(read.page, kept, placeOfCandidate)
			if len(listed) == 0 {
				return nil, nil
			}
			items, err := s.readRouteStatusSummaries(ctx, tx, listed, read.viewer, read.moved, read.texts.order)
			if err != nil {
				return nil, err
			}
			return items, addListedIssueFields(ctx, tx, items, read.include)
		})
	if !ok {
		return
	}
	s.writeIssueListPageV2(w, r.WithContext(ctx), newIssueListPageV2(items, total, read.page, next), read.include, "")
}

func changedAfterCursor(examined, largest, horizon int64) (through int64, complete bool) {
	if examined < changedAfterExamined || largest >= horizon {
		return horizon, true
	}
	return largest, false
}

func (s *Server) writeChangedAfterPageV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead, items []issueListItemV2, through int64, complete bool) {
	var next string
	if !complete {
		next = changedAfterNextTarget(r, through)
	}
	s.writeIssueListPageV2(w, r, newChangedAfterPageV2(items, read.page, through, complete), read.include, next)
}

func (s *Server) answerChangedAfterIssueListV2(w http.ResponseWriter, r *http.Request, read v2IssueListRead, cursor int64) {
	ctx := r.Context()
	horizon, _, err := s.SinceHorizon(ctx, changedAfterSinceWait)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if cursor >= horizon || read.keys != nil && len(read.keys) == 0 {
		s.writeChangedAfterPageV2(w, r, read, nil, horizon, true)
		return
	}
	readExamined := func(tx pgx.Tx) (through int64, complete bool, err error) {
		if read.holdsNothing() {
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

	if read.routeStatus == "" {
		var items []issueListItemV2
		var through int64
		var complete bool
		err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			var err error
			if ctx, _, err = read.snapshotViewer(s, r, tx); err != nil {
				return err
			}
			if !read.holdsNothing() {
				text, err := read.text(false)
				if err != nil {
					return err
				}
				if items, err = scanIssueSummariesV2(ctx, tx, text, read.arguments(false, cursor, horizon)); err != nil {
					return err
				}
			}
			if len(items) == read.page.Limit {
				through = *items[len(items)-1].LastEventID
				complete = through >= horizon
			} else if through, complete, err = readExamined(tx); err != nil {
				return err
			}
			return addListedIssueFields(ctx, tx, items, read.include)
		})
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.enrichIssueListV2(ctx, items, read.known)
		s.writeChangedAfterPageV2(w, r.WithContext(ctx), read, items, through, complete)
		return
	}

	var through int64
	var complete bool
	items, ok := s.readRouteStatusPage(w, r, read.routeStatus, read.known, nil, s.Deps.Store.Pool.InSnapshot,
		func(tx pgx.Tx) (context.Context, error) {
			var err error
			ctx, _, err = read.snapshotViewer(s, r, tx)
			return ctx, err
		},
		func(tx pgx.Tx) ([]v2IssueRouteCandidate, error) {
			if read.holdsNothing() {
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
			return items, addListedIssueFields(ctx, tx, items, read.include)
		})
	if !ok {
		return
	}
	s.writeChangedAfterPageV2(w, r.WithContext(ctx), read, items, through, complete)
}

func checkV2KeyBound(raw []string) error {
	if len(raw) > contracts.MaxIssuePageLimit {
		return core.Errorf(apicode.InvalidQuery, "key names %d issues; it names at most %d", len(raw), contracts.MaxIssuePageLimit)
	}
	return nil
}
