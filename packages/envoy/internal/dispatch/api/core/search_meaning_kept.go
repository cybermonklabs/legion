package core

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const meaningKeptOrWalked = 2

const meaningKeptPastBound = "null"

func meaningWalkBreakEvenVectors(depth int, copies int64) int64 {
	walked := float64(depth) * float64(copies)
	return int64(max(math.Sqrt(walked), walked/meaningScanTuples))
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
	var worst meaningFilteredOutcome
	var slowest time.Duration
	for _, pass := range passes {
		worst, slowest = max(worst, pass.outcome), max(slowest, pass.preparation)
	}
	if worst == 0 {
		return nil
	}
	var kinds []string
	for _, pass := range passes {
		if pass.outcome == worst {
			kinds = append(kinds, pass.graph)
		}
	}
	return []SearchStep{{Name: searchStepFilteredPass, US: slowest.Microseconds(), Outcome: worst.String(), Path: strings.Join(kinds, ",")}}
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

func (a meaningItemArm) keptItems(filters meaningFilters, gate, project string) string {
	when := func(filter meaningFilters, test string) []string {
		if filters&filter == 0 {
			return nil
		}
		return []string{test}
	}
	written := func(column string) []string {
		return slices.Concat(when(meaningFilterSince, column+" >= q.updated_since"), when(meaningFilterUntil, column+" < q.updated_to"))
	}
	author := func(column string) []string {
		return when(meaningFilterAuthor, "("+column+" #>> '{id}') = q.author_filter")
	}
	ofIssue := when(meaningFilterStatus, "i.status = q.status_filter")
	where := func(tests ...string) string {
		return "\n   where " + strings.Join(append([]string{gate}, tests...), "\n     and ")
	}
	if a.arm == meaningVectorIssueArm {
		if filters&(meaningFilterStatus|meaningFilterAuthor) == 0 {
			return "select t.key as id\n    from issue_list_times t, q" +
				where(append([]string{"split_part(t.key, '-', 1) = " + project}, written("t.updated_at")...)...)
		}
		return "select i.key as id\n    from issues i, q" +
			where(slices.Concat([]string{"i.project_key = " + project}, ofIssue, author("i.created_by"), written("i.updated_at"))...)
	}
	items := []string{"s.project_key = " + project, "s.kind = '" + SearchIndexedKinds[a.arm.search] + "'"}
	var dated []string
	for _, test := range written("s.written_at") {
		dated = append(dated, meaningVectorTestNeutral(test))
	}
	switch {
	case filters&meaningFilterAuthor != 0:
		tests := append(items, author("s.author")...)
		for _, test := range ofIssue {
			tests = append(tests, meaningVectorTestNeutral("exists (select from issues i where i.key = s.issue_key and "+test+")"))
		}
		return "select s.id\n    from search_items s, q" + where(append(tests, dated...)...)
	case filters&meaningFilterStatus != 0:
		tests := append(append(items, "s.issue_key = i.key"), dated...)
		return "select s.id\n    from issues i cross join q\n    cross join lateral (select s.id from search_items s where " + strings.Join(tests, " and ") + " offset 0) s" +
			where(append([]string{"i.project_key = " + project}, ofIssue...)...)
	}
	return "select s.id\n    from search_items s, q" + where(append(items, written("s.written_at")...)...) + "\n   order by s.written_at"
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
  ` + a.keptItems(filters, gate, project) + `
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
   limit ` + most + ` + 1
),
` + k.name + `_kept as materialized (
  select v.id as meaning_id, v.owner_id as meaning_owner, v.project_key as meaning_project, v.meaning_distance
    from ` + vectors + ` v` + k.reads + meaningVectorSourceRead(k.kind, "$11", "") + `, q
   where ` + within + `
     and ` + k.live(searchParam(a.seen)) + `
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
