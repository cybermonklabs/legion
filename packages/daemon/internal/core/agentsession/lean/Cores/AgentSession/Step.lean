import Cores.AgentSession.Window
import Cores.AgentSession.Evidence

namespace AgentSession

def seqOfFresh (s : State) (q : Int64) (f : State → State × List Effect) : State × List Effect :=
  if s.seq < q then f { s with seq := q } else (s, [])

def advance (s : State) (q : Int64) : State :=
  if s.seq < q then { s with seq := q } else s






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

def endWaits (_s : State) (code : TurnCode) : Bool :=
  code == .costLimit || code == .stepLimit

def settleInputs (s : State) (code : TurnCode) : State :=
  if endWaits s code then s else { s with taken := s.taken ++ s.joined, joined := [] }

def endListed (s : State) : List Int64 :=
  s.started ++ s.taken

def endTurn (s : State) (code : TurnCode) (endedBy : String := "") : State × List Effect :=
  let settled := settleInputs s code
  ({ settled with phase := .ending, code := code, endedBy := endedBy, calling := false },
    [.endTurn code (endListed settled) endedBy])

def input (s : State) (q : Int64) (wake : Bool) : State × List Effect :=
  if !wake then (s, [])
  else if s.phase != .idle || blocked s then ({ s with waiting := s.waiting ++ [q] }, [])
  else startTurn s (s.waiting ++ [q])

def turnStarted (s : State) (t : Int64) : State × List Effect :=
  if s.phase == .starting && t == s.turn then
    if s.cancel != .none then endTurn { s with phase := .running } s.code
    else callModel { s with phase := .running }
  else (s, [])

def addCalls (turn q : Int64) : List Call → List ToolCall → List Call × List Effect
  | calls, [] => (calls, [])
  | calls, tc :: rest =>
    if known calls tc.id then addCalls turn q calls rest
    else
      let planned := addCalls turn q (calls ++ [⟨tc.id, tc.placement, turn, .planning, q, 0, false⟩]) rest
      (planned.1, .planTool tc.id tc.placement :: planned.2)

def replied (s : State) (requestSeq : Int64) (fault : Fault) : State :=
  let seen := fun q : Int64 => fault.answered && decide (0 < requestSeq ∧ q ≤ requestSeq)
  { s with
    calling := false
    taken := s.taken ++ (if fault = .stepLimit then [] else s.joined) ++ s.waiting.takeWhile seen
    joined := if fault = .stepLimit then s.joined else []
    waiting := s.waiting.dropWhile seen }

def markShown (s : State) (r : Int64) (fault : Fault) : State :=
  { s with shown := if fault.answered && s.shown < r then r else s.shown }

def endsBy (calls : List Call) (turn : Int64) : Option String :=
  (calls.find? fun c => c.turn == turn && c.endsTurn && c.status == .done).map (·.id)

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
    else
      let planned := addCalls s.turn q s.calls calls
      let answered := markShown (replied s r fault) r fault
      if planned.2 != [] then ({ answered with calls := planned.1 }, planned.2)
      else if !final || answered.waiting != [] then callModel answered
      else endTurn answered .done
  else (s, [])

def toolPlanned (s : State) (id : String) (endsTurn : Bool) : State × List Effect :=
  if hasStatus s.calls id .planning then
    ({ s with calls := s.calls.map fun c =>
        if c.id == id && c.status == .planning then { c with status := .planned, endsTurn := endsTurn }
        else c },
      if s.cancel == .none && mayRun s.calls id && !blocked s then [.runTool id] else [])
  else (s, [])

def tombstone (s : State) (id : String) (q : Int64) : Call :=
  ⟨id, .executor, s.turn, .done, q, q, false⟩

def noteIncarnation (s : State) (q : Int64) (incarnation : Incarnation) : State :=
  { s with
    awaitingEvidence := withWait s.awaitingEvidence incarnation fun w =>
      { w with lastStarted := if w.lastStarted < q then q else w.lastStarted },
    evidenceRound := 0 }

def toolStarted (s : State) (id : String) (q : Int64) (incarnation : Incarnation) : State :=
  let next :=
    if known s.calls id then
      { s with calls := s.calls.map fun c =>
          if c.id == id && (c.status == .planning || c.status == .planned) then
            { c with status := .started }
          else c }
    else { s with calls := s.calls ++ [tombstone s id q] }
  if incarnation.id != "" && !placedOn s.calls id .driver then
    noteIncarnation next q incarnation
  else next

