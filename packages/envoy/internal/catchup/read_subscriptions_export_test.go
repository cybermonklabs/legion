package catchup

import "github.com/sjawhar/envoy/listenerwire"

// QueueGroup is the queue group of every endpoint and every stored-read subscription of every
// replica (queueGroup).
const QueueGroup = queueGroup

// StoredReadRefusalForTest is s's refusal of a stored read of kind for reason (storedReadRefusal).
func StoredReadRefusalForTest(s *Service, kind, reason string) *listenerwire.CatchupRefusal {
	return s.storedReadRefusal(listenerwire.CatchupStoredReadKind(kind), storedReadRefusalReason(reason))
}

// StoredReadInFlightForTest reports whether s holds context's stored-read admission.
func StoredReadInFlightForTest(s *Service, context string) bool {
	s.slots.mu.Lock()
	defer s.slots.mu.Unlock()
	_, held := s.admission.inFlight[context]
	return held
}
