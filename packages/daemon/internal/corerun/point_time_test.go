package corerun_test

import (
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun"
)

type backClock struct {
	mu    sync.Mutex
	times []time.Time
}

func (c *backClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.times[0]
	if len(c.times) > 1 {
		c.times = c.times[1:]
	}
	return now
}

func TestAPointAppliesAtOrAfterItsDueTimeWhenTheClockStepsBack(t *testing.T) {
	t.Parallel()
	pool := pointPool(t)
	p := tallyPoint("s", 1)
	openObligation(t, pool, p)
	runner := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](factPool(pool), pointTally{}).
		WithClock(&backClock{times: []time.Time{epoch, epoch.Add(-time.Second)}})

	if delivered, err := runner.DeliverPoint(t.Context(), p); err != nil || !delivered {
		t.Fatalf("DeliverPoint at the point's due time = %v, %v; want true, nil", delivered, err)
	}
	var at core.Time
	if err := pool.QueryRow(t.Context(), `select at from core_events where core = 'tally' and subject = $1 and key = 'point:P:1'`, p.Issue).Scan(&at); err != nil {
		t.Fatalf("read the time the point applied at: %v", err)
	}
	if at < p.Due || total(t, pool, "s") != 1 || spent(t, pool, p) != 1 {
		t.Fatalf("the point applied at %d with total %d and its key spent %d times; want it applied once at or after %d",
			at, total(t, pool, "s"), spent(t, pool, p), p.Due)
	}
}
