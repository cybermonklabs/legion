package core

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	meaningFilteredDocumentAllowance    = time.Second
	meaningFilteredDocumentPassFraction = 3.0 / 4
	meaningFilteredCommentAllowance     = 4 * time.Second
	meaningFilteredCommentPassFraction  = 7.0 / 8
)

type meaningFilteredBudget struct {
	allowance    time.Duration
	passFraction float64
	passRows     int64
	exactWindows int64
}

func meaningFilteredBudgetFor(key string, allowance time.Duration, passFraction float64) meaningFilteredBudget {
	kind, _ := store.MeaningGraphKindOf(key)
	return meaningFilteredBudget{allowance: allowance, passFraction: passFraction,
		passRows: kind.FilteredPassRows, exactWindows: kind.FilteredExactWindows}
}

var meaningFilteredBudgets = map[string]meaningFilteredBudget{
	"document": meaningFilteredBudgetFor("document", meaningFilteredDocumentAllowance, meaningFilteredDocumentPassFraction),
	"comment":  meaningFilteredBudgetFor("comment", meaningFilteredCommentAllowance, meaningFilteredCommentPassFraction),
}

func (s *Server) meaningFilteredBudgetOf(arm *meaningVectorArmKind) meaningFilteredBudget {
	budget := meaningFilteredBudgets[arm.graph.Key]
	if s.MeaningFilteredTuning != nil {
		budget = s.MeaningFilteredTuning(arm.graph.Key, budget)
	}
	return budget
}

type meaningFilteredPath int

const (
	meaningFilteredPass meaningFilteredPath = iota + 1
	meaningFilteredCode
	meaningFilteredWalk
	meaningFilteredFallback
	meaningFilteredFirstSearch
	meaningFilteredKept
)

type meaningFilteredOutcome int

const (
	meaningFilteredComplete meaningFilteredOutcome = iota + 1
	meaningFilteredRowBound
	meaningFilteredTimedOut
	meaningFilteredIndexesMissing
)

func (outcome meaningFilteredOutcome) String() string {
	switch outcome {
	case meaningFilteredComplete:
		return SearchOutcomeOK
	case meaningFilteredRowBound:
		return searchOutcomeRowBound
	case meaningFilteredTimedOut:
		return SearchOutcomeTimedOut
	case meaningFilteredIndexesMissing:
		return searchOutcomeIndexesMissing
	}
	return ""
}

type meaningFilteredEvent struct {
	graph       string
	project     string
	path        meaningFilteredPath
	started     bool
	allowance   time.Duration
	preparation time.Duration
	outcome     meaningFilteredOutcome
}

type meaningFilteredPassState struct {
	graph       string
	budget      meaningFilteredBudget
	slices      map[string]*meaningFilteredSlice
	started     time.Time
	deadline    time.Time
	preparation time.Duration
	outcome     meaningFilteredOutcome
}

func (pass *meaningFilteredPassState) projects() []string {
	return slices.Sorted(maps.Keys(pass.slices))
}

type meaningFilteredSlice struct {
	pass     *meaningFilteredPassState
	reach    store.MeaningReach
	path     meaningFilteredPath
	deadline time.Time
	count    int64
	counted  map[string]bool
}

func (q *meaningQueue) filteredSearch() bool {
	return q.cutItems == nil && q.parameters.filtered() && slices.ContainsFunc(q.arms, meaningFilteredArm)
}

func meaningFilteredArm(arm *meaningVectorArmKind) bool {
	return slices.Contains(meaningVectorFormArms, arm)
}

func (q *meaningQueue) markFiltered(item *meaningItem, read []meaningRow) bool {
	slice := item.filtered
	if slice.path != meaningFilteredWalk {
		return true
	}
	if len(read) >= q.walkDepth(item.arm) {
		return false
	}
	if slice.pass.outcome != meaningFilteredComplete || slice.counted == nil {
		return true
	}
	walked := make(map[string]bool, len(read))
	for _, row := range read {
		walked[row.ID] = true
	}
	for id := range slice.counted {
		if !walked[id] {
			return true
		}
	}
	return false
}

