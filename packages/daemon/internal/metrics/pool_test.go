package metrics

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func TestTheDatabaseClassFamiliesCarryEachDeclaredClass(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	for _, class := range []string{"facts", "outbox", "api", "supervise", "boot", "hold", "sessions", "unmarked"} {
		requireSamples(t, r,
			fmt.Sprintf(`legion_db_connections_in_use{class=%q,project="TEST"} 0`, class),
			fmt.Sprintf(`legion_db_connection_wait_seconds_count{class=%q,project="TEST"} 0`, class))
	}

	bounds := []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 30}
	counts := []uint64{0, 1, 0, 2, 0, 0, 0, 0, 0, 1}
	inUse := int64(3)
	r.SetClassCountsSource(func() map[pg.Class]pg.ClassCount {
		return map[pg.Class]pg.ClassCount{
			pg.ClassFacts: {InUse: inUse, Wait: pg.Histogram{
				Bounds: bounds, Counts: counts, Sum: 40.065, Count: 4,
			}},
		}
	})
	requireSamples(t, r,
		`legion_db_connections_in_use{class="facts",project="TEST"} 3`,
		`legion_db_connection_wait_seconds_bucket{class="facts",project="TEST",le="0.01"} 1`,
		`legion_db_connection_wait_seconds_bucket{class="facts",project="TEST",le="0.05"} 3`,
		`legion_db_connection_wait_seconds_bucket{class="facts",project="TEST",le="+Inf"} 4`,
		`legion_db_connection_wait_seconds_sum{class="facts",project="TEST"} 40.065`)
	inUse = 0
	requireSamples(t, r, `legion_db_connections_in_use{class="facts",project="TEST"} 0`)
	if !slices.Equal(counts, []uint64{0, 1, 0, 2, 0, 0, 0, 0, 0, 1}) {
		t.Fatal("scrape changed the source's bucket counts")
	}
}

func TestUnreadableRowsAreCurrentAndUseClosedKinds(t *testing.T) {
	r := New("TEST", BuildInfo{}, testSets())
	requireSamples(t, r,
		`legion_outbox_unreadable_rows{kind="supervise",project="TEST"} 0`,
		`legion_outbox_unreadable_rows{kind="unknown",project="TEST"} 0`)
	counts := map[string]int{"supervise": 2, "future_kind": 3, "SECRET-123": 5}
	r.SetUnreadableRowsSource(func() map[string]int { return counts })
	requireSamples(t, r,
		`legion_outbox_unreadable_rows{kind="supervise",project="TEST"} 2`,
		`legion_outbox_unreadable_rows{kind="unknown",project="TEST"} 8`)
	clear(counts)
	requireSamples(t, r,
		`legion_outbox_unreadable_rows{kind="supervise",project="TEST"} 0`,
		`legion_outbox_unreadable_rows{kind="unknown",project="TEST"} 0`)
}
