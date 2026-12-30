package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) beginItemRead(ctx context.Context) (context.Context, pgx.Tx, model.Viewer, error) {
	pool, err := s.readyPool()
	if err != nil {
		return ctx, nil, model.Viewer{}, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return ctx, nil, model.Viewer{}, err
	}
	ctx, viewer, err := snapshotViewerOf(ctx, tx)
	if err != nil {
		tx.Rollback(ctx)
		return ctx, nil, model.Viewer{}, err
	}
	return ctx, tx, viewer, nil
}

func (s *server) readPullRequestItemUses(ctx context.Context, q store.Queryer, viewer model.Viewer, pulls []delivery.PullRequestKey) ([]delivery.PullRequestItemUse, error) {
	var uses []delivery.PullRequestItemUse
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsRepositoryReferences, func(metadata store.Queryer) error {
		var err error
		uses, err = delivery.ReadPullRequestItemUses(ctx, metadata, pulls, viewer.Sees, viewer.EveryProject, viewer.Open)
		return err
	})
	return uses, err
}

func (s *server) readPullRequestItemUsesWithAnswers(ctx context.Context, q store.Queryer, viewer model.Viewer, pulls []delivery.PullRequestKey, answers delivery.HeadAnswers) ([]delivery.PullRequestItemUse, error) {
	var uses []delivery.PullRequestItemUse
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsRepositoryReferences, func(metadata store.Queryer) error {
		var err error
		uses, err = delivery.ReadPullRequestItemUsesWithAnswers(ctx, metadata, pulls, viewer.Sees, viewer.EveryProject, viewer.Open, answers)
		return err
	})
	return uses, err
}

func (s *server) withRawItemViewer(ctx context.Context, q store.Queryer, read func(context.Context) error) (err error) {
	if err := store.RequireOwnerRule(ctx, store.OwnerReadsRepositoryReferences); err != nil {
		return err
	}
	lazy, _ := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if lazy == nil {
		return errors.New("item candidate has no resolved raw request viewer")
	}
	tx, transaction := q.(pgx.Tx)
	if transaction {
		if boundary := store.TransactionContext(tx); boundary != nil {
			captured, _ := boundary.Value(requestViewerKey{}).(*lazyViewer)
			if err := requireRawItemViewer(captured); err != nil {
				return err
			}
			if !access.ResolvesAlike(lazy.caller, captured.caller) {
				return errViewerCallerMismatch
			}
			lazy = captured
		}
	}
	if err := requireRawItemViewer(lazy); err != nil {
		return err
	}
	raw := withReadViewer(ctx, &lazyViewer{caller: lazy.caller, viewer: lazy.viewer, snapshot: lazy.snapshot})
	hold := lazy.hold.Load()
	if hold == nil || !transaction {
		return read(raw)
	}
	var role, sees, person, session, project, open, proven string
	if err := tx.QueryRow(ctx, `select current_user::text,
		current_setting('dispatch.viewer_sees'), current_setting('dispatch.viewer_person'),
		current_setting('dispatch.viewer_session'), current_setting('dispatch.viewer_project'),
		current_setting('dispatch.viewer_open'), current_setting('dispatch.viewer_session_proven')`).Scan(&role, &sees, &person, &session, &project, &open, &proven); err != nil {
		return err
	}
	matches := func(viewer model.Viewer) bool {
		keys := viewer.Sees
		if viewer.EveryProject {
			keys = slices.Concat([]string{store.EveryProjectTarget}, keys)
		}
		return sees == strings.Join(keys, ",") && person == viewer.Person &&
			session == viewer.Session && proven == strconv.FormatBool(viewer.SessionProven) &&
			project == viewer.HeldTo && open == strconv.FormatBool(viewer.Open)
	}
	if !store.IsRequestRole(role) {
		// The schema of a later release lets this build work as the tables' owner while everybody may see everything.
		var limited bool
		if err := tx.QueryRow(ctx, `select public.dispatch_privacy_active() or exists (select from public.people where member_kind = 'restricted')`).Scan(&limited); err != nil {
			return err
		}
		if limited {
			return errors.New("item candidate transaction does not run as a request's role")
		}
	}
	if matches(lazy.viewer) {
		return read(raw)
	}
	if !matches(*hold) {
		return errors.New("item candidate transaction has no authorized installed viewer")
	}
	if err := store.SetViewer(ctx, tx, storeViewerOf(lazy.viewer)); err != nil {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancel()
		_ = tx.Rollback(rollback)
		return err
	}
	defer func() {
		restore, cancel := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		failed := store.SetViewer(restore, tx, storeViewerOf(*hold))
		cancel()
		if failed != nil {
			rollback, cancelRollback := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
			defer cancelRollback()
			_ = tx.Rollback(rollback)
			err = errors.Join(err, fmt.Errorf("restore the item candidate's authorized write viewer: %w", failed))
		}
	}()
	return read(raw)
}

func requireRawItemViewer(lazy *lazyViewer) error {
	if lazy == nil || !lazy.read.Load() || lazy.held || lazy.viewer.All {
		return errors.New("item candidate has no resolved raw request viewer")
	}
	return lazy.err
}
