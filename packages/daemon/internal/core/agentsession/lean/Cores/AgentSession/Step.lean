import Cores.AgentSession.Types

/-!
# `AgentSession.Step`: the copy of `internal/core/agentsession/step.go`

Each function is the Go function of the same name, written by structural recursion so `decide`
can evaluate a concrete run. A Go loop over a list is a `List` function here, in the same order.
-/

namespace AgentSession

def seqOfFresh (s : State) (q : Int64) (f : State → State × List Effect) : State × List Effect :=
  if s.seq < q then f { s with seq := q } else (s, [])

def advance (s : State) (q : Int64) : State :=
  if s.seq < q then { s with seq := q } else s

def known (calls : List Call) (id : String) : Bool :=
  calls.any fun c => c.id == id

def hasStatus (calls : List Call) (id : String) (st : CallStatus) : Bool :=
  calls.any fun c => c.id == id && c.status == st

def hasOpen (calls : List Call) (id : String) : Bool :=
  calls.any fun c => c.id == id && c.status != .done

def anyOpen (calls : List Call) : Bool :=
  calls.any fun c => c.status != .done

def canRewind (s : State) : Bool :=
  s.reappending.isEmpty && s.phase == .idle && !s.compacting &&
    s.session == .active && !anyOpen s.calls

def rewindDecision (s : State) : List Effect :=
  if canRewind s then
    match s.rewinds with
    | [] => []
    | r :: _ => [.rewind r.seq r.to s.waiting]
  else []

def emitRewind (s : State) : State × List Effect :=
  let effects := rewindDecision s
  ({ s with rewindWriting := s.rewindWriting || !effects.isEmpty }, effects)

def maybeRewind (s : State) : State × List Effect :=
  let effects := if s.rewindWriting then [] else rewindDecision s
  ({ s with rewindWriting := s.rewindWriting || !effects.isEmpty }, effects)

def appendRewind (r : State × List Effect) : State × List Effect :=
  let next := maybeRewind r.1
  (next.1, r.2 ++ next.2)

/-- The state knows the call and holds no sign that it started or finished. -/
def mayRun (calls : List Call) (id : String) : Bool :=
  (calls.all fun c => c.id != id || c.status == .planning || c.status == .planned) && known calls id

/-- Each call a cancel kills: those that may have a process. -/
def killList (calls : List Call) : List String :=
  (calls.filter fun c => c.status == .planned || c.status == .started).map (·.id)

/-- Starts a turn with `inputs`, and with every input the state still holds, so a turn stopped
before its model reply loses none of them. In a run from a new session a turn starts idle, where
`started`, `taken` and `joined` are empty. -/
def startTurn (s : State) (inputs : List Int64) : State × List Effect :=
  ({ s with
      turn := s.turn + 1, phase := .starting, step := 0, calling := false, cancel := .none,
      started := s.started ++ (s.taken ++ (s.joined ++ inputs)), taken := [], joined := [],
      waiting := [] },
    [.startTurn (s.turn + 1) (s.started ++ (s.taken ++ (s.joined ++ inputs)))])

def callModel (s : State) : State × List Effect :=
  if !s.rewinds.isEmpty then (s, []) else
  ({ s with step := s.step + 1, calling := true, joined := s.joined ++ s.waiting, waiting := [] },
    [.callModel s.turn (s.step + 1)])

/-- Unanswered inputs wait again when a turn reaches a budget or the session closes. -/
def endWaits (s : State) (code : TurnCode) : Bool :=
  code == .costLimit || code == .stepLimit || s.session == .closing

/-- The state a turn's end leaves: `taken` holds every listed input but the starting ones, and
`joined` only those that wait again, so nothing recomputes the split later. -/
def settleInputs (s : State) (code : TurnCode) : State :=
  if endWaits s code then s else { s with taken := s.taken ++ s.joined, joined := [] }

/-- The inputs a turn's end lists, once it is settled. -/
def endListed (s : State) : List Int64 :=
  s.started ++ s.taken

