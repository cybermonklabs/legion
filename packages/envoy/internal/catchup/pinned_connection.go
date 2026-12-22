package catchup

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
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
		client, err := s.dialPinned(ctx)
		if err != nil {
			return
		}
		keepCtx, cancel := serviceboot.FromStop(context.WithoutCancel(ctx), s.stop)
		defer cancel()
		close(first)
		s.keepPinned(keepCtx, client)
	}()
	select {
	case <-first:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) dialPinned(ctx context.Context) (*bus.Client, error) {
	urls := s.settings.NATSURLs
	if s.hooks.pinnedURLs != nil {
		urls = s.hooks.pinnedURLs
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if s.stopped() {
			return nil, context.Canceled
		}
		// Each write of this client is a conditional write that names its stream, which judges the
		// subject, so deployed stream subjects have no use here.
		client, err := s.connect(urls, ServiceName+"-pinned", StoreCredentialsFileSetting, s.settings.StoreCredentialsFile, bus.WithoutReconnect(), bus.WithoutStreamSubjects())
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
				return nil, ended
			}
			return client, nil
		}
		if ctx.Err() != nil || s.stopped() {
			return nil, context.Canceled
		}
		s.logger.Warn("catch-up waits for the pinned connection to NATS", "error", err)
		wait := time.NewTimer(storeRetryWait)
		select {
		case <-wait.C:
		case <-ctx.Done():
			wait.Stop()
			return nil, ctx.Err()
		}
	}
}

func (s *Service) keepPinned(ctx context.Context, client *bus.Client) {
	for {
		changed := client.ConnectionChanged()
		if client.Connected() {
			select {
			case <-changed:
				continue
			case <-ctx.Done():
				return
			}
		}
		s.mu.Lock()
		if s.pinnedClient == client {
			s.pinnedClient = nil
		}
		s.mu.Unlock()
		client.Close()
		replacement, err := s.dialPinned(ctx)
		if err != nil {
			return
		}
		client = replacement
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
