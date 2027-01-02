package agentsession

import "slices"

func callModel(s State) (State, []Effect) {
	if workBlocked(s) {
		return s, nil
	}
	s.Step++
	s.Calling = true
	s.Joined = concatInts(s.Joined, s.Waiting)
	s.Waiting = nil
	return s, []Effect{CallModel{Turn: s.Turn, Step: s.Step}}
}

func reply(s State, e Reply, reuseCalls bool) (State, []Effect) {
	if s.Phase != Running || !s.Calling || e.Turn != s.Turn || e.Step != s.Step {
		return s, nil
	}
	s.Calling = false
	if e.Fault == FaultStepLimit {
		return endTurn(s, CodeStepLimit)
	}
	seen := 0
	if e.Answered() && e.RequestSeq > 0 {
		for seen < len(s.Waiting) && s.Waiting[seen] <= e.RequestSeq {
			seen++
		}
	}
	if seen > 0 {
		s.Taken = slices.Concat(s.Taken, s.Joined, s.Waiting[:seen])
		s.Waiting = s.Waiting[seen:]
		if len(s.Waiting) == 0 {
			s.Waiting = nil
		}
	} else {
		s.Taken = concatInts(s.Taken, s.Joined)
	}
	s.Joined = nil
	if e.Answered() {
		s.Shown = max(s.Shown, e.RequestSeq)
	}
	if e.Fault != FaultNone {
		return endTurn(s, e.Fault.Code())
	}
	if workBlocked(s) || s.Cancel != CancelNone {
		return afterClose(s)
	}
	calls, plans := s.Calls, []Effect(nil)
	for _, tc := range e.Calls {
		if known(calls, tc.ID) {
			continue
		}
		calls = appendCall(calls, reuseCalls, Call{ID: tc.ID, Placement: tc.Placement, Turn: s.Turn, Status: Planning, Opened: e.Seq})
		plans = append(plans, PlanTool{Call: tc.ID, Placement: tc.Placement})
	}
	if plans != nil {
		s.Calls = calls
		return s, plans
	}
	if !e.Final || len(s.Waiting) > 0 {
		return callModel(s)
	}
	return endTurn(s, CodeDone)
}
