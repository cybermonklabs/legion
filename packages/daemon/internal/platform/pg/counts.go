package pg

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

var WaitBuckets = []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 30}

type Histogram struct {
	Bounds []float64
	Counts []uint64
	Sum    float64
	Count  uint64
}

type ClassCount struct {
	InUse        int64
	Wait         Histogram
	WriteNoWrite uint64
}

type classCounter struct {
	inUse        atomic.Int64
	wroteNothing atomic.Uint64
	mu           sync.Mutex
	counts       [len(waitBuckets) + 1]uint64
	sum          float64
	count        uint64
}

var waitBuckets = [...]float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 30}

func init() {
	if !slices.Equal(WaitBuckets, waitBuckets[:]) {
		panic("pg: WaitBuckets and waitBuckets disagree")
	}
}

func (c *classCounter) observe(d time.Duration) {
	seconds := d.Seconds()
	bucket, _ := slices.BinarySearch(waitBuckets[:], seconds)
	c.mu.Lock()
	c.counts[bucket]++
	c.sum += seconds
	c.count++
	c.mu.Unlock()
}

func (c *classCounter) snapshot() ClassCount {
	c.mu.Lock()
	defer c.mu.Unlock()
	return ClassCount{
		InUse: c.inUse.Load(),
		Wait: Histogram{
			Bounds: slices.Clone(waitBuckets[:]),
			Counts: slices.Clone(c.counts[:]),
			Sum:    c.sum,
			Count:  c.count,
		},
		WriteNoWrite: c.wroteNothing.Load(),
	}
}

type classCounters [len(ClassTable)]classCounter

type Counts = classCounters

func (p *Pool) Counts() *Counts { return &p.counts }

func (c *classCounters) of(class Class) (*classCounter, Class) {
	for i, spec := range ClassTable {
		if spec.Name == class {
			return &c[i], spec.Name
		}
	}
	return c.of(ClassUnmarked)
}

func (p *Pool) ClassCounts() map[Class]ClassCount {
	counts := make(map[Class]ClassCount, len(ClassTable))
	for i, spec := range ClassTable {
		counts[spec.Name] = p.counts[i].snapshot()
	}
	return counts
}
