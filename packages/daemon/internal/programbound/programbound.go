package programbound

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

var (
	mu         sync.RWMutex
	registered = map[*time.Duration]time.Duration{}
	deadline   time.Time
	span       time.Duration
	reserve    time.Duration
)

func Register(bounds ...*time.Duration) {
	mu.Lock()
	defer mu.Unlock()
	for _, bound := range bounds {
		registered[bound] = *bound
	}
}

func Of(bound *time.Duration) time.Duration {
	mu.RLock()
	defer mu.RUnlock()
	if product, ok := registered[bound]; !ok || deadline.IsZero() || *bound != product {
		return *bound
	}
	return min(time.Until(deadline)-reserve, span)
}

func SetDeadline(end time.Time, within, reserve time.Duration) {
	if !testing.Testing() {
		panic("programbound: SetDeadline outside a test binary")
	}
	setDeadline(end, within, reserve)
}

func setDeadline(end time.Time, within, spare time.Duration) {
	if !end.IsZero() && within <= 0 {
		panic(fmt.Sprintf("programbound: a deadline of %s is given no positive span (%s)", end.Format(time.RFC3339Nano), within))
	}
	if spare < 0 {
		panic(fmt.Sprintf("programbound: a deadline of %s is given a negative reserve (%s)", end.Format(time.RFC3339Nano), spare))
	}
	mu.Lock()
	defer mu.Unlock()
	deadline, span, reserve = end, within, spare
}
