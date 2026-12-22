package metrics

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

type podCollector struct {
	desc   *prometheus.Desc
	mu     sync.RWMutex
	source func() map[string]int
}

func newPodCollector(name, help string) *podCollector {
	return &podCollector{desc: prometheus.NewDesc(name, help, []string{"phase"}, nil)}
}

func podPhases() []string {
	return []string{"pending", "running", "succeeded", "failed", "unknown"}
}

func (c *podCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.desc }
func (c *podCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.RLock()
	source := c.source
	c.mu.RUnlock()
	var counts map[string]int
	if source != nil {
		counts = source()
	}
	for _, phase := range podPhases() {
		ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(counts[phase]), phase)
	}
}

// SetPodSource installs the in-memory pod informer reader.
func (r *Registry) SetPodSource(source func() map[string]int) {
	if r == nil || r.pods == nil {
		return
	}
	r.pods.mu.Lock()
	r.pods.source = source
	r.pods.mu.Unlock()
}
