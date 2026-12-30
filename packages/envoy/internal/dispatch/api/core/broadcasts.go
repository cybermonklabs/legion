package core

import (
	"cmp"
	"context"

	"errors"
	"fmt"

	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
)

const broadcastResolveConcurrency = 8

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
	readFailure := func(err error) error {
		if ctx.Err() == nil {
			return err
		}
		return fmt.Errorf("%w: selected sessions were not resolved within %s: %w", dispatchenvoy.ErrUnavailable, budget, err)
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, readFailure(err)
	}
	visible, _, err := SessionRows(ctx, s.Deps.Store.Pool, requested, viewer)
	if err != nil {
		return nil, readFailure(err)
	}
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
			if !visible[sessionID] {
				mu.Lock()
				decided++
				mu.Unlock()
				return nil
			}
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
	titles, err := s.VisibleSessionTitles(ctx, requested)
	if err != nil {
		return nil, readFailure(err)
	}
	for id, title := range titles {
		if session, held := live[id]; held {
			session.Title = title
			live[id] = session
		}
	}
	for _, sessionID := range requested {
		if session, titled := live[sessionID]; titled && session.Title != "" {
			NoteRefusalItem(ctx, RefusalItem{Table: "session_titles", ID: sessionID})
		}
	}
	return live, nil
}