/-- Ends the turn with `code`, by the result of call `endedBy`, or by nothing where it is `""`
(Go's `endTurn` and `endTurnBy`). The turn's inputs stay in the state until its `turn_ended`, so a
recovery re-emits the same `EndTurn`, and a close that commits in between changes neither the
record nor the state. -/
def endTurn (s : State) (code : TurnCode) (endedBy : String := "") : State × List Effect :=
  ({ settleInputs s code with phase := .ending, code := code, endedBy := endedBy, calling := false },
    [.endTurn code (endListed (settleInputs s code)) endedBy])

def input (s : State) (q : Int64) (wake : Bool) : State × List Effect :=
  let s := { s with reappending := s.reappending.filter (· != q) }
  if !wake || s.session != .active then maybeRewind s
  else
    let s := { s with waiting := s.waiting ++ [q] }
    if !s.rewinds.isEmpty then maybeRewind s
    else if s.phase != .idle then (s, [])
    else startTurn s s.waiting

def turnStarted (s : State) (t : Int64) : State × List Effect :=
  if s.phase == .starting && t == s.turn then
    if s.cancel != .none then endTurn { s with phase := .running } s.code
    else callModel { s with phase := .running }
  else (s, [])

/-- The calls of a reply the state does not know yet, each planned, in the reply's order. -/
def addCalls (turn q : Int64) : List Call → List ToolCall → List Call × List Effect
  | calls, [] => (calls, [])
  | calls, tc :: rest =>
    if known calls tc.id then addCalls turn q calls rest
    else
      ((addCalls turn q (calls ++ [⟨tc.id, tc.placement, turn, .planning, q, 0, false⟩]) rest).1,
        .planTool tc.id tc.placement ::
          (addCalls turn q (calls ++ [⟨tc.id, tc.placement, turn, .planning, q, 0, false⟩]) rest).2)

/-- The reply takes the joined inputs and the prefix of waiting inputs that arrived before
the request was built. -/
def replied (s : State) (requestSeq : Int64) (fault : Fault) : State :=
  let seen := fun q : Int64 => fault.answered && decide (0 < requestSeq ∧ q ≤ requestSeq)
  { s with
    calling := false
    taken := s.taken ++ (if fault = .stepLimit then [] else s.joined) ++ s.waiting.takeWhile seen
    joined := if fault = .stepLimit then s.joined else []
    waiting := s.waiting.dropWhile seen }

/-- The state a reply leaves when it answered (`fault.answered`): the model read the log up to its
request seq `r`. -/
def markShown (s : State) (r : Int64) (fault : Fault) : State :=
  { s with shown := if fault.answered && s.shown < r then r else s.shown }

def reply (s : State) (q t k r : Int64) (calls : List ToolCall) (final : Bool) (fault : Fault) :
    State × List Effect :=
  if s.phase == .running && s.calling && t == s.turn && k == s.step then
    if fault != .none then endTurn (markShown (replied s r fault) r fault) fault.code
    else if (addCalls s.turn q s.calls calls).2 != [] then
      ({ markShown (replied s r fault) r fault with calls := (addCalls s.turn q s.calls calls).1 },
        (addCalls s.turn q s.calls calls).2)
    else if !final || (replied s r fault).waiting != [] then callModel (markShown (replied s r fault) r fault)
    else endTurn (markShown (replied s r fault) r fault) .done
  else (s, [])

def toolPlanned (s : State) (id : String) (endsTurn : Bool) : State × List Effect :=
  if hasStatus s.calls id .planning then
    ({ s with calls := s.calls.map fun c =>
        if c.id == id && c.status == .planning then { c with status := .planned, endsTurn := endsTurn }
        else c },
      if s.cancel == .none && mayRun s.calls id && s.rewinds.isEmpty then [.runTool id] else [])
  else (s, [])

/-- A call the state holds no reply of, remembered as done, so no later reply runs it. -/
def tombstone (s : State) (id : String) (q : Int64) : Call :=
  ⟨id, .executor, s.turn, .done, q, q, false⟩

def toolStarted (s : State) (id : String) (q : Int64) : State :=
  if known s.calls id then
    { s with calls := s.calls.map fun c =>
        if c.id == id && (c.status == .planning || c.status == .planned) then
          { c with status := .started }
        else c }
  else { s with calls := s.calls ++ [tombstone s id q] }

/-- The first call of the turn whose result is in and ends the turn. -/
def endsBy (calls : List Call) (turn : Int64) : Option String :=
  (calls.find? fun c => c.turn == turn && c.endsTurn && c.status == .done).map (·.id)

/-- The running turn moves on once it waits on nothing: its end under a cancel or a limit, its end
by a call that ends the turn, or else its next model call. -/
def afterClose (s : State) : State × List Effect :=
  if s.phase == .running && !s.calling && !anyOpen s.calls then
    if s.cancel != .none then endTurn s s.code
    else match endsBy s.calls s.turn with
      | some id => endTurn s .done id
      | none => callModel s
  else (s, [])

def toolResult (s : State) (id : String) (q : Int64) (r : ResultStatus) : State × List Effect :=
  if !known s.calls id then ({ s with calls := s.calls ++ [tombstone s id q] }, [])
  else if !hasOpen s.calls id then (s, [])
  else afterClose { s with calls := s.calls.map fun c =>
    if c.id == id && c.status != .done then
      { c with status := .done, closed := q, endsTurn := c.endsTurn && r == .ok } else c }

/-- Each call that never started, closed at seq `q`. -/
def closeUnstarted (calls : List Call) (q : Int64) : List Call :=
  calls.map fun c =>
    if c.status == .planning || c.status == .planned then { c with status := .done, closed := q } else c

/-- The state a stop leaves before its `cancel_applied`: a standing cancel with the code, and no
model call. -/
def stoppedState (s : State) (code : TurnCode) : State :=
  { s with cancel := .cancelling, code := code, calling := false }

/-- Stops the starting or running turn with `code`: writes `cancel_applied` with the code, kills
each call that may have a process, runs no call after it, and ends the turn with the code once no
call is open (at once when none is). A cancel, a cost limit and a failed compaction stop a turn
this way. -/
def stopTurn (s : State) (code : TurnCode) : State × List Effect :=
  if (s.phase == .starting || s.phase == .running) && s.cancel == .none then
    if s.phase == .running && !anyOpen s.calls then
      ((endTurn (stoppedState s code) code).1,
        Effect.applyCancel s.turn (killList s.calls) code :: (killList s.calls).map .killTool ++
          (endTurn (stoppedState s code) code).2)
    else
      (stoppedState s code,
        Effect.applyCancel s.turn (killList s.calls) code :: (killList s.calls).map .killTool)
  else (s, [])

def cancelRequested (s : State) : State × List Effect := stopTurn s .cancelled

def withdrawStarting (s : State) : State :=
  { s with
    phase := .idle, cancel := .cancelled, calling := false,
    waiting := s.started ++ (s.taken ++ (s.joined ++ s.waiting)),
    started := [], taken := [], joined := [] }

def rewindStarting (s : State) : State × List Effect :=
  let next := maybeRewind (withdrawStarting s)
  (next.1, (killList s.calls).map .killTool ++ next.2)

def rewindRequested (s : State) (q to : Int64) : State × List Effect :=
  if s.session != .active || s.parent != "" || s.oneTurn then (s, [])
  else
    let s := { s with rewinds := s.rewinds ++ [⟨q, to⟩] }
    if s.phase == .starting then rewindStarting s
    else if s.phase == .running then stopTurn s .cancelled
    else maybeRewind s

/-- A `cancel_applied` of the current turn is followed with or without a standing cancel: a replay
reads the `cancel_applied` of a limit or a failed compaction without the driver event behind it. -/
def cancelApplied (s : State) (q t : Int64) (code : TurnCode) : State × List Effect :=
  if s.phase != .idle && s.cancel != .cancelled && t == s.turn then
    afterClose
      { s with
        cancel := .cancelled, code := code, calling := false, calls := closeUnstarted s.calls q }
  else (s, [])

@[simp]
def endSessionEffect (s : State) : Effect :=
  .endSession s.endCode (if s.endCode == .closed then s.rewinds.map (·.seq) else [])

def endSessionClosed (s : State) : State × List Effect :=
  -- The session takes no more turns, so a pending input starts none; the log keeps it.
  let s := { s with session := .ending, endCode := .closed }
  (s, [endSessionEffect s])

/-- A close cancels an open turn as a cancel does and ends the session when the turn ends, at once
when no turn is open. -/
def closeRequested (s : State) : State × List Effect :=
  let s := { s with rewindWriting := false, reappending := [] }
  if s.session != .active then (s, [])
  else if s.phase == .idle then endSessionClosed s
  else if s.phase == .ending then ({ s with session := .closing }, [])
  else cancelRequested { s with session := .closing }

/-- A limit asks to stop the starting or running turn that reached it: it emits the stop's
records (`applyCancel` with `cost_limit`, and `killTool` for each call that may have a process) and
changes no state; the stop applies at its `cancel_applied`, as a replay applies it. -/
def limitReached (s : State) (t : Int64) : State × List Effect :=
  if t == s.turn && (s.phase == .starting || s.phase == .running) && s.cancel == .none then
    (s, Effect.applyCancel s.turn (killList s.calls) .costLimit :: (killList s.calls).map .killTool)
  else (s, [])

/-- The state a fenced `turn_ended` leaves: idle, with the turn's code, and each call that never
started closed at the event's seq. -/
def endedState (s : State) (q : Int64) (code : TurnCode) : State :=
  { (if s.phase == .ending then s else settleInputs s code) with
    phase := .idle, started := [], taken := [], joined := [],
    waiting := (if s.phase == .ending then s else settleInputs s code).joined ++ s.waiting,
    code := code, calling := false, calls := closeUnstarted s.calls q }

/-- A fenced `turn_ended` of the current turn is followed whatever the turn's phase: it is an earlier
holder's decision, which a replay reads without the driver events that led to it. -/
def turnEnded (s : State) (q t : Int64) (code : TurnCode) : State × List Effect :=
  if s.phase != .idle && t == s.turn then
    if s.session == .closing then endSessionClosed (endedState s q code)
    else if (s.parent != "" || s.oneTurn) && s.session == .active then
      ({ endedState s q code with session := .ending, endCode := code },
        [.endSession code])
    else if !s.rewinds.isEmpty then maybeRewind (endedState s q code)
    else if (endedState s q code).waiting != [] then
      startTurn (endedState s q code) (endedState s q code).waiting
    else (endedState s q code, [])
  else (s, [])

def checkpoint (s : State) (coversTo : Int64) : State :=
  { s with
    compacting := false, method := "", coversTo := 0,
    floor := if s.floor < coversTo then coversTo else s.floor,
    calls := s.calls.filter fun c =>
      c.status != .done || (if s.floor < coversTo then coversTo else s.floor) < c.closed }

def rewound (s : State) (request coversTo : Int64) (cleared reappended : List Int64) :
    State × List Effect :=
  let s := { checkpoint s coversTo with
    waiting := s.waiting.filter fun q => !cleared.contains q
    reappending := reappended, code := .done, endedBy := "" }
  let s := match s.rewinds with
    | r :: rs => if r.seq == request then { s with rewinds := rs, rewindWriting := false } else s
    | [] => s
  maybeRewind s

def endedSessionState (s : State) (session : SessionState) : State :=
  { s with session, rewinds := [], rewindWriting := false, reappending := [] }

def sessionEnded (s : State) : State × List Effect :=
  if s.session == .ending then
    if s.parent == "" then (endedSessionState s .closed, [])
    else (endedSessionState s .publishing, [.publishChildEnd s.parent])
  else (s, [])

def childEndPublished (s : State) : State :=
  if s.session == .publishing then { s with session := .closed } else s

/-- A checkpoint covering up to `b` would cover the call's reply and not its result. -/
def splits (c : Call) (b : Int64) : Bool :=
  decide (c.opened ≤ b) && (c.status != .done || decide (b < c.closed))

def validBoundary (calls : List Call) (b : Int64) : Bool :=
  calls.all fun c => !splits c b

def lowerPass (calls : List Call) (b : Int64) : Int64 :=
  calls.foldl (fun b c => if splits c b then c.opened - 1 else b) b

def lower (calls : List Call) : Nat → Int64 → Int64
  | 0, b => b
  | n + 1, b => if lowerPass calls b == b then b else lower calls n (lowerPass calls b)

/-- The oldest input of the model call that is open whose reply is not in the log, `0` where none
is: a checkpoint that covered such an input would leave the next window with an input the reply
after it answers. The inputs that started the turn count only until its first recorded reply,
which held them; after that they stay in `started` for the turn's end alone. -/
def unanswered (s : State) : Int64 :=
  if s.calling then
    (if s.step ≤ 1 then s.started ++ s.joined else s.joined).foldl
      (fun oldest q => if oldest == 0 || q < oldest then q else oldest) 0
  else 0

/-- The newest seq the model has read: `shown`, or `seq` where that is lower. -/
def readTo (s : State) : Int64 :=
  if s.shown < s.seq then s.shown else s.seq

/-- The newest seq that the model has read, splits no call and covers no input the open model
call's reply has not answered, found by moving below each call that splits it. -/
def boundary (s : State) : Int64 :=
  lower s.calls (s.calls.length + 1)
    (if 0 < unanswered s && unanswered s - 1 < readTo s then unanswered s - 1 else readTo s)

/-- A compaction request: a checkpoint up to the newest boundary, or `compactSkipped` when no
boundary is above the newest checkpoint; nothing while a compaction runs, whose outcome ends the
request. -/
def contextFull (s : State) (method : String) : State × List Effect :=
  if !s.rewinds.isEmpty then (s, [.compactSkipped "rewinding"])
  else
  if s.compacting then (s, [])
  else if s.floor < boundary s && boundary s ≤ s.seq && boundary s ≤ s.shown &&
      validBoundary s.calls (boundary s) then
    ({ s with compacting := true, method := method, coversTo := boundary s },
      [.compact method (boundary s)])
  else (s, [.compactSkipped "nothing_to_compact"])

/-- No compaction method produced a checkpoint: the owed Compact is dropped, and a starting or
running turn is stopped as a cancel does, with `history_refused` when the compaction was the repair
of a window a provider refused, else with `context_overflow`. With none open, an owed rewind can
proceed. -/
def compactFailed (s : State) (historyRefused : Bool) : State × List Effect :=
  appendRewind (stopTurn { s with compacting := false, method := "", coversTo := 0 }
    (if historyRefused then .historyRefused else .contextOverflow))

def recoverCall (s : State) (found : List String) (c : Call) : Call × List Effect :=
  match c.status with
  | .planning => (c, [.planTool c.id c.placement])
  | .planned | .started =>
    if found.contains c.id then
      ({ c with status := .started },
        if s.cancel != .none then [.attach c.id, .killTool c.id] else [.attach c.id])
    else if c.status == .started then ({ c with status := .marking }, [.markMayHaveRun c.id])
    else if s.cancel == .none && mayRun s.calls c.id && s.rewinds.isEmpty then (c, [.runTool c.id])
    else (c, [])
  | .marking => (c, [.markMayHaveRun c.id])
  | .done => (c, [])

def recoverCalls (s : State) (found : List String) : List Call → List Call × List Effect
  | [] => ([], [])
  | c :: cs => ((recoverCall s found c).1 :: (recoverCalls s found cs).1,
      (recoverCall s found c).2 ++ (recoverCalls s found cs).2)

/-- A Compact not yet confirmed is still owed: its boundary is above the newest checkpoint, covers
no input of the open model call, and splits no call. -/
def keepCompact (s : State) : Bool :=
  s.compacting && decide (s.floor < s.coversTo) && decide (s.coversTo ≤ s.seq) &&
    decide (s.coversTo ≤ s.shown) &&
    (unanswered s == 0 || decide (s.coversTo < unanswered s)) &&
    validBoundary s.calls s.coversTo

def recovered (s : State) (live exited : List String) : State × List Effect :=
  let after : State := { s with
      calls := (recoverCalls s (live ++ exited) s.calls).1,
      compacting := keepCompact s,
      method := if keepCompact s then s.method else "",
      coversTo := if keepCompact s then s.coversTo else 0 }
  let rewind := emitRewind after
  (rewind.1,
    (if s.phase == .starting then [.startTurn s.turn s.started] else []) ++
    (if s.cancel == .cancelling then
      [.applyCancel s.turn (killList (recoverCalls s (live ++ exited) s.calls).1) s.code] else []) ++
    (recoverCalls s (live ++ exited) s.calls).2 ++
    (if s.phase == .running && s.calling && s.rewinds.isEmpty then [.callModel s.turn s.step]
      else if s.phase == .ending then [.endTurn s.code (endListed s) s.endedBy] else []) ++
    (if keepCompact s then [.compact s.method s.coversTo] else []) ++
    (match s.session with
      | .ending => [endSessionEffect s]
      | .publishing => [.publishChildEnd s.parent]
      | _ => []) ++ rewind.2)

def step (s : State) (e : Event) : State × List Effect :=
  if s.lost then (s, [])
  else match e with
    | .opened p one => ({ s with parent := p, oneTurn := one }, [])
    | .input q wake => seqOfFresh s q (input · q wake)
    | .turnStarted q t => seqOfFresh s q (turnStarted · t)
    | .reply q t k r calls final fault => seqOfFresh s q (reply · q t k r calls final fault)
    | .toolPlanned q id ends => seqOfFresh s q (toolPlanned · id ends)
    | .toolStarted q id => (toolStarted (advance s q) id q, [])
    | .toolResult q id r => toolResult (advance s q) id q r
    | .cancelRequested q => seqOfFresh s q cancelRequested
    | .closeRequested q => seqOfFresh s q closeRequested
    | .limitReached t => limitReached s t
    | .cancelApplied q t c => seqOfFresh s q (cancelApplied · q t c)
    | .turnEnded q t code => seqOfFresh s q (turnEnded · q t code)
    | .checkpoint q c => seqOfFresh s q fun s => maybeRewind (checkpoint s c)
    | .rewindRequested q to => seqOfFresh s q (rewindRequested · q to)
    | .rewound q r c cleared reappended => seqOfFresh s q (rewound · r c cleared reappended)
    | .sessionEnded q _ => seqOfFresh s q sessionEnded
    | .childEndPublished q => seqOfFresh s q fun s => (childEndPublished s, [])
    | .leaseLost => ({ s with lost := true }, [])
    | .recovered live exited _ => recovered s live exited
    | .contextFull m => contextFull s m
    | .compactFailed r => compactFailed s r

/-- Runs `es` from `s` with `step`, answering the last state and every effect in order. -/
def runWith (step : State → Event → State × List Effect) : State → List Event → State × List Effect
  | s, [] => (s, [])
  | s, e :: es => ((runWith step (step s e).1 es).1, (step s e).2 ++ (runWith step (step s e).1 es).2)

def run : State → List Event → State × List Effect := runWith step

def admit (e : Entry) : Ack := ⟨e.seq, e.dup⟩

def accept (h : Head) (w : Write) (now : Int64) : Bool :=
  w.epoch == h.epoch && decide (now < h.expiresAt)

end AgentSession