func (item *meaningItem) filteredPath() meaningFilteredPath {
	switch {
	case item.kind == meaningPassItem:
		return meaningFilteredPass
	case item.kind == meaningKeptItem:
		return meaningFilteredKept
	case item.filtered != nil:
		return item.filtered.path
	}
	return 0
}

type meaningPassAnswer struct {
	Bounded  bool `json:"bounded"`
	Projects []struct {
		Project string   `json:"project"`
		Count   int64    `json:"count"`
		IDs     []string `json:"ids"`
	} `json:"projects"`
}

func (q *meaningQueue) recordPass(item *meaningItem, answer meaningItemAnswer) error {
	var read meaningPassAnswer
	if err := json.Unmarshal([]byte(answer.rows), &read); err != nil {
		return fmt.Errorf("read the answer of a meaning %s item: %w", meaningItemMarker[item.kind], err)
	}
	pass := item.pass
	switch {
	case !answer.flag:
		pass.outcome = meaningFilteredIndexesMissing
	case read.Bounded:
		pass.outcome = meaningFilteredRowBound
	default:
		pass.outcome = meaningFilteredComplete
		for _, slice := range pass.slices {
			slice.counted = map[string]bool{}
		}
		for _, project := range read.Projects {
			slice := pass.slices[project.Project]
			if slice == nil {
				return fmt.Errorf("a meaning %s item of %s counted project %q, which it was not given", meaningItemMarker[item.kind], pass.graph, project.Project)
			}
			slice.count, slice.counted = project.Count, nil
			if project.IDs != nil {
				slice.counted = make(map[string]bool, len(project.IDs))
				for _, id := range project.IDs {
					slice.counted[id] = true
				}
			}
		}
	}
	q.endPass(item.arm, pass)
	return nil
}

func (q *meaningQueue) filteredTimeout(item *meaningItem) (time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.clock.Now()
	share := q.shareLocked(now)
	if item.kind == meaningKeptItem {
		timeout := share / meaningKeptOrWalked
		return timeout, timeout > 0
	}
	var deadline *time.Time
	if pass := item.pass; pass != nil {
		deadline = &pass.deadline
		if deadline.IsZero() {
			*deadline = now.Add(time.Duration(pass.budget.passFraction * float64(min(pass.budget.allowance, share))))
			if deadline.After(now) {
				pass.started = now
			}
		}
	} else {
		slice := item.filtered
		deadline = &slice.deadline
		if deadline.IsZero() {
			allowance := share
			if slice.pass != nil {
				allowance = min(slice.pass.budget.allowance-slice.pass.preparation, share)
			}
			*deadline = now.Add(max(0, allowance))
		}
	}
	if bound := now.Add(share); bound.Before(*deadline) {
		*deadline = bound
	}
	timeout := deadline.Sub(now)
	return timeout, timeout > 0
}

func (q *meaningQueue) filteredTimedOut(item *meaningItem, elapsed time.Duration) {
	if item.kind == meaningKeptItem {
		q.endKept(item, meaningFilteredTimedOut, elapsed)
		return
	}
	if item.pass == nil {
		q.causes = append(q.causes, SearchCauseFilterBudget)
		return
	}
	item.pass.outcome = meaningFilteredTimedOut
	q.endPass(item.arm, item.pass)
}

func (q *meaningQueue) endPass(arm *meaningVectorArmKind, pass *meaningFilteredPassState) {
	if !pass.started.IsZero() {
		pass.preparation = q.clock.Now().Sub(pass.started)
	}
	if hook := q.s.MeaningFilteredSeen; hook != nil {
		hook(meaningFilteredEvent{graph: pass.graph, path: meaningFilteredPass, preparation: pass.preparation, outcome: pass.outcome})
	}
	q.queueDependents(arm, pass)
}

func (q *meaningQueue) queueDependents(arm *meaningVectorArmKind, pass *meaningFilteredPassState) {
	for _, project := range pass.projects() {
		slice := pass.slices[project]
		if pass.outcome == meaningFilteredComplete && slice.count <= pass.budget.exactWindows {
			slice.path = meaningFilteredCode
			q.queue(&meaningItem{kind: meaningCodeItem, arm: arm, project: project, copies: slice.reach.Copies, filtered: slice})
			continue
		}
		slice.path = meaningFilteredWalk
		if pass.outcome == meaningFilteredTimedOut {
			slice.path = meaningFilteredFallback
		}
		q.queueFilteredWalk(arm, project, slice)
	}
}

