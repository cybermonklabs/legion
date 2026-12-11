package metrics

import (
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

func (r *Registry) PoolAcquire(wait time.Duration) {
	if r == nil || r.registry == nil {
		return
	}
	r.families["legion_db_pool_acquire_seconds"].histogram.WithLabelValues().Observe(wait.Seconds())
}

type poolCollector struct {
	desc   *prometheus.Desc
	mu     sync.RWMutex
	source func() (int32, int32, int32)
}

func newPoolCollector(name, help string) *poolCollector {
	return &poolCollector{desc: prometheus.NewDesc(name, help, []string{"state"}, nil)}
}

func (p *poolCollector) Describe(ch chan<- *prometheus.Desc) { ch <- p.desc }

func (p *poolCollector) Collect(ch chan<- prometheus.Metric) {
	p.mu.RLock()
	source := p.source
	p.mu.RUnlock()
	var acquired, idle, constructing int32
	if source != nil {
		acquired, idle, constructing = source()
	}
	ch <- prometheus.MustNewConstMetric(p.desc, prometheus.GaugeValue, float64(acquired), "acquired")
	ch <- prometheus.MustNewConstMetric(p.desc, prometheus.GaugeValue, float64(idle), "idle")
	ch <- prometheus.MustNewConstMetric(p.desc, prometheus.GaugeValue, float64(constructing), "constructing")
}

// SetPoolSource installs the in-memory pgx pool statistics reader.
func (r *Registry) SetPoolSource(source func() (int32, int32, int32)) {
	if r == nil || r.pool == nil {
		return
	}
	r.pool.mu.Lock()
	r.pool.source = source
	r.pool.mu.Unlock()
}
