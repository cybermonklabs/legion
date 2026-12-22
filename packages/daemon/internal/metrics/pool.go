package metrics

import (
	"sync"
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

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

type classCollector struct {
	inUse, wait *prometheus.Desc
	source      atomic.Pointer[func() map[pg.Class]pg.ClassCount]
}

func (c *classCollector) Describe(ch chan<- *prometheus.Desc) {
	if c.inUse != nil {
		ch <- c.inUse
	}
	if c.wait != nil {
		ch <- c.wait
	}
}

func (c *classCollector) Collect(ch chan<- prometheus.Metric) {
	var snapshot map[pg.Class]pg.ClassCount
	if source := c.source.Load(); source != nil {
		snapshot = (*source)()
	}
	for _, class := range pg.ClassTable {
		name := string(class.Name)
		count := snapshot[class.Name]
		if c.inUse != nil {
			ch <- prometheus.MustNewConstMetric(c.inUse, prometheus.GaugeValue, float64(count.InUse), name)
		}
		if c.wait == nil {
			continue
		}
		buckets := make(map[float64]uint64, len(pg.WaitBuckets))
		var cumulative uint64
		if count.Wait.Bounds == nil {
			for _, bound := range pg.WaitBuckets {
				buckets[bound] = 0
			}
		} else {
			for i, bound := range count.Wait.Bounds {
				cumulative += count.Wait.Counts[i]
				buckets[bound] = cumulative
			}
		}
		ch <- prometheus.MustNewConstHistogram(c.wait, count.Wait.Count, count.Wait.Sum, buckets, name)
	}
}

// SetClassCountsSource installs the pool's connection-class snapshot reader.
func (r *Registry) SetClassCountsSource(source func() map[pg.Class]pg.ClassCount) {
	if r == nil || r.classes == nil {
		return
	}
	if source == nil {
		r.classes.source.Store(nil)
		return
	}
	r.classes.source.Store(&source)
}

type unreadableCollector struct {
	desc   *prometheus.Desc
	kinds  []string
	source atomic.Pointer[func() map[string]int]
}

func (c *unreadableCollector) Describe(ch chan<- *prometheus.Desc) { ch <- c.desc }

func (c *unreadableCollector) Collect(ch chan<- prometheus.Metric) {
	var snapshot map[string]int
	if source := c.source.Load(); source != nil {
		snapshot = (*source)()
	}
	unknown := 0
	for _, n := range snapshot {
		unknown += n
	}
	for _, kind := range c.kinds {
		if kind == "unknown" {
			continue
		}
		n := snapshot[kind]
		ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(n), kind)
		unknown -= n
	}
	ch <- prometheus.MustNewConstMetric(c.desc, prometheus.GaugeValue, float64(unknown), "unknown")
}

// SetUnreadableRowsSource installs the outbox's current count by kind. The
// collector groups unrecognized database values under its fixed "unknown" label.
func (r *Registry) SetUnreadableRowsSource(source func() map[string]int) {
	if r == nil || r.unreadable == nil {
		return
	}
	if source == nil {
		r.unreadable.source.Store(nil)
		return
	}
	r.unreadable.source.Store(&source)
}