func (q *meaningQueue) queueFirstSearches(arm *meaningVectorArmKind, pass *meaningFilteredPassState) {
	for _, project := range pass.projects() {
		slice := pass.slices[project]
		slice.pass, slice.path = nil, meaningFilteredFirstSearch
		q.queueFilteredWalk(arm, project, slice)
	}
}

func (q *meaningQueue) queueFilteredWalk(arm *meaningVectorArmKind, project string, slice *meaningFilteredSlice) {
	switch slice.reach.State {
	case store.MeaningReachWalked:
		q.queue(&meaningItem{kind: meaningWalkItem, arm: arm, project: project, copies: slice.reach.Copies, filtered: slice})
	case store.MeaningReachCold:
		q.causes = append(q.causes, SearchCauseGraphCold)
	default:
		q.causes = append(q.causes, SearchCauseGraphMissing)
	}
}

const meaningScanTuples = 20000

type meaningFilters uint8

const (
	meaningFilterStatus meaningFilters = 1 << iota
	meaningFilterAuthor
	meaningFilterSince
	meaningFilterUntil
)

func meaningFiltersOf(parameters SearchParameters) meaningFilters {
	var filters meaningFilters
	if parameters.Status != "" {
		filters |= meaningFilterStatus
	}
	if parameters.Author != "" {
		filters |= meaningFilterAuthor
	}
	if parameters.Since != nil {
		filters |= meaningFilterSince
	}
	if parameters.Until != nil {
		filters |= meaningFilterUntil
	}
	return filters
}

type meaningFilteredFormKey struct {
	arm      *meaningVectorArmKind
	kind     meaningItemKind
	window   searchWindow
	projects searchProjectScope
	filters  meaningFilters
}

var meaningFilteredForms sync.Map

func meaningFilteredSQL(arm *meaningVectorArmKind, kind meaningItemKind, window searchWindow, projects searchProjectScope, filters meaningFilters) meaningItemStatement {
	if kind == meaningCodeItem {
		filters = 0
	}
	key := meaningFilteredFormKey{arm: arm, kind: kind, window: window, projects: projects, filters: filters}
	if built, ok := meaningFilteredForms.Load(key); ok {
		return built.(meaningItemStatement)
	}
	a := meaningItemArmOf(arm, window, projects)
	statement := a.codeStatement()
	switch kind {
	case meaningPassItem:
		statement = a.passStatement(filters)
	case meaningKeptItem:
		statement = a.keptStatement(filters)
	}
	built, _ := meaningFilteredForms.LoadOrStore(key, statement)
	return built.(meaningItemStatement)
}

