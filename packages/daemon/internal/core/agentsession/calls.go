package agentsession

func toolPlanned(s State, e ToolPlanned, reuseCalls bool) (State, []Effect) {
	if !hasStatus(s.Calls, e.Call, Planning) {
		return s, nil
	}
	run := !workBlocked(s) && s.Cancel == CancelNone && mayRun(s.Calls, e.Call)
	s.Calls = mapCalls(s.Calls, reuseCalls, func(c Call) Call {
		if c.ID == e.Call && c.Status == Planning {
			c.Status = Planned
			c.EndsTurn = e.EndsTurn
		}
		return c
	})
	if run {
		return s, []Effect{RunTool{Call: e.Call}}
	}
	return s, nil
}

func toolStarted(s State, e ToolStarted, reuseCalls bool) State {
	if e.Incarnation.ID != "" && !placedOn(s.Calls, e.Call, PlaceDriver) {
		s.AwaitingEvidence = withWait(s.AwaitingEvidence, e.Incarnation, func(w EvidenceWait) EvidenceWait {
			w.LastStarted = max(w.LastStarted, e.Seq)
			return w
		})
		s.EvidenceRound = 0
	}
	if !known(s.Calls, e.Call) {
		s.Calls = appendCall(s.Calls, reuseCalls, tombstone(s, e.Call, e.Seq))
		return s
	}
	s.Calls = mapCalls(s.Calls, reuseCalls, func(c Call) Call {
		if c.ID == e.Call && (c.Status == Planning || c.Status == Planned) {
			c.Status = Started
		}
		return c
	})
	return s
}

func toolResult(s State, e ToolResult, reuseCalls bool) (State, []Effect) {
	if !known(s.Calls, e.Call) {
		s.Calls = appendCall(s.Calls, reuseCalls, tombstone(s, e.Call, e.Seq))
		return s, nil
	}
	if !hasOpen(s.Calls, e.Call) {
		return s, nil
	}
	s.Calls = mapCalls(s.Calls, reuseCalls, func(c Call) Call {
		if c.ID == e.Call && c.Status != Done {
			c.Status = Done
			c.Closed = e.Seq
			c.EndsTurn = c.EndsTurn && e.Status == ResultOK
		}
		return c
	})
	return afterClose(s)
}

func tombstone(s State, id CallID, seq int64) Call {
	return Call{ID: id, Turn: s.Turn, Status: Done, Opened: seq, Closed: seq}
}

func closeUnstarted(calls []Call, seq int64) []Call {
	return mapCalls(calls, false, func(c Call) Call {
		if c.Status == Planning || c.Status == Planned {
			c.Status = Done
			c.Closed = seq
		}
		return c
	})
}

func killList(calls []Call) []CallID {
	var kill []CallID
	for _, c := range calls {
		if c.Status == Planned || c.Status == Started {
			kill = append(kill, c.ID)
		}
	}
	return kill
}

func placedOn(calls []Call, id CallID, p Placement) bool {
	for _, c := range calls {
		if c.ID == id {
			return c.Placement == p
		}
	}
	return false
}

func known(calls []Call, id CallID) bool {
	for _, c := range calls {
		if c.ID == id {
			return true
		}
	}
	return false
}

func hasStatus(calls []Call, id CallID, status CallStatus) bool {
	for _, c := range calls {
		if c.ID == id && c.Status == status {
			return true
		}
	}
	return false
}

func hasOpen(calls []Call, id CallID) bool {
	for _, c := range calls {
		if c.ID == id && c.Status != Done {
			return true
		}
	}
	return false
}

func anyOpen(calls []Call) bool {
	for _, c := range calls {
		if c.Status != Done {
			return true
		}
	}
	return false
}

func mayRun(calls []Call, id CallID) bool {
	for _, c := range calls {
		if c.ID == id && c.Status != Planning && c.Status != Planned {
			return false
		}
	}
	return known(calls, id)
}

func containsID(ids []CallID, id CallID) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

func mapCalls(calls []Call, reuse bool, f func(Call) Call) []Call {
	out := calls
	if !reuse && calls != nil {
		out = make([]Call, len(calls))
	}
	for i, c := range calls {
		out[i] = f(c)
	}
	return out
}

func appendCall(calls []Call, reuse bool, c Call) []Call {
	if !reuse {
		out := make([]Call, len(calls), len(calls)+1)
		copy(out, calls)
		calls = out
	}
	return append(calls, c)
}
