package api

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) inShortCardRead(ctx context.Context, q store.Queryer, reader model.Actor, read func(context.Context, pgx.Tx, model.Actor) error) error {
	ctx = withRequestViewer(ctx, reader)
	if tx, ok := q.(pgx.Tx); ok {
		ctx, viewer, err := snapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		reader.Viewer = &viewer
		return read(ctx, tx, reader)
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		return err
	}
	reader.Viewer = &viewer
	if err := read(ctx, tx, reader); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *server) readAdmittedShortCardStream(ctx context.Context, request goingRequest, after int, reader model.Actor) ([]goingEvent, goingRunState, error) {
	if !goingRunIsTheCallers(request.Author, reader) {
		return nil, goingRunState{}, pgx.ErrNoRows
	}
	var frames []goingEvent
	var state goingRunState
	err := s.inShortCardRead(ctx, s.deps.Store.Pool, reader, func(ctx context.Context, tx pgx.Tx, reader model.Actor) error {
		var err error
		frames, state, err = readGoingStreamIn(ctx, tx, request.ID, after, nil)
		if errors.Is(err, pgx.ErrNoRows) {
			// The stream was already admitted; a mid-stream source revoke can hide going_requests under RLS.
			// Read only the ending sequence as owner so the caller receives a synthetic withdrawal and no payload.
			var terminal int
			if err := store.AsOwnerIn(ctx, tx, store.OwnerReadsGoingReplayEvidence, func(owner store.Queryer) error {
				return owner.QueryRow(ctx, `select coalesce(`+graphstore.RunEndingSQL("r.id")+`, 0)
					from going_requests r where r.id = $1::uuid and `+
					graphstore.AuthorCredentialIsSQL("r.author", "$2"), request.ID, refs.VisibilityArg(reader)).Scan(&terminal)
			}); err != nil {
				return err
			}
			frames, state = nil, goingRunState{Terminal: terminal, Withdrawn: true}
			return nil
		}
		if err != nil {
			return err
		}
		if !state.Withdrawn && len(frames) != 0 {
			readable, err := refs.ShortCardSourcesReadable(ctx, tx, reader, request.ID)
			if err != nil {
				return err
			}
			if !readable {
				frames, state.Withdrawn = nil, true
			}
		}
		return nil
	})
	if err != nil {
		return nil, goingRunState{}, err
	}
	return frames, state, nil
}
