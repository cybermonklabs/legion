package agentsession

import "slices"

func recovered(s State, e Recovered) (State, []Effect) {
	calls := make([]Call, len(s.Calls))
	copy(calls, s.Calls)
	var callEffects []Effect
	for i, c := range calls {
		found := containsID(e.Live, c.ID) || containsID(e.Exited, c.ID)
		switch c.Status {
		case Planning:
			callEffects = append(callEffects, PlanTool{Call: c.ID, Placement: c.Placement})
		case Planned, Started:
			switch {
			case found:
				calls[i].Status = Started
				callEffects = append(callEffects, Attach{Call: c.ID})
				if s.Cancel != CancelNone {
					callEffects = append(callEffects, KillTool{Call: c.ID})
				}
			case c.Status == Started:
				calls[i].Status = Marking
				callEffects = append(callEffects, MarkMayHaveRun{Call: c.ID})
			case !workBlocked(s) && s.Cancel == CancelNone && mayRun(s.Calls, c.ID):
				callEffects = append(callEffects, RunTool{Call: c.ID})
			}
		case Marking:
			callEffects = append(callEffects, MarkMayHaveRun{Call: c.ID})
		}
	}
	if len(calls) == 0 {
		calls = nil
	}
	q := unanswered(s)
	keep := s.Compacting && s.Floor < s.CoversTo && s.CoversTo <= s.Seq && s.CoversTo <= s.Shown &&
		(q == 0 || s.CoversTo < q) && validBoundary(s.Calls, s.CoversTo)
	s.Calls = calls
	var effects []Effect
	if s.Phase == Starting {
		effects = append(effects, StartTurn{Turn: s.Turn, Inputs: s.Started})
	}
	if s.Cancel == Cancelling {
		effects = append(effects, ApplyCancel{Turn: s.Turn, Kill: killList(calls), Code: s.Code})
	}
	effects = append(effects, callEffects...)
	switch {
	case s.Phase == Running && s.Calling && !workBlocked(s):
		effects = append(effects, CallModel{Turn: s.Turn, Step: s.Step})
	case s.Phase == Ending:
		effects = append(effects, EndTurn{Code: s.Code, Inputs: concatInts(s.Started, s.Taken),
			EndedBy: s.EndedBy})
	}
	switch {
	case s.Compacting && workBlocked(s):
		effects = append(effects, CompactSkipped{Reason: ReasonStopping})
	case !keep:
		s.Compacting = false
		s.Method = ""
		s.CoversTo = 0
	default:
		effects = append(effects, Compact{Method: s.Method, CoversTo: s.CoversTo})
	}
	s.Asking = s.EvidenceRound
	if readyForStopEvidence(s) && len(s.AwaitingEvidence) == 0 {
		stops := slices.Clone(s.Stops)
		for i, stop := range stops {
			if stop.Completing {
				settled, returned := splitInputs(stop.Seq, stop.Settled, nil)
				stops[i].Settled = settled
				s.Waiting = concatInts(s.Waiting, returned)
				effects = append(effects, CompleteStop{Request: stop.Seq, Settled: settled})
			}
		}
		s.Stops = stops
	}
	s, more := completeReadyStops(s)
	return s, append(effects, more...)
}
