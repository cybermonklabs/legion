package issues

import (
	"context"
	"errors"

	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/deliveryrank"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (s *Server) RunRankOrders(ctx context.Context, wake <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		}
		s.publishPendingRankOrders(ctx)
	}
}

func (s *Server) publishPendingRankOrders(ctx context.Context) {
	ctx = store.WithBackgroundPass(ctx)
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
			return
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
	var published model.Event
	err := s.Deps.Store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "project-order", Subject: project,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
				return err
			}
			_, err := store.LockRows(ctx, tx, issuekit.RankRevisionQuery+` for update`, project)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `delete from delivery_rank_order_wakes where project_key = $1 and advanced`, project)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			order, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
			if err != nil || order.Unread != nil {
				return err
			}
			var previous []string
			if err := tx.QueryRow(ctx, `select coalesce((select payload #> '{rank_order,keys}' from events
				where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
				order by seq desc limit 1), '[]'::jsonb)`, project).Scan(&previous); err != nil {
				return err
			}
			if slices.Equal(previous, order.Keys) {
				return nil
			}
			event, err := issuekit.Of(s.Server).RankOrderEvent(ctx, tx, project, model.Actor{Kind: "system", ID: "dispatch"}, order)
			if err != nil {
				return err
			}
			published, err = s.Deps.Events.Append(ctx, tx, event)
			return err
		},
	})
	if err == nil && published.ID != 0 {
		s.Publish(ctx, published)
	}
	return true, err
}