def toolResult (s : State) (id : String) (q : Int64) (r : ResultStatus) : State × List Effect :=
  if !known s.calls id then ({ s with calls := s.calls ++ [tombstone s id q] }, [])
  else if !hasOpen s.calls id then (s, [])
  else afterClose { s with calls := s.calls.map fun c =>
    if c.id == id && c.status != .done then
      { c with status := .done, closed := q, endsTurn := c.endsTurn && r == .ok } else c }

def closeUnstarted (calls : List Call) (q : Int64) : List Call :=
  calls.map fun c =>
    if c.status == .planning || c.status == .planned then { c with status := .done, closed := q } else c

def stoppedState (s : State) (code : TurnCode) : State :=
  { s with cancel := .cancelling, code := code, calling := false }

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

def cancelApplied (s : State) (q t : Int64) (code : TurnCode) : State × List Effect :=
  if s.phase != .idle && s.cancel != .cancelled && t == s.turn then
    afterClose
      { s with
        cancel := .cancelled, code := code, calling := false, calls := closeUnstarted s.calls q }
  else (s, [])

def thenComplete (r : State × List Effect) : State × List Effect :=
  let next := tryComplete r.1
  (next.1, r.2 ++ next.2)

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

def refused (request : Int64) (r : Stop) : Bool :=
  r.seq == request && r.completing

def completeRefused (s : State) (request : Int64) : State × List Effect :=
  if s.stops.any (refused request) then
    ({ s with
        waiting := (s.waiting ++ (s.stops.filter (refused request)).flatMap (·.settled)).mergeSort
          fun a b => decide (a ≤ b)
        stops := s.stops.map fun r =>
          if refused request r then { r with completing := false, settled := [] } else r }, [])
  else (s, [])

def limitReached (s : State) (t : Int64) : State × List Effect :=
  if t == s.turn && (s.phase == .starting || s.phase == .running) && s.cancel == .none then
    (s, Effect.applyCancel s.turn (killList s.calls) .costLimit :: (killList s.calls).map .killTool)
  else (s, [])

def endedState (s : State) (q : Int64) (code : TurnCode) : State :=
  { (if s.phase == .ending then s else settleInputs s code) with
    phase := .idle, started := [], taken := [], joined := [],
    waiting := (if s.phase == .ending then s else settleInputs s code).joined ++ s.waiting,
    code := code, calling := false, calls := closeUnstarted s.calls q }

def turnEnded (s : State) (q t : Int64) (code : TurnCode) : State × List Effect :=
  if s.phase != .idle && t == s.turn then
    if blocked (endedState s q code) then tryComplete (endedState s q code)
    else resumeWaiting (endedState s q code)
  else (s, [])


def compactFailed (s : State) (historyRefused stopping interrupted : Bool) : State × List Effect :=
  let cleared := { s with compacting := false, method := "", coversTo := 0 }
  if stopping || interrupted then tryComplete cleared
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
  | c :: cs =>
    let current := recoverCall s found c
    let tail := recoverCalls s found cs
    (current.1 :: tail.1, current.2 ++ tail.2)


def recovered (s : State) (live exited : List String) : State × List Effect :=
  let recoveredCalls := recoverCalls s (live ++ exited) s.calls
  let calls := recoveredCalls.1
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
  let complete := tryComplete base'
  (complete.1,
    (if s.phase == .starting then [.startTurn s.turn s.started] else []) ++
    (if s.cancel == .cancelling then [.applyCancel s.turn (killList calls) s.code] else []) ++
    recoveredCalls.2 ++
    (if s.phase == .running && s.calling && !blocked s then [.callModel s.turn s.step]
      else if s.phase == .ending then [.endTurn s.code (endListed s) s.endedBy] else []) ++
    (if stopping then [.compactSkipped "stopping"]
      else if keep then [.compact s.method s.coversTo] else []) ++
    repeats.2.2 ++ complete.2)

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
    | .compactFailed r stopping interrupted => compactFailed s r stopping interrupted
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
    | .launchReserved q i => seqOfFresh s q fun s' => (noteIncarnation s' q i, [])

def runWith (step : State → Event → State × List Effect) : State → List Event → State × List Effect
  | s, [] => (s, [])
  | s, e :: es =>
    let current := step s e
    let tail := runWith step current.1 es
    (tail.1, current.2 ++ tail.2)

def run : State → List Event → State × List Effect := runWith step

def admit (e : Entry) : Ack := ⟨e.seq, e.dup⟩

def accept (h : Head) (w : Write) (now : Int64) : Bool :=
  w.epoch == h.epoch && decide (now < h.expiresAt)

end AgentSession
