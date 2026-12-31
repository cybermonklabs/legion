package core

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
)

const relayOutcomeBound = time.Second

type SettleNotices struct {
	mu      sync.Mutex
	next    uint64
	Waiting map[string]map[uint64]chan struct{} `json:"-" dispatch:"private"`
}

func (n *SettleNotices) waitFor(intents []string) (<-chan struct{}, func()) {
	signal := make(chan struct{}, 1)
	n.mu.Lock()
	defer n.mu.Unlock()
	id := n.next
	n.next++
	for _, intent := range intents {
		waiters := n.Waiting[intent]
		if waiters == nil {
			waiters = map[uint64]chan struct{}{}
			n.Waiting[intent] = waiters
		}
		waiters[id] = signal
	}
	return signal, func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		for _, intent := range intents {
			delete(n.Waiting[intent], id)
			if len(n.Waiting[intent]) == 0 {
				delete(n.Waiting, intent)
			}
		}
	}
}

func (n *SettleNotices) Settled(intentID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, waiter := range n.Waiting[intentID] {
		Signal(waiter)
	}
}

func (n *SettleNotices) Connected() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, waiters := range n.Waiting {
		for _, waiter := range waiters {
			Signal(waiter)
		}
	}
}

func (s *Server) runAfterDeliveryCommit(ctx context.Context, write DeliveryWrite) {
	if s.AfterDeliveryCommit != nil {
		s.AfterDeliveryCommit(ctx, write)
	}
}

func (s *Server) AwaitRelayOutcome(
	ctx context.Context, write DeliveryWrite, intents []string, read func(context.Context) (bool, error),
) {
	s.runAfterDeliveryCommit(ctx, write)
	if s.SettleNotices == nil || len(intents) == 0 || ctx.Err() != nil {
		return
	}
	signal, forget := s.SettleNotices.waitFor(intents)
	defer forget()
	bound := s.Clock().NewTimer(relayOutcomeBound)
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

func (s *Server) relayReceipts(ctx context.Context, write DeliveryWrite, intents []string) {
	rows, err := s.Deps.Store.Pool.Query(ctx, `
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
	PartialWriteRecipients(ctx)
	if ctx.Err() == nil {
		slog.Warn("dispatch: read the receipts the relay appended for a waiting request",
			"post_kind", write.PostKind, "post", write.PostID, "error", err)
	}
}
