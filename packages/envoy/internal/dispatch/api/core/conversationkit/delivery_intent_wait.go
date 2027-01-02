package conversationkit

import (
	"context"
	"log/slog"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const relayOutcomeBound = time.Second

func (s *Server) AwaitRelayOutcome(
	ctx context.Context, write core.DeliveryWrite, intents []string, read func(context.Context) (bool, error),
) {
	s.Hooks.AfterDeliveryCommitForAPI(ctx, write)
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
	receipts, err := receiptsOf(ctx, s.Deps.Store.Pool, `
		select receipt_event_id from delivery_intents
		where id = any($1::uuid[]) and receipt_event_id is not null
		order by receipt_event_id
	`, intents)
	if err == nil {
		for _, receipt := range receipts {
			events.ObserveCommittedID(ctx, receipt)
		}
		return
	}
	PartialWriteRecipients(ctx)
	if ctx.Err() == nil {
		slog.Warn("dispatch: read the receipts the relay appended for a waiting request",
			"post_kind", write.PostKind, "post", write.PostID, "error", err)
	}
}

func receiptsOf(ctx context.Context, q core.Queryer, statement string, args ...any) ([]int64, error) {
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// AttemptReceipts are the events with which the relay recorded what became of attempt.
func AttemptReceipts(ctx context.Context, q core.Queryer, attempt model.CommentDelivery) ([]model.Event, error) {
	ids, err := receiptsOf(ctx, q, `
		select receipt_event_id from delivery_intents
		where post_kind = any($1) and post_id = $2 and target = $3 and attempt = $4 and receipt_event_id is not null
		order by receipt_event_id
	`, model.IntentPostKinds, attempt.CommentID, attempt.Target, attempt.Attempt)
	receipts := make([]model.Event, len(ids))
	for at, id := range ids {
		receipts[at].ID = id
	}
	return receipts, err
}
