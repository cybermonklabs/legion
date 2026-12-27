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

def blocked (s : State) : Bool :=
  !s.stops.isEmpty || !s.held.isEmpty

def newest (s : State) : Int64 :=
  s.stops.foldl (fun n r => if n < r.seq then r.seq else n) 0

def quiet (s : State) : Bool :=
  s.phase == .idle && !anyOpen s.calls && !s.compacting && s.awaiting.isEmpty &&
    s.stops.all (·.asked)

def holdUnion (held origins : List String) : List String :=
  origins.foldl (fun acc origin => if acc.contains origin then acc else acc ++ [origin]) held

def markAsked (stops : List Stop) (request : Int64) : List Stop :=
  stops.map fun r => if r.seq == request then { r with asked := true } else r

def addChildren (awaiting children : List ChildAsk) : List ChildAsk :=
  children.foldl (fun acc child => if acc.any (fun a => decide (a = child)) then acc
    else acc ++ [child]) awaiting

def removeChild (awaiting : List ChildAsk) (child : String) (request : Int64) : List ChildAsk :=
  awaiting.filter fun a => !(a.child == child && a.request == request)

/-- `f` applied to the first wait of `incarnation`, or to a new wait appended when none is there
(Go's `withWait`). -/
def withWait (waits : List EvidenceWait) (incarnation : Incarnation)
    (f : EvidenceWait → EvidenceWait) : List EvidenceWait :=
  match waits with
  | [] => [f ⟨incarnation, 0, 0, false⟩]
  | w :: ws => if w.incarnation = incarnation then f w :: ws else w :: withWait ws incarnation f

/-- Every wait of `incarnation` removed (Go's `withoutWait`). -/
def withoutWait (waits : List EvidenceWait) (incarnation : Incarnation) : List EvidenceWait :=
  waits.filter fun w => decide (w.incarnation ≠ incarnation)

/-- The placement of the first call `id`, compared with `p` (Go's `placedOn`). -/
def placedOn (calls : List Call) (id : String) (p : Placement) : Bool :=
  match calls.find? (fun c => c.id == id) with
  | some c => c.placement == p
  | none => false

/-- A stop not completing yet partitions its previous settled inputs and the waiting inputs at
its seq, and is marked completing; a completing stop is left as it is. -/
def settleStop (r : Stop) (waiting : List Int64) : Stop × List Int64 :=
  if r.completing then (r, waiting)
  else
    ({ r with
      completing := true, settled := (r.settled ++ waiting).filter (fun q => decide (q < r.seq)) },
      (r.settled ++ waiting).filter fun q => decide (r.seq ≤ q))

/-- Each stop not completing yet, in order, settles the waiting inputs below its seq and is marked
completing; answers the stops, the inputs still waiting and each `CompleteStop`. -/
def settleStops : List Stop → List Int64 → List Stop × List Int64 × List Effect
  | [], waiting => ([], waiting, [])
  | r :: rs, waiting =>
    ((settleStop r waiting).1 :: (settleStops rs (settleStop r waiting).2).1,
      (settleStops rs (settleStop r waiting).2).2.1,
      (if r.completing then [] else [.completeStop r.seq (settleStop r waiting).1.settled]) ++
        (settleStops rs (settleStop r waiting).2).2.2)

/-- Re-emit completing stops after discarding no input: return any settled input at or above its
request to waiting, and emit only the inputs below it. -/
def repeatStops : List Stop → List Stop × List Int64 × List Effect
  | [] => ([], [], [])
  | r :: rs =>
    let tail := repeatStops rs
    if r.completing then
      let lower := r.settled.filter fun q => decide (q < r.seq)
      let upper := r.settled.filter fun q => decide (r.seq ≤ q)
      ({ r with settled := lower } :: tail.1, upper ++ tail.2.1,
        .completeStop r.seq lower :: tail.2.2)
    else (r :: tail.1, tail.2.1, tail.2.2)

def tryComplete (s : State) : State × List Effect :=
  if s.stops.isEmpty || !quiet s then (s, [])
  else if !s.awaitingEvidence.isEmpty then
    if s.evidenceRound < newest s && s.asking < newest s then
      ({ s with asking := newest s },
        [.endProcesses (newest s) (s.awaitingEvidence.map (·.incarnation))])
    else (s, [])
  else
    ({ s with stops := (settleStops s.stops s.waiting).1, waiting := (settleStops s.stops s.waiting).2.1 },
      (settleStops s.stops s.waiting).2.2)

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
  if blocked s then (s, [])
  else ({ s with step := s.step + 1, calling := true, joined := s.joined ++ s.waiting, waiting := [] },
    [.callModel s.turn (s.step + 1)])

/-- Unanswered inputs wait again when a turn reaches a budget or step limit. -/
def endWaits (_s : State) (code : TurnCode) : Bool :=
  code == .costLimit || code == .stepLimit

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
  if !wake then (s, [])
  else if s.phase != .idle || blocked s then ({ s with waiting := s.waiting ++ [q] }, [])
  else startTurn s (s.waiting ++ [q])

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

def reply (s : State) (q t k r : Int64) (calls : List ToolCall) (final : Bool) (fault : Fault) :
    State × List Effect :=
  if s.phase == .running && s.calling && t == s.turn && k == s.step then
    if fault != .none then endTurn (markShown (replied s r fault) r fault) fault.code
    else if blocked s || s.cancel != .none then afterClose (markShown (replied s r fault) r fault)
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
      if s.cancel == .none && mayRun s.calls id && !blocked s then [.runTool id] else [])
  else (s, [])

/-- A call the state holds no reply of, remembered as done, so no later reply runs it. -/
def tombstone (s : State) (id : String) (q : Int64) : Call :=
  ⟨id, .executor, s.turn, .done, q, q, false⟩

def toolStarted (s : State) (id : String) (q : Int64) (incarnation : Incarnation) : State :=
  let next :=
    if known s.calls id then
      { s with calls := s.calls.map fun c =>
          if c.id == id && (c.status == .planning || c.status == .planned) then
            { c with status := .started }
          else c }
    else { s with calls := s.calls ++ [tombstone s id q] }
  if incarnation.id != "" && !placedOn s.calls id .driver then
    { next with
      awaitingEvidence := withWait s.awaitingEvidence incarnation fun w =>
        { w with lastStarted := if w.lastStarted < q then q else w.lastStarted },
      evidenceRound := 0 }
  else next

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

/-- A `cancel_applied` of the current turn is followed with or without a standing cancel: a replay
reads the `cancel_applied` of a limit or a failed compaction without the driver event behind it. -/
def cancelApplied (s : State) (q t : Int64) (code : TurnCode) : State × List Effect :=
  if s.phase != .idle && s.cancel != .cancelled && t == s.turn then
    afterClose
      { s with
        cancel := .cancelled, code := code, calling := false, calls := closeUnstarted s.calls q }
  else (s, [])

/-- A step's state and effects, then `tryComplete` of that state, its effects after them. -/
def thenComplete (r : State × List Effect) : State × List Effect :=
  ((tryComplete r.1).1, r.2 ++ (tryComplete r.1).2)

def stopRequested (s : State) (q : Int64) (origins : List String) : State × List Effect :=
  thenComplete (stopTurn { s with
    stops := s.stops ++ [⟨q, false, false, []⟩], held := holdUnion s.held origins } .cancelled)

def childrenStopping (s : State) (request : Int64) (children : List ChildAsk) : State × List Effect :=
  tryComplete { s with
    stops := markAsked s.stops request, awaiting := addChildren s.awaiting children }

def childStopped (s : State) (child : String) (request : Int64) : State × List Effect :=
  tryComplete { s with awaiting := removeChild s.awaiting child request }

def holdSet (s : State) (origins : List String) : State × List Effect :=
  stopTurn { s with held := holdUnion s.held origins } .cancelled

def resumeWaiting (s : State) : State × List Effect :=
  if !blocked s && s.phase == .idle && !s.waiting.isEmpty then startTurn s s.waiting
  else (s, [])

def holdReleased (s : State) (origin : String) : State × List Effect :=
  resumeWaiting { s with held := s.held.filter (· != origin) }

def stopComplete (s : State) (request : Int64) : State × List Effect :=
  let stops := s.stops.filter fun r => r.seq != request
  resumeWaiting { s with
    stops := stops, asking := if stops.isEmpty then 0 else s.asking,
    evidenceRound := if stops.isEmpty then 0 else s.evidenceRound }

/-- Apply an end report to its first eligible wait only. Other waits, including stale or lost
waits for the same incarnation, remain until their own evidence or a fence. -/
def endFirstWait (waits : List EvidenceWait) (incarnation : Incarnation) (cutoff : Int64)
    (scope : EvidenceScope) : List EvidenceWait :=
  match waits with
  | [] => []
  | w :: ws =>
    if w.incarnation = incarnation && w.lastStarted ≤ cutoff then
      if w.lost && scope != .sessionCgroup then { w with covered := cutoff } :: ws else ws
    else w :: endFirstWait ws incarnation cutoff scope

def processesEnded (s : State) (incarnation : Incarnation) (cutoff : Int64)
    (scope : EvidenceScope) : State × List Effect :=
  tryComplete { s with awaitingEvidence := endFirstWait s.awaitingEvidence incarnation cutoff scope }

def processesLost (s : State) (incarnation : Incarnation) : State × List Effect :=
  ({ s with awaitingEvidence := withWait s.awaitingEvidence incarnation fun w => { w with lost := true } },
    [])

def callsFenced (s : State) (incarnation : Incarnation) : State × List Effect :=
  tryComplete { s with awaitingEvidence := withoutWait s.awaitingEvidence incarnation }

def evidenceAsked (s : State) (request : Int64) : State :=
  if !s.stops.isEmpty && request == newest s then { s with evidenceRound := request } else s

/-- A stop of `request` that is completing. -/
def refused (request : Int64) (r : Stop) : Bool :=
  r.seq == request && r.completing

/-- A refused completion: each completing stop of `request` is pending again, and the inputs it
settled wait again, sorted with the waiting ones; nothing is emitted. Each input keeps its count. -/
def completeRefused (s : State) (request : Int64) : State × List Effect :=
  if s.stops.any (refused request) then
    ({ s with
        waiting := (s.waiting ++ (s.stops.filter (refused request)).flatMap (·.settled)).mergeSort
          fun a b => decide (a ≤ b)
        stops := s.stops.map fun r =>
          if refused request r then { r with completing := false, settled := [] } else r }, [])
  else (s, [])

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
    if blocked (endedState s q code) then tryComplete (endedState s q code)
    else resumeWaiting (endedState s q code)
  else (s, [])

def checkpoint (s : State) (coversTo : Int64) : State :=
  { s with
    compacting := false, method := "", coversTo := 0,
    floor := if s.floor < coversTo then coversTo else s.floor,
    calls := s.calls.filter fun c =>
      c.status != .done || (if s.floor < coversTo then coversTo else s.floor) < c.closed }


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
  if s.compacting then (s, [])
  else if blocked s then (s, [.compactSkipped "stopping"])
  else if s.floor < boundary s && boundary s ≤ s.seq && boundary s ≤ s.shown &&
      validBoundary s.calls (boundary s) then
    ({ s with compacting := true, method := method, coversTo := boundary s },
      [.compact method (boundary s)])
  else (s, [.compactSkipped "nothing_to_compact"])

/-- No compaction method produced a checkpoint: the owed Compact is dropped, and a starting or
running turn is stopped as a cancel does, with `history_refused` when the compaction was the repair
of a window a provider refused, else with `context_overflow`; with none open the next input tries
again. -/
def compactFailed (s : State) (historyRefused stopping : Bool) : State × List Effect :=
  let cleared := { s with compacting := false, method := "", coversTo := 0 }
  if stopping then tryComplete cleared
  else thenComplete (stopTurn cleared (if historyRefused then .historyRefused else .contextOverflow))

def recoverCall (s : State) (found : List String) (c : Call) : Call × List Effect :=
  match c.status with
  | .planning => (c, [.planTool c.id c.placement])
  | .planned | .started =>
    if found.contains c.id then
      ({ c with status := .started },
        if s.cancel != .none then [.attach c.id, .killTool c.id] else [.attach c.id])
    else if c.status == .started then ({ c with status := .marking }, [.markMayHaveRun c.id])
    else if s.cancel == .none && mayRun s.calls c.id && !blocked s then (c, [.runTool c.id])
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
  let calls := (recoverCalls s (live ++ exited) s.calls).1
  let stopping := s.compacting && blocked s
  let keep := keepCompact s
  let retain := stopping || keep
  let base := { s with
    calls := calls, compacting := retain, asking := s.evidenceRound,
    method := if retain then s.method else "", coversTo := if retain then s.coversTo else 0 }
  let repeats :=
    if quiet base && base.awaitingEvidence.isEmpty then repeatStops base.stops
    else (base.stops, [], [])
  let base' := { base with stops := repeats.1, waiting := base.waiting ++ repeats.2.1 }
  ((tryComplete base').1,
    (if s.phase == .starting then [.startTurn s.turn s.started] else []) ++
    (if s.cancel == .cancelling then [.applyCancel s.turn (killList calls) s.code] else []) ++
    (recoverCalls s (live ++ exited) s.calls).2 ++
    (if s.phase == .running && s.calling && !blocked s then [.callModel s.turn s.step]
      else if s.phase == .ending then [.endTurn s.code (endListed s) s.endedBy] else []) ++
    (if stopping then [.compactSkipped "stopping"]
      else if keep then [.compact s.method s.coversTo] else []) ++
    repeats.2.2 ++ (tryComplete base').2)

def step (s : State) (e : Event) : State × List Effect :=
  if s.lost then (s, [])
  else match e with
    | .opened p => ({ s with parent := p }, [])
    | .input q wake => seqOfFresh s q (input · q wake)
    | .turnStarted q t => seqOfFresh s q (turnStarted · t)
    | .reply q t k r calls final fault => seqOfFresh s q (reply · q t k r calls final fault)
    | .toolPlanned q id ends => seqOfFresh s q (toolPlanned · id ends)
    | .toolStarted q id incarnation => (toolStarted (advance s q) id q incarnation, [])
    | .toolResult q id r => toolResult (advance s q) id q r
    | .cancelRequested q => seqOfFresh s q cancelRequested
    | .limitReached t => limitReached s t
    | .cancelApplied q t c => seqOfFresh s q (cancelApplied · q t c)
    | .turnEnded q t code => seqOfFresh s q (turnEnded · q t code)
    | .checkpoint q c => seqOfFresh s q fun s => tryComplete (checkpoint s c)
    | .leaseLost => ({ s with lost := true }, [])
    | .recovered live exited _ => recovered s live exited
    | .contextFull m => contextFull s m
    | .compactFailed r stopping => compactFailed s r stopping
    | .stopRequested q origins => seqOfFresh s q (stopRequested · q origins)
    | .childrenStopping q request children => seqOfFresh s q (childrenStopping · request children)
    | .childStopped q child request => seqOfFresh s q (childStopped · child request)
    | .stopComplete q request => seqOfFresh s q (stopComplete · request)
    | .holdSet q origins => seqOfFresh s q (holdSet · origins)
    | .holdReleased q origin => seqOfFresh s q (holdReleased · origin)
    | .processesEnded q incarnation _ cutoff scope =>
      seqOfFresh s q (processesEnded · incarnation cutoff scope)
    | .processesLost q incarnation => seqOfFresh s q (processesLost · incarnation)
    | .callsFenced q incarnation => seqOfFresh s q (callsFenced · incarnation)
    | .evidenceAsked q request _ => seqOfFresh s q fun s => (evidenceAsked s request, [])
    | .completeRefused request => completeRefused s request
    | .retryStops => tryComplete s

/-- Runs `es` from `s` with `step`, answering the last state and every effect in order. -/
def runWith (step : State → Event → State × List Effect) : State → List Event → State × List Effect
  | s, [] => (s, [])
  | s, e :: es => ((runWith step (step s e).1 es).1, (step s e).2 ++ (runWith step (step s e).1 es).2)

def run : State → List Event → State × List Effect := runWith step

def admit (e : Entry) : Ack := ⟨e.seq, e.dup⟩

def accept (h : Head) (w : Write) (now : Int64) : Bool :=
  w.epoch == h.epoch && decide (now < h.expiresAt)

end AgentSession
