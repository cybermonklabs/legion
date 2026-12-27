package catchup

// TextsInFlightForTest reports whether s holds a texts request of session sid's context cid.
func TextsInFlightForTest(s *Service, sid, cid string) bool {
	s.texts.mu.Lock()
	defer s.texts.mu.Unlock()
	return s.texts.contexts[sid+"."+cid].inFlight
}

// TextsContextsHeld is how many contexts s's texts admission holds an entry for, once it has
// forgotten at s's clock each context whose bucket is full again, as each admission does first.
func TextsContextsHeld(s *Service) int {
	a := &s.texts
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forget(s.now())
	return len(a.contexts)
}
