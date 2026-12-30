package cistore

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
)

const directReadsAtOnce = 4

type directReads struct {
	slots chan struct{}

	mu    sync.Mutex
	round *directRound
}

type directRound struct {
	running sync.WaitGroup
	awaited bool

	reads, found, failed int
}

func (s *Store) headsOfCommit(ctx context.Context, owner, repo, sha string) ([]contracts.CIHead, error) {
	if s.watcher.Following() {
		return s.heldHeads(owner, repo, sha), nil
	}
	round := s.joinDirectRound()
	defer round.running.Done()
	heads, err := s.headsOnLeader(ctx, owner, repo, sha)
	s.direct.mu.Lock()
	round.reads++
	if err != nil {
		round.failed++
	} else if len(heads) > 0 {
		round.found++
	}
	s.direct.mu.Unlock()
	return heads, err
}

func (s *Store) headsOnLeader(ctx context.Context, owner, repo, sha string) ([]contracts.CIHead, error) {
	ctx, cancel := s.clock.WithTimeout(ctx, RecordWait)
	defer cancel()
	select {
	case s.direct.slots <- struct{}{}:
		defer func() { <-s.direct.slots }()
	case <-ctx.Done():
		return nil, fmt.Errorf("cistore: %d other events were asking the store for the records of their commits: %w", directReadsAtOnce, ctx.Err())
	}
	heads, err := s.recordsOnLeader(ctx, owner, repo, sha)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(heads, headOrder)
	return heads, nil
}

func (s *Store) joinDirectRound() *directRound {
	s.direct.mu.Lock()
	defer s.direct.mu.Unlock()
	if s.direct.round == nil {
		s.direct.round = &directRound{}
	}
	round := s.direct.round
	round.running.Add(1)
	if !round.awaited {
		round.awaited = true
		go s.logDirectRound(round)
	}
	return round
}

func (s *Store) logDirectRound(round *directRound) {
	err := s.watcher.WaitFollowing(context.Background())
	s.direct.mu.Lock()
	if err != nil {
		round.awaited = false
		s.direct.mu.Unlock()
		return
	}
	s.direct.round = nil
	s.direct.mu.Unlock()
	round.running.Wait()
	s.logger.Info("ci store asked in place of a copy that did not follow it",
		slog.Int("reads", round.reads), slog.Int("found", round.found), slog.Int("failed", round.failed))
}
