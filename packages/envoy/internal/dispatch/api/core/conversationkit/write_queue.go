package conversationkit

import (
	"context"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func (s *Server) queueItemReferences(ctx context.Context, tx pgx.Tx, queue core.WriteQueue, writer model.Actor, kind refs.ItemKind, itemID, body string, source refs.PendingSource, at time.Time, cites bool, read *core.ItemReads) (model.ReferenceChanges, error) {
	ctx = queue.ReadContext(ctx)
	changes, write, err := s.PlanPendingItem(ctx, tx, writer, kind, itemID, body, source, at, cites, read)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, queue.Queue(write)
}
