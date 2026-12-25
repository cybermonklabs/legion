package store

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/metricregistry"
)

type factGateSourceKey struct{}

func WithFactGateSource(ctx context.Context, source string) context.Context {
	switch source {
	case "github", "wake":
		return context.WithValue(ctx, factGateSourceKey{}, source)
	default:
		return ctx
	}
}

type factGateMetrics struct {
	wait    *metricregistry.FixedHistogram
	hold    *metricregistry.FixedHistogram
	release *metricregistry.FixedHistogram
}

func (p *Pool) RegisterFactGateMetrics(registry *metricregistry.Registry) {
	buckets := []float64{0.0001, 0.001, 0.01, 0.1, 0.5, 1, 5, 10, 30, 60, 120}
	mode := metricregistry.Label{Name: "mode", Values: []string{"shared", "exclusive"}}
	source := metricregistry.Label{Name: "source", Values: []string{"github", "wake", "other"}}
	outcome := metricregistry.Label{Name: "outcome", Values: []string{"admitted", "cancelled"}}
	observations := &factGateMetrics{
		wait: registry.NewFixedHistogram("legion_fact_gate_wait_seconds",
			"Seconds from entering the fact gate to admission or observed cancellation", buckets, mode, outcome, source),
		hold: registry.NewFixedHistogram("legion_fact_gate_hold_seconds",
			"Seconds from admission until the fact gate slot is relinquished", buckets, mode, source),
		release: registry.NewFixedHistogram("legion_fact_gate_release_seconds",
			"Seconds for a caller to release the fact gate slot and advance its queue", buckets, mode, source),
	}
	registry.NewGaugeFunc("legion_fact_gate_waiters", "Facts currently queued for the fact gate", func() int64 {
		return int64(p.FactGateWaiting())
	})
	p.gate.mu.Lock()
	p.gate.metrics = observations
	p.gate.mu.Unlock()
}

type factGateTiming struct {
	metrics *factGateMetrics
	mode    string
	source  string
	started time.Time
}

func (t factGateTiming) waitEnded(ended time.Time, outcome string) {
	if t.metrics != nil {
		t.metrics.wait.Observe(ended.Sub(t.started).Seconds(), t.mode, outcome, t.source)
	}
}

func (t factGateTiming) holdEnded(admitted, left time.Time) {
	if t.metrics != nil {
		t.metrics.hold.Observe(left.Sub(admitted).Seconds(), t.mode, t.source)
	}
}

func (t factGateTiming) released(admitted, started, left, advanced time.Time) {
	t.holdEnded(admitted, left)
	if t.metrics != nil {
		t.metrics.release.Observe(advanced.Sub(started).Seconds(), t.mode, t.source)
	}
}
