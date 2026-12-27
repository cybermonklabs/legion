package catchup

// TextsContextsHeld is how many contexts s's texts admission holds an entry for, once it has
// forgotten at s's clock each context whose bucket is full again, as each admission does first.
func TextsContextsHeld(s *Service) int {
	a := &s.texts
	a.mu.Lock()
	defer a.mu.Unlock()
	a.forget(s.now())
	return len(a.contexts)
}

// TextsInFlightForTest is how many contexts have a texts request in flight on s.
func TextsInFlightForTest(s *Service) int {
	a := &s.texts
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, e := range a.contexts {
		if e.inFlight {
			n++
		}
	}
	return n
}
