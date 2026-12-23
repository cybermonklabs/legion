package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// PublishWorkerEvents turns the worker events of claim writes and release records on. Every
// claim of an issue this daemon runs queues them, one of another project's issue that the operator
// spawned among them: a worker row is keyed by the daemon's own project, which no other daemon
// runs. A claim of no issue, as the project controller's is (claim.IsController), queues none
// (queuesWorker).
func (s *Store) PublishWorkerEvents(queue func(context.Context, pgx.Tx, workerevent.Event) error) {
	s.workerEvents.Store(&queue)
}

func (s *Store) queuesWorker(c supervise.Claim) func(context.Context, pgx.Tx, workerevent.Event) error {
	queue := s.workerEvents.Load()
	if queue == nil || c.Issue == "" {
		return nil
	}
	return *queue
}

func queueClaimWorker(ctx context.Context, tx pgx.Tx, queue func(context.Context, pgx.Tx, workerevent.Event) error,
	c supervise.Claim, stored storedClaim) error {
	if c.Released() && c.Session != "" {
		// The mark is read for key share, the lock the foreign key's check takes, so a delete of
		// the mark that commits while this waits leaves nothing to insert; a plain read would
		// insert the row and the check would then refuse it (SQLSTATE 23503).
		_, err := tx.Exec(ctx, `insert into issue_release_worker_sessions (issue_release_id, claim, role, session)
			select id, $3, $4, $5 from issue_releases where project = $1 and issue = $2 for key share
			on conflict do nothing`,
			c.Project, c.Issue, string(c.Token), string(c.Role), c.Session)
		if err != nil {
			return fmt.Errorf("snapshot the released session of %s: %w", c.Token, err)
		}
	}
	if supervise.IsBooting(stored.state) &&
		c.State == supervise.StateRegistered && c.Session != "" && c.SessionRun.WorkerRelease != "" {
		start := workerevent.StartFresh
		if stored.session != "" {
			start = workerevent.StartResume
		}
		event := workerevent.Event{Kind: workerevent.Launch, Issue: c.Issue, Role: string(c.Role), Session: c.Session,
			Model: c.SessionRun.WorkerModel, Release: c.SessionRun.WorkerRelease, Image: c.SessionRun.WorkerImage,
			Start: start, Resumes: stored.session}
		if err := queue(ctx, tx, event); err != nil {
			return fmt.Errorf("queue the launch of %s: %w", c.Token, err)
		}
	}
	// An end is queued only for a process that registered its session (supervise.HoldsCapability),
	// so a resume that dies before it registers ends no session the lane saw launched.
	if stored.hasProcess && c.Locator == nil && stored.session != "" && supervise.HoldsCapability(stored.state) {
		event := workerevent.Event{Kind: workerevent.End, Issue: c.Issue, Role: string(c.Role), Session: stored.session}
		if err := queue(ctx, tx, event); err != nil {
			return fmt.Errorf("queue the end of %s: %w", c.Token, err)
		}
	}
	return nil
}

func (s *Store) queuePodReleased(ctx context.Context, tx pgx.Tx, rel PodRelease, mark int64) error {
	queue := s.workerEvents.Load()
	if queue == nil || len(rel.Claims) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `select role, session from issue_release_worker_sessions
		where issue_release_id = $1 and claim = any($2) order by claim`, mark, rel.Claims)
	if err != nil {
		return fmt.Errorf("read released sessions: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (workerevent.Event, error) {
		event := workerevent.Event{Kind: workerevent.Release, Issue: rel.Issue, Pod: rel.PodUID}
		err := row.Scan(&event.Role, &event.Session)
		return event, err
	})
	if err != nil {
		return fmt.Errorf("read released sessions: %w", err)
	}
	for _, event := range events {
		if err := (*queue)(ctx, tx, event); err != nil {
			return fmt.Errorf("queue released session: %w", err)
		}
	}
	return nil
}
