package core

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// ReadLegionBoard reads what a project's board shows from content, which is the request pool for a live view of a reader who does not see
// every row, and the system pool for a route. What decides about a card, and about its column, is read as the tables' owner in both.
func (s *Server) ReadLegionBoard(ctx context.Context, content *store.Pool, project string, visible []string, now time.Time) (*legionBoardPopulation, error) {
	pool := s.Deps.Store.Pool
	started := time.Now()
	private, err := readLegionBoardSetting(ctx, pool, project)
	if err != nil {
		return nil, err
	}
	population := &legionBoardPopulation{
		Project: project, Private: private, Issues: map[string]*legionBoardIssue{}, Parents: map[string]string{},
	}
	setting := time.Since(started)
	acquiring := func() time.Duration {
		if content == pool {
			return pool.Stat().AcquireDuration()
		}
		return pool.Stat().AcquireDuration() + content.Stat().AcquireDuration()
	}
	acquired := acquiring()
	var recorded, listed time.Duration
	if err := poolguard.ReadSideBySide(ctx,
		func(ctx context.Context) error {
			reading := time.Now()
			err := population.ReadRecorded(ctx, content)
			recorded = time.Since(reading)
			return err
		},
		func(ctx context.Context) error {
			reading := time.Now()
			err := population.ReadIssues(ctx, content)
			listed = time.Since(reading)
			return err
		},
	); err != nil {
		return nil, err
	}
	ctx = WithHeldViewer(ctx, population.Reader)
	describing := time.Now()
	described, err := population.Describe(ctx, content)
	if err != nil {
		return nil, err
	}
	if content.IsRequest() {
		if err := population.ResolvePriorities(ctx, pool, described); err != nil {
			return nil, err
		}
	}
	if err := population.HidePrioritySources(ctx, pool); err != nil {
		return nil, err
	}
	population.Times.Priority = time.Since(describing)
	placing := time.Now()
	if err := population.ReadPhaseWork(ctx, pool); err != nil {
		return nil, err
	}
	population.Cards = population.PlaceCards()
	population.Times.Cards = setting + max(recorded, listed) + time.Since(placing)
	population.Times.Wait = acquiring() - acquired
	reading := time.Now()
	population.ReadTelemetry(ctx, s.Telemetry, visible, now)
	population.Times.Telemetry = time.Since(reading)
	return population, nil
}
