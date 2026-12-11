package metrics

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// ClaimSnapshot is the published, lock-free reading of one supervised claim.
type ClaimSnapshot struct {
	Role, State                        string
	Retired, OpenTurn, RecordsContract bool
	PluginContract                     int
}

// TurnRefused counts a distinct provider refusal report without recording a
// second duration for the turn's stream end.
func (r *Registry) TurnRefused(role Role) { r.add("turns_total", 1, string(role), "refused") }
func (r *Registry) TurnWithoutDuration(role Role, outcome TurnOutcome) {
	r.add("turns_total", 1, string(role), string(outcome))
}

// ClaimSource reads the supervisor's current machines without taking their locks.
type ClaimSource func() []ClaimSnapshot

type stepEndedKey struct{}

// WithStepEnded binds the workflow's committed start callback to this daemon.
func WithStepEnded(ctx context.Context, fn func(string, string, string, time.Time)) context.Context {
	return context.WithValue(ctx, stepEndedKey{}, fn)
}

// StepEnded reports a committed workflow start to the daemon's step clock.
func StepEnded(ctx context.Context, issue, role, phase string, at time.Time) {
	if fn, ok := ctx.Value(stepEndedKey{}).(func(string, string, string, time.Time)); ok && fn != nil {
		fn(issue, role, phase, at)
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
