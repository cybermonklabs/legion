package issues

import (
	"context"
	"errors"

	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) RunRankOrders(ctx context.Context, wake <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
		for ctx.Err() == nil {
			more, err := s.publishPendingRankOrder(ctx)
			if err != nil {
				slog.ErrorContext(ctx, "dispatch: publish committed project order", "error", err)
				if s.Clock().Sleep(ctx, time.Second) != nil {
					return
				}
				continue
			}
			if !more {
				break
			}
		}
	}
}

func (s *Server) publishPendingRankOrder(ctx context.Context) (bool, error) {
	// No caller asks for these orders, and each counts the issues of every project.
	ctx = store.WithSystemWork(ctx)
	var project string
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select project_key from delivery_rank_order_wakes
		where advanced order by writer, project_key limit 1`).Scan(&project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.ProjectOwner(project))
	})
	if err != nil {
		return true, err
	}
	defer tx.Rollback(ctx)
	published, err := s.writePendingRankOrder(ctx, tx, project)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err == nil && published.ID != 0 {
		s.Publish(ctx, published)
	}
	return true, err
}

func (s *Server) writePendingRankOrder(ctx context.Context, tx pgx.Tx, project string) (model.Event, error) {
	if err := store.ExecLockWait(ctx, tx, `select revision from delivery_rank_project_revisions where project_key = $1 for update`, project); err != nil {
		return model.Event{}, err
	}
	tag, err := tx.Exec(ctx, `delete from delivery_rank_order_wakes where project_key = $1 and advanced`, project)
	if err != nil || tag.RowsAffected() == 0 {
		return model.Event{}, err
	}
	order, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
	if err != nil || order.Unread != nil {
		return model.Event{}, err
	}
	var previous []string
	if err := tx.QueryRow(ctx, `select coalesce((select payload #> '{rank_order,keys}' from events
		where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
		order by seq desc limit 1), '[]'::jsonb)`, project).Scan(&previous); err != nil {
		return model.Event{}, err
	}
	if slices.Equal(previous, order.Keys) {
		return model.Event{}, nil
	}
	event, err := issuekit.Of(s.Server).RankOrderEvent(ctx, tx, project, model.Actor{Kind: "system", ID: "dispatch"}, order)
	if err != nil {
		return model.Event{}, err
	}
	return s.Deps.Events.Append(ctx, tx, event)
}
