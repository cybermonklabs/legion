package sim

import (
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The slowdown factor of R3 is f, the slowdown for 42 more issues in flight, so it is a finite
// number above 0. A run refuses a negative, NaN or infinite factor and names it, rather than run
// it as 1 or carry it into a segment's length; the zero value of Options.Slowdown is a caller
// that names none, which runs at 1, as an expect file that names no factor does.
func TestARunRefusesASlowdownThatIsNoFactor(t *testing.T) {
	t.Parallel()
	w := fixtureWindow(t, 1, fixtureIssue(t, "ACME-1", "10:00", work(t, phase.Implementing, "10:00", "11:00")))
	opts := Options{Admission: "test-cap+cap=1", Merge: "recorded", Priority: "test-arrival", Seed: 1}
	for _, slowdown := range []float64{-1, -0.5, math.NaN(), math.Inf(1), math.Inf(-1)} {
		named := strconv.FormatFloat(slowdown, 'g', -1, 64)
		each := opts
		each.Slowdown = slowdown
		if _, err := Run(w, each); err == nil || !strings.Contains(err.Error(), named) {
			t.Errorf("Run with the slowdown factor %s answered %v; want a refusal that names %s", named, err, named)
		}
		if _, err := RunSeeds(w, each); err == nil || !strings.Contains(err.Error(), named) {
			t.Errorf("RunSeeds with the slowdown factor %s answered %v; want a refusal that names %s", named, err, named)
		}
	}
	report, err := RunSeeds(w, opts)
	if err != nil {
		t.Fatalf("RunSeeds with no slowdown factor named: %v", err)
	}
	if report.Slowdown != 1 {
		t.Errorf("a run that names no slowdown factor ran at %v; want 1", report.Slowdown)
	}
}
