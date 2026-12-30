package core

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const meaningKeptOrWalked = 2

const meaningKeptPastBound = "null"

const meaningKeptVectorWalkRows = 3

const meaningListedIssueFromHeap = "i.updated_at as not_from_an_index_alone"

var meaningListPlansWithout = []string{"enable_seqscan", "enable_mergejoin"}

func meaningWalkBreakEvenVectors(depth int, copies int64) int64 {
	walked := float64(depth) * float64(copies)
	return int64(max(math.Sqrt(walked/meaningKeptVectorWalkRows), walked/meaningScanTuples))
}

func (q *meaningQueue) readsKept(arm *meaningVectorArmKind) bool {
	return q.cutItems == nil && q.parameters.filtered() && slices.Contains(searchMeaningVectorArms, arm)
}

func (q *meaningQueue) queueKept(slice meaningSlice) {
	at := slices.IndexFunc(q.keptPasses, func(pass *meaningFilteredPassState) bool { return pass.graph == slice.arm.graph.Key })
	if at < 0 {
		at = len(q.keptPasses)
		q.keptPasses = append(q.keptPasses, &meaningFilteredPassState{graph: slice.arm.graph.Key})
	}
	q.queue(&meaningItem{kind: meaningKeptItem, arm: slice.arm, project: slice.project, copies: slice.reach.Copies, pass: q.keptPasses[at], whole: slice})
}

func meaningKeptSteps(passes []*meaningFilteredPassState) []SearchStep {
	var last meaningFilteredPassState
	for _, pass := range passes {
		if cmp.Or(cmp.Compare(pass.outcome, last.outcome), cmp.Compare(pass.preparation, last.preparation)) > 0 {
			last = *pass
		}
	}
	if last.outcome == 0 {
		return nil
	}
	return []SearchStep{{Name: searchStepFilteredPass, US: last.preparation.Microseconds(), Outcome: last.outcome.String(), Path: last.graph}}
}

func meaningKeptOutcome(answer meaningItemAnswer) meaningFilteredOutcome {
	switch {
	case !answer.flag:
		return meaningFilteredIndexesMissing
	case answer.rows == meaningKeptPastBound:
		return meaningFilteredRowBound
	}
	return meaningFilteredComplete
}

func (q *meaningQueue) endKept(item *meaningItem, outcome meaningFilteredOutcome, elapsed time.Duration) {
	item.pass.outcome = max(item.pass.outcome, outcome)
	item.pass.preparation = max(item.pass.preparation, elapsed)
	if outcome != meaningFilteredComplete {
		q.queueWhole(item.whole)
	}
}

func (a meaningItemArm) keptItems(filters meaningFilters, gate, project, most string) string {
	when := func(filter meaningFilters, test string) []string {
		if filters&filter == 0 {
			return nil
		}
		return []string{test}
	}
	written := func(column string) []string {
		return slices.Concat(when(meaningFilterSince, column+" >= q.updated_since"), when(meaningFilterUntil, column+" < q.updated_to"))
	}
	where := func(tests ...string) string {
		return "\n   where " + strings.Join(append([]string{gate}, tests...), "\n     and ")
	}
	kind, ofIssues := "'"+SearchIndexedKinds[a.arm.search]+"'", a.arm == meaningVectorIssueArm
	issues, dates := when(meaningFilterStatus, "i.status = q.status_filter"), written("s.written_at")
	if ofIssues {
		issues, dates = append(issues, written("i.updated_at")...), nil
	}
	leadIssues := len(issues) > 0
	issues = append([]string{"i.project_key = " + project}, issues...)
	perIssue := func(more ...string) string {
		items := []string{"s.project_key = " + project, "s.kind = " + kind, "s.issue_key = i.key"}
		for _, test := range slices.Concat(when(meaningFilterAuthor, meaningItemsAuthorTest), dates) {
			items = append(items, meaningVectorTestNeutral(test))
		}
		return "select s.id, " + meaningListedIssueFromHeap + "\n    from issues i cross join q\n    cross join lateral (select s.id from search_items s where " +
			strings.Join(items, " and ") + " offset 0) s" + where(slices.Concat(more, issues)...)
	}
	switch {
	case filters&meaningFilterAuthor != 0 && leadIssues:
		mine := a.arm.name + "_kept_of_author"
		count := "(select count(*) from " + mine + ")"
		return "with " + mine + " as materialized (\n    select s.id, s.issue_key, s.written_at\n      from search_items s, q" + where(meaningItemsOfAuthor(project, kind)) +
			"\n     limit " + most + " + 1\n  )\n  select s.id, i.not_from_an_index_alone\n    from " + mine + " s cross join q\n    cross join lateral (select " + meaningListedIssueFromHeap +
			" from issues i where " + strings.Join(append([]string{"i.key = s.issue_key"}, issues...), " and ") + " offset 0) i" +
			where(append([]string{count + " <= " + most}, dates...)...) + "\n  union all\n  " + perIssue(count+" > "+most)
	case filters&meaningFilterAuthor != 0:
		tests := []string{meaningItemsOfAuthor(project, kind)}
		for _, test := range dates {
			tests = append(tests, meaningVectorTestNeutral(test))
		}
		return "select s.id\n    from search_items s, q" + where(tests...)
	case ofIssues:
		return "select i.key as id, " + meaningListedIssueFromHeap + "\n    from issues i, q" + where(issues...)
	case leadIssues:
		return perIssue()
	}
	return "select s.id\n    from search_items s, q" + where(meaningItemsWritten(filters, project, kind)) + "\n   order by " + meaningItemsWrittenOrder
}

