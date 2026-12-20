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

/-- The state knows the call and holds no sign that it started or finished. -/
def mayRun (calls : List Call) (id : String) : Bool :=
  (calls.all fun c => c.id != id || c.status == .planning || c.status == .planned) && known calls id

/-- Each call a cancel kills: those that may have a process. -/
def killList (calls : List Call) : List String :=
  (calls.filter fun c => c.status == .planned || c.status == .started).map (·.id)

def startTurn (s : State) (inputs : List Int64) : State × List Effect :=
  ({ s with
      turn := s.turn + 1, phase := .starting, step := 0, calling := false, cancel := .none,
      taken := inputs, waiting := [] },
    [.startTurn (s.turn + 1) inputs])

def callModel (s : State) : State × List Effect :=
  ({ s with step := s.step + 1, calling := true, taken := s.taken ++ s.waiting, waiting := [] },
    [.callModel s.turn (s.step + 1)])

/-- Ends the turn with `code`, by the result of call `endedBy`, or by nothing where it is `""`
(Go's `endTurn` and `endTurnBy`). -/
def endTurn (s : State) (code : TurnCode) (endedBy : String := "") : State × List Effect :=
  ({ s with phase := .ending, code := code, endedBy := endedBy, calling := false },
    [.endTurn code s.taken endedBy])

def input (s : State) (q : Int64) (wake : Bool) : State × List Effect :=
  if !wake || s.session != .active then (s, [])
  else if s.phase != .idle then ({ s with waiting := s.waiting ++ [q] }, [])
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

def reply (s : State) (q t k : Int64) (calls : List ToolCall) (final : Bool) (fault : Fault) :
    State × List Effect :=
  if s.phase == .running && s.calling && t == s.turn && k == s.step then
    if fault != .none then endTurn { s with calling := false } fault.code
    else if (addCalls s.turn q s.calls calls).2 != [] then
      ({ s with calling := false, calls := (addCalls s.turn q s.calls calls).1 },
        (addCalls s.turn q s.calls calls).2)
    else if !final || s.waiting != [] then callModel { s with calling := false }
    else endTurn { s with calling := false } .done
  else (s, [])

def toolPlanned (s : State) (id : String) (endsTurn : Bool) : State × List Effect :=
  if hasStatus s.calls id .planning then
    ({ s with calls := s.calls.map fun c =>
        if c.id == id && c.status == .planning then { c with status := .planned, endsTurn := endsTurn }
        else c },
      if s.cancel == .none && mayRun s.calls id then [.runTool id] else [])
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

def toolResult (s : State) (id : String) (q : Int64) : State × List Effect :=
  if !known s.calls id then ({ s with calls := s.calls ++ [tombstone s id q] }, [])
  else if !hasOpen s.calls id then (s, [])
  else afterClose { s with calls := s.calls.map fun c =>
    if c.id == id && c.status != .done then { c with status := .done, closed := q } else c }

def cancelRequested (s : State) : State × List Effect :=
  if (s.phase == .starting || s.phase == .running) && s.cancel == .none then
    if s.phase == .running && !anyOpen s.calls then
      ((endTurn { s with cancel := .cancelling, code := .cancelled, calling := false } .cancelled).1,
        Effect.applyCancel s.turn (killList s.calls) :: (killList s.calls).map .killTool ++
          (endTurn { s with cancel := .cancelling, code := .cancelled, calling := false } .cancelled).2)
    else
      ({ s with cancel := .cancelling, code := .cancelled, calling := false },
        Effect.applyCancel s.turn (killList s.calls) :: (killList s.calls).map .killTool)
  else (s, [])

def cancelApplied (s : State) (q t : Int64) : State × List Effect :=
  if s.cancel == .cancelling && t == s.turn then
    afterClose { s with cancel := .cancelled, calls := s.calls.map fun c =>
      if c.status == .planning || c.status == .planned then { c with status := .done, closed := q }
      else c }
  else (s, [])

def endSessionClosed (s : State) : State × List Effect :=
  ({ s with session := .ending, endCode := .closed, waiting := [] }, [.endSession .closed])

/-- A close cancels an open turn as a cancel does and ends the session when the turn ends, at once
when no turn is open. -/
def closeRequested (s : State) : State × List Effect :=
  if s.session != .active then (s, [])
  else if s.phase == .idle then endSessionClosed s
  else if s.phase == .ending then ({ s with session := .closing }, [])
  else cancelRequested { s with session := .closing }

/-- Each call that never started, closed at seq `q`. -/
def closeUnstarted (calls : List Call) (q : Int64) : List Call :=
  calls.map fun c =>
    if c.status == .planning || c.status == .planned then { c with status := .done, closed := q } else c

/-- The state a limit leaves: a standing cancel with code `cost_limit`, no model call, and every
call that never started closed. -/
def limitState (s : State) : State :=
  { s with
    cancel := .cancelled, code := .costLimit, calling := false,
    calls := closeUnstarted s.calls s.seq }

/-- A limit kills the turn's calls that may have a process and closes those that never started;
the turn ends with `cost_limit` once it waits on nothing. -/
def limitReached (s : State) (t : Int64) : State × List Effect :=
  if (s.phase == .starting || s.phase == .running) && t == s.turn && s.cancel == .none then
    if s.phase == .running && !anyOpen (closeUnstarted s.calls s.seq) then
      ((endTurn (limitState s) .costLimit).1,
        (killList s.calls).map .killTool ++ (endTurn (limitState s) .costLimit).2)
    else (limitState s, (killList s.calls).map .killTool)
  else (s, [])

def turnEnded (s : State) (t : Int64) (code : TurnCode) : State × List Effect :=
  if s.phase == .ending && t == s.turn then
    if s.session == .closing then endSessionClosed { s with phase := .idle, taken := [] }
    else if s.parent != "" && s.session == .active then
      ({ s with phase := .idle, taken := [], session := .ending, endCode := code, waiting := [] },
        [.endSession code])
    else if s.waiting != [] then startTurn { s with phase := .idle, taken := [] } s.waiting
    else ({ s with phase := .idle, taken := [] }, [])
  else (s, [])

def checkpoint (s : State) (coversTo : Int64) : State :=
  { s with
    compacting := false, method := "", coversTo := 0,
    floor := if s.floor < coversTo then coversTo else s.floor,
    calls := s.calls.filter fun c =>
      c.status != .done || (if s.floor < coversTo then coversTo else s.floor) < c.closed }

def sessionEnded (s : State) : State × List Effect :=
  if s.session == .ending then
    if s.parent == "" then ({ s with session := .closed }, [])
    else ({ s with session := .publishing }, [.publishChildEnd s.parent])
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

/-- The newest seq that splits no call, found by moving below each call that splits it. -/
def boundary (s : State) : Int64 :=
  lower s.calls (s.calls.length + 1) s.seq

/-- A compaction request: a checkpoint up to the newest boundary, or `compactSkipped` when no
boundary is above the newest checkpoint; nothing while a compaction runs, whose outcome ends the
request. -/
def contextFull (s : State) (method : String) : State × List Effect :=
  if s.compacting then (s, [])
  else if s.floor < boundary s && validBoundary s.calls (boundary s) then
    ({ s with compacting := true, method := method, coversTo := boundary s },
      [.compact method (boundary s)])
  else (s, [.compactSkipped "nothing_to_compact"])

/-- No compaction method produced a checkpoint: the owed Compact is dropped, and a running turn
ends with `context_overflow`; with none running the next input tries again. -/
def compactFailed (s : State) : State × List Effect :=
  if s.phase == .running then
    endTurn { s with compacting := false, method := "", coversTo := 0 } .contextOverflow
  else ({ s with compacting := false, method := "", coversTo := 0 }, [])

def recoverCall (s : State) (found : List String) (c : Call) : Call × List Effect :=
  match c.status with
  | .planning => (c, [.planTool c.id c.placement])
  | .planned | .started =>
    if found.contains c.id then
      ({ c with status := .started },
        if s.cancel != .none then [.attach c.id, .killTool c.id] else [.attach c.id])
    else if c.status == .started then ({ c with status := .marking }, [.markMayHaveRun c.id])
    else if s.cancel == .none && mayRun s.calls c.id then (c, [.runTool c.id])
    else (c, [])
  | .marking => (c, [.markMayHaveRun c.id])
  | .done => (c, [])

def recoverCalls (s : State) (found : List String) : List Call → List Call × List Effect
  | [] => ([], [])
  | c :: cs => ((recoverCall s found c).1 :: (recoverCalls s found cs).1,
      (recoverCall s found c).2 ++ (recoverCalls s found cs).2)

/-- A Compact not yet confirmed is still owed: its boundary is above the newest checkpoint and
splits no call. -/
def keepCompact (s : State) : Bool :=
  s.compacting && decide (s.floor < s.coversTo) && validBoundary s.calls s.coversTo

def recovered (s : State) (live exited : List String) : State × List Effect :=
  ({ s with
      calls := (recoverCalls s (live ++ exited) s.calls).1,
      compacting := keepCompact s,
      method := if keepCompact s then s.method else "",
      coversTo := if keepCompact s then s.coversTo else 0 },
    (if s.phase == .starting then [.startTurn s.turn s.taken] else []) ++
    (if s.cancel == .cancelling then
      [.applyCancel s.turn (killList (recoverCalls s (live ++ exited) s.calls).1)] else []) ++
    (recoverCalls s (live ++ exited) s.calls).2 ++
    (if s.phase == .running && s.calling then [.callModel s.turn s.step]
      else if s.phase == .ending then [.endTurn s.code s.taken s.endedBy] else []) ++
    (if keepCompact s then [.compact s.method s.coversTo] else []) ++
    (match s.session with
      | .ending => [.endSession s.endCode]
      | .publishing => [.publishChildEnd s.parent]
      | _ => []))

def step (s : State) (e : Event) : State × List Effect :=
  if s.lost then (s, [])
  else match e with
    | .opened p => ({ s with parent := p }, [])
    | .input q wake => seqOfFresh s q (input · q wake)
    | .turnStarted q t => seqOfFresh s q (turnStarted · t)
    | .reply q t k calls final fault => seqOfFresh s q (reply · q t k calls final fault)
    | .toolPlanned q id ends => seqOfFresh s q (toolPlanned · id ends)
    | .toolStarted q id => (toolStarted (advance s q) id q, [])
    | .toolResult q id _ => toolResult (advance s q) id q
    | .cancelRequested q => seqOfFresh s q cancelRequested
    | .closeRequested q => seqOfFresh s q closeRequested
    | .limitReached t => limitReached s t
    | .cancelApplied q t => seqOfFresh s q (cancelApplied · q t)
    | .turnEnded q t code => seqOfFresh s q (turnEnded · t code)
    | .checkpoint q c => seqOfFresh s q fun s => (checkpoint s c, [])
    | .sessionEnded q _ => seqOfFresh s q sessionEnded
    | .childEndPublished q => seqOfFresh s q fun s => (childEndPublished s, [])
    | .leaseLost => ({ s with lost := true }, [])
    | .recovered live exited _ => recovered s live exited
    | .contextFull m => contextFull s m
    | .compactFailed => compactFailed s

/-- Runs `es` from `s` with `step`, answering the last state and every effect in order. -/
def runWith (step : State → Event → State × List Effect) : State → List Event → State × List Effect
  | s, [] => (s, [])
  | s, e :: es => ((runWith step (step s e).1 es).1, (step s e).2 ++ (runWith step (step s e).1 es).2)

def run : State → List Event → State × List Effect := runWith step

def admit (e : Entry) : Ack := ⟨e.seq, e.dup⟩

def accept (h : Head) (w : Write) (now : Int64) : Bool :=
  w.epoch == h.epoch && decide (now < h.expiresAt)

end AgentSession
