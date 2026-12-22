package catchup

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
)

func (s *Service) startPinned(ctx context.Context) error {
	s.report(listenerwire.HealthStarting, "waiting for the pinned connection to NATS")
	first := make(chan struct{})
	watching := make(chan struct{})
	s.mu.Lock()
	s.pinnedWatching = watching
	s.mu.Unlock()
	go func() {
		defer close(watching)
		client, presented, err := s.dialPinned(ctx)
		if err != nil {
			return
		}
		keepCtx, cancel := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
		defer cancel()
		close(first)
		s.keepPinned(keepCtx, client, presented)
	}()
	select {
	case <-first:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) dialPinned(ctx context.Context) (*bus.Client, func() string, error) {
	urls := s.settings.NATSURLs
	if s.hooks.pinnedURLs != nil {
		urls = s.hooks.pinnedURLs
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if s.stopped() {
			return nil, nil, context.Canceled
		}
		// Each write of this client is a conditional write that names its stream, which judges the
		// subject, so deployed stream subjects have no use here.
		client, presented, err := s.connectPresenting(urls, ServiceName+"-pinned", IdentityStore, bus.WithoutReconnect(), bus.WithoutStreamSubjects())
		if err == nil {
			s.mu.Lock()
			ended := ctx.Err()
			if ended == nil && s.stopping {
				ended = context.Canceled
			}
			if ended == nil {
				s.pinnedClient = client
			}
			s.mu.Unlock()
			if ended != nil {
				client.Close()
				return nil, nil, ended
			}
			return client, presented, nil
		}
		if ctx.Err() != nil || s.stopped() {
			return nil, nil, context.Canceled
		}
		s.logger.Warn("catch-up waits for the pinned connection to NATS", "error", err)
		wait := time.NewTimer(storeRetryWait)
		select {
		case <-wait.C:
		case <-ctx.Done():
			wait.Stop()
			return nil, nil, ctx.Err()
		}
	}
}

// keepPinned replaces client, the pinned client, with a client of its own dial each time it ends:
// when its connection drops, and pinnedRenewBefore before the token it presented lapses, since a
// pinned connection runs no keeper and the server would otherwise end it at that expiry with a
// write in flight. It returns once ctx ends, leaving the client to Stop.
func (s *Service) keepPinned(ctx context.Context, client *bus.Client, presented func() string) {
	for {
		if !s.pinnedStands(ctx, client, presented()) {
			return
		}
		s.mu.Lock()
		if s.pinnedClient == client {
			s.pinnedClient = nil
		}
		s.mu.Unlock()
		client.Close()
		replacement, replacementPresented, err := s.dialPinned(ctx)
		if err != nil {
			return
		}
		client, presented = replacement, replacementPresented
	}
}

// pinnedStands waits while client stands, and reports whether it ended before ctx did: its
// connection drops, or the moment pinnedRenewBefore before the expiry of token, the token it
// presented, read as natscred's Keeper reads it, comes. A token already within that lead when its
// connection was made is the newest the replica could read, so its connection stands until the
// server ends it: ending it at once would dial again with that same token.
func (s *Service) pinnedStands(ctx context.Context, client *bus.Client, token string) bool {
	var due <-chan time.Time
	if expiry, err := natscred.Expiry(token); err == nil {
		if wait := time.Until(expiry.Add(-s.pinnedRenewBefore)); wait > 0 {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			due = timer.C
		}
	}
	for {
		changed := client.ConnectionChanged()
		if !client.Connected() {
			return true
		}
		select {
		case <-changed:
		case <-due:
			return true
		case <-ctx.Done():
			return false
		}
	}
}

func (s *Service) pinned() (*bus.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopping && s.pinnedClient != nil && s.pinnedClient.Connected() {
		return s.pinnedClient, nil
	}
	return nil, refusedWith(listenerwire.CatchupRefusalUnavailable)
}
