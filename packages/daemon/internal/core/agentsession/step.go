package agentsession

import "slices"

// Step applies one event to the state and answers the next state and the effects, in the order the
// driver carries them out.
func Step(s State, e Event) (State, []Effect) {
	return step(s, e, false)
}

// StepOwned applies Step to a state whose Calls slice is not shared with any other
// state or reader. It can update those calls in place and reuse capacity for new calls.
func StepOwned(s *State, e Event) []Effect {
	next, effects := step(*s, e, true)
	*s = next
	return effects
}

func step(s State, e Event, reuseCalls bool) (State, []Effect) {
	if s.Lost {
		return s, nil
	}
	switch e := e.(type) {
	case Opened:
		s.Parent = e.Parent
		return s, nil
	case LeaseLost:
		s.Lost = true
		return s, nil
	case Recovered:
		return recovered(s, e)
	case ContextFull:
		return contextFull(s, e.Method)
	case CompactFailed:
		return compactFailed(s, e)
	case CompleteRefused:
		return completeRefused(s, e.Request)
	case RetryStops:
		return tryComplete(s)
	case ToolStarted:
		return toolStarted(advance(s, e.Seq), e, reuseCalls), nil
	case ToolResult:
		return toolResult(advance(s, e.Seq), e, reuseCalls)
	case LimitReached:
		return limitReached(s, e.Turn)
	}
	seq := seqOf(e)
	if seq <= s.Seq {
		return s, nil
	}
	s.Seq = seq
	switch e := e.(type) {
	case Input:
		return input(s, e)
	case TurnStarted:
		return turnStarted(s, e)
	case Reply:
		return reply(s, e, reuseCalls)
	case ToolPlanned:
		return toolPlanned(s, e, reuseCalls)
	case CancelRequested:
		return cancelRequested(s)
	case CancelApplied:
		return cancelApplied(s, e)
	case TurnEnded:
		return turnEnded(s, e)
	case Checkpoint:
		return tryComplete(checkpoint(s, e))
	case StopRequested:
		return stopRequested(s, e)
	case ChildrenStopping:
		return childrenStopping(s, e)
	case ChildStopped:
		s.Awaiting = slices.DeleteFunc(slices.Clone(s.Awaiting), func(a ChildAsk) bool {
			return a.Child == e.Child && a.Request == e.Request
		})
		return tryComplete(s)
	case StopComplete:
		return stopComplete(s, e.Request)
	case HoldSet:
		s.Held = union(s.Held, e.Origins)
		return stopTurn(s, CodeCancelled)
	case HoldReleased:
		s.Held = slices.DeleteFunc(slices.Clone(s.Held), func(o string) bool { return o == e.Origin })
		return resume(s)
	case ProcessesEnded:
		return processesEnded(s, e)
	case ProcessesLost:
		s.AwaitingEvidence = withWait(s.AwaitingEvidence, e.Incarnation, func(w EvidenceWait) EvidenceWait {
			w.Lost = true
			return w
		})
		return s, nil
	case CallsFenced:
		s.AwaitingEvidence = withoutWait(s.AwaitingEvidence, e.Incarnation)
		return tryComplete(s)
	case EvidenceAsked:
		if len(s.Stops) > 0 && e.Request == newest(s) {
			s.EvidenceRound = e.Request
		}
		return s, nil
	}
	return s, nil
}

// Admit is the gateway's answer to an input once the log holds it: the seq of the entry it
// reached, never one it did not.
func Admit(e Entry) Ack {
	return Ack{Seq: e.Seq, Dup: e.Dup}
}

// Accept is the log's fenced-write rule: a write commits only under the head's epoch, before the
// lease expires by the database clock.
func Accept(h Head, w Write, now int64) bool {
	return w.Epoch == h.Epoch && now < h.ExpiresAt
}

func seqOf(e Event) int64 {
	switch e := e.(type) {
	case Input:
		return e.Seq
	case TurnStarted:
		return e.Seq
	case Reply:
		return e.Seq
	case ToolPlanned:
		return e.Seq
	case CancelRequested:
		return e.Seq
	case CancelApplied:
		return e.Seq
	case TurnEnded:
		return e.Seq
	case Checkpoint:
		return e.Seq
	case StopRequested:
		return e.Seq
	case ChildrenStopping:
		return e.Seq
	case ChildStopped:
		return e.Seq
	case StopComplete:
		return e.Seq
	case HoldSet:
		return e.Seq
	case HoldReleased:
		return e.Seq
	case ProcessesEnded:
		return e.Seq
	case ProcessesLost:
		return e.Seq
	case CallsFenced:
		return e.Seq
	case EvidenceAsked:
		return e.Seq
	}
	return 0
}

func advance(s State, seq int64) State {
	if seq > s.Seq {
		s.Seq = seq
	}
	return s
}

