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
	case ToolStarted:
		// A fact about a call moves it forward whatever its seq, so a call the log shows started
		// or finished is never run again; only the seq ignores an event at or below it.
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
	case CloseRequested:
		return closeRequested(s)
	case CancelApplied:
		return cancelApplied(s, e)
	case TurnEnded:
		return turnEnded(s, e)
	case Checkpoint:
		return checkpoint(s, e), nil
	case SessionEnded:
		return sessionEnded(s)
	case ChildEndPublished:
		if s.Session == SessionPublishing {
			s.Session = SessionClosed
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
	case CloseRequested:
		return e.Seq
	case CancelApplied:
		return e.Seq
	case TurnEnded:
		return e.Seq
	case Checkpoint:
		return e.Seq
	case SessionEnded:
		return e.Seq
	case ChildEndPublished:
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
	if !e.Wake || s.Session != SessionOpen {
		return s, nil
	}
	waiting := appendInt(s.Waiting, e.Seq)
	if s.Phase != Idle {
		s.Waiting = waiting
		return s, nil
	}
	return startTurn(s, waiting)
}

// startTurn starts a turn with inputs, and with every input the state still holds, so a turn
// stopped before its model reply loses none of them. In a run from a new session a turn starts
// idle, where Started, Taken and Joined are empty.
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
	s.Step++
	s.Calling = true
	s.Joined = concatInts(s.Joined, s.Waiting)
	s.Waiting = nil
	return s, []Effect{CallModel{Turn: s.Turn, Step: s.Step}}
}

// endWaits says when an unanswered input waits again: on a turn budget stop or when
// the session closes without taking another turn.
func endWaits(s State, code TurnCode) bool {
	return code == CodeCostLimit || code == CodeStepLimit || s.Session == SessionClosing
}

// settleInputs decides, at the turn's end, which of its inputs its turn_ended lists: the inputs
// that started it and those a model reply's request held are always listed, and those a later
// model call took unless they wait again. Taken then holds every listed input but the starting
// ones, and Joined only those that wait again, so nothing recomputes the split later.
func settleInputs(s State, code TurnCode) State {
	if !endWaits(s, code) {
		s.Taken = concatInts(s.Taken, s.Joined)
		s.Joined = nil
	}
	return s
}

func endTurn(s State, code TurnCode) (State, []Effect) {
	return endTurnBy(s, code, "")
}

