package conversations

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) queueEditedItemReferences(ctx context.Context, tx pgx.Tx, queue core.WriteQueue, writer, actor model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit) (model.ReferenceChanges, error) {
	changes, write, err := s.planEditedItem(queue.ReadContext(ctx), tx, writer, actor, kind, itemID, previous, body, at, carried)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, queue.Queue(write)
}

func (s *Server) planEditedItem(
	ctx context.Context, tx pgx.Tx, writer, actor model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit,
) (model.ReferenceChanges, writequeue.Step, error) {
	return s.PlanItemWrite(ctx, tx, writer, kind, itemID, body, nil, at, true, carried, &core.ItemEdit{Previous: previous, Actor: actor}, nil)
}
