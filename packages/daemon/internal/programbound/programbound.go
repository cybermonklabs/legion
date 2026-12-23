package programbound

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

const Margin = 30 * time.Second

var (
	mu         sync.RWMutex
	registered = map[*time.Duration]time.Duration{}
	deadline   time.Time
	span       time.Duration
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
	return min(time.Until(deadline)-Margin, span)
}

func SetDeadline(end time.Time, within time.Duration) {
	if !testing.Testing() {
		panic("programbound: SetDeadline outside a test binary")
	}
	setDeadline(end, within)
}

func setDeadline(end time.Time, within time.Duration) {
	if !end.IsZero() && within <= 0 {
		panic(fmt.Sprintf("programbound: a deadline of %s is given no positive span (%s)", end.Format(time.RFC3339Nano), within))
	}
	mu.Lock()
	defer mu.Unlock()
	deadline, span = end, within
}
