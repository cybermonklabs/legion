package catchup

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func AnswerFollowsListingForTest(s *Service, answer func(context.Context, string, func() (bus.StreamStatus, error)) (bus.StreamStatus, error)) func() {
	prior := s.hooks.followsListing
	s.hooks.followsListing = answer
	return func() { s.hooks.followsListing = prior }
}

func HoldFollowsClockForTest(s *Service) {
	s.follows.mu.Lock()
	defer s.follows.mu.Unlock()
	s.follows.clock = func() time.Duration { return 0 }
	s.follows.at = 0
}

func AdvanceFollowsClockForTest(s *Service, d time.Duration) {
	s.follows.mu.Lock()
	defer s.follows.mu.Unlock()
	at := s.follows.clock() + d
	s.follows.clock = func() time.Duration { return at }
}