// endTurnBy ends the turn with code, by the result of call by, or by nothing where by is "". The
// turn's inputs stay in the state until its turn_ended, so a recovery re-emits the same EndTurn,
// and a close that commits in between changes neither the record nor the state.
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
		// This was a recorded stop before making a request, not a reply that took the inputs.
		return endTurn(s, CodeStepLimit)
	}
	// Between CallModel and building the request, catch-up may have added more wake
	// inputs to Waiting. The reply commits which of those inputs the request held.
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
		// The model read the log up to the request this reply answers, a reply cut at its output
		// limit or at the tool-refusal limit included.
		s.Shown = max(s.Shown, e.RequestSeq)
	}
	if e.Fault != FaultNone {
		return endTurn(s, e.Fault.Code())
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
	run := s.Cancel == CancelNone && mayRun(s.Calls, e.Call)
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

// tombstone remembers a call the state holds no reply of, as done, so no later reply runs it.
func tombstone(s State, id CallID, seq int64) Call {
	return Call{ID: id, Turn: s.Turn, Status: Done, Opened: seq, Closed: seq}
}

// afterClose moves the running turn on once it waits on nothing: its end under a cancel or a
// limit, its end by a call that ends the turn, or else its next model call.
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

// endsBy is the first call of the turn whose result is in and ends the turn.
func endsBy(calls []Call, turn int64) (CallID, bool) {
	for _, c := range calls {
		if c.Turn == turn && c.EndsTurn && c.Status == Done {
			return c.ID, true
		}
	}
	return "", false
}

// stopTurn stops the starting or running turn with code: it writes cancel_applied with the code,
// kills each call that may have a process, runs no call after it, and ends the turn with the code
// once no call is open (at once when none is). A cancel, a cost limit and a failed compaction stop
// a turn this way, so the log records each and refuses a later tool_started of the turn.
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

// cancelApplied follows a cancel_applied of the current turn, with or without a standing cancel: a
// replay reads the cancel_applied of a limit or a failed compaction without the driver event that
// led to it. It closes each call of the turn that never started.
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

// closeRequested cancels an open turn as a cancel does and ends the session when the turn ends,
// at once when no turn is open.
func closeRequested(s State) (State, []Effect) {
	if s.Session != SessionOpen {
		return s, nil
	}
	switch s.Phase {
	case Idle:
		return endSessionClosed(s)
	case Ending:
		s.Session = SessionClosing
		return s, nil
	}
	s.Session = SessionClosing
	return cancelRequested(s)
}

func endSessionClosed(s State) (State, []Effect) {
	s.Session = SessionEnding
	s.EndCode = CodeClosed
	// The session takes no more turns, so a pending input starts none; the log keeps it.
	return s, []Effect{EndSession{Code: CodeClosed}}
}

// limitReached asks to stop the starting or running turn that reached its cost limit: it emits the
// stop's records (ApplyCancel with cost_limit, and KillTool for each call that may have a process)
// and changes no state. The stop applies at its cancel_applied, as a replay applies it, so an
// executor result that commits between the two applies alike for the holder and a replay.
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

// closeUnstarted closes each call that never started, at seq.
func closeUnstarted(calls []Call, seq int64) []Call {
	return mapCalls(calls, false, func(c Call) Call {
		if c.Status == Planning || c.Status == Planned {
			c.Status = Done
			c.Closed = seq
		}
		return c
	})
}

// turnEnded follows a fenced turn_ended of the current turn whatever the turn's phase: it is an
// earlier holder's decision, which a replay reads without the driver events that led to it (a
// limit, a failed compaction). It closes each call of the turn that never started.
func turnEnded(s State, e TurnEnded) (State, []Effect) {
	if s.Phase == Idle || e.Turn != s.Turn {
		return s, nil
	}
	// An EndTurn settled the split already; a record that arrives in another phase is an earlier
	// holder's, and the same rule settles it here.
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
	if s.Session == SessionClosing {
		return endSessionClosed(s)
	}
	if s.Parent != "" && s.Session == SessionOpen {
		s.Session = SessionEnding
		s.EndCode = e.Code
		// A pending input starts no turn of an ending session; the log keeps it.
		return s, []Effect{EndSession{Code: e.Code}}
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

func sessionEnded(s State) (State, []Effect) {
	if s.Session != SessionEnding {
		return s, nil
	}
	if s.Parent == "" {
		s.Session = SessionClosed
		return s, nil
	}
	s.Session = SessionPublishing
	return s, []Effect{PublishChildEnd{Parent: s.Parent}}
}

// compactFailed drops the Compact still owed, and stops a starting or running turn as a cancel
// does: with history_refused when the compaction was repairing a window a provider refused, else
// with context_overflow. With none open, the next input tries again.
func compactFailed(s State, e CompactFailed) (State, []Effect) {
	s.Compacting = false
	s.Method = ""
	s.CoversTo = 0
	code := CodeContextOverflow
	if e.HistoryRefused {
		code = CodeHistoryRefused
	}
	return stopTurn(s, code)
}

func contextFull(s State, method string) (State, []Effect) {
	if s.Compacting {
		return s, nil
	}
	b := boundary(s)
	if b <= s.Floor || b > s.Seq || b > s.Shown || !validBoundary(s.Calls, b) {
		return s, []Effect{CompactSkipped{Reason: ReasonNothingToCompact}}
	}
	s.Compacting = true
	s.Method = method
	s.CoversTo = b
	return s, []Effect{Compact{Method: method, CoversTo: b}}
}

// splits says whether a checkpoint covering up to b would cover the call's reply and not its
// result.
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

// unanswered is the oldest input of the model call that is open whose reply is not in the log, 0
// where none is: a checkpoint that covered such an input would leave the next window with an input
// the reply after it answers. The inputs that started the turn count only until its first recorded
// reply, which held them; after that they stay in Started for the turn's end alone.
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

// boundary is the newest seq that the model has read (Shown), splits no call and covers no input
// the open model call's reply has not answered, found by moving below each call that splits it
// until none does; one pass per call is enough, since each pass that moves leaves one more call
// above the boundary for good. So a result the model has not read yet, a may_have_run warning
// included, stays after the checkpoint word for word.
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
			case s.Cancel == CancelNone && mayRun(s.Calls, c.ID):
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
	case s.Phase == Running && s.Calling:
		effects = append(effects, CallModel{Turn: s.Turn, Step: s.Step})
	case s.Phase == Ending:
		effects = append(effects, EndTurn{Code: s.Code, Inputs: concatInts(s.Started, s.Taken),
			EndedBy: s.EndedBy})
	}
	if keep {
		effects = append(effects, Compact{Method: s.Method, CoversTo: s.CoversTo})
	} else {
		s.Compacting = false
		s.Method = ""
		s.CoversTo = 0
	}
	switch s.Session {
	case SessionEnding:
		effects = append(effects, EndSession{Code: s.EndCode})
	case SessionPublishing:
		effects = append(effects, PublishChildEnd{Parent: s.Parent})
	}
	return s, effects
}

// killList is each call a cancel kills: those that may have a process.
func killList(calls []Call) []CallID {
	var kill []CallID
	for _, c := range calls {
		if c.Status == Planned || c.Status == Started {
			kill = append(kill, c.ID)
		}
	}
	return kill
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

// mayRun says that the state knows the call and holds no sign that it started or finished.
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

// mapCalls writes to a copy unless the caller has exclusive use of calls.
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
