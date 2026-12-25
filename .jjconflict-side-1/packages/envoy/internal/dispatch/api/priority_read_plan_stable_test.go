//go:build !race

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const prioritiesReadPlanRatio float64 = planBuffersRatio

//nolint:paralleltest // its margin is no more than the three shared buffers that a catalog lookup alone added to a node's count, the case TestThePrioritiesReadWalksIssuesOnceOnTheCorpus records. On the corpus (PostgreSQL 18.6, 2026-12-14), the live priorities statement read 3 shared buffers on each plan, in the full read and in the summary with PRDA named, against its bound of at most 2 times: a margin of 3 buffers. Its full statements read 2428 against 2489 and its summary statements 397 against 1012. A test beside it would change the catalog the server shares: the package's parallel tests create and drop databases on the same Postgres server all the time, and one catalog lookup in a node's count takes the live priorities statement to its bound.
func TestThePrioritiesReadKeepsItsPlansWithAProjectNamed(t *testing.T) {
	corpus := seedPrioritiesReadCorpus(t)
	t.Log(corpus.census)
	corpus.census.hold(t)
	project := readCorpusLargestProjects(t, corpus.database, 1)[0]
	servers := make([]prioritiesReadServer, len(prioritiesReadPlans))
	for index, plan := range prioritiesReadPlans {
		servers[index] = newPrioritiesReadServer(t, corpus.database, plan)
	}
	for _, form := range prioritiesReadForms {
		target := form.target([]string{project})
		read := make([][]prioritiesReadStatement, len(servers))
		plans := make([][]prioritiesStatementPlan, len(servers))
		for index, served := range servers {
			_, request := served.warm(t, target)
			read[index] = request.own
			served.requirePlansRun(t, read[index], prioritiesReadWarmReads)
			for _, statement := range read[index] {
				plans[index] = append(plans[index], served.explain(t, statement))
			}
		}
		generic, custom := read[0], read[1]
		if len(generic) != len(custom) {
			t.Fatalf("%s with project %s sent %d statements under the generic plan and %d under the plan made for its values, want the same statements",
				form.called, project, len(generic), len(custom))
		}
		for index, statement := range generic {
			onGeneric, onCustom := plans[0][index], plans[1][index]
			ratio := 1.0
			switch {
			case onCustom.buffers() > 0:
				ratio = onGeneric.buffers() / onCustom.buffers()
			case onGeneric.buffers() > 0:
				ratio = math.Inf(1)
			}
			t.Logf("c-plan-stable: %s of %s with project %s: %.0f shared buffers (hit %.0f, read %.0f) in %.1f ms on the generic plan, %.0f (hit %.0f, read %.0f) in %.1f ms on the plan made for its values: %.2f times, at most %.0f; on the generic plan %s, on the plan made for its values %s\n  the generic plan:\n%s\n  the plan made for its values:\n%s",
				statement.name, form.called, project,
				onGeneric.buffers(), onGeneric.hit, onGeneric.read, onGeneric.milliseconds,
				onCustom.buffers(), onCustom.hit, onCustom.read, onCustom.milliseconds,
				ratio, prioritiesReadPlanRatio, onGeneric.walk(), onCustom.walk(),
				indentPlan(onGeneric.text), indentPlan(onCustom.text))
			t.Logf("c-plan-stable: parts: %s of %s with project %s: on the generic plan %s; on the plan made for its values %s",
				statement.name, form.called, project, onGeneric.partsRead(), onCustom.partsRead())
			if ratio > prioritiesReadPlanRatio {
				t.Errorf("%s of %s with project %s: %.0f shared buffers on the generic plan, %.2f times the %.0f on the plan made for its values, want at most %.0f times",
					statement.name, form.called, project, onGeneric.buffers(), ratio, onCustom.buffers(), prioritiesReadPlanRatio)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // its margin is under the three shared buffers that a catalog lookup alone added to a node's count, the case the comment above records. On the corpus (PostgreSQL 18.6, 2026-12-14), the walk read 3962 shared buffers against main's walk's 3962 under each plan, with no project named and with PRDA named: a margin of 0 buffers. A test beside it would change the catalog the server shares: the package's parallel tests create and drop databases on the same Postgres server all the time, and with a margin of 0 buffers one catalog lookup in a node's count fails the test.
func TestThePrioritiesReadWalksIssuesOnceOnTheCorpus(t *testing.T) {
	corpus := seedPrioritiesReadCorpus(t)
	t.Log(corpus.census)
	corpus.census.hold(t)
	ctx := context.Background()
	ids := livePriorityIDs(t, corpus.database)
	seedKeys, seedIDs := priorityCorpusSeed(t, corpus.database, ids)
	keys := explaintest.NewIndexKeys(corpus.database.Pool)
	connection, err := corpus.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()

	project := readCorpusLargestProjects(t, corpus.database, 1)[0]
	probedQuery := priorityMemberIssueProbedQuery(t)
	const mains, statement, keyed, probed = 0, 1, 2, 3
	for scopeNumber, scope := range []struct {
		name     string
		projects []string
	}{
		{"no project named", []string{}},
		{"project " + project + " named", []string{project}},
	} {
		seeded := []any{seedKeys, seedIDs, scope.projects}
		texts := []struct {
			name, statement string
			arguments       []any
		}{
			mains:     {"main's newest event", mainPriorityNewestEventQuery, seeded},
			statement: {"the priorities read's walking statement", priorityReadWalkQuery, []any{ids, scope.projects}},
			keyed:     {"the newest event with its walk keyed", priorityNewestEventKeyedWalkQuery, seeded},
			probed:    {"the walking statement with member_issue probed", probedQuery, []any{ids, scope.projects}},
		}
		plans := []struct {
			name  string
			plans []json.RawMessage
		}{{name: "the generic plan"}, {name: "the plan for its values"}}
		for textNumber, text := range texts {
			parameters, literals := benchtime.PreparedArguments(t, text.name+" with "+scope.name, text.arguments...)
			plans[0].plans = append(plans[0].plans, explaintest.AnalyzedGenericPlan(t, ctx, connection,
				fmt.Sprintf("corpus_walk_%d_%d", scopeNumber, textNumber), text.statement, parameters, literals))
			plans[1].plans = append(plans[1].plans, explaintest.AnalyzedPlanUnder(t, ctx, connection,
				text.statement, nil, text.arguments...))
		}
		for _, plan := range plans {
			subjects := make([]string, len(texts))
			for textNumber, text := range texts {
				subjects[textNumber] = fmt.Sprintf("%s under %s on the corpus with %s", text.name, plan.name, scope.name)
			}
			mainsWalk := newestEventWalkBuffers(t, plan.plans[mains], subjects[mains])
			if mainsWalk == 0 {
				t.Fatalf("%s reads no shared buffer in its walk over the members, so the bound on the walk holds nothing:\n%s",
					subjects[mains], plan.plans[mains])
			}
			requireWalkReadsIssuesOnce(t, plan.plans[statement], subjects[statement])
			requireWalkWithinMains(t, plan.plans[statement], subjects[statement], mainsWalk)
			requireMemberIssueReadsIssuesOnce(t, plan.plans[statement], subjects[statement])
			requireNewestEventProbes(t, keys, plan.plans[statement], subjects[statement], 0)
			for _, control := range []struct {
				text       int
				cannotTell string
				check      func(t testing.TB, plan json.RawMessage, subject string)
			}{
				{keyed, "a walk that reads issues for each member row from one that reads it once", requireWalkReadsIssuesOnce},
				{keyed, "a walk that reads more shared buffers than main's from one that reads no more", func(t testing.TB, plan json.RawMessage, subject string) {
					requireWalkWithinMains(t, plan, subject, mainsWalk)
				}},
				{probed, "a member_issue that probes issues_pkey once for each member issue from one that reads issues in one scan", requireMemberIssueReadsIssuesOnce},
				{statement, "a walk that reads the whole of issues from one keyed through an index", requireEveryScanKeyed},
			} {
				subject, controlPlan := subjects[control.text], plan.plans[control.text]
				explaintest.RequireControlFails(t, subject, "a control", control.cannotTell, controlPlan,
					func(t testing.TB) { control.check(t, controlPlan, subject) })
			}
		}
	}
}

func newestEventWalk(t testing.TB, plan json.RawMessage, subject string) json.RawMessage {
	t.Helper()
	return planSubplan(t, plan, newestEventWalkCTE, subject)
}

func newestEventWalkBuffers(t testing.TB, plan json.RawMessage, subject string) float64 {
	t.Helper()
	top := explaintest.Nodes(t, newestEventWalk(t, plan, subject))[0]
	return top.SharedHitBlocks + top.SharedReadBlocks
}

func requireWalkReadsIssuesOnce(t testing.TB, plan json.RawMessage, subject string) {
	t.Helper()
	reads := walkIssueScans(t, plan, subject)
	if len(reads) != 1 {
		t.Errorf("%s scans issues %d times for its walk over the members (%s, %s), want one scan:\n%s",
			subject, len(reads), newestEventWalkCTE, priorityMemberChildrenCTE, plan)
		return
	}
	if reads[0].Loops != 1 {
		t.Errorf("%s runs its scan of issues for its walk over the members (%s, %s) %v times, want once:\n%s",
			subject, newestEventWalkCTE, priorityMemberChildrenCTE, reads[0].Loops, plan)
	}
}

func walkIssueScans(t testing.TB, plan json.RawMessage, subject string) []explaintest.Scan {
	t.Helper()
	var reads []explaintest.Scan
	read := func(of json.RawMessage) {
		for _, scan := range explaintest.Scans(t, of) {
			if scan.Relation == "issues" {
				reads = append(reads, scan)
			}
		}
	}
	read(newestEventWalk(t, plan, subject))
	for _, children := range planSubplans(t, plan, priorityMemberChildrenCTE, subject) {
		read(children)
	}
	return reads
}

func requireWalkWithinMains(t testing.TB, plan json.RawMessage, subject string, mainsWalk float64) {
	t.Helper()
	relations := newestEventWalkRelationsBuffers(t, plan, subject)
	children := newestEventWalkChildrenBuffers(t, plan, subject)
	walk := newestEventWalkBuffers(t, plan, subject) - relations + children
	t.Logf("%s reads %v shared buffers in its walk over the members beside %v in its read of the relations, %v of them in the children term the walk's own nodes did not count, and main's walk %v",
		subject, walk, relations, children, mainsWalk)
	if walk > mainsWalk {
		t.Errorf("%s reads %v shared buffers in its walk over the members (%s, %s) beside its read of the relations, more than the %v of main's walk under the same plan, want at most main's:\n%s",
			subject, walk, newestEventWalkCTE, priorityMemberChildrenCTE, mainsWalk, plan)
	}
}

func walkCTEBuffers(t testing.TB, plan json.RawMessage, subject, term string) (own, counted float64) {
	t.Helper()
	for _, subplan := range planSubplans(t, plan, "CTE "+term, subject) {
		top := explaintest.Nodes(t, subplan)[0]
		own += top.SharedHitBlocks + top.SharedReadBlocks
	}
	for _, node := range explaintest.Nodes(t, newestEventWalk(t, plan, subject)) {
		if node.Type == "CTE Scan" && node.CTE == term {
			counted += node.SharedHitBlocks + node.SharedReadBlocks
		}
	}
	return own, counted
}

func newestEventWalkChildrenBuffers(t testing.TB, plan json.RawMessage, subject string) float64 {
	t.Helper()
	own, counted := walkCTEBuffers(t, plan, subject, priorityMemberChildrenTerm)
	return own - min(counted, own)
}

func newestEventWalkRelationsBuffers(t testing.TB, plan json.RawMessage, subject string) float64 {
	t.Helper()
	own, counted := walkCTEBuffers(t, plan, subject, "members_seed")
	return min(counted, own)
}
