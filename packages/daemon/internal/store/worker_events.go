package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// PublishWorkerEvents turns the worker events of claim writes on. Every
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
