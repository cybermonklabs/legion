package issues

import (
	"context"
	"log/slog"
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
	rankOrderLook    = 5 * time.Second
	rankOrderRead    = 5 * time.Second
)

type rankOrderTurn struct {
	project string
	err     error
}

// RunRankOrders publishes the delivery order of each project that a committed write staged, until ctx
// ends, and returns once no project is at work. A project has one goroutine at a time, so writes that
// come while its order is read cost one more read, and one that failed waits rankOrderRest without
// holding a place. It also looks for waiting projects every rankOrderLook, because a notice is lost
// where the connection that listens for it died without an error. Only the holder of the outbox's
// publisher hold runs it.
//
// An order is read in a snapshot, without the project's lock, so no write waits for the read. It is
// stored in a transaction that takes that lock first, and only if the rows that asked for it still
// wait and its revision is above the last published one. Rows that are gone were taken by a server of
// an earlier build, which read the order later and publishes nothing where the keys are those of the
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
			if turn.err == nil {
				delete(taken, turn.project)
				break
			}
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "dispatch: publish the delivery order of a project", "project", turn.project, "error", turn.err)
			}
			rest(turn.project)
		}
		if running == rankOrderPlaces || taken[everyProject] {
			continue
		}
		waiting, err := s.projectsAwaitingRankOrder(ctx)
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
				turn := rankOrderTurn{project: project, err: s.computeRankOrder(poolguard.ForConcurrentWorker(ctx), project)}
				select {
				case ended <- turn:
				case <-ctx.Done():
				}
			})
		}
	}
}

func (s *Server) projectsAwaitingRankOrder(ctx context.Context) ([]string, error) {
	ctx, cancel := s.Clock().WithTimeout(ctx, rankOrderRead)
	defer cancel()
	rows, err := s.Deps.Store.Pool.Query(ctx, `select project_key from delivery_rank_order_wakes
		where advanced group by project_key order by min(writer), project_key`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Server) computeRankOrder(ctx context.Context, project string) error {
	pending, err := s.readPendingRankOrder(ctx, project)
	if err != nil || len(pending.writers) == 0 {
		return err
	}
	return s.publishRankOrder(ctx, pending)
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
	ctx = store.WithSystemWork(ctx)
	var published model.Event
	if err := s.Deps.Store.Pool.InBackground(ctx, store.BackgroundStep{
		Name: "project-order", Subject: pending.project, GiveWay: rankOrderGiveWay,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := store.LockOwner(ctx, tx, store.ProjectOwner(pending.project)); err != nil {
				return err
			}
			_, err := store.LockRows(ctx, tx, `select 1 from projects where key = $1 for no key update`, pending.project)
			return err
		},
		Work: func(ctx context.Context, tx pgx.Tx) error {
			taken, err := tx.Exec(ctx, `delete from delivery_rank_order_wakes where project_key = $1 and writer = any($2)`,
				pending.project, pending.writers)
			if err != nil || taken.RowsAffected() == 0 || pending.order.Unread != nil {
				return err
			}
			var newest int64
			if err := tx.QueryRow(ctx, `select coalesce((select (payload #>> '{rank_order,revision}')::bigint
				from events where project_key = $1 and type = 'project.updated' and jsonb_typeof(payload->'rank_order') = 'object'
				order by seq desc limit 1), 0)`, pending.project).Scan(&newest); err != nil || pending.order.Revision <= newest {
				return err
			}
			project, err := s.LoadProject(ctx, tx, pending.project)
			if err != nil {
				return err
			}
			published, err = s.Deps.Events.Append(ctx, tx, model.ProjectUpdated.New(
				model.Event{ProjectKey: &pending.project}, model.Actor{Kind: "system", ID: "dispatch"}, model.ProjectUpdatedEventPayload{
					Project: project, Changed: []string{model.ProjectRankOrderField},
					RankOrder: &model.ProjectRankOrder{Revision: pending.order.Revision, Keys: pending.order.Keys},
				}))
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
