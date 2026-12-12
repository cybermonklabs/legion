package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type workerPublicationState struct {
	project string
	queue   func(context.Context, pgx.Tx, supervise.WorkerEvent) error
	wake    func()
}

func (s *Store) PublishWorkerEvents(project string, queue func(context.Context, pgx.Tx, supervise.WorkerEvent) error, wake func()) {
	if wake == nil {
		wake = func() {}
	}
	s.workerEvents.Store(&workerPublicationState{project: project, queue: queue, wake: wake})
}

func (s *Store) queuesWorker(c supervise.Claim) *workerPublicationState {
	publication := s.workerEvents.Load()
	if publication == nil || c.Issue == "" || !claim.KeyOfProject(publication.project, c.Issue) {
		return nil
	}
	return publication
}

func (s *Store) queuePodReleased(ctx context.Context, tx pgx.Tx, rel PodRelease) error {
	publication := s.workerEvents.Load()
	if publication == nil || len(rel.Claims) == 0 || !claim.KeyOfProject(publication.project, rel.Issue) {
		return nil
	}
	rows, err := tx.Query(ctx, `select entry.value->>'role', entry.value->>'session'
		from issue_releases release, jsonb_each(release.worker_sessions) entry
		where release.id = $1 and entry.key = any($2) order by entry.key`, rel.Release, rel.Claims)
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
