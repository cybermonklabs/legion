package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workerevent"
)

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
	if endsStoredProcess(c, stored) && stored.session != "" && supervise.HoldsCapability(stored.state) {
		event := workerevent.Event{Kind: workerevent.End, Issue: c.Issue, Role: string(stored.role), Session: stored.session}
		if err := queue(ctx, tx, event); err != nil {
			return fmt.Errorf("queue the end of %s: %w", c.Token, err)
		}
	}
	return nil
}

func endsStoredProcess(c supervise.Claim, stored storedClaim) bool {
	if c.Locator == nil {
		return stored.hasProcess
	}
	return supervise.RunsNothingState(c.State) && !c.ProcessEndedAt().IsZero() &&
		c.Generation == stored.generation && c.Locator.Incarnation == stored.incarnation
}

func staleProcessEnd(c supervise.Claim, stored storedClaim) bool {
	if c.Locator == nil {
		return c.Generation < stored.generation
	}
	return !c.ProcessEndedAt().IsZero() &&
		(c.Generation < stored.generation || c.Generation == stored.generation && stored.hasProcess &&
			c.Locator.Incarnation != stored.incarnation)
}
