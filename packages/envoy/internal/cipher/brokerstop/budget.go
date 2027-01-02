// Package brokerstop defines the time the broker can spend in each phase after SIGTERM.
package brokerstop

import (
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const (
	// DefaultDrainSeconds is the broker's default wait before stopping its HTTP listeners.
	DefaultDrainSeconds = 5
	// ReplicaWriteTimeout bounds a single replica row write.
	ReplicaWriteTimeout = 5 * time.Second
	// ReplicaDeleteTimeout bounds attempts to remove the replica row after writers have exited.
	ReplicaDeleteTimeout = 10 * time.Second
	// CalloutDrainStep bounds each of the two subscription waits and the final reporting wait.
	CalloutDrainStep = 5 * time.Second
	// HTTPShutdownTimeout covers the full exchange of a request admitted at the end of the drain.
	HTTPShutdownTimeout = wire.RequestDeadline + wire.RequestWriteMargin
)

// Budget gives the maximum time to spend on each sequential phase of a broker stop.
type Budget struct {
	MarkDraining time.Duration
	Callout      time.Duration
	Drain        time.Duration
	Shutdown     time.Duration
	Unregister   time.Duration
	Cleanup      time.Duration
}

// For returns the process budget, separate from platform hooks and scheduling time.
func For(drain time.Duration, withCallout bool) Budget {
	budget := Budget{
		MarkDraining: 2 * ReplicaWriteTimeout,
		Drain:        drain,
		Shutdown:     HTTPShutdownTimeout,
		Unregister:   ReplicaWriteTimeout + ReplicaDeleteTimeout,
		Cleanup:      5 * time.Second,
	}
	if withCallout {
		const workerExit = 5 * time.Second
		budget.Callout = 3*CalloutDrainStep + workerExit
	}
	return budget
}

// Total returns the time the process needs after SIGTERM.
func (b Budget) Total() time.Duration {
	return b.MarkDraining + b.Callout + b.Drain + b.Shutdown + b.Unregister + b.Cleanup
}
