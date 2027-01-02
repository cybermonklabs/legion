package agentsession

func checkpoint(s State, e Checkpoint) State {
	s.Compacting = false
	s.Method = ""
	s.CoversTo = 0
	if e.CoversTo > s.Floor {
		s.Floor = e.CoversTo
	}
	var kept []Call
	for _, c := range s.Calls {
		if c.Status != Done || c.Closed > s.Floor {
			kept = append(kept, c)
		}
	}
	s.Calls = kept
	return s
}

func compactFailed(s State, e CompactFailed) (State, []Effect) {
	s.Compacting = false
	s.Method = ""
	s.CoversTo = 0
	if e.Stopping || e.Interrupted {
		return completeReadyStops(s)
	}
	code := CodeContextOverflow
	if e.HistoryRefused {
		code = CodeHistoryRefused
	}
	s, effects := stopTurn(s, code)
	s, more := completeReadyStops(s)
	return s, append(effects, more...)
}

func contextFull(s State, method string) (State, []Effect) {
	if s.Compacting {
		return s, nil
	}
	b, reason := CompactionBoundary(s)
	if reason != "" {
		return s, []Effect{CompactSkipped{Reason: reason}}
	}
	s.Compacting = true
	s.Method = method
	s.CoversTo = b
	return s, []Effect{Compact{Method: method, CoversTo: b}}
}

func CompactionBoundary(s State) (coversTo int64, reason string) {
	if workBlocked(s) {
		return 0, ReasonStopping
	}
	b := boundary(s)
	if b <= s.Floor || b > s.Seq || b > s.Shown || !validBoundary(s.Calls, b) {
		return 0, ReasonNothingToCompact
	}
	return b, ""
}

func splits(c Call, b int64) bool {
	return c.Opened <= b && (c.Status != Done || b < c.Closed)
}

func validBoundary(calls []Call, b int64) bool {
	for _, c := range calls {
		if splits(c, b) {
			return false
		}
	}
	return true
}

func unanswered(s State) int64 {
	if !s.Calling {
		return 0
	}
	held := s.Joined
	if s.Step <= 1 {
		held = concatInts(s.Started, s.Joined)
	}
	oldest := int64(0)
	for _, q := range held {
		if oldest == 0 || q < oldest {
			oldest = q
		}
	}
	return oldest
}

func boundary(s State) int64 {
	b := min(s.Seq, s.Shown)
	if q := unanswered(s); q > 0 && q-1 < b {
		b = q - 1
	}
	for range len(s.Calls) + 1 {
		next := b
		for _, c := range s.Calls {
			if splits(c, next) {
				next = c.Opened - 1
			}
		}
		if next == b {
			break
		}
		b = next
	}
	return b
}
