package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type workerPublication struct {
	project string
	queue   func(context.Context, pgx.Tx, supervise.WorkerEvent) error
	wake    func()
}

func (s *Store) PublishWorkerEvents(project string, queue func(context.Context, pgx.Tx, supervise.WorkerEvent) error, wake func()) {
	if wake == nil {
		wake = func() {}
	}
	s.workerEvents.Store(&workerPublication{project: project, queue: queue, wake: wake})
}

func (s *Store) queuesWorker(c supervise.Claim) *workerPublication {
	publication := s.workerEvents.Load()
	if publication == nil || c.Issue == "" || !claim.KeyOfProject(publication.project, c.Issue) {
		return nil
	}
	return publication
}

func queueClaimWorker(ctx context.Context, tx pgx.Tx, worker *workerPublication, c supervise.Claim, stored storedClaim) error {
	if c.Released() && c.Session != "" {
		_, err := tx.Exec(ctx, `update issue_releases set worker_sessions = worker_sessions ||
			jsonb_build_object($3::text, jsonb_build_object('role', $4::text, 'session', $5::text))
			where project = $1 and issue = $2 and not (worker_sessions ? $3::text)`,
			c.Project, c.Issue, string(c.Token), string(c.Role), c.Session)
		if err != nil {
			return fmt.Errorf("snapshot the released session of %s: %w", c.Token, err)
		}
	}
	if (stored.state == supervise.StateLaunching || stored.state == supervise.StateShimConnected) &&
		c.State == supervise.StateRegistered && c.Session != "" && c.SessionRun.WorkerRelease != "" {
		start := "fresh"
		if stored.session != "" {
			start = "resume"
		}
		event := supervise.WorkerEvent{Kind: "launch", Issue: c.Issue, Role: string(c.Role), Session: c.Session,
			Model: c.SessionRun.WorkerModel, Release: c.SessionRun.WorkerRelease, Image: c.SessionRun.WorkerImage,
			Start: start, Resumes: stored.session}
		if err := worker.queue(ctx, tx, event); err != nil {
			return fmt.Errorf("queue the launch of %s: %w", c.Token, err)
		}
		OnCommit(ctx, worker.wake)
	}
	if stored.hasProcess && c.Locator == nil && stored.session != "" {
		event := supervise.WorkerEvent{Kind: "end", Issue: c.Issue, Role: string(c.Role), Session: stored.session}
		if err := worker.queue(ctx, tx, event); err != nil {
			return fmt.Errorf("queue the end of %s: %w", c.Token, err)
		}
		OnCommit(ctx, worker.wake)
	}
	return nil
}

func (s *Store) queuePodReleased(ctx context.Context, tx pgx.Tx, rel PodRelease, mark int64) error {
	publication := s.workerEvents.Load()
	if publication == nil || len(rel.Claims) == 0 || !claim.KeyOfProject(publication.project, rel.Issue) {
		return nil
	}
	rows, err := tx.Query(ctx, `select entry.value->>'role', entry.value->>'session'
		from issue_releases release, jsonb_each(release.worker_sessions) entry
		where release.id = $1 and entry.key = any($2) order by entry.key`, mark, rel.Claims)
	if err != nil {
		return fmt.Errorf("read released sessions: %w", err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (supervise.WorkerEvent, error) {
		event := supervise.WorkerEvent{Kind: "release", Issue: rel.Issue, Pod: rel.PodUID}
		err := row.Scan(&event.Role, &event.Session)
		return event, err
	})
	if err != nil {
		return fmt.Errorf("read released sessions: %w", err)
	}
	for _, event := range events {
		if err := publication.queue(ctx, tx, event); err != nil {
			return fmt.Errorf("queue released session: %w", err)
		}
	}
	if len(events) > 0 {
		OnCommit(ctx, publication.wake)
	}
	return nil
}
