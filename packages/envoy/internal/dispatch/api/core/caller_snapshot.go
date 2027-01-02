package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// AdmittedActor is the caller that the chain of an operation admitted.
func AdmittedActor(callers routing.Callers) (model.Actor, error) {
	admitted, _, err := callers.Admitted()
	if err != nil {
		return model.Actor{}, err
	}
	return admitted.(model.Actor), nil
}

// InCallerSnapshot runs read in one snapshot of the request's store (StoreOf), with what caller sees at the
// moment of that snapshot.
func (s *Server) InCallerSnapshot(ctx context.Context, caller model.Actor, read func(context.Context, pgx.Tx, model.Viewer) error) error {
	if _, err := s.ReadyPool(); err != nil {
		return err
	}
	ctx = WithRequestViewer(ctx, caller)
	return s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, viewer, err := SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		return read(ctx, tx, viewer)
	})
}
