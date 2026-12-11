package daemon

import (
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
)

type waitedStepKey struct {
	issue      string
	generation uint64
	task       string
}

type stepTiming struct {
	phase          metrics.Phase
	ended, started time.Time
}

// stepClock keeps only unfinished measurements; a restart loses them rather than guessing.
type stepClock struct {
	mu       sync.Mutex
	registry *metrics.Registry
	entries  map[int64]stepTiming
	waited   map[waitedStepKey]stepTiming
}

func newStepClock(registry *metrics.Registry) *stepClock {
	return &stepClock{registry: registry, entries: make(map[int64]stepTiming), waited: make(map[waitedStepKey]stepTiming)}
}

func (c *stepClock) Ended(rowID int64, phase string, at time.Time) {
	if rowID <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[rowID] = stepTiming{phase: metrics.Phase(phase), ended: at}
}

func (c *stepClock) Waited(issue string, generation uint64, task, phase string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := waitedStepKey{issue, generation, task}
	c.waited[key] = stepTiming{phase: metrics.Phase(phase), ended: at}
}

func (c *stepClock) HandedOn(issue string, generation uint64, task string, rowID int64, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := waitedStepKey{issue, generation, task}
	entry, ok := c.waited[key]
	delete(c.waited, key)
	if ok && rowID > 0 && !at.Before(entry.ended) && at.Sub(entry.ended) < 6*time.Hour {
		c.entries[rowID] = entry
	}
}

func (c *stepClock) Forget(issue string, generation uint64, task string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.waited, waitedStepKey{issue, generation, task})
}

func (c *stepClock) ForgetGeneration(issue string, generation uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.waited {
		if key.issue == issue && key.generation == generation {
			delete(c.waited, key)
		}
	}
}

func (c *stepClock) sweep(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key, entry := range c.entries {
		if now.Sub(entry.ended) >= 6*time.Hour {
			delete(c.entries, key)
		}
	}
	for key, entry := range c.waited {
		if now.Sub(entry.ended) >= 6*time.Hour {
			delete(c.waited, key)
		}
	}
}

func (c *stepClock) Started(rowID int64, at time.Time) {
	c.mu.Lock()
	entry, ok := c.entries[rowID]
	if ok && at.Sub(entry.ended) >= 6*time.Hour {
		delete(c.entries, rowID)
		ok = false
	}
	if !ok || !entry.started.IsZero() || at.Before(entry.ended) {
		c.mu.Unlock()
		return
	}
	entry.started = at
	c.entries[rowID] = entry
	c.mu.Unlock()
	c.registry.StepNextStart(entry.phase, at.Sub(entry.ended))
}

func (c *stepClock) FirstTurn(rowID int64, at time.Time) {
	c.mu.Lock()
	entry, ok := c.entries[rowID]
	if ok && at.Sub(entry.ended) >= 6*time.Hour {
		delete(c.entries, rowID)
		ok = false
	}
	if !ok || entry.started.IsZero() || at.Before(entry.started) {
		c.mu.Unlock()
		return
	}
	delete(c.entries, rowID)
	c.mu.Unlock()
	c.registry.StepFirstTurn(entry.phase, at.Sub(entry.ended))
}
