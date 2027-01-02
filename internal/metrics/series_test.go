package metrics

import (
	"strings"
	"testing"
)

func TestASeriesAppearsAtItsFirstObservationAndAddsToItsLabelSet(t *testing.T) {
	registry := New()
	histogram := registry.NewHistogram("test_seconds", "A test histogram.", LimitBuckets)
	series := histogram.Series([2]string{"pool", "shared"})
	histogram.Declare([2]string{"pool", "declared"})
	if text := string(registry.Text("test_seconds")); strings.Contains(text, `pool="shared"`) {
		t.Fatalf("a series observed nothing yet is on the scrape:\n%s", text)
	}
	series.Observe(0.2)
	histogram.Observe(0.3, [2]string{"pool", "shared"})
	series.Observe(0.3)
	series.Observe(61)
	histogram.Declare([2]string{"pool", "shared"})
	text := string(registry.Text("test_seconds"))
	for _, want := range []string{
		`test_seconds_bucket{pool="shared",le="0.2"} 1`,
		`test_seconds_bucket{pool="shared",le="0.25"} 1`,
		`test_seconds_bucket{pool="shared",le="0.3"} 3`,
		`test_seconds_bucket{pool="shared",le="60"} 3`,
		`test_seconds_bucket{pool="shared",le="+Inf"} 4`,
		`test_seconds_count{pool="shared"} 4`,
		`test_seconds_bucket{pool="declared",le="0.005"} 0`,
		`test_seconds_bucket{pool="declared",le="+Inf"} 0`,
		`test_seconds_sum{pool="declared"} 0`,
		`test_seconds_count{pool="declared"} 0`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("the scrape lacks %q:\n%s", want, text)
		}
	}
}

func TestASeriesObservationAllocatesNothing(t *testing.T) {
	series := New().NewHistogram("test_seconds", "A test histogram.", LimitBuckets).Series([2]string{"pool", "shared"})
	series.Observe(0.2)
	if allocs := testing.AllocsPerRun(1000, func() { series.Observe(0.2) }); allocs != 0 {
		t.Fatalf("an observation of a series its first observation made allocates %v times, want 0", allocs)
	}
}
