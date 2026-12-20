package daemon

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A pending observation is process-local: a crash before the database accepts it is unknown
// history, not evidence that a start did or did not fail. The database rechecks the original
// episode and launch generation even on a delayed retry.
type startFailureObservation struct {
	token    claim.Token
	identity supervise.StartObligation
	launch   uint64
	text     string
	serial   uint64
}

type startFailureWriter func(context.Context, claim.Token, supervise.StartObligation, uint64, string) (bool, error)

type startFailureQueue struct {
	mu       sync.Mutex
	pending  map[claim.Token]startFailureObservation
	serial   uint64
	wake     chan struct{}
	write    startFailureWriter
	interval time.Duration
}

func newStartFailureQueue(write startFailureWriter, interval time.Duration) *startFailureQueue {
	return &startFailureQueue{pending: make(map[claim.Token]startFailureObservation), wake: make(chan struct{}, 1), write: write, interval: interval}
}

func (q *startFailureQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *startFailureQueue) attempt(ctx context.Context, o startFailureObservation) (bool, error) {
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return q.write(bounded, o.token, o.identity, o.launch, o.text)
}

// record first tries the database, then retains a sanitized diagnostic for retry without blocking
// the claim's next launch indefinitely. A false answer with no error means the episode went stale.
func (q *startFailureQueue) record(ctx context.Context, token claim.Token, identity supervise.StartObligation, launch uint64, text string) (bool, error) {
	o := startFailureObservation{token: token, identity: identity, launch: launch, text: storetext.FarSideError(redact.TokenRunsShown(text, "[redacted]"))}
	written, err := q.attempt(ctx, o)
	q.mu.Lock()
	defer q.mu.Unlock()
	old, exists := q.pending[token]
	if err == nil {
		if exists && old.launch <= launch {
			delete(q.pending, token)
		}
		return written, nil
	}
	if !exists || old.launch <= launch {
		q.serial++
		o.serial = q.serial
		q.pending[token] = o
		q.signal()
	}
	return false, err
}

// run retries while the daemon runs. On a committed write or a stale identity it removes only the
// same observation; a later failed launch can replace it while its predecessor is still in flight.
func (q *startFailureQueue) run(ctx context.Context) {
	interval := q.interval
	if interval <= 0 {
		interval = time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
		case <-ticker.C:
		}
		q.mu.Lock()
		var o startFailureObservation
		var ok bool
		for _, o = range q.pending {
			ok = true
			break
		}
		q.mu.Unlock()
		if !ok {
			continue
		}
		_, err := q.attempt(ctx, o)
		if err != nil {
			continue
		}
		q.mu.Lock()
		if current, exists := q.pending[o.token]; exists && current.serial == o.serial {
			delete(q.pending, o.token)
		}
		more := len(q.pending) > 0
		q.mu.Unlock()
		if more {
			q.signal()
		}
	}
}
