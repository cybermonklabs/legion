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
<<<<<<< 05a4f6ee
	type source struct{ kind, id *string }
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (source, error) {
		var item source
		err := row.Scan(&item.kind, &item.id)
		return item, err
	})
	if err != nil || len(sources) == 0 {
		return err == nil, err
	}
	argument := access.VisibilityArgument(viewer)
	batch := &pgx.Batch{}
	visible := true
	batch.Queue(`select exists (select from going_requests r where r.id = $1::uuid and `+
		goingStoredSourceSeen("going_requests", "r", "$2")+`)`, id, argument).QueryRow(func(row pgx.Row) error {
		return row.Scan(&visible)
	})
	for _, item := range sources {
		if item.kind == nil || item.id == nil {
			return false, nil
		}
		var statement string
		switch *item.kind {
		case "issue":
			statement = sightIssueStatement
		case "document":
			statement = sightArtifactStatement
		case "ask":
			statement = sightAskStatement
		case "comment":
			statement = sightCommentStatement
		case "message":
			statement = sightMessageStatement
		default:
			return false, nil
		}
		batch.Queue(statement, *item.id, argument).QueryRow(func(row pgx.Row) error {
			var sees bool
			if err := row.Scan(&sees); err != nil && !unaddressed(err) {
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	type source struct{ kind, id *string }
	sources, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (source, error) {
		var item source
		err := row.Scan(&item.kind, &item.id)
		return item, err
	})
	if err != nil || len(sources) == 0 {
		return err == nil, err
	}
	argument := access.VisibilityArgument(viewer)
	batch := &pgx.Batch{}
	visible := true
	for _, item := range sources {
		if item.kind == nil || item.id == nil {
			return false, nil
		}
		var statement string
		switch *item.kind {
		case "issue":
			statement = sightIssueStatement
		case "document":
			statement = sightArtifactStatement
		case "ask":
			statement = sightAskStatement
		case "comment":
			statement = sightCommentStatement
		case "message":
			statement = sightMessageStatement
		default:
			return false, nil
		}
		batch.Queue(statement, *item.id, argument).QueryRow(func(row pgx.Row) error {
			var sees bool
			if err := row.Scan(&sees); err != nil && !unaddressed(err) {
=======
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
					graphstore.RunAuthorIsSQL("r.author", "$2"), request.ID, refs.VisibilityArg(reader)).Scan(&terminal)
			}); err != nil {
>>>>>>> origin/legion/i19-e812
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
