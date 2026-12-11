package daemon

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestStepClockMeasuresNextStartAndFirstTurn(t *testing.T) {
	t.Parallel()
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Phases: []string{string(phase.Implementing)}})
	c := newStepClock(r)
	at := time.Unix(1000, 0)
	ctx := withStepClock(metrics.With(context.Background(), r), c)
	sup := newSupervisor(ctx, nil, "test", t.TempDir(), quietLogger())
	if sup.stepClock != c {
		t.Fatal("workflow and supervisor use different step clocks")
	}
	metrics.StepEnded(ctx, "ISSUE-1", string(claim.RoleImplementer), string(phase.Implementing), at)
	c.started("ISSUE-1", claim.RoleImplementer, at.Add(3*time.Second))
	c.started("ISSUE-1", claim.RoleImplementer, at.Add(4*time.Second))
	c.firstTurn("ISSUE-1", claim.RoleImplementer, at.Add(8*time.Second))
	c.firstTurn("ISSUE-1", claim.RoleImplementer, at.Add(9*time.Second))
	c.ended("ISSUE-2", claim.RoleTester, phase.Implementing, at)
	c.ended("ISSUE-3", claim.RoleTester, phase.Implementing, at.Add(7*time.Hour))
	c.started("ISSUE-2", claim.RoleTester, at.Add(7*time.Hour))
	c.firstTurn("ISSUE-2", claim.RoleTester, at.Add(7*time.Hour))
	c.ended("ISSUE-4", claim.RoleTester, phase.Implementing, at)
	c.sweep(at.Add(6 * time.Hour))
	if _, exists := c.entries[stepClockKey{"ISSUE-4", claim.RoleTester}]; exists {
		t.Fatal("the six-hour sweep retained an expired step")
	}
	if _, exists := c.entries[stepClockKey{"ISSUE-3", claim.RoleTester}]; !exists {
		t.Fatal("the six-hour sweep removed a newer step")
	}
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{
		`legion_step_next_start_seconds_count{phase="implementing",project="TEST"} 1`,
		`legion_step_next_start_seconds_sum{phase="implementing",project="TEST"} 3`,
		`legion_step_first_turn_seconds_count{phase="implementing",project="TEST"} 1`,
		`legion_step_first_turn_seconds_sum{phase="implementing",project="TEST"} 8`,
	} {
		if !strings.Contains(w.Body.String(), "\n"+sample+"\n") {
			t.Errorf("missing %q", sample)
		}
	}
}

type startObservationStore struct {
	supervise.Store
	row      int64
	registry *metrics.Registry
	seen     atomic.Bool
	recorded atomic.Bool
}

func (s *startObservationStore) PutClaim(ctx context.Context, c supervise.Claim) error {
	if c.LastStartRow == s.row && s.seen.CompareAndSwap(false, true) {
		response := httptest.NewRecorder()
		s.registry.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
		s.recorded.Store(strings.Contains(response.Body.String(), "\n"+`legion_step_next_start_seconds_count{phase="planning",project="TEST"} 1`+"\n"))
	}
	return s.Store.PutClaim(ctx, c)
}

func TestStepClockFollowsOutboxStartAndFirstTurn(t *testing.T) {
	rig := newOneStartRig(t)
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Phases: []string{string(phase.Planning)}})
	clock := newStepClock(reg)
	rig.sup.stepClock = clock
	rig.runner.now = rig.sup.deps.Clock.Now
	at := rig.sup.deps.Clock.Now().Add(-time.Second)
	clock.ended(rig.issue.Key, claim.RoleImplementer, phase.Planning, at)
	start := theOneStartRow(t, rig.pool, rig.issue.Key)
	observed := &startObservationStore{Store: rig.sup.deps.Store, row: start.row.ID, registry: reg}
	rig.sup.deps.Store = observed
	if err := rig.runner.execute(context.Background(), start.row); err != nil {
		t.Fatal(err)
	}
	if !observed.seen.Load() || !observed.recorded.Load() {
		t.Fatal("the start request was not measured before its claim write")
	}
	machine, ok := rig.sup.Machine(rig.token)
	if !ok {
		t.Fatal("outbox start created no machine")
	}
	generation := machine.Claim().Generation
	conns := rig.sup.deps.Conns.(*fake.Conns)
	conns.Register(rig.token, fake.NewConn())
	for _, event := range []supervise.Event{
		supervise.StreamHello{Claim: rig.token, Generation: generation},
		supervise.RequestRegister{Claim: rig.token, Generation: generation, Session: "ses_step_clock", SessionFile: "/sessions/step-clock.jsonl", CapabilityHash: []byte("cap"), PluginContract: rig.sup.deps.PluginContract},
		supervise.RequestReady{Claim: rig.token, Generation: generation, Session: "ses_step_clock"},
		supervise.StreamTurnStart{Claim: rig.token},
	} {
		if err := machine.Handle(context.Background(), event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
	}
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{
		`legion_step_next_start_seconds_count{phase="planning",project="TEST"} 1`,
		`legion_step_first_turn_seconds_count{phase="planning",project="TEST"} 1`,
	} {
		if !strings.Contains(response.Body.String(), "\n"+sample+"\n") {
			t.Errorf("missing %q", sample)
		}
	}
}
