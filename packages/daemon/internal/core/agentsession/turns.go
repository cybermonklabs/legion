package agentsession

func startTurn(s State, inputs []int64) (State, []Effect) {
	held := concatInts(s.Started, concatInts(s.Taken, concatInts(s.Joined, inputs)))
	s.Turn++
	s.Phase = Starting
	s.Step = 0
	s.Calling = false
	s.Cancel = CancelNone
	s.Started = held
	s.Taken = nil
	s.Joined = nil
	s.Waiting = nil
	return s, []Effect{StartTurn{Turn: s.Turn, Inputs: held}}
}

func turnStarted(s State, e TurnStarted) (State, []Effect) {
	if s.Phase != Starting || e.Turn != s.Turn {
		return s, nil
	}
	s.Phase = Running
	if s.Cancel != CancelNone {
		return endTurn(s, s.Code)
	}
	return callModel(s)
}

func endWaits(code TurnCode) bool {
	return code == CodeCostLimit || code == CodeStepLimit
}

func settleInputs(s State, code TurnCode) State {
	if !endWaits(code) {
		s.Taken = concatInts(s.Taken, s.Joined)
		s.Joined = nil
	}
	return s
}

func endTurn(s State, code TurnCode) (State, []Effect) {
	return endTurnBy(s, code, "")
}

func endTurnBy(s State, code TurnCode, by CallID) (State, []Effect) {
	s = settleInputs(s, code)
	s.Phase = Ending
	s.Code = code
	s.EndedBy = by
	s.Calling = false
	return s, []Effect{EndTurn{Code: code, Inputs: concatInts(s.Started, s.Taken), EndedBy: by}}
}

func afterClose(s State) (State, []Effect) {
	if s.Phase != Running || s.Calling || anyOpen(s.Calls) {
		return s, nil
	}
	if s.Cancel != CancelNone {
		return endTurn(s, s.Code)
	}
	if by, ok := endsBy(s.Calls, s.Turn); ok {
		return endTurnBy(s, CodeDone, by)
	}
	return callModel(s)
}

func endsBy(calls []Call, turn int64) (CallID, bool) {
	for _, c := range calls {
		if c.Turn == turn && c.EndsTurn && c.Status == Done {
			return c.ID, true
		}
	}
	return "", false
}

func stopTurn(s State, code TurnCode) (State, []Effect) {
	if (s.Phase != Starting && s.Phase != Running) || s.Cancel != CancelNone {
		return s, nil
	}
	kill := killList(s.Calls)
	s.Cancel = Cancelling
	s.Code = code
	s.Calling = false
	effects := []Effect{ApplyCancel{Turn: s.Turn, Kill: kill, Code: code}}
	for _, id := range kill {
		effects = append(effects, KillTool{Call: id})
	}
	if s.Phase == Running && !anyOpen(s.Calls) {
		var end []Effect
		s, end = endTurn(s, code)
		effects = append(effects, end...)
	}
	return s, effects
}

func cancelRequested(s State) (State, []Effect) {
	return stopTurn(s, CodeCancelled)
}

func cancelApplied(s State, e CancelApplied) (State, []Effect) {
	if s.Phase == Idle || s.Cancel == Cancelled || e.Turn != s.Turn {
		return s, nil
	}
	s.Cancel = Cancelled
	s.Code = e.Code
	s.Calling = false
	s.Calls = closeUnstarted(s.Calls, e.Seq)
	return afterClose(s)
}

func limitReached(s State, turn int64) (State, []Effect) {
	if turn != s.Turn || (s.Phase != Starting && s.Phase != Running) || s.Cancel != CancelNone {
		return s, nil
	}
	kill := killList(s.Calls)
	effects := []Effect{ApplyCancel{Turn: s.Turn, Kill: kill, Code: CodeCostLimit}}
	for _, id := range kill {
		effects = append(effects, KillTool{Call: id})
	}
	return s, effects
}

func turnEnded(s State, e TurnEnded) (State, []Effect) {
	if s.Phase == Idle || e.Turn != s.Turn {
		return s, nil
	}
	if s.Phase != Ending {
		s = settleInputs(s, e.Code)
	}
	s.Calls = closeUnstarted(s.Calls, e.Seq)
	s.Code = e.Code
	s.Calling = false
	s.Phase = Idle
	s.Started = nil
	s.Taken = nil
	s.Waiting = concatInts(s.Joined, s.Waiting)
	s.Joined = nil
	if workBlocked(s) {
		return completeReadyStops(s)
	}
	if len(s.Waiting) > 0 {
		return startTurn(s, s.Waiting)
	}
	return s, nil
}
