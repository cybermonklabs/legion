package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

const relayOutcomeBound = time.Second

type settleNotices struct {
	mu      sync.Mutex
	next    uint64
	waiting map[string]map[uint64]chan struct{}
}

func newSettleNotices() *settleNotices {
	return &settleNotices{waiting: map[string]map[uint64]chan struct{}{}}
}

func (n *settleNotices) waitFor(intents []string) (<-chan struct{}, func()) {
	signal := make(chan struct{}, 1)
	n.mu.Lock()
	defer n.mu.Unlock()
	id := n.next
	n.next++
	for _, intent := range intents {
		waiters := n.waiting[intent]
		if waiters == nil {
			waiters = map[uint64]chan struct{}{}
			n.waiting[intent] = waiters
		}
		waiters[id] = signal
	}
	return signal, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		for _, intent := range intents {
			delete(n.waiting[intent], id)
			if len(n.waiting[intent]) == 0 {
				delete(n.waiting, intent)
			}
		}
	}
}

func (n *settleNotices) settled(intentID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, waiter := range n.waiting[intentID] {
		signal(waiter)
	}
}

func (n *settleNotices) connected() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, waiters := range n.waiting {
		for _, waiter := range waiters {
			signal(waiter)
		}
	}
}

func (s *server) runAfterDeliveryCommit(ctx context.Context, write deliveryWrite) {
	if s.afterDeliveryCommit != nil {
		s.afterDeliveryCommit(ctx, write)
	}
}

func (s *server) awaitRelayOutcome(
	ctx context.Context, write deliveryWrite, intents []string, read func(context.Context) (bool, error),
) {
	s.runAfterDeliveryCommit(ctx, write)
	if s.settleNotices == nil || len(intents) == 0 || ctx.Err() != nil {
		return
	}
	signal, forget := s.settleNotices.waitFor(intents)
	defer forget()
	after := relayOutcomeBound
	if s.clock() == clock.Real() {
		after = time.Nanosecond
	}
	bound := s.clock().NewTimer(after)
	defer bound.Stop()
	answered := func() bool {
		settled, err := read(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("dispatch: read the attempt a request waits for the relay to settle",
					"post_kind", write.PostKind, "post", write.PostID, "error", err)
			}
			return true
		}
		if settled {
			s.relayReceipts(ctx, write, intents)
		}
		return settled
	}
	for !answered() {
		select {
		case <-signal:
		case <-bound.C():
			answered()
			return
		case <-ctx.Done():
			return
		}
	}
}

func (s *server) relayReceipts(ctx context.Context, write deliveryWrite, intents []string) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select receipt_event_id from delivery_intents
		where id = any($1::uuid[]) and receipt_event_id is not null
		order by receipt_event_id
	`, intents)
	if err == nil {
		var receipts []int64
		if receipts, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err == nil {
			for _, receipt := range receipts {
				events.ObserveCommittedID(ctx, receipt)
			}
			return
		}
	}
	partialWriteRecipients(ctx)
	if ctx.Err() == nil {
		slog.Warn("dispatch: read the receipts the relay appended for a waiting request",
			"post_kind", write.PostKind, "post", write.PostID, "error", err)
	}
}
