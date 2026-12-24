package catchup

import (
	"context"
	"time"
)

// SetRequestTimeForTest sets s's request_time, below the floor its settings allow, so a test holds
// a change past it within seconds; it must run before the requests it bounds.
func SetRequestTimeForTest(s *Service, requestTime time.Duration) {
	s.settings.RequestTime = requestTime
}

// InFlightStoresForTest is how many charged stores of s are in flight (sendChargedStore).
func InFlightStoresForTest(s *Service) int {
	s.refunds.mu.Lock()
	defer s.refunds.mu.Unlock()
	return s.refunds.inFlight
}

// ServeContextEndpointsForTest adds s's endpoints again on its answering connection, once
// StopContextEndpointsForTest has stopped them.
func ServeContextEndpointsForTest(ctx context.Context, s *Service) error {
	s.mu.Lock()
	answer := s.answer
	s.mu.Unlock()
	return s.serveEndpoints(ctx, answer)
}
