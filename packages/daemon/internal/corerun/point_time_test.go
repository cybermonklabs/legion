package corerun_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun"
)

// backClock answers its times in turn, then its last one for good.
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

// A point applies at or after its due time, once, even where the clock steps back while it is
// delivered: the runner's clock reads the point's due time, then a second before it, then that
// earlier time for good. The point applies once, and its event's time is not below its due time.
//
// The fault it catches is a delivery that reads the clock again after its due check (its control:
// the apply's own read, which applies the point a second before it is due and still spends its key).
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
	key := fmt.Sprintf("point:%s:%d", p.Project, p.ID)
	if err := pool.QueryRow(t.Context(), `select at from core_events where core = 'tally' and subject = $1 and key = $2`, p.Issue, key).Scan(&at); err != nil {
		t.Fatalf("read the time point %s applied at: %v", key, err)
	}
	if at < p.Due || total(t, pool, "s") != 1 || spent(t, pool, p) != 1 {
		t.Fatalf("the point applied at %d with total %d and its key spent %d times; want it applied once at or after %d",
			at, total(t, pool, "s"), spent(t, pool, p), p.Due)
	}
}
