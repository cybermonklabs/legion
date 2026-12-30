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
	ofAuthor, neutral := when(meaningFilterAuthor, meaningItemsAuthorTest), func(tests ...string) []string {
		out := make([]string, len(tests))
		for at, test := range tests {
			out[at] = meaningVectorTestNeutral(test)
		}
		return out
	}
	byAuthor, byDate := meaningItemsOfAuthor(project, kind), meaningItemsWritten(filters, project, kind)+"\n   order by "+meaningItemsWrittenOrder
	inProject := append([]string{"i.project_key = " + project}, issues...)
	switch {
	case ofIssues && len(ofAuthor) == 0:
		return "select i.key as id, " + meaningListedIssueFromHeap + "\n    from issues i, q" + where(inProject...)
	case len(issues) == 0 && len(ofAuthor) > 0:
		return "select s.id\n    from search_items s, q" + where(append([]string{byAuthor}, neutral(dates...)...)...)
	case len(issues) == 0:
		return "select s.id\n    from search_items s, q" + where(byDate)
	}
	var lists, reads, past []string
	lead := func(name, items string, tests []string) {
		name = a.arm.name + name
		count := "(select count(*) from " + name + ")"
		lists = append(lists, name+" as materialized (\n    select s.id, s.issue_key, s.author, s.written_at\n      from search_items s, q"+
			where(append(slices.Clone(past), items)...)+"\n     limit "+most+" + 1\n  )")
		reads = append(reads, "select s.id, i.not_from_an_index_alone\n    from "+name+" s cross join q\n    cross join lateral (select "+meaningListedIssueFromHeap+
			" from issues i where "+strings.Join(append([]string{"i.key = s.issue_key"}, inProject...), " and ")+" offset 0) i"+
			where(slices.Concat(past, []string{count + " <= " + most}, tests)...))
		past = append(past, count+" > "+most)
	}
	if len(ofAuthor) > 0 {
		lead("_kept_of_author", byAuthor, dates)
	}
	if len(dates) > 0 {
		lead("_kept_written", byDate, ofAuthor)
	}
	items := append([]string{"s.project_key = " + project, "s.kind = " + kind, "s.issue_key = i.key"}, neutral(slices.Concat(ofAuthor, dates)...)...)
	reads = append(reads, "select s.id, "+meaningListedIssueFromHeap+"\n    from issues i cross join q\n    cross join lateral (select s.id from search_items s where "+
		strings.Join(items, " and ")+" offset 0) s"+where(slices.Concat(past, inProject)...))
	if len(lists) == 0 {
		return reads[0]
	}
	return "with " + strings.Join(lists, ",\n  ") + "\n  " + strings.Join(reads, "\n  union all\n  ")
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
