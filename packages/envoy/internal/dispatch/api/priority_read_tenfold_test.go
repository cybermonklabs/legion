//go:build !race

package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestThePrioritiesReadAtTenTimesTheMembers measures unloaded request time at ten times the
// members of the regular corpus. The build Job on c4d-standard-16 sets the heavy flag to
// run the measurement and its latency gate. The test measures both forms under both plans.
func TestThePrioritiesReadAtTenTimesTheMembers(t *testing.T) {
	// Not parallel: the wall-clock gate measures unloaded request latency.
	requireHeavyPrioritiesFixture(t)
	const multiple = 10
	database := withJITOff(t, storetest.OpenFrom(t, "the priorities corpus at ten times the members", func(url string) error {
		return writePrioritiesReadCorpus(t, url, multiple, func(database *store.Store, _ int) {
			var issues, members, pairs int
			if err := database.Pool.QueryRow(t.Context(), `
				select (select count(*) from issues), count(distinct m.issue_key), count(*)
				from priority_members m join priority_nodes p on p.id = m.priority_id
				where p.kind = 'priority' and p.state = 'live'`).Scan(&issues, &members, &pairs); err != nil {
				t.Fatalf("read the tenfold corpus census: %v", err)
			}
			t.Logf("tenfold corpus: %d issues, %d members, %d member pairs", issues, members, pairs)
			if issues != multiple*readCorpusIssues || members != multiple*readCorpusAdvancing || pairs != multiple*readCorpusPairs {
				t.Fatalf("tenfold corpus holds (%d issues, %d members, %d pairs), want (%d, %d, %d)",
					issues, members, pairs, multiple*readCorpusIssues, multiple*readCorpusAdvancing, multiple*readCorpusPairs)
			}
		})
	}))
	for _, plan := range prioritiesReadPlans {
		t.Run(plan.name, func(t *testing.T) {
			served := newPrioritiesReadServer(t, database, plan)
			for _, form := range prioritiesReadForms {
				t.Run(form.name, func(t *testing.T) {
					target := form.target(nil)
					answer, statements, trips := served.warm(t, target)
					wantStatements := priorityBodyStatements
					if form.summary {
						wantStatements = prioritySummaryStatements
					}
					if len(statements) != wantStatements || trips != priorityReadRoundTrips {
						t.Fatalf("%s sends %d statements in %d trips, want %d in %d", form.called, len(statements), trips, wantStatements, priorityReadRoundTrips)
					}
					if faults := readCorpusAnswerFaults(decodeBody[model.Priorities](t, answer), form.summary, multiple); len(faults) > 0 {
						t.Fatalf("%s differs from the tenfold corpus's answer: %s", form.called, strings.Join(faults, "; "))
					}
					reads := make([]time.Duration, prioritiesReadReads)
					for i := range reads {
						reads[i] = served.read(t, target)
					}
					served.requirePlansRun(t, statements, prioritiesReadWarmReads+len(reads))
					slices.Sort(reads)
					p50, p90 := nearestRank(reads, 0.5), nearestRank(reads, prioritiesReadQuantile)
					limit := 60 * time.Millisecond
					if form.summary {
						limit = 30 * time.Millisecond
					}
					var buffers float64
					for _, statement := range statements {
						reading := served.explain(t, statement)
						buffers += reading.buffers()
						t.Logf("%s: %.0f shared buffers (hit %.0f, read %.0f)\n%s", statement.name, reading.buffers(), reading.hit, reading.read, indentPlan(reading.text))
					}
					fmt.Printf("priorities-tenfold: form=%s plan=%s p50=%.1fms p90=%.1fms limit=%s buffers=%.0f\n",
						form.name, plan.name, readMilliseconds(p50), readMilliseconds(p90), limit, buffers)
					if p90 > limit {
						t.Errorf("%s under %s: p90 %s exceeds %s", form.called, plan.called, p90, limit)
					}
				})
			}
		})
	}
}
