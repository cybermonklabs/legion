package conversationkit

import (
	"context"
	"log/slog"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

const relayOutcomeBound = time.Second

func (s *Server) runAfterDeliveryCommit(ctx context.Context, write core.DeliveryWrite) {
	if s.AfterDeliveryCommit != nil {
		s.AfterDeliveryCommit(ctx, write)
	}
}

func (s *Server) AwaitRelayOutcome(
	ctx context.Context, write core.DeliveryWrite, intents []string, read func(context.Context) (bool, error),
) {
	s.runAfterDeliveryCommit(ctx, write)
	if s.SettleNotices == nil || len(intents) == 0 || ctx.Err() != nil {
		return
	}
	signal, forget := s.SettleNotices.WaitFor(intents)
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

func (s *Server) relayReceipts(ctx context.Context, write core.DeliveryWrite, intents []string) {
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
