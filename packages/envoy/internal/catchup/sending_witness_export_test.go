package catchup

import "context"

// WitnessSendingAttemptForTest runs one witness attempt of s for a sending connection named
// connection, with its attempt number, as the dialer runs each before the connection is usable.
func WitnessSendingAttemptForTest(ctx context.Context, s *Service, connection string, attempt uint64) error {
	c := &sendingConn{s: s, connection: connection, done: make(chan struct{})}
	_, err := c.witnessAttempt(ctx, attempt)
	return err
}

// HubCheckHoldsForTest reports whether s's hub check passed when it last read its servers.
func HubCheckHoldsForTest(s *Service) bool { return s.causeHolds(servingHubCheck) }

// ForgetHubVerdictForTest has s's next hub check read its servers again, as a connection event does.
func ForgetHubVerdictForTest(s *Service) {
	s.hub.turn <- struct{}{}
	s.hub.gate = nil
	<-s.hub.turn
}

// FailRecordFormForTest has s stop as it does at a confirmation record of a form it does not know.
func FailRecordFormForTest(s *Service) {
	s.setServing(servingRecordForm, false, "a test fails the record form")
}

// MayStoreForTest asks s's store gate.
func MayStoreForTest(ctx context.Context, s *Service) bool { return s.mayStore(ctx) }

// ConfirmationReadsForTest is the sequence of each copy whose read s's confirmation writer keeps.
func ConfirmationReadsForTest(s *Service) []uint64 {
	s.confirmation.mu.Lock()
	defer s.confirmation.mu.Unlock()
	var seqs []uint64
	for _, read := range s.confirmation.state.reads {
		seqs = append(seqs, read.seq)
	}
	return seqs
}
