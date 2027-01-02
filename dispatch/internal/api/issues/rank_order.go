package issues

import (
	"context"
	"errors"
	"fmt"

	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"
	"github.com/cybermonklabs/legion/dispatch/internal/deliveryrank"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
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
	var writer int64
	var project string
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select writer, project_key from delivery_rank_order_wakes
		where advanced or writer <= 0 order by writer, project_key limit 1`).Scan(&writer, &project); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if writer < 0 {
		return true, s.oweLinkedRereads(ctx, writer, project)
	}
	take := takeMovedOrder
	if writer == 0 {
		take = takeOwedReread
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
			due, order, err := take(ctx, tx, project)
			if err != nil || !due {
				return err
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

func takeMovedOrder(ctx context.Context, tx pgx.Tx, project string) (due bool, moved *model.ProjectRankOrder, err error) {
	tag, err := tx.Exec(ctx, `delete from delivery_rank_order_wakes where project_key = $1 and advanced`, project)
	if err != nil || tag.RowsAffected() == 0 {
		return false, nil, err
	}
	order, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
	if err != nil || order.Unread != nil {
		return false, nil, err
	}
	var previous []string
	if err := tx.QueryRow(ctx, `select coalesce((select payload #> '{rank_order,keys}' from events
		where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
		order by seq desc limit 1), '[]'::jsonb)`, project).Scan(&previous); err != nil {
		return false, nil, err
	}
	return !slices.Equal(previous, order.Keys), &model.ProjectRankOrder{Revision: order.Revision, Keys: order.Keys}, nil
}

func takeOwedReread(ctx context.Context, tx pgx.Tx, project string) (due bool, noOrder *model.ProjectRankOrder, err error) {
	if err := tx.QueryRow(ctx, `with taken as (
			delete from delivery_rank_order_wakes where writer = 0 and project_key = $1 returning project_key
		) select exists (select from taken join projects p on p.key = taken.project_key)`, project).Scan(&due); err != nil || !due {
		return false, nil, err
	}
	if _, err := tx.Exec(ctx, `select delivery_rank_advance_project($1)`, project); err != nil {
		return false, nil, fmt.Errorf("advance the delivery-rank revision of %s: %w", project, err)
	}
	return true, nil, nil
}

// oweLinkedRereads owes a reread to each project with an issue that a blocker or a parent links to an issue of project,
// whose visibility switched in the transaction -switched. It runs after that commit, so it sees each link that was there by
// then. The event of a reread names no order, so that a daemon tells it from a move of the order, which hides no issue.
func (s *Server) oweLinkedRereads(ctx context.Context, switched int64, project string) error {
	_, err := s.Deps.Store.Pool.Exec(ctx, `
		with told as (
			delete from delivery_rank_order_wakes where writer = $1 and project_key = $2 returning project_key
		), linked(key) as (
			select l.target_key from issues i join issue_links l on l.issue_key = i.key and l.kind = 'blocked_by' where i.project_key = $2
			union
			select l.issue_key from issues i join issue_links l on l.target_key = i.key and l.kind = 'blocked_by' where i.project_key = $2
			union
			select parent_key from issues where project_key = $2 and split_part(parent_key, '-', 1) <> project_key
			union
			select child.key from issues i join issues child on child.parent_key = i.key and split_part(child.parent_key, '-', 1) <> child.project_key
				where i.project_key = $2
		)
		insert into delivery_rank_order_wakes (writer, project_key)
			select distinct 0, i.project_key from linked join issues i on i.key = linked.key
			where i.project_key <> $2 and exists (select from told)
			order by i.project_key
			on conflict do nothing
	`, switched, project)
	if err != nil {
		return fmt.Errorf("owe a reread to the projects that are linked to %s: %w", project, err)
	}
	return nil
}