func (a meaningItemArm) passStatement(filters meaningFilters) meaningItemStatement {
	k := a.arm
	first := a.seen + 4
	param := func(offset int) string { return searchParam(first + offset) }
	projects, rows, bound := param(0)+"::text[]", param(1)+"::bigint", param(2)+"::bigint"
	credential := searchParam(a.seen)
	name := k.name + "_pass"
	gate := "(select current from " + name + "_gate)"
	itemKind := SearchIndexedKinds[k.search]

	written := func() string {
		var tests []string
		if filters&meaningFilterSince != 0 {
			tests = append(tests, "s.written_at >= q.updated_since")
		}
		if filters&meaningFilterUntil != 0 {
			tests = append(tests, "s.written_at < q.updated_to")
		}
		out := ""
		for _, test := range tests {
			out += "\n     and " + meaningVectorTestNeutral(test)
		}
		return out
	}
	author := func(lead bool) string {
		if filters&meaningFilterAuthor == 0 {
			return ""
		}
		test := "(s." + store.FilteredPassAuthorIDSQL + ") = q.author_filter"
		if !lead {
			test = meaningVectorTestNeutral(test)
		}
		return "\n     and " + test
	}

	body := name + `_gate as materialized (
  select ` + store.FilteredPassIndexesCurrentSQL + ` as current
),
`
	counted := "select count(*) as n from " + name + "_items"
	if filters&meaningFilterStatus != 0 {
		body += name + `_issues as materialized (
  select i.*
    from unnest(` + projects + `) as p(project_key)
    cross join lateral (
      select i.project_key, i.key, ` + meaningListedIssueFromHeap + `
        from issues i, q
       where ` + gate + ` and i.project_key = p.project_key and i.project_key = any(` + projects + `) and i.status = q.status_filter
       limit ` + rows + ` + 1
    ) i
   limit ` + rows + ` + 1
),
` + name + `_items as materialized (
  select s.project_key, s.id
    from ` + name + `_issues i
    cross join lateral (
      select s.project_key, s.id
        from search_items s` + k.itemLive + `, q
       where s.project_key = i.project_key and s.kind = '` + itemKind + `' and s.issue_key = i.key` + author(false) + written() + `
      offset 0
    ) s
   limit ` + rows + ` + 1 - (select count(*) from ` + name + `_issues)
),
`
		counted = "select (select count(*) from " + name + "_issues) + (select count(*) from " + name + "_items) as n"
	} else {
		tests := "s.project_key = p.project_key and s.project_key = any(" + projects + ") and s.kind = '" + itemKind + "'" + author(true) + written()
		if filters&meaningFilterAuthor == 0 {
			tests = meaningItemsWritten(filters, "p.project_key", "'"+itemKind+"'") + "\n       order by " + meaningItemsWrittenOrder
		}
		body += name + `_items as materialized (
  select s.project_key, s.id
    from unnest(` + projects + `) as p(project_key)
    cross join lateral (
      select s.project_key, s.id
        from search_items s` + k.itemLive + `, q
       where ` + gate + ` and ` + tests + `
       limit ` + rows + ` + 1
    ) s
   limit ` + rows + ` + 1
),
`
	}
	body += name + `_counted as materialized (
  ` + counted + `
),
` + name + `_windows as materialized (
  select v.project_key, v.id
    from ` + name + `_items s
    cross join lateral (
      select v.project_key, v.id, v.owner_id
        from meaning_vectors v
       where v.kind = '` + k.kind + `' and v.owner_id = s.id and v.project_key = any(` + projects + `)
         and v.` + k.graph.Column + ` is not null and v.model = $11
      offset 0
    ) v` + k.reads + meaningVectorSourceRead(k.kind, "$11", "") + `, q
   where (select n from ` + name + `_counted) <= ` + rows + `
     and ` + k.live(credential) + `
     and ` + k.readable + k.filters(a.window) + `
),
` + name + `_counts as materialized (
  select w.project_key as project, count(*) as count,
         case when count(*) <= ` + bound + ` then array_agg(w.id order by w.id) end as ids
    from ` + name + `_windows w
   group by w.project_key
),
`
	answer := "select " + gate + ", jsonb_build_object('bounded', (select n from " + name + "_counted) > " + rows +
		", 'projects', coalesce((select jsonb_agg(to_jsonb(x) order by x.project) from " + name + "_counts x), '[]'::jsonb))::text"
	text := "/* meaning " + meaningItemMarker[meaningPassItem] + " " + k.graph.Key + " */" + a.opener + body
	unread := searchParamsUnread(text+answer, first+2)
	return meaningItemStatement{sql: text + meaningArmsUnreadSQL(unread) + answer, first: first, unread: unread}
}

func (a meaningItemArm) codeStatement() meaningItemStatement {
	k := a.arm
	first := a.seen + 4
	param := func(offset int) string { return searchParam(first + offset) }
	order := k.walkOrder(param(1))
	body := k.name + `_code as materialized (
  select v.id as meaning_id, v.owner_id as meaning_owner, (` + order + `)::float8 as meaning_distance
    from meaning_vectors v
   where v.project_key = ` + param(0) + ` and v.kind = '` + k.kind + `' and v.id = any(` + param(2) + `::text[])
   order by (` + order + `) + 0, v.id
   limit ` + param(3) + `
),
`
	answer := "select true, " + meaningItemRows(k.name+"_code")
	text := "/* meaning " + meaningItemMarker[meaningCodeItem] + " " + k.graph.Key + " */" + a.opener + body
	unread := searchParamsUnread(text+answer, first+3)
	return meaningItemStatement{sql: text + meaningArmsUnreadSQL(unread) + answer, first: first, unread: unread}
}