func input(s State, e Input) (State, []Effect) {
	if !e.Wake {
		return s, nil
	}
	waiting := appendInt(s.Waiting, e.Seq)
	if s.Phase != Idle || blocked(s) {
		s.Waiting = waiting
		return s, nil
	}
	return startTurn(s, waiting)
}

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

func callModel(s State) (State, []Effect) {
	if blocked(s) {
		return s, nil
	}
	s.Step++
	s.Calling = true
	s.Joined = concatInts(s.Joined, s.Waiting)
	s.Waiting = nil
	return s, []Effect{CallModel{Turn: s.Turn, Step: s.Step}}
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
	if blocked(s) || s.Cancel != CancelNone {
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

func toolPlanned(s State, e ToolPlanned, reuseCalls bool) (State, []Effect) {
	if !hasStatus(s.Calls, e.Call, Planning) {
		return s, nil
	}
	run := !blocked(s) && s.Cancel == CancelNone && mayRun(s.Calls, e.Call)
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

func closeUnstarted(calls []Call, seq int64) []Call {
	return mapCalls(calls, false, func(c Call) Call {
		if c.Status == Planning || c.Status == Planned {
			c.Status = Done
			c.Closed = seq
		}
		return c
	})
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
	if blocked(s) {
		return tryComplete(s)
	}
	if len(s.Waiting) > 0 {
		return startTurn(s, s.Waiting)
	}
	return s, nil
}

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
	if e.Stopping {
		return tryComplete(s)
	}
	code := CodeContextOverflow
	if e.HistoryRefused {
		code = CodeHistoryRefused
	}
	s, effects := stopTurn(s, code)
	s, more := tryComplete(s)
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

// CompactionBoundary is a pure query for the manual scheduler: it neither reserves a boundary nor
// changes an automatic compaction's state.
func CompactionBoundary(s State) (coversTo int64, reason string) {
	if blocked(s) {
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
			case !blocked(s) && s.Cancel == CancelNone && mayRun(s.Calls, c.ID):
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
	case s.Phase == Running && s.Calling && !blocked(s):
		effects = append(effects, CallModel{Turn: s.Turn, Step: s.Step})
	case s.Phase == Ending:
		effects = append(effects, EndTurn{Code: s.Code, Inputs: concatInts(s.Started, s.Taken),
			EndedBy: s.EndedBy})
	}
	switch {
	case s.Compacting && blocked(s):
		effects = append(effects, CompactSkipped{Reason: ReasonStopping})
	case !keep:
		s.Compacting = false
		s.Method = ""
		s.CoversTo = 0
	default:
		effects = append(effects, Compact{Method: s.Method, CoversTo: s.CoversTo})
	}
	s.Asking = s.EvidenceRound
	if quiet(s) && len(s.AwaitingEvidence) == 0 {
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
	s, more := tryComplete(s)
	return s, append(effects, more...)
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

func appendInt(xs []int64, x int64) []int64 {
	out := make([]int64, len(xs), len(xs)+1)
	copy(out, xs)
	return append(out, x)
}

func concatInts(a, b []int64) []int64 {
	if len(a)+len(b) == 0 {
		return nil
	}
	out := make([]int64, 0, len(a)+len(b))
	return append(append(out, a...), b...)
}

// blocked says whether a stop or a hold keeps the session from starting work.
func blocked(s State) bool {
	return len(s.Stops) > 0 || len(s.Held) > 0
}

// newest is the largest request seq of the pending stops.
func newest(s State) int64 {
	var n int64
	for _, stop := range s.Stops {
		n = max(n, stop.Seq)
	}
	return n
}

// quiet says whether the session's own work is over: no turn, no open call, no compaction, every
// stop's children recorded and none still stopping.
func quiet(s State) bool {
	if s.Phase != Idle || anyOpen(s.Calls) || s.Compacting || len(s.Awaiting) > 0 {
		return false
	}
	for _, stop := range s.Stops {
		if !stop.Asked {
			return false
		}
	}
	return true
}

func stopRequested(s State, e StopRequested) (State, []Effect) {
	s.Stops = append(slices.Clone(s.Stops), Stop{Seq: e.Seq})
	s.Held = union(s.Held, e.Origins)
	s, effects := stopTurn(s, CodeCancelled)
	s, more := tryComplete(s)
	return s, append(effects, more...)
}

func childrenStopping(s State, e ChildrenStopping) (State, []Effect) {
	s.Stops = mapStop(s.Stops, e.Request, func(stop Stop) Stop {
		stop.Asked = true
		return stop
	})
	for _, a := range e.Children {
		if !slices.Contains(s.Awaiting, a) {
			s.Awaiting = append(slices.Clip(s.Awaiting), a)
		}
	}
	return tryComplete(s)
}

func stopComplete(s State, request int64) (State, []Effect) {
	s.Stops = slices.DeleteFunc(slices.Clone(s.Stops), func(stop Stop) bool { return stop.Seq == request })
	if len(s.Stops) == 0 {
		s.Asking = 0
		s.EvidenceRound = 0
	}
	return resume(s)
}

// resume starts a turn of the waiting inputs once nothing blocks the session and no turn runs.
func resume(s State) (State, []Effect) {
	if blocked(s) || s.Phase != Idle || len(s.Waiting) == 0 {
		return s, nil
	}
	return startTurn(s, s.Waiting)
}

func processesEnded(s State, e ProcessesEnded) (State, []Effect) {
	for i, w := range s.AwaitingEvidence {
		if w.Incarnation != e.Incarnation || e.Cutoff < w.LastStarted {
			continue
		}
		waits := slices.Clone(s.AwaitingEvidence)
		if w.Lost && e.Scope != ScopeSessionCgroup {
			waits[i].Covered = e.Cutoff
		} else {
			waits = slices.Delete(waits, i, i+1)
			if len(waits) == 0 {
				waits = nil
			}
		}
		s.AwaitingEvidence = waits
		break
	}
	return tryComplete(s)
}

// completeRefused takes back a completion the log refused: the stop is pending again, with its
// settled inputs waiting, and the driver retries it with RetryStops once it has fed the events the
// refusal was about.
func completeRefused(s State, request int64) (State, []Effect) {
	stops := slices.Clone(s.Stops)
	var back []int64
	matched := false
	for i, stop := range stops {
		if stop.Seq != request || !stop.Completing {
			continue
		}
		matched = true
		back = append(back, stop.Settled...)
		stops[i].Completing = false
		stops[i].Settled = nil
	}
	if !matched {
		return s, nil
	}
	s.Stops = stops
	s.Waiting = slices.Concat(s.Waiting, back)
	slices.Sort(s.Waiting)
	if len(s.Waiting) == 0 {
		s.Waiting = nil
	}
	return s, nil
}

// tryComplete completes the pending stops once the session is quiet: first it asks for evidence
// that the processes its executors started have ended, once per newest request, and completes
// nothing while any is missing; then each stop not completing yet settles the waiting inputs that
// committed before it.
func tryComplete(s State) (State, []Effect) {
	if len(s.Stops) == 0 || !quiet(s) {
		return s, nil
	}
	if len(s.AwaitingEvidence) > 0 {
		n := newest(s)
		if s.EvidenceRound >= n || s.Asking >= n {
			return s, nil
		}
		s.Asking = n
		incarnations := make([]Incarnation, len(s.AwaitingEvidence))
		for i, w := range s.AwaitingEvidence {
			incarnations[i] = w.Incarnation
		}
		return s, []Effect{EndProcesses{Request: n, Incarnations: incarnations}}
	}
	var effects []Effect
	stops := slices.Clone(s.Stops)
	for i, stop := range stops {
		if stop.Completing {
			continue
		}
		settled, waiting := splitInputs(stop.Seq, stop.Settled, s.Waiting)
		s.Waiting = waiting
		stops[i].Completing = true
		stops[i].Settled = settled
		effects = append(effects, CompleteStop{Request: stop.Seq, Settled: settled})
	}
	s.Stops = stops
	return s, effects
}

// splitInputs preserves occurrence order and multiplicity, including in decoded states whose
// retained settlement contains inputs at or after its request.
func splitInputs(request int64, prior, pending []int64) (settled, waiting []int64) {
	for _, inputs := range [2][]int64{prior, pending} {
		for _, q := range inputs {
			if q < request {
				settled = append(settled, q)
			} else {
				waiting = append(waiting, q)
			}
		}
	}
	return settled, waiting
}

func mapStop(stops []Stop, seq int64, f func(Stop) Stop) []Stop {
	out := slices.Clone(stops)
	for i, stop := range out {
		if stop.Seq == seq {
			out[i] = f(stop)
		}
	}
	return out
}

// withWait applies f to incarnation's wait, which it adds when absent.
func withWait(waits []EvidenceWait, inc Incarnation, f func(EvidenceWait) EvidenceWait) []EvidenceWait {
	out := slices.Clone(waits)
	for i, w := range out {
		if w.Incarnation == inc {
			out[i] = f(w)
			return out
		}
	}
	return append(out, f(EvidenceWait{Incarnation: inc}))
}

func withoutWait(waits []EvidenceWait, inc Incarnation) []EvidenceWait {
	out := slices.DeleteFunc(slices.Clone(waits), func(w EvidenceWait) bool { return w.Incarnation == inc })
	if len(out) == 0 {
		return nil
	}
	return out
}

// union is xs with each of ys not already in it, in order.
func union[T comparable](xs, ys []T) []T {
	out := slices.Clip(xs)
	for _, y := range ys {
		if !slices.Contains(out, y) {
			out = append(out, y)
		}
	}
	return out
}
