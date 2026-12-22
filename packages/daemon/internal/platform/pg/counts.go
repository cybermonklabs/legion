package pg

import (
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// WaitBuckets are the upper bounds, in seconds, of the wait histogram's buckets. 0.05 s bounds the
// facts class's wait at p99 under load, 1 s bounds another class's begin, and 30 s is the
// idle-in-transaction bound. A wait above the last bound lands in the overflow bucket.
var WaitBuckets = []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 30}

// Histogram is a copy of one class's waits: Counts[i] holds the waits no longer than Bounds[i]
// and above the bound before it, and the last entry of Counts the waits above every bound.
type Histogram struct {
	Bounds []float64
	Counts []uint64
	Sum    float64
	Count  uint64
}

// ClassCount is a copy of one class's counts: the connections it holds now, its waits, and the
// typed write transactions of the class that committed with no Write, Batch holding a Write or
// Copy (Pool.Write).
type ClassCount struct {
	InUse        int64
	Wait         Histogram
	WriteNoWrite uint64
}

// classCounter counts one class: its connections in use, its waits under one mutex, and its
// write transactions that wrote nothing.
type classCounter struct {
	inUse        atomic.Int64
	wroteNothing atomic.Uint64
	mu           sync.Mutex
	counts       [len(waitBuckets) + 1]uint64
	sum          float64
	count        uint64
}

// waitBuckets fixes the bucket count for classCounter's array; WaitBuckets is its exported copy.
var waitBuckets = [...]float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 30}

func init() {
	if !slices.Equal(WaitBuckets, waitBuckets[:]) {
		panic("pg: WaitBuckets and waitBuckets disagree")
	}
}

// observe adds one wait of d to the histogram.
func (c *classCounter) observe(d time.Duration) {
	seconds := d.Seconds()
	bucket, _ := slices.BinarySearch(waitBuckets[:], seconds)
	c.mu.Lock()
	c.counts[bucket]++
	c.sum += seconds
	c.count++
	c.mu.Unlock()
}

// snapshot is a copy of the counter that shares no memory with it.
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

// classCounters holds one counter for each class of ClassTable.
type classCounters [len(ClassTable)]classCounter

// Counts is the pool's connection accounting, which a connection dialled outside the pool shares.
type Counts = classCounters

// Counts returns the accounting that Dial and DialSessionStore count into.
func (p *Pool) Counts() *Counts { return &p.counts }

// of returns class's counter and the class it actually counts under.
func (c *classCounters) of(class Class) (*classCounter, Class) {
	for i, spec := range ClassTable {
		if spec.Name == class {
			return &c[i], spec.Name
		}
	}
	return c.of(ClassUnmarked)
}

// ClassCounts returns a copy of every class's counts, one entry for each class of ClassTable.
func (p *Pool) ClassCounts() map[Class]ClassCount {
	counts := make(map[Class]ClassCount, len(ClassTable))
	for i, spec := range ClassTable {
		counts[spec.Name] = p.counts[i].snapshot()
	}
	return counts
}
