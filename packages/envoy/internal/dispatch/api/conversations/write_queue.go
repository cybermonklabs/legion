package conversations

import (
	"context"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *Server) queueEditedItemReferences(ctx context.Context, tx pgx.Tx, queue core.WriteQueue, writer model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit) (model.ReferenceChanges, error) {
	changes, write, err := s.planEditedItem(queue.ReadContext(ctx), tx, writer, kind, itemID, previous, body, at, carried)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, queue.Queue(write)
}

func (s *Server) planEditedItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit,
) (model.ReferenceChanges, writequeue.Step, error) {
	return s.PlanItemWrite(ctx, tx, writer, kind, itemID, body, nil, at, true, carried, func(found []text.Ref) []refs.Target {
		return refs.EditedTargets(ctx, s.Deps.Texts, previous, body, s.Deps.Origins, found)
	}, nil)
}
