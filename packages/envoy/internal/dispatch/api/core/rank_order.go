package core

import (
	"context"
	"errors"
	"fmt"

	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

func rankOrderProjects(ctx context.Context, q Queryer, seeds []string) ([]string, error) {
	if len(seeds) == 0 {
		return nil, nil
	}
	var projects []string
	if err := q.QueryRow(ctx, `
		select array(select p from delivery_rank_order_projects($1::text[]) p order by p)
	`, seeds).Scan(&projects); err != nil {
		return nil, fmt.Errorf("read the projects whose delivery-rank order %v can move: %w", seeds, err)
	}
	return projects, nil
}

func rankOrderOwners(projects []string, actor model.Actor) []model.Event {
	owners := make([]model.Event, len(projects))
	for index, project := range projects {
		owners[index] = ProjectOwner(project).Event(actor)
	}
	return owners
}

type rankOrders struct {
	projects []string
	before   []deliveryrank.ProjectOrder
}

// LockRankOrders locks the projects whose delivery order a write of seeds can move, with the projects
// of also in the same sorted call, and reads each order before the write. A link that commits while
// it waits can add a project, so it reads the set again under the locks and tries once more.
func (s *Server) LockRankOrders(ctx context.Context, tx pgx.Tx, seeds []string, actor model.Actor, also ...string) (rankOrders, error) {
	return s.rankOrdersUnder(ctx, tx, seeds, also, func(attempt pgx.Tx, projects []string) error {
		return s.Deps.Events.LockOwners(ctx, attempt, rankOrderOwners(projects, actor)...)
	})
}

// tryRankOrders is LockRankOrders for a write that holds a board rank key: it only tries the
// projects' owner locks. A create of release 59.7.2 or earlier holds its project's owner lock while
// it waits for that project's rank key, so a write that waited for the owner while it held the key
// would wait on that create while the create waits on it. An owner held elsewhere answers
// *rankOrderOwnersHeld, and the caller lets go of its transaction and waits for those owners
// holding nothing (waitRankOrderOwners) before it writes again.
func (s *Server) tryRankOrders(ctx context.Context, tx pgx.Tx, seeds []string) (rankOrders, error) {
	return s.rankOrdersUnder(ctx, tx, seeds, nil, func(attempt pgx.Tx, projects []string) error {
		owners := make([]store.Owner, len(projects))
		for index, project := range projects {
			owners[index] = store.ProjectOwner(project)
		}
		taken, err := store.TryLockOwners(ctx, attempt, owners...)
		if err != nil {
			return err
		}
		held := &rankOrderOwnersHeld{}
		for _, owner := range owners {
			if !slices.Contains(taken, owner) && !slices.Contains(held.Owners, owner) {
				held.Owners = append(held.Owners, owner)
			}
		}
		if len(held.Owners) > 0 {
			return held
		}
		return nil
	})
}

func (s *Server) rankOrdersUnder(ctx context.Context, tx pgx.Tx, seeds, also []string, lock func(attempt pgx.Tx, projects []string) error) (rankOrders, error) {
	projects, err := rankOrderProjects(ctx, tx, seeds)
	if err != nil {
		return rankOrders{}, err
	}
	for range ParentLockAttempts {
		attempt, err := tx.Begin(ctx)
		if err != nil {
			return rankOrders{}, err
		}
		if err := lock(attempt, slices.Concat(projects, also)); err != nil {
			_ = attempt.Rollback(ctx)
			return rankOrders{}, err
		}
		held, err := rankOrderProjects(ctx, attempt, seeds)
		if err != nil {
			_ = attempt.Rollback(ctx)
			return rankOrders{}, err
		}
		if slices.Equal(projects, held) {
			if err := attempt.Commit(ctx); err != nil {
				return rankOrders{}, err
			}
			return readRankOrders(ctx, tx, projects)
		}
		if err := attempt.Rollback(ctx); err != nil {
			return rankOrders{}, err
		}
		projects = held
	}
	return rankOrders{}, s.writeConflict(ctx, "the projects whose delivery order it moves changed at each attempt",
		"projects", projects, "attempts", ParentLockAttempts)
}

// lockBackOffs bounds how many times one write lets go of everything to wait for a lock it only
// tried (a board rank key, or the owner locks of the projects whose delivery order it publishes) and
// starts again. A write backs off again only when another write took the lock first, and a write
// that backed off can take the lock again before it, so no count follows from the number of writers:
// the bound turns a write that keeps losing its locks into WRITE_CONFLICT, which applied nothing, in
// place of a wait without end. A move between equal neighbours, which tries the keys of every project
// of its run, loses to creates most often; waves of 24 creates and 6 moves showed up to 18.
const lockBackOffs = 100

// LockBackOffSeries counts the writes refused because they backed off more than lockBackOffs times.
type LockBackOffSeries struct {
	Refusals *metrics.FixedCounter
}

// lockHeld reports whether err is a try's answer that another write held a lock the write needed:
// a board rank key (boardrank.Contended) or owner locks of projects whose delivery order it
// publishes (rankOrderOwnersHeld). A write that gets one lets go of everything and calls backOff.
func lockHeld(err error) bool {
	var contended *boardrank.Contended
	var held *rankOrderOwnersHeld
	return errors.As(err, &contended) || errors.As(err, &held)
}

// backOff is the back-off of a write that let go of everything because a try found a lock held
// (lockHeld). It counts one more back-off of the write, refuses the write past lockBackOffs, and
// otherwise waits, in a transaction that holds nothing else, for the one lock that err names, and
// returns nil so that the write starts again.
func (s *Server) backOff(ctx context.Context, write string, backOffs *int, err error) error {
	if *backOffs++; *backOffs > lockBackOffs {
		s.LockBackOffs.Refusals.Inc()
		s.Log().WarnContext(ctx, "dispatch: a write was refused with WRITE_CONFLICT after its lock back-offs",
			"route", RouteName(ctx), "write", write, "back_offs", lockBackOffs)
		refusal := Errorf(apicode.WriteConflict, "other writes took the locks this write needed %d times; nothing was applied", lockBackOffs)
		refusal.RetryAfter = 1
		return refusal
	}
	pool, poolErr := s.ReadyPool()
	if poolErr != nil {
		return poolErr
	}
	var contended *boardrank.Contended
	if errors.As(err, &contended) {
		return boardrank.WaitKey(ctx, pool, contended)
	}
	var held *rankOrderOwnersHeld
	if errors.As(err, &held) {
		return waitRankOrderOwners(ctx, pool, held)
	}
	return err
}

// noteBackOffs logs how many times a write that ended backed off, where it backed off at all.
func (s *Server) noteBackOffs(ctx context.Context, write string, backOffs int) {
	if backOffs > 0 {
		s.Log().InfoContext(ctx, "dispatch: lock back-offs", "route", RouteName(ctx), "write", write, "back_offs", backOffs)
	}
}

// rankOrderOwnersHeld is tryRankOrders' answer when another transaction holds owners it tried.
type rankOrderOwnersHeld struct {
	Owners []store.Owner
}

func (h *rankOrderOwnersHeld) Error() string {
	return fmt.Sprintf("the owner locks %v of projects whose delivery order the write moves are held", h.Owners)
}

// waitRankOrderOwners waits, in a transaction that holds nothing else, until it can take the first
// owner that tryRankOrders found held, and lets it go at once. It waits for that one owner alone: a
// wait for several would hold the first while it waits for the next, and so hold a lock the write
// says it gave up. The write's next try finds any other owner still held and waits for it then.
func waitRankOrderOwners(ctx context.Context, pool *store.Pool, held *rankOrderOwnersHeld) error {
	if len(held.Owners) == 0 {
		return nil
	}
	owner := held.Owners[0]
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := store.LockOwners(ctx, tx, owner); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("wait for the owner lock %v: %w", owner, err)
	}
	return nil
}