const meaningItemsAuthorTest = "(s." + store.FilteredPassAuthorIDSQL + ") = q.author_filter"

func meaningItemsOfAuthor(project, kind string) string {
	columns, values := "(s.project_key, s.kind, (s."+store.FilteredPassAuthorIDSQL+"))", "("+project+", "+kind+", q.author_filter)"
	return columns + " >= " + values + " and " + columns + " <= " + values + " and " + meaningItemsAuthorTest
}

const meaningItemsWrittenOrder = "s.project_key, s.kind, s.written_at"

func meaningItemsWritten(filters meaningFilters, project, kind string) string {
	first, last := "(s.project_key, s.kind) >= ("+project+", "+kind+")", "(s.project_key, s.kind) <= ("+project+", "+kind+")"
	if filters&meaningFilterSince != 0 {
		first = "(" + meaningItemsWrittenOrder + ") >= (" + project + ", " + kind + ", q.updated_since)"
	}
	if filters&meaningFilterUntil != 0 {
		last = "(" + meaningItemsWrittenOrder + ") < (" + project + ", " + kind + ", q.updated_to)"
	}
	return first + " and " + last
}

func (a meaningItemArm) keptStatement(filters meaningFilters) meaningItemStatement {
	k := a.arm
	first := a.seen + 4
	project, most := searchParam(first), searchParam(first+1)+"::bigint"
	items, vectors := k.name+"_kept_items", k.name+"_kept_vectors"
	gate := "(select current from " + k.name + "_kept_gate)"
	within := "greatest((select count(*) from " + items + "), (select count(*) from " + vectors + ")) <= " + most
	body := k.name + `_kept_gate as materialized (
  select ` + store.FilteredPassIndexesCurrentSQL + ` as current
),
` + items + ` as materialized (
  ` + a.keptItems(filters, gate, project, most) + `
   limit ` + most + ` + 1
),
` + vectors + ` as materialized (
  select v.*
    from ` + items + ` s
    cross join lateral (
      select v.project_key, v.kind, v.id, v.owner_id, v.embedding <=> $9::vector::halfvec(1536) as meaning_distance
        from meaning_vectors v
       where v.kind = '` + k.kind + `' and v.owner_id = s.id and v.project_key = ` + project + ` and v.model = $11
      offset 0
    ) v
   where (select count(*) from ` + items + `) <= ` + most + `
   limit ` + most + ` + 1
),
` + k.name + `_kept as materialized (
  select v.id as meaning_id, v.owner_id as meaning_owner, v.project_key as meaning_project, v.meaning_distance
    from ` + vectors + ` v` + k.reads + meaningVectorSourceRead(k.kind, "$11", "") + `, q
   where ` + k.live(searchParam(a.seen)) + `
     and ` + k.readable + k.filters(a.window) + `
   order by v.meaning_distance
   ` + searchWindowLimit + `
),
`
	answer := "select " + gate + ", case when " + within + " then " + meaningItemRows(k.name+"_kept") + " else '" + meaningKeptPastBound + "' end"
	text := "/* meaning " + meaningItemMarker[meaningKeptItem] + " " + k.graph.Key + " */" + a.opener + body
	unread := searchParamsUnread(text+answer, first+1)
	return meaningItemStatement{sql: text + meaningArmsUnreadSQL(unread) + answer, first: first, unread: unread}
}
