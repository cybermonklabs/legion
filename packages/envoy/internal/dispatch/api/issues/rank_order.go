package issues

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	rankOrderPlaces  = 4
	rankOrderRest    = time.Second
	rankOrderGiveWay = 200 * time.Millisecond
	rankOrderWait    = 2 * time.Second
	rankOrderLook    = 5 * time.Second
	rankOrderRead    = 5 * time.Second
)

type rankOrderTurn struct {
	project string
	err     error
}

// RunRankOrders does what the rows of delivery_rank_order_wakes ask for, until ctx ends, and returns
// once no project is at work. A project has one goroutine at a time, so writes that come while its
// order is read cost one more read, and one that failed waits rankOrderRest without holding a place.
// A turn also fails where another write holds the project for rankOrderWait. The projects whose last
// turn failed come after the others, the one that failed first before the rest, so held projects do not
// keep the places from a project that is free. It also looks for waiting projects every rankOrderLook,
// because a notice is lost where the connection that listens for it died without an error. Only the
// holder of the outbox's publisher hold runs it.
//
// A row is one of three kinds, and a turn of a project does them in this order:
//   - A writer below 0 switched the visibility of the project. Each project with an issue that a
//     blocker or a parent links to one of it is then owed a reread. They are read after the switch
//     has committed, so no link that was there by then is missed.
//   - Writer 0 is such a reread. Its event has a new revision and no order, and asks the project's
//     daemon to read its issues and its order again.
//   - A writer above 0 moved the project's order, which is published.
//
// An order is read in a snapshot, without the project's lock, so no write waits for the read. It is
// stored in a transaction that takes that lock first, and only if the rows that asked for it still
// wait and its revision is above that of the last published order and not below that of the last
// reread, after which a daemon takes any order. Rows that are gone were taken by a server of an
// earlier build, which read the order later and publishes nothing where the keys are those of the
// last event. Here the keys do not decide: an order that went away and came back can have been read
// by a daemon in between, which then needs the event.
func (s *Server) RunRankOrders(ctx context.Context, wake <-chan struct{}) {
	ctx = store.WithSystemWork(poolguard.ForConcurrentWorker(ctx))
	var turns sync.WaitGroup
	defer turns.Wait()
	ended, rested := make(chan rankOrderTurn), make(chan string)
	rest := func(project string) {
		turns.Go(func() {
			if s.Clock().Sleep(ctx, rankOrderRest) != nil {
				return
			}
			select {
			case rested <- project:
			case <-ctx.Done():
			}
		})
	}
	look := s.Clock().NewTimer(rankOrderLook)
	defer look.Stop()
	const everyProject = ""
	taken, running := map[string]bool{}, 0
	var failed []string
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-look.C():
			look.Reset(rankOrderLook)
		case project := <-rested:
			delete(taken, project)
		case turn := <-ended:
			running--
			failed = slices.DeleteFunc(failed, func(project string) bool { return project == turn.project })
			if turn.err == nil {
				delete(taken, turn.project)
				break
			}
			failed = append(failed, turn.project)
			if ctx.Err() == nil {
				level := slog.LevelError
				if errors.Is(turn.err, store.ErrStepWaited) {
					level = slog.LevelWarn
				}
				slog.Log(ctx, level, "dispatch: publish the delivery order of a project", "project", turn.project, "error", turn.err)
			}
			rest(turn.project)
		}
		if running == rankOrderPlaces || taken[everyProject] {
			continue
		}
		waiting, err := s.projectsAwaitingRankOrder(ctx, failed)
		if err != nil {
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "dispatch: read the projects whose delivery order waits to be published", "error", err)
			}
			taken[everyProject] = true
			rest(everyProject)
			continue
		}
		for _, project := range waiting {
			if running == rankOrderPlaces {
				break
			}
			if taken[project] {
				continue
			}
			taken[project] = true
			running++
			turns.Go(func() {
				turn := rankOrderTurn{project: project, err: s.serveRankOrder(poolguard.ForConcurrentWorker(ctx), project)}
				select {
				case ended <- turn:
				case <-ctx.Done():
				}
			})
		}
	}
}

func (s *Server) projectsAwaitingRankOrder(ctx context.Context, last []string) ([]string, error) {
	ctx, cancel := s.Clock().WithTimeout(ctx, rankOrderRead)
	defer cancel()
	rows, err := s.Deps.Store.Pool.Query(ctx, `select project_key from delivery_rank_order_wakes
		where advanced or writer <= 0 group by project_key order by array_position($1::text[], project_key) nulls first, min(writer), project_key`, last)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Server) serveRankOrder(ctx context.Context, project string) error {
	switched, reread, err := s.rankRereadsOwed(ctx, project)
	if err != nil {
		return err
	}
	if switched {
		if err := s.oweLinkedRereads(ctx, project); err != nil {
			return err
		}
	}
	if reread {
		if err := s.publishOwedReread(ctx, project); err != nil {
			return err
		}
	}
	pending, err := s.readPendingRankOrder(ctx, project)
	if err != nil || len(pending.writers) == 0 {
		return err
	}
	return s.publishRankOrder(ctx, pending)
}

func (s *Server) rankRereadsOwed(ctx context.Context, project string) (switched, reread bool, err error) {
	ctx, cancel := s.Clock().WithTimeout(store.WithSystemWork(ctx), rankOrderRead)
	defer cancel()
	err = s.Deps.Store.Pool.QueryRow(ctx, `select coalesce(bool_or(writer < 0), false), coalesce(bool_or(writer = 0), false)
		from delivery_rank_order_wakes where project_key = $1`, project).Scan(&switched, &reread)
	return switched, reread, err
}

