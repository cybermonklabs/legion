package daemon

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestStepClockMeasuresNextStartAndFirstTurn(t *testing.T) {
	t.Parallel()
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Phases: []string{string(phase.Implementing)}})
	c := newStepClock(r)
	at := time.Unix(1000, 0)
	ctx := withStepClock(metrics.With(context.Background(), r), c)
	sup := newSupervisor(ctx, nil, "test", t.TempDir(), quietLogger())
	if sup.stepClock != c { t.Fatal("workflow and supervisor use different step clocks") }
	metrics.StepEnded(ctx, "ISSUE-1", string(claim.RoleImplementer), string(phase.Implementing), at)
	c.started("ISSUE-1", claim.RoleImplementer, at.Add(3*time.Second))
	c.started("ISSUE-1", claim.RoleImplementer, at.Add(4*time.Second))
	c.firstTurn("ISSUE-1", claim.RoleImplementer, at.Add(8*time.Second))
	c.firstTurn("ISSUE-1", claim.RoleImplementer, at.Add(9*time.Second))
	c.ended("ISSUE-2", claim.RoleTester, phase.Implementing, at)
	c.ended("ISSUE-3", claim.RoleTester, phase.Implementing, at.Add(7*time.Hour))
	c.started("ISSUE-2", claim.RoleTester, at.Add(7*time.Hour))
	c.firstTurn("ISSUE-2", claim.RoleTester, at.Add(7*time.Hour))
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{
		`legion_step_next_start_seconds_count{phase="implementing",project="TEST"} 1`,
		`legion_step_next_start_seconds_sum{phase="implementing",project="TEST"} 3`,
		`legion_step_first_turn_seconds_count{phase="implementing",project="TEST"} 1`,
		`legion_step_first_turn_seconds_sum{phase="implementing",project="TEST"} 8`,
	} {
		if !strings.Contains(w.Body.String(), sample) { t.Errorf("missing %q", sample) }
	}
}
