package promtext

import (
	"math"
	"strings"
	"testing"
)

// Write writes each family's help and type lines and then its samples, one line each, with label
// values and help text escaped as the format reads them, and a family with no sample keeps its
// two header lines.
func TestWriteWritesEachFamilyInTheTextFormat(t *testing.T) {
	t.Parallel()
	var got strings.Builder
	err := Write(&got, []Family{
		{Name: "legion_intake_lag_seconds", Help: "Age of the oldest message.\nNot yet acknowledged.", Type: Gauge, Samples: []Sample{
			{Labels: []Label{{"consumer", "dispatch"}}, Value: 30},
			{Labels: []Label{{"consumer", `git"hub\x` + "\n"}}, Value: 0.25},
		}},
		{Name: "legion_intake_handled_total", Help: `a \ help`, Type: Counter, Samples: []Sample{{Value: 7}}},
		{Name: "legion_intake_none", Help: "empty", Type: Gauge},
		{Name: "legion_intake_edges", Help: "edges", Type: Gauge, Samples: []Sample{
			{Labels: []Label{{"v", "inf"}}, Value: math.Inf(1)},
			{Labels: []Label{{"v", "-inf"}}, Value: math.Inf(-1)},
			{Labels: []Label{{"v", "nan"}}, Value: math.NaN()},
			{Labels: []Label{{"a", "1"}, {"b", "2"}}, Value: 1e21},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `# HELP legion_intake_lag_seconds Age of the oldest message.\nNot yet acknowledged.
# TYPE legion_intake_lag_seconds gauge
legion_intake_lag_seconds{consumer="dispatch"} 30
legion_intake_lag_seconds{consumer="git\"hub\\x\n"} 0.25
# HELP legion_intake_handled_total a \\ help
# TYPE legion_intake_handled_total counter
legion_intake_handled_total 7
# HELP legion_intake_none empty
# TYPE legion_intake_none gauge
# HELP legion_intake_edges edges
# TYPE legion_intake_edges gauge
legion_intake_edges{v="inf"} +Inf
legion_intake_edges{v="-inf"} -Inf
legion_intake_edges{v="nan"} NaN
legion_intake_edges{a="1",b="2"} 1e+21
`
	if got.String() != want {
		t.Fatalf("Write wrote\n%s\nwant\n%s", got.String(), want)
	}
}