func (s *Server) oweLinkedRereads(ctx context.Context, project string) error {
	ctx, cancel := s.Clock().WithTimeout(store.WithSystemWork(ctx), rankOrderRead)
	defer cancel()
	if _, err := s.Deps.Store.Pool.Exec(ctx, `
		with told as (
			delete from delivery_rank_order_wakes where writer < 0 and project_key = $1 returning project_key
		), linked(key) as (
			select l.target_key from issues i join issue_links l on l.issue_key = i.key and l.kind = 'blocked_by' where i.project_key = $1
			union
			select l.issue_key from issues i join issue_links l on l.target_key = i.key and l.kind = 'blocked_by' where i.project_key = $1
			union
			select parent_key from issues where project_key = $1 and split_part(parent_key, '-', 1) <> project_key
			union
			select child.key from issues i join issues child on child.parent_key = i.key and split_part(child.parent_key, '-', 1) <> child.project_key
				where i.project_key = $1
		)
		insert into delivery_rank_order_wakes (writer, project_key)
			select distinct 0, i.project_key from linked join issues i on i.key = linked.key
			where i.project_key <> $1 and exists (select from told)
			order by i.project_key
			on conflict do nothing
	`, project); err != nil {
		return fmt.Errorf("owe a reread to the projects that are linked to %s: %w", project, err)
	}
	return nil
}

func (s *Server) publishOwedReread(ctx context.Context, project string) error {
	return s.appendRankOrderEvent(ctx, project, func(ctx context.Context, tx pgx.Tx) (bool, *model.ProjectRankOrder, error) {
		taken, err := tx.Exec(ctx, `delete from delivery_rank_order_wakes where writer = 0 and project_key = $1`, project)
		if err != nil || taken.RowsAffected() == 0 {
			return false, nil, err
		}
		_, err = tx.Exec(ctx, `select delivery_rank_advance_project($1)`, project)
		return err == nil, nil, err
	})
}

type pendingRankOrder struct {
	project string
	writers []int64
	order   deliveryrank.ProjectOrder
}

func (s *Server) readPendingRankOrder(ctx context.Context, project string) (pendingRankOrder, error) {
	ctx, cancel := s.Clock().WithTimeout(store.WithSystemWork(ctx), rankOrderRead)
	defer cancel()
	pending := pendingRankOrder{project: project}
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select coalesce(array_agg(writer), '{}') from delivery_rank_order_wakes
			where project_key = $1 and advanced`, project).Scan(&pending.writers); err != nil || len(pending.writers) == 0 {
			return err
		}
		var err error
		pending.order, err = deliveryrank.ReadProjectOrder(ctx, tx, project)
		return err
	})
	return pending, err
}

func (s *Server) publishRankOrder(ctx context.Context, pending pendingRankOrder) error {
	return s.appendRankOrderEvent(ctx, pending.project, func(ctx context.Context, tx pgx.Tx) (bool, *model.ProjectRankOrder, error) {
		taken, err := tx.Exec(ctx, `delete from delivery_rank_order_wakes where project_key = $1 and writer = any($2)`,
			pending.project, pending.writers)
		if err != nil || taken.RowsAffected() == 0 || pending.order.Unread != nil {
			return false, nil, err
		}
		var newest int64
		var ordered bool
		if err := tx.QueryRow(ctx, `select coalesce((payload->>'rank_revision')::bigint, (payload #>> '{rank_order,revision}')::bigint, 0),
				coalesce(jsonb_typeof(payload->'rank_order') = 'object', false)
			from events where project_key = $1 and type = 'project.updated' and payload->'changed' ? $2
			order by seq desc limit 1`, pending.project, model.ProjectRankOrderField).Scan(&newest, &ordered); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, nil, err
		}
		due := pending.order.Revision > newest || pending.order.Revision == newest && !ordered
		return due, &model.ProjectRankOrder{Revision: pending.order.Revision, Keys: pending.order.Keys}, nil
	})
}

func (s *Server) appendRankOrderEvent(ctx context.Context, project string, take func(context.Context, pgx.Tx) (due bool, order *model.ProjectRankOrder, err error)) error {
	ctx = store.WithSystemWork(ctx)
	var published model.Event
	var exists bool
	if err := s.Deps.Store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "project-order", Subject: project, GiveWay: rankOrderGiveWay, Wait: rankOrderWait,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
				return err
			}
			row, err := store.LockRows(ctx, tx, `select 1 from projects where key = $1 for no key update`, project)
			exists = row.RowsAffected() != 0
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			due, order, err := take(ctx, tx)
			if err != nil || !due || !exists {
				return err
			}
			row, err := s.LoadProject(ctx, tx, project)
			if err != nil {
				return err
			}
			published, err = s.Deps.Events.Append(ctx, tx, model.ProjectUpdated.New(
				model.Event{ProjectKey: &project}, model.Actor{Kind: "system", ID: "dispatch"},
				model.ProjectUpdatedEventPayload{Project: row, Changed: []string{model.ProjectRankOrderField}, RankOrder: order}))
			return err
		},
	}); err != nil {
		return err
	}
	if published.ID != 0 {
		s.Publish(ctx, published)
	}
	return nil
}
