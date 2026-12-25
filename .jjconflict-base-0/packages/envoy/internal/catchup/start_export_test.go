package catchup

import "github.com/sjawhar/envoy/internal/bus"

// StartCheckEvery is how often a waiting replica's start check reads every fact again, and
// DispatchHealthWait how long one read of Dispatch's /healthz waits for its answer.
const (
	StartCheckEvery    = startCheckEvery
	DispatchHealthWait = dispatchHealthWait
)

// FactDispatchStep, FactFanoutOwnership and FactBucketRecovery are the facts a waiting replica's
// start-check lines name in their fact attribute.
const (
	FactDispatchStep    = factDispatchStep
	FactFanoutOwnership = factFanoutOwnership
	FactBucketRecovery  = factBucketRecovery
)

// StoreClientForTest is s's storage client, nil before Start dials it.
func StoreClientForTest(s *Service) *bus.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store
}
