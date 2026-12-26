package catchup

import (
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

func PinnedForTest(s *Service) (*bus.Client, error) { return s.pinned() }

func PinnedClientForTest(s *Service) *bus.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pinnedClient
}

func PinnedWatcherForTest(s *Service) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pinnedWatching
}

func PinnedRefusalCodeForTest(err error) listenerwire.CatchupRefusalCode {
	var refused *refusedError
	if errors.As(err, &refused) {
		return refused.refusal.Code
	}
	return ""
}
