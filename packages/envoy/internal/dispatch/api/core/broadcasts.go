package core

import (
	"cmp"
	"context"

	"errors"
	"fmt"

	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
)

const broadcastResolveConcurrency = contracts.MaxBroadcastRecipients

const broadcastResolveTimeout = 5 * time.Second

func (s *Server) broadcastResolveAllowance() time.Duration {
	return cmp.Or(s.BroadcastResolveBudget, broadcastResolveTimeout)
}

type BroadcastExclusion struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Reason    string `json:"reason"`
}

type BroadcastRecovery struct {
	BroadcastID string               `json:"broadcast_id"`
	Excluded    []BroadcastExclusion `json:"excluded"`
}

func (s *Server) ResolveBroadcastSessions(
	ctx context.Context, requested []string,
) (map[string]dispatchenvoy.Session, error) {
	budget := s.broadcastResolveAllowance()
	ctx, cancel := s.Clock().WithTimeout(ctx, budget)
	defer cancel()
	var mu sync.Mutex
	live := make(map[string]dispatchenvoy.Session, len(requested))
	decided := 0
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(broadcastResolveConcurrency)
	for _, sessionID := range requested {
		if groupCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			session, err := s.Deps.Envoy.SessionIncludingStopped(groupCtx, sessionID)
			if err != nil && !errors.Is(err, dispatchenvoy.ErrNotFound) {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			decided++
			if err == nil {
				live[sessionID] = session
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	if decided != len(requested) {
		return nil, fmt.Errorf(
			"%w: decided %d of %d selected sessions within the %s resolution budget (%v)",
			dispatchenvoy.ErrUnavailable, decided, len(requested), budget, ctx.Err(),
		)
	}
	return live, nil
}
