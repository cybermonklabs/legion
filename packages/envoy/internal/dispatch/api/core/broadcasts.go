package core

import (
	"cmp"
	"context"

	"errors"
	"fmt"
	"net/http"
	"slices"

	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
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

// WithoutHiddenTitles leaves out the title of each excluded session that r's caller may not see. A recovery keeps the
// titles as they were, since the caller of a repeat may see other sessions.
func (s *Server) WithoutHiddenTitles(r *http.Request, excluded []BroadcastExclusion) []BroadcastExclusion {
	var titled []string
	for _, item := range excluded {
		if item.Title != "" {
			titled = append(titled, item.SessionID)
		}
	}
	if len(titled) == 0 {
		return excluded
	}
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err == nil && !resolved {
		return excluded
	}
	var seen map[string]bool
	if err == nil {
		seen, err = s.ProjectVisibleSessions(r.Context(), s.Database(), titled, viewer)
	}
	if err != nil {
		s.Log().WarnContext(r.Context(), "dispatch: a broadcast's answer leaves without the titles of its excluded sessions, since it could not be read which agents its caller sees",
			append([]any{"operation", RouteName(r.Context())}, apirefusal.LogFields(err)...)...)
	}
	shown := slices.Clone(excluded)
	for index := range shown {
		if !seen[shown[index].SessionID] {
			shown[index].Title = ""
		}
	}
	return shown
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
