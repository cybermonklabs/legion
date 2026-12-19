package census

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"testing/synctest"
)

func TestTheCensusRefusesARecordPastItsDerivedBoundAndCountsIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, store, source, met := newMemoryProducer(t)
		WithRecordBound(1)(p)
		source.known = sessions{"first": {token: token("a")}}
		p.step(t.Context())
		if len(store.marks) != 1 {
			t.Fatalf("%d state records stored for one session under a bound of one", len(store.marks))
		}
		marks, writes := maps.Clone(store.marks), maps.Clone(store.writes)
		source.known["second"] = knownSession{token: token("b")}
		steps(p, 1, stepEvery(Tick))
		if !maps.Equal(store.marks, marks) || !maps.Equal(store.writes, writes) {
			t.Fatalf("the bucket changed past the bound: %d records and writes %v, want %d and %v", len(store.marks), store.writes, len(marks), writes)
		}
		if body := scrape(met); !strings.Contains(body, "envoy_absence_census_records_refused_total 1\n") {
			t.Fatalf("one record refused at the bound, metrics:\n%s", body)
		}
	})
}

func TestARefusedCensusRecordLeavesTheReportIncomplete(t *testing.T) {
	for _, row := range []struct {
		bound    int
		complete bool
	}{{1, false}, {2, true}} {
		t.Run(fmt.Sprintf("bound %d", row.bound), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, _, source, met := newMemoryProducer(t)
				WithRecordBound(row.bound)(p)
				source.known = sessions{"first": {token: token("a")}, "second": {token: token("b")}}
				p.step(t.Context())
				every := stepEvery(Tick)
				steps(p, int(Window/every)+1, every)
				body := scrape(met)
				if got := strings.Contains(body, "envoy_absence_census_complete 1\n"); got != row.complete {
					t.Fatalf("two sessions under a bound of %d after 72 observed hours, complete %t, want %t:\n%s", row.bound, got, row.complete, body)
				}
			})
		})
	}
}
