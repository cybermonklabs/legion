package conversationkit

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

const relayOutcomeBound = time.Second

func (s *Server) AwaitRelayOutcome(
	ctx context.Context, write core.DeliveryWrite, intents []string, read func(context.Context) (bool, error),
) {
	s.Hooks.AfterDeliveryCommitForAPI(ctx, write)
	if s.SettleNotices == nil || len(intents) == 0 || ctx.Err() != nil {
		return
	}
	notices := make([]string, len(intents))
	for index, intent := range intents {
		notices[index] = attempts.Notice(intent)
	}
	signal, forget := s.SettleNotices.WaitFor(notices)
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
		select send_receipt_event_id from comment_deliveries
		where comment_id = $1 and delivery_attempt_wait_key(comment_id, target, attempt) = any($2::text[])
		  and send_receipt_event_id is not null
		order by send_receipt_event_id
	`, write.PostID, intents)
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
