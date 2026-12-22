package daemon

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

func TestBootedSupervisorReceivesStepClock(t *testing.T) {
	t.Parallel()
	_, address := testnats.StartInProcess(t)
	js := workflowJetStream(t, address)
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	cfg := workflowConfig(t, address)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	clock := make(chan metrics.StepClock, 1)
	o.supervising = func(sup *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		clock <- sup.stepClock
	}
	startDaemon(t, cfg, o)
	if <-clock == nil {
		t.Fatal("the booted supervisor has no step clock")
	}
}

func TestStepClockMeasuresNextStartAndFirstTurn(t *testing.T) {
	t.Parallel()
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Phases: []string{string(phase.Implementing)}})
	c := newStepClock(r)
	at := time.Unix(1000, 0)
	r.SetStepClock(c)
	ctx := metrics.With(context.Background(), r)
	sup := newSupervisor(ctx, nil, "test", "TEST", t.TempDir(), quietLogger())
	if sup.stepClock != c {
		t.Fatal("workflow and supervisor use different step clocks")
	}
	c.Ended(101, string(phase.Implementing), at)
	c.Started(999, at.Add(2*time.Second))
	c.FirstTurn(999, at.Add(2*time.Second))
	c.Started(101, at.Add(3*time.Second))
	c.Started(101, at.Add(4*time.Second))
	c.FirstTurn(101, at.Add(8*time.Second))
	c.FirstTurn(101, at.Add(9*time.Second))
	c.Ended(102, string(phase.Implementing), at)
	c.Ended(103, string(phase.Implementing), at.Add(7*time.Hour))
	c.Started(102, at.Add(7*time.Hour))
	c.FirstTurn(102, at.Add(7*time.Hour))
	c.Ended(104, string(phase.Implementing), at)
	c.sweep(at.Add(6 * time.Hour))
	if _, exists := c.entries[104]; exists {
		t.Fatal("the six-hour sweep retained an expired step")
	}
	if _, exists := c.entries[103]; !exists {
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

func TestStepClockKeepsWaitedEndAndDropsMissingPairs(t *testing.T) {
	t.Parallel()
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Phases: []string{string(phase.Implementing)}})
	c := newStepClock(r)
	at := time.Unix(1000, 0)
	c.Waited("ISSUE-1", 1, "task", string(phase.Implementing), at)
	c.HandedOn("ISSUE-1", 1, "task", 101, at.Add(5*time.Second))
	c.Started(101, at.Add(6*time.Second))
	c.FirstTurn(101, at.Add(9*time.Second))

	// A different row, a task end, an old generation and a restart have no pair.
	c.Started(999, at.Add(7*time.Second))
	c.FirstTurn(999, at.Add(10*time.Second))
	c.Waited("ISSUE-2", 1, "task", string(phase.Implementing), at)
	c.Forget("ISSUE-2", 1, "task")
	c.HandedOn("ISSUE-2", 1, "task", 102, at.Add(5*time.Second))
	c.Started(102, at.Add(6*time.Second))
	c.Waited("ISSUE-3", 1, "task", string(phase.Implementing), at)
	c.ForgetGeneration("ISSUE-3", 1)
	c.HandedOn("ISSUE-3", 1, "task", 103, at.Add(5*time.Second))
	c.Started(103, at.Add(6*time.Second))
	c.Waited("ISSUE-4", 1, "task", string(phase.Implementing), at)
	c.sweep(at.Add(6 * time.Hour))
	c.HandedOn("ISSUE-4", 1, "task", 104, at.Add(6*time.Hour))
	c.Started(104, at.Add(6*time.Hour))
	restarted := newStepClock(r)
	restarted.HandedOn("ISSUE-1", 1, "task", 105, at.Add(5*time.Second))
	restarted.Started(105, at.Add(6*time.Second))

	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{
		`legion_step_next_start_seconds_count{phase="implementing",project="TEST"} 1`,
		`legion_step_next_start_seconds_sum{phase="implementing",project="TEST"} 6`,
		`legion_step_first_turn_seconds_count{phase="implementing",project="TEST"} 1`,
		`legion_step_first_turn_seconds_sum{phase="implementing",project="TEST"} 9`,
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
	t.Parallel()
	rig := newOneStartRig(t)
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{Phases: []string{string(phase.Planning)}})
	clock := newStepClock(reg)
	rig.sup.stepClock = clock
	rig.runner.now = rig.sup.deps.Clock.Now
	at := rig.sup.deps.Clock.Now().Add(-time.Second)
	start := theOneStartRow(t, rig.pool, rig.issue.Key)
	clock.Ended(start.row.ID, string(phase.Planning), at)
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
