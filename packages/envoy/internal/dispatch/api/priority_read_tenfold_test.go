//go:build !race

package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestThePrioritiesReadAtTenTimesTheMembers(t *testing.T) {
	// Not parallel: the wall-clock gate measures unloaded request latency.
	requireHeavyPrioritiesFixture(t, "the corpus of production's counts at ten times its members")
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
					answer, request := served.warm(t, target)
					statements := request.own
					if len(statements) != 2 || request.roundTrips != 3 {
						t.Fatalf("%s sends %d own statements in %d trips, want 2 and one sight-gate resolve in 3 trips", form.called, len(statements), request.roundTrips)
					}
					if stored := fieldsFillText(form.summary, true); statements[len(statements)-1].sql != stored {
						t.Fatalf("%s sends %s last, not the statement over the stored membership and its fields", form.called, statements[len(statements)-1].name)
					}
					if faults := readCorpusAnswerFaultsAt(decodeBody[displaymodel.Priorities](t, answer), form.summary, multiple); len(faults) > 0 {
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
