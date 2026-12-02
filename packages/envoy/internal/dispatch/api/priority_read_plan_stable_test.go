//go:build !race

package api

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestThePrioritiesReadKeepsItsPlansWithAProjectNamed reads both forced plans of each form,
// with no project and with the corpus's largest project. Each statement must stay within
// twice the custom plan's shared buffers. The frozen read on the same corpus supplies the
// before buffer counts and must fail the projection's index check.
func TestThePrioritiesReadKeepsItsPlansWithAProjectNamed(t *testing.T) {
	// Not parallel: this test compares shared buffers between plans on the same corpus.
	corpus := seedPrioritiesReadCorpus(t)
	t.Log(corpus.census)
	corpus.census.hold(t)
	project := readCorpusLargestProjects(t, corpus.database, 1)[0]
	for _, form := range prioritiesReadForms {
		sql, base := priorityReadQuery, mergeBasePriorityReadQuery
		wantStatements := priorityBodyStatements
		if form.summary {
			sql, base = prioritySummaryQuery, mergeBasePrioritySummaryQuery
			wantStatements = prioritySummaryStatements
		}
		t.Logf("%s statement:\n%s", form.name, sql)
		for _, projects := range [][]string{{}, {project}} {
			t.Run(form.name+"/"+projectsNamed(projects), func(t *testing.T) {
				var measured [2][]prioritiesStatementPlan
				for index, plan := range prioritiesReadPlans {
					served := newPrioritiesReadServer(t, corpus.database, plan)
					_, statements, trips := served.warm(t, form.target(projects))
					if len(statements) != wantStatements || trips != priorityReadRoundTrips || statements[1].sql != sql {
						t.Fatalf("%s: got %d statements in %d trips; want %d statements (including the %s statement) in %d trips",
							plan.name, len(statements), trips, wantStatements, form.name, priorityReadRoundTrips)
					}
					served.requirePlansRun(t, statements, prioritiesReadWarmReads)
					for _, statement := range statements {
						reading := served.explain(t, statement)
						measured[index] = append(measured[index], reading)
						t.Logf("%s %s: %.0f shared buffers (hit %.0f read %.0f), EXPLAIN (ANALYZE, BUFFERS), execution %.3f ms, planning %.3f ms:\n%s",
							plan.name, statement.name, reading.buffers(), reading.hit, reading.read, reading.milliseconds, reading.planning, indentPlan(reading.text))
					}
					reading := measured[index][1]
					var node analyzedNode
					if err := json.Unmarshal(reading.raw, &node); err != nil {
						t.Fatalf("decode the %s plan: %v", plan.name, err)
					}
					check := func(t testing.TB, node analyzedNode) {
						for _, fault := range priorityPlanFaults(node, form.summary) {
							t.Errorf("%s", fault)
						}
					}
					check(t, node)
					before := served.explain(t, prioritiesReadStatement{
						name:           "the merge-base statement",
						speedStatement: speedStatement{sql: base, arguments: statements[1].arguments},
					})
					t.Logf("%s %s buffers: projection=%.0f (hit %.0f read %.0f), merge-base=%.0f (hit %.0f read %.0f)",
						plan.name, form.name, reading.buffers(), reading.hit, reading.read, before.buffers(), before.hit, before.read)
					explaintest.RequireControlFails(t, fmt.Sprintf("the frozen %s statement under %s", form.name, plan.name), "a control",
						"the recursive read from the indexed projection", before.raw, func(t testing.TB) {
							var node analyzedNode
							if err := json.Unmarshal(before.raw, &node); err != nil {
								t.Fatalf("decode the frozen plan: %v", err)
							}
							check(t, node)
						})
				}
				for index, generic := range measured[0] {
					custom := measured[1][index]
					if generic.buffers() > planBuffersRatio*custom.buffers() {
						t.Errorf("statement %d: generic uses %.0f buffers against custom's %.0f; want at most %dx", index+1, generic.buffers(), custom.buffers(), planBuffersRatio)
					}
				}
			})
		}
	}
}
