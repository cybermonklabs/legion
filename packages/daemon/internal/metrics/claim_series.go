package metrics

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// ClaimSnapshot is the published, lock-free reading of one supervised claim.
type ClaimSnapshot struct {
	Role, State                        string
	Retired, OpenTurn, RecordsContract bool
	PluginContract                     int
}

// TurnRefused counts a distinct provider refusal report. The same turn is also
// counted as ended when its stream ends, so summing outcomes overcounts turns.
func (r *Registry) TurnRefused(role Role) { r.add("turns_total", 1, string(role), "refused") }
func (r *Registry) TurnWithoutDuration(role Role, outcome TurnOutcome) {
	r.add("turns_total", 1, string(role), string(outcome))
}

// ClaimSource reads the supervisor's current machines without taking their locks.
type ClaimSource func() []ClaimSnapshot

// StepClock pairs committed step ends with the start rows that follow them.
type StepClock interface {
	Ended(rowID int64, phase string, at time.Time)
	Waited(issue string, generation uint64, task, phase string, at time.Time)
	HandedOn(issue string, generation uint64, task string, rowID int64, at time.Time)
	Forget(issue string, generation uint64, task string)
	ForgetGeneration(issue string, generation uint64)
	Started(rowID int64, at time.Time)
	FirstTurn(rowID int64, at time.Time)
}

type stepClockCell struct{ clock StepClock }

// SetStepClock publishes this daemon's shared step clock.
func (r *Registry) SetStepClock(clock StepClock) {
	if r != nil && r.registry != nil {
		r.stepClock.Store(&stepClockCell{clock: clock})
	}
}

// StepClock returns the daemon's clock, or nil when none was installed.
func (r *Registry) StepClock() StepClock {
	if r == nil {
		return nil
	}
	if cell := r.stepClock.Load(); cell != nil {
		return cell.clock
	}
	return nil
}

// ObserveStepAgentWait records a completed step once the wait for its successor's agent commits.
// The caller must have kept the wait in the current transaction.
func ObserveStepAgentWait(ctx context.Context, issue string, generation uint64, task string, from phase.Phase) {
	if from == "" || from == phase.Admitted {
		return
	}
	if clock := From(ctx).StepClock(); clock != nil {
		pg.OnCommitBeforeRelease(ctx, func() { clock.Waited(issue, generation, task, string(from), time.Now()) })
	}
}

type claimCollector struct {
	mu       sync.Mutex
	registry *Registry
	source   ClaimSource
	vectors  []*vector
}

func (c *claimCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, v := range c.vectors {
		v.gauge.Describe(ch)
	}
}

func (c *claimCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.registry
	for _, role := range r.sets.Roles {
		for _, state := range r.sets.ClaimStates {
			r.set("live_claims", 0, role, state)
		}
	}
	r.families["legion_live_claim_plugin_contract_min"].gauge.Reset()
	r.families["legion_live_claim_plugin_contract_max"].gauge.Reset()
	claims := c.source()
	active, min, max := 0, 0, 0
	counts := make(map[[2]string]int)
	for _, claim := range claims {
		if claim.Retired {
			continue
		}
		counts[[2]string{claim.Role, claim.State}]++
		if claim.OpenTurn {
			active++
		}
		if claim.RecordsContract {
			if min == 0 || claim.PluginContract < min {
				min = claim.PluginContract
			}
			if claim.PluginContract > max {
				max = claim.PluginContract
			}
		}
	}
	for key, n := range counts {
		r.set("live_claims", float64(n), key[0], key[1])
	}
	r.set("turns_active", float64(active))
	r.set("supervisor_machines", float64(len(claims)))
	if min != 0 {
		r.set("live_claim_plugin_contract_min", float64(min))
		r.set("live_claim_plugin_contract_max", float64(max))
	}
	for _, v := range c.vectors {
		v.gauge.Collect(ch)
	}
}

// RegisterClaims replaces the snapshot gauge vectors with a collector that reads source on scrape.
// It must be called once, before the registry is served.
func (r *Registry) RegisterClaims(source ClaimSource) {
	if r == nil || r.registry == nil || source == nil {
		return
	}
	reg := prometheus.WrapRegistererWith(prometheus.Labels{"project": r.Project()}, r.registry)
	c := &claimCollector{registry: r, source: source}
	for _, name := range []string{"live_claims", "turns_active", "supervisor_machines", "live_claim_plugin_contract_min", "live_claim_plugin_contract_max"} {
		v := r.families["legion_"+name]
		if !reg.Unregister(v.gauge) {
			panic("claim metric already registered by another collector: " + name)
		}
		c.vectors = append(c.vectors, v)
	}
	reg.MustRegister(c)
}
