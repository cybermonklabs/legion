package catchup

import (
	"context"
	"fmt"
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
		client, presented, err := s.dialPinned(ctx, nil)
		if err != nil {
			return
		}
		keepCtx, cancel := serviceboot.FromStop(context.WithoutCancel(ctx), s.pinnedStop)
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

type connectionEvents interface {
	Connected() bool
	ConnectionChanged() <-chan struct{}
}

func storageAcross(pinned, store connectionEvents) (kept func() bool, cause string) {
	changed := store.ConnectionChanged()
	switch {
	case !pinned.Connected():
		return nil, pinnedEndConnection
	case !store.Connected():
		return nil, pinnedEndStorageChanged
	}
	return func() bool { return store.Connected() && !happened(changed) }, ""
}

// dialPinned dials the pinned connection until one stands, and installs it. kept, nil for any dial
// but one after a planned end, reports whether the storage connection has stood since that end
// (storageAcross): only then does the confirmation's writer keep its reads. Any other dial starts the
// writer again just before the install, since the replacement is the first pinned connection after a
// writer hold, however short, and until the hold ended the storage connection too, the replica's
// follower of the copies went on reading them there.
func (s *Service) dialPinned(ctx context.Context, kept func() bool) (*bus.Client, func() string, error) {
	urls := s.settings.NATSURLs
	if s.hooks.pinnedURLs != nil {
		urls = s.hooks.pinnedURLs
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if s.pinnedEnded() {
			return nil, nil, context.Canceled
		}
		client, presented, err := s.connectPinned(urls)
		if err == nil {
			if kept == nil {
				s.restartConfirmation()
			} else if !kept() {
				s.confirmationPinnedEnded(pinnedEndStorageChanged)
			}
			s.mu.Lock()
			ended := ctx.Err()
			if ended == nil && s.pinnedEnded() {
				ended = context.Canceled
			}
			if ended == nil {
				client.ShareOpenBatches(s.store)
				s.pinnedClient = client
			}
			s.mu.Unlock()
			if ended != nil {
				client.Close()
				return nil, nil, ended
			}
			return client, presented, nil
		}
		if bus.AuthorizationRefused(err) {
			s.confirmationPinnedEnded(pinnedEndAuthRefused)
		}
		if ctx.Err() != nil || s.pinnedEnded() {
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

// connectPinned dials the pinned connection once the token file holds a token whose end
// (pinnedEnd) is still to come, since a connection made with any other could not end before its
// token lapses. After a planned end that is a later token than the ended connection presented,
// which the kubelet may write only after that end: until it does, dialPinned reads the file again
// at each storeRetryWait and the pin stays unavailable.
func (s *Service) connectPinned(urls []string) (*bus.Client, func() string, error) {
	token, err := natscred.ServiceFile(s.settings.NATSTokenFile, NATSTokenFileSetting).Read()
	if err != nil {
		return nil, nil, err
	}
	end, err := s.pinnedEnd(token)
	if err != nil {
		return nil, nil, err
	}
	if !time.Now().Before(end) {
		return nil, nil, fmt.Errorf("%s holds a token whose pinned connection would end at %s, which has passed: catch-up waits for the file to hold a later token", NATSTokenFileSetting, end.UTC().Format(time.RFC3339))
	}
	// Each write of this client is a conditional write that names its stream, which judges the
	// subject, so deployed stream subjects have no use here.
	return s.connectPresenting(urls, ServiceName+"-pinned", IdentityStore, bus.WithoutReconnect(), bus.WithoutStreamSubjects())
}

// pinnedRenewLead is how long before its token's expiry the replica ends its pinned connection:
// after the storage client's keeper has moved to the later token, natscred.ServiceRenewBefore
// before that expiry, so the storage connection that a planned redial keeps the writer's reads
// across began before the planned end (dialPinned), and after the kubelet, which writes the later
// token once the token is 80% through its life, has written it, so the pin does not wait for it.
const pinnedRenewLead = 8 * time.Minute

// pinnedEnd is when a pinned connection that presented token ends: pinnedRenewBefore before the
// token's expiry, read as natscred's Keeper reads it, since a pinned connection runs no keeper and
// the server would otherwise end it at that expiry with a write in flight.
func (s *Service) pinnedEnd(token string) (time.Time, error) {
	expiry, err := natscred.Expiry(token)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s holds a token whose expiry cannot be read: %w", NATSTokenFileSetting, err)
	}
	return expiry.Add(-s.pinnedRenewBefore), nil
}

// keepPinned replaces client, the pinned client, with a client of its own dial each time it ends:
// when its connection drops, and at its end (pinnedEnd). Each end's cause goes to the confirmation's
// writer (confirmationPinnedEnded); across a planned end the writer keeps its reads only while the
// storage connection stands from that end until the replacement is installed (storageAcross). A
// writer hold ends every connection of the replica, so one before the planned end shows in client,
// which never reconnects, and one after it in the storage client, whose connected flag falls before
// its connection event. The hub check runs once the ended client leaves it and once the new dial
// stands, so the new connection is checked whatever server it reaches (checkHub). It returns once
// ctx ends, leaving the client to Stop.
func (s *Service) keepPinned(ctx context.Context, client *bus.Client, presented func() string) {
	for {
		cause := s.pinnedStands(ctx, client, presented())
		if cause == "" {
			return
		}
		s.confirmationPinnedEnded(cause)
		var kept func() bool
		if cause == pinnedEndPlanned {
			s.mu.Lock()
			store := s.store
			s.mu.Unlock()
			var lost string
			if kept, lost = storageAcross(client, store); kept == nil {
				s.confirmationPinnedEnded(lost)
			}
		}
		s.mu.Lock()
		if s.pinnedClient == client {
			s.pinnedClient = nil
		}
		if cause == pinnedEndPlanned {
			s.pinnedPlanned = client
		}
		s.mu.Unlock()
		client.Close()
		s.checkHub(ctx)
		replacement, replacementPresented, err := s.dialPinned(ctx, kept)
		if err != nil {
			return
		}
		s.checkHub(ctx)
		client, presented = replacement, replacementPresented
	}
}

// pinnedStands waits while client stands, and answers the cause of its end, "" where ctx ended
// first: its connection drops (pinnedEndConnection), or the end of token, the token it presented,
// comes (pinnedEndPlanned). connectPinned dials only with a token whose end is to come and whose
// expiry it read; a token that the file took between that read and the CONNECT and whose expiry
// cannot be read has no end to wait for, so its connection ends at once, as no planned end.
func (s *Service) pinnedStands(ctx context.Context, client *bus.Client, token string) string {
	end, err := s.pinnedEnd(token)
	if err != nil {
		return pinnedEndUnreadableToken
	}
	due := time.NewTimer(time.Until(end))
	defer due.Stop()
	for {
		changed := client.ConnectionChanged()
		if !client.Connected() {
			return pinnedEndConnection
		}
		select {
		case <-changed:
		case <-due.C:
			return pinnedEndPlanned
		case <-ctx.Done():
			return ""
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

func (s *Service) pinnedEnded() bool {
	select {
	case <-s.pinnedStop:
		return true
	default:
		return false
	}
}

func (s *Service) endPinned() *bus.Client {
	s.pinnedStopOnce.Do(func() { close(s.pinnedStop) })
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pinnedClient
}