func readRankOrders(ctx context.Context, tx pgx.Tx, projects []string) (rankOrders, error) {
	orders := rankOrders{projects: projects, before: make([]deliveryrank.ProjectOrder, len(projects))}
	for index, project := range projects {
		order, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
		if err != nil {
			return rankOrders{}, err
		}
		orders.before[index] = order
	}
	return orders, nil
}

func (s *Server) QueueRankOrderChanges(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, actor model.Actor, orders rankOrders, appended *[]*model.Event) error {
	if len(orders.projects) == 0 {
		return nil
	}
	return ledger.AfterWrites(func(batch *store.WriteBatch) error {
		for index, project := range orders.projects {
			if _, err := tx.Exec(ctx, `insert into delivery_rank_project_revisions (project_key, revision)
				values ($1, 0) on conflict do nothing`, project); err != nil {
				return err
			}
			if err := store.ExecLockWait(ctx, tx, `select revision from delivery_rank_project_revisions where project_key = $1 for update`, project); err != nil {
				return err
			}
			after, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
			if err != nil {
				return err
			}
			before := orders.before[index]
			if after.Unread != nil || (before.Unread == nil && slices.Equal(before.Keys, after.Keys)) {
				continue
			}
			if _, err := tx.Exec(ctx, `select delivery_rank_advance_project($1)`, project); err != nil {
				return fmt.Errorf("advance the delivery-rank revision of %s: %w", project, err)
			}
			var revision int64
			if err := tx.QueryRow(ctx, `select revision from delivery_rank_project_revisions where project_key = $1`, project).Scan(&revision); err != nil {
				return fmt.Errorf("read the delivery-rank revision of %s: %w", project, err)
			}
			after.Revision = revision
			event, err := s.RankOrderEvent(ctx, tx, project, actor, after)
			if err != nil {
				return err
			}
			if err := s.Deps.Events.QueueAppend(batch, event, func(written model.Event) {
				*appended = append(*appended, &written)
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Server) RankOrderEvent(ctx context.Context, tx pgx.Tx, project string, actor model.Actor, order deliveryrank.ProjectOrder) (model.Event, error) {
	row, err := s.LoadProject(ctx, tx, project)
	if err != nil {
		return model.Event{}, err
	}
	return model.ProjectUpdated.New(model.Event{ProjectKey: &project}, actor, model.ProjectUpdatedEventPayload{
		Project: row, Changed: []string{model.ProjectRankOrderField},
		RankOrder: &model.ProjectRankOrder{Revision: order.Revision, Keys: order.Keys},
	}), nil
}
