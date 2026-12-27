package catchup

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

func AnswerFollowsListingForTest(s *Service, answer func(context.Context, string, func() (bus.StreamStatus, error)) (bus.StreamStatus, error)) func() {
	prior := s.hooks.followsListing
	s.hooks.followsListing = answer
	return func() { s.hooks.followsListing = prior }
}

// HoldFollowsClockForTest holds still the time s's followers limiter stamps its takes with, so no
// token refills until AdvanceFollowsClockForTest moves it.
func HoldFollowsClockForTest(s *Service) {
	s.follows.mu.Lock()
	defer s.follows.mu.Unlock()
	at := time.Now()
	s.follows.now = func() time.Time { return at }
}

// AdvanceFollowsClockForTest moves the held time of s's followers limiter on by d.
func AdvanceFollowsClockForTest(s *Service, d time.Duration) {
	s.follows.mu.Lock()
	defer s.follows.mu.Unlock()
	at := s.follows.now().Add(d)
	s.follows.now = func() time.Time { return at }
}

// FollowsTopicInFlightForTest reports whether s holds a followers read of request's topic in flight.
func FollowsTopicInFlightForTest(s *Service, request listenerwire.CatchupDispatchFollowsRequest) bool {
	topic, _ := contracts.TopicOfForms(request.Forms)
	s.follows.mu.Lock()
	defer s.follows.mu.Unlock()
	return s.follows.active[topic]
}

// FollowsInFlightForTest is how many topics hold a followers read in flight on s.
func FollowsInFlightForTest(s *Service) int {
	s.follows.mu.Lock()
	defer s.follows.mu.Unlock()
	return len(s.follows.active)
}
