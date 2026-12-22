package metrics

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

type ClaimSnapshot struct {
	Role, State                        string
	Retired, OpenTurn, RecordsContract bool
	PluginContract                     int
}

// TurnRefused counts a distinct provider refusal report. The same turn is also
// counted as ended when its stream ends, so summing outcomes overcounts turns.
func (r *Registry) TurnRefused(role Role) { r.TurnWithoutDuration(role, TurnRefused) }

// ClaimSource reads the supervisor's current machines without taking their locks.
// Concurrent scrapes may call it at the same time.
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
	registry *Registry
	source   atomic.Pointer[ClaimSource]

	live, turns, machines    *prometheus.Desc
	contractMin, contractMax *prometheus.Desc
}

func (c *claimCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, desc := range [...]*prometheus.Desc{c.live, c.turns, c.machines, c.contractMin, c.contractMax} {
		if desc != nil {
			ch <- desc
		}
	}
}

func (c *claimCollector) Collect(ch chan<- prometheus.Metric) {
	var claims []ClaimSnapshot
	if source := c.source.Load(); source != nil {
		claims = (*source)()
	}
	r := c.registry
	active, min, max := 0, 0, 0
	counts := make(map[[2]string]int)
	for _, claim := range claims {
		if claim.Retired {
			continue
		}
		if c.live != nil && r.vectorFor("live_claims", claim.Role, claim.State) != nil {
			counts[[2]string{claim.Role, claim.State}]++
		}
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
	if c.live != nil {
		for _, role := range r.sets.Roles {
			for _, state := range r.sets.ClaimStates {
				count := counts[[2]string{role, state}]
				ch <- prometheus.MustNewConstMetric(c.live, prometheus.GaugeValue, float64(count), role, state)
			}
		}
	}
	if c.turns != nil {
		ch <- prometheus.MustNewConstMetric(c.turns, prometheus.GaugeValue, float64(active))
	}
	if c.machines != nil {
		ch <- prometheus.MustNewConstMetric(c.machines, prometheus.GaugeValue, float64(len(claims)))
	}
	if min != 0 {
		if c.contractMin != nil {
			ch <- prometheus.MustNewConstMetric(c.contractMin, prometheus.GaugeValue, float64(min))
		}
		if c.contractMax != nil {
			ch <- prometheus.MustNewConstMetric(c.contractMax, prometheus.GaugeValue, float64(max))
		}
	}
}

// SetClaimSource installs the claim snapshot source. A nil source detaches it.
func (r *Registry) SetClaimSource(source ClaimSource) {
	if r == nil || r.claims == nil {
		return
	}
	if source == nil {
		r.claims.source.Store(nil)
		return
	}
	r.claims.source.Store(&source)
}
