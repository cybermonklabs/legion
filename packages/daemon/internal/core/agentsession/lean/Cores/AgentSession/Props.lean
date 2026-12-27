import Cores.AgentSession.Step

/-!
# `AgentSession.Props`: the eight properties, each of any step, accept or admit

Each property takes the function it holds of, so a planted fault (`Faults/`) can state that its
faulted function breaks it, and `Proofs` that the copy's own holds it. The words are those of the
plan's contract.
-/

namespace AgentSession

/-- `e` is a log fact that call `id` started or finished. -/
def Event.reports : Event → String → Bool
  | .toolStarted _ c _, id => c == id
  | .toolResult _ c _, id => c == id
  | _, _ => false

def Event.isCheckpoint : Event → Bool
  | .checkpoint .. => true
  | _ => false

def Event.isRecovered : Event → Bool
  | .recovered .. => true
  | _ => false

/-- A starting or running turn blocked by a stop or hold has a standing cancel. -/
def StopInvariant (s : State) : Prop :=
  s.stops ≠ [] ∨ s.held ≠ [] →
    s.cancel ≠ .none ∨ s.phase = .idle ∨ s.phase = .ending

/-- `stopInv`: the start of every session holds `StopInvariant`, and every step keeps it. -/
def StopInv (st : State → Event → State × List Effect) : Prop :=
  StopInvariant (default : State) ∧
    ∀ s e, StopInvariant s → StopInvariant (st s e).1

/-- A stop or a hold is pending. -/
def Stopping (s : State) : Prop := s.stops ≠ [] ∨ s.held ≠ []

/-- `stopAfterWork`: a `CompleteStop r ins` comes only from a state where the stop `r` is
completing with `settled = ins`, every stop's children are recorded, the turn is idle, no call is
open, no compaction runs, no incarnation waits for evidence, no child is still stopping, and every
settled input is below `r`. -/
def StopAfterWork (st : State → Event → State × List Effect) : Prop :=
  ∀ s e r ins, StopInvariant s → .completeStop r ins ∈ (st s e).2 →
    (∃ x ∈ (st s e).1.stops, x.seq = r ∧ x.completing = true ∧ x.settled = ins) ∧
    (∀ x ∈ (st s e).1.stops, x.asked = true) ∧ (st s e).1.phase = .idle ∧
    anyOpen (st s e).1.calls = false ∧ (st s e).1.compacting = false ∧
    (st s e).1.awaitingEvidence = [] ∧ (st s e).1.awaiting = [] ∧ ∀ q ∈ ins, q < r

/-- `refusedStopRetries`: after `CompleteRefused r` while the stop `r` is completing, the stop is
pending and not completing, its settled inputs wait again, and nothing is emitted (the driver's
`RetryStops` tries again). -/
def RefusedStopRetries (st : State → Event → State × List Effect) : Prop :=
  ∀ s r x, s.lost = false → x ∈ s.stops → x.seq = r → x.completing = true →
    (st s (.completeRefused r)).2 = [] ∧
    (∃ y ∈ (st s (.completeRefused r)).1.stops, y.seq = r) ∧
    (∀ y ∈ (st s (.completeRefused r)).1.stops, y.seq = r → y.completing = false) ∧
    ∀ q ∈ x.settled, q ∈ (st s (.completeRefused r)).1.waiting

/-- `noStaleEvidence`: a report whose cutoff is below the incarnation's last start, or a report of
one generation for a lost incarnation, leaves the incarnation waiting. -/
def NoStaleEvidence (st : State → Event → State × List Effect) : Prop :=
  ∀ s w q i g c sc, w ∈ s.awaitingEvidence → w.incarnation = i →
    (c < w.lastStarted ∨ (w.lost = true ∧ sc = .generation)) →
    ∃ w' ∈ (st s (.processesEnded q i g c sc)).1.awaitingEvidence, w'.incarnation = i

/-- `noWorkWhileStopping`: a step after which a stop or a hold is pending runs no call and calls
no model, and starts a turn only as `Recovered` restarting the current one. -/
def NoWorkWhileStopping (st : State → Event → State × List Effect) : Prop :=
  ∀ s e, StopInvariant s → Stopping (st s e).1 →
    (∀ id, .runTool id ∉ (st s e).2) ∧ (∀ t k, .callModel t k ∉ (st s e).2) ∧
    ∀ t ins, .startTurn t ins ∈ (st s e).2 → e.isRecovered = true ∧ t = s.turn

/-- `noCompactWhileStopping`: a step after which a stop or a hold is pending asks for no
compaction. -/
def NoCompactWhileStopping (st : State → Event → State × List Effect) : Prop :=
  ∀ s e, Stopping (st s e).1 → ∀ m b, .compact m b ∉ (st s e).2

/-- `inputStartsIdleSession`: a wake input of an idle session with nothing pending starts a turn
that holds it. -/
def InputStartsIdleSession (st : State → Event → State × List Effect) : Prop :=
  ∀ s q, s.lost = false → s.phase = .idle → s.stops = [] → s.held = [] → s.seq < q →
    ∃ t ins, (st s (.input q true)).2 = [.startTurn t ins] ∧ q ∈ ins

/-- `continuesAfterStop`: an idle session with waiting inputs starts a turn holding them when its
only pending stop completes with no hold left, or when its only hold is released with no stop
left; releasing one of two distinct holds starts nothing. -/
def ContinuesAfterStop (st : State → Event → State × List Effect) : Prop :=
  (∀ s q r, s.lost = false → s.phase = .idle → s.waiting ≠ [] → s.stops = [r] → s.held = [] →
    s.seq < q → ∃ t ins, (st s (.stopComplete q r.seq)).2 = [.startTurn t ins] ∧ s.waiting <:+ ins) ∧
  (∀ s q o, s.lost = false → s.phase = .idle → s.waiting ≠ [] → s.stops = [] → s.held = [o] →
    s.seq < q → ∃ t ins, (st s (.holdReleased q o)).2 = [.startTurn t ins] ∧ s.waiting <:+ ins) ∧
  (∀ s q o₁ o₂, s.held = [o₁, o₂] → o₁ ≠ o₂ →
    ∀ t ins, .startTurn t ins ∉ (st s (.holdReleased q o₁)).2)

/-- The inputs held by the turn, the waiting list and pending stop settlements. -/
def pending (s : State) : List Int64 :=
  s.started ++ (s.taken ++ (s.joined ++ (s.waiting ++ s.stops.flatMap (·.settled))))

/-- The input an event adds to the session: a committed wake input. -/
def admits (s : State) : Event → List Int64
  | .input q wake => if wake && decide (s.seq < q) && !s.lost then [q] else []
  | _ => []

/-- The inputs a log record lists as a turn's: a `turn_ended` of the current turn lists those its
`EndTurn` settled (`started ++ taken` while it is ending), and otherwise what its code's rule
lists, since no `EndTurn` came first. -/
def listsAt (s : State) : Event → List Int64
  | .turnEnded q t code =>
    if !s.lost && decide (s.seq < q) && s.phase != .idle && t == s.turn then
      endListed (if s.phase == .ending then s else settleInputs s code)
    else []
  | .stopComplete q request =>
    if !s.lost && decide (s.seq < q) then
      s.stops.flatMap fun r => if r.seq == request then r.settled else []
    else []
  | _ => []

/-- Input accounting compares occurrences, not the order of accounting buckets. For example,
splitting waiting inputs `[1, 6, 2]` at request `5` gives settled `[1, 2]` and waiting `[6]`;
neither bucket order preserves the original interleaving. `List.Perm` retains multiplicity. -/
def NoLostInput (st : State → Event → State × List Effect) : Prop :=
  (∀ s e, e.isRecovered = false →
    (pending s ++ admits s e).Perm (listsAt s e ++ pending (st s e).1)) ∧
  (∀ s e code ins by_, .endTurn code ins by_ ∈ (st s e).2 → ins = endListed (st s e).1)

/-- A status that shows the call started: started, marked may-have-run, or done. -/
def CallStatus.settled : CallStatus → Bool
  | .started | .marking | .done => true
  | _ => false

/-- The state knows call `id` as started, marked may-have-run or done. -/
def startedOrDone (calls : List Call) (id : String) : Bool :=
  calls.any fun c => c.id == id && c.status.settled

/-- `noSecondRun`: no `RunTool` for a call already started, finished or may-have-run. Within a
window (no checkpoint among the earlier events, as a checkpoint forgets the calls it covers), a
step emits `RunTool id` only when neither the start state nor an earlier event nor the event itself
shows `id` started or finished. -/
def NoSecondRun (st : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (pre : List Event) (e : Event) (id : String),
    (∀ x ∈ pre, x.isCheckpoint = false) →
    .runTool id ∈ (st (runWith st s pre).1 e).2 →
    startedOrDone s.calls id = false ∧ (∀ x ∈ pre, x.reports id = false) ∧ e.reports id = false

/-- `noEffectAfterLeaseLost`: after `LeaseLost`, no step of any run emits an effect. -/
def NoEffectAfterLeaseLost (st : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (pre post : List Event),
    (runWith st s (pre ++ .leaseLost :: post)).2 = (runWith st s pre).2

/-- A checkpoint covering up to `b` would cover the reply that made the call (its `opened`) and
not the call's result. -/
def Splits (c : Call) (b : Int64) : Prop :=
  c.opened ≤ b ∧ (c.status ≠ .done ∨ b < c.closed)

instance (c : Call) (b : Int64) : Decidable (Splits c b) := by unfold Splits; infer_instance

/-- `checkpointKeepsPairs`: no `Compact.CoversTo` between the reply that made a call (the last
`Reply` before its `ToolPlanned`) and the call's result, none at or below the newest checkpoint's,
none above the newest event applied, and none above the newest request an answered reply held
(`shown`), so no result the model has not read is covered. The second half ties a call's `opened`
to that reply: the step of a reply records each call it plans with `opened` = the reply's seq,
before its `ToolPlanned`. -/
def CheckpointKeepsPairs (st : State → Event → State × List Effect) : Prop :=
  (∀ (s : State) (e : Event) (m : String) (b : Int64),
    .compact m b ∈ (st s e).2 →
      s.floor < b ∧ b ≤ s.seq ∧ b ≤ s.shown ∧ ∀ c ∈ s.calls, ¬ Splits c b) ∧
  (∀ (s : State) (q t k r : Int64) (cs : List ToolCall) (f : Bool) (u : Fault) (id : String)
      (p : Placement),
    .planTool id p ∈ (st s (.reply q t k r cs f u)).2 →
    ∃ c ∈ (st s (.reply q t k r cs f u)).1.calls, c.id = id ∧ c.opened = q ∧ c.status = .planning)

/-- A call that may have a process: its `RunTool` was emitted, or it started. -/
def mayHaveProcess (c : Call) : Bool :=
  c.status == .planned || c.status == .started

/-- `cancelKillsRunning`: the step of a cancel that applies kills each call that may have a
process and runs none; while a cancel stands no step runs a call; and a cancel stands until a new
turn starts. -/
def CancelKillsRunning (st : State → Event → State × List Effect) : Prop :=
  (∀ (s : State) (q : Int64), s.lost = false → s.seq < q →
      (s.phase = .starting ∨ s.phase = .running) → s.cancel = .none →
      (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (st s (.cancelRequested q)).2) ∧
      (st s (.cancelRequested q)).1.cancel ≠ .none) ∧
  (∀ (s : State) (e : Event) (id : String), s.cancel ≠ .none → .runTool id ∉ (st s e).2) ∧
  (∀ (s : State) (e : Event), s.cancel ≠ .none →
      (st s e).1.cancel ≠ .none ∨ ∃ t ins, (st s e).2 = [.startTurn t ins])

/-- A result cannot advance the turn while another call is open. The last result ends the turn
`done` by the turn-ending call, without another model call. -/
def EndsTurnAfterAllResults (st : State → Event → State × List Effect) : Prop :=
  (∀ (s : State) (q : Int64) (id : String) (r : ResultStatus),
    anyOpen (st s (.toolResult q id r)).1.calls = true →
    (st s (.toolResult q id r)).2 = []) ∧
  (∀ (s : State) (q : Int64) (id : String) (r : ResultStatus),
    s.lost = false → s.phase = .running → s.calling = false → s.cancel = .none →
    hasOpen s.calls id = true →
    (∀ c ∈ (st s (.toolResult q id r)).1.calls, c.status = .done) →
    (∃ c ∈ (st s (.toolResult q id r)).1.calls, c.turn = s.turn ∧ c.endsTurn = true) →
    ∃ who ins, (st s (.toolResult q id r)).2 = [.endTurn .done ins who] ∧
      ∃ c ∈ (st s (.toolResult q id r)).1.calls, c.id = who ∧ c.turn = s.turn ∧ c.endsTurn = true)

/-- The code a failed compaction stops its turn with: `history_refused` when the compaction was the
repair of a window a provider refused for good, since the window did not overflow, else
`context_overflow`. -/
def failedCompactionCode (historyRefused : Bool) : TurnCode :=
  if historyRefused then .historyRefused else .contextOverflow

/-- `limitKillsRunning`, in three parts. A cost limit on the starting or running turn emits the
stop's records (`cancel_applied` with `cost_limit`, a kill of each call that may have a process),
runs no call and changes no state, so the stop applies at its `cancel_applied` alike for the holder
and a replay. A failed compaction stops the turn at its own record: `cancel_applied` with its code
(`failedCompactionCode`), the kills, no run, a standing cancel with that code, and the turn's end
with that code at once when no call is open. A `cancel_applied` of the current turn, with or
without a standing cancel, leaves a standing cancel with its code, runs no call, and ends a running
turn with that code at once when no call has a process left. -/
def LimitKillsRunning (st : State → Event → State × List Effect) : Prop :=
  (∀ s : State, s.lost = false → (s.phase = .starting ∨ s.phase = .running) → s.cancel = .none →
    (∃ ks, .applyCancel s.turn ks .costLimit ∈ (st s (.limitReached s.turn)).2) ∧
    (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (st s (.limitReached s.turn)).2) ∧
    (∀ id, .runTool id ∉ (st s (.limitReached s.turn)).2) ∧
    (st s (.limitReached s.turn)).1 = s) ∧
  (∀ (s : State) (r : Bool), s.lost = false → (s.phase = .starting ∨ s.phase = .running) →
    s.cancel = .none →
    (∃ ks, .applyCancel s.turn ks (failedCompactionCode r) ∈ (st s (.compactFailed r false)).2) ∧
    (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (st s (.compactFailed r false)).2) ∧
    (∀ id, .runTool id ∉ (st s (.compactFailed r false)).2) ∧
    (st s (.compactFailed r false)).1.cancel ≠ .none ∧
    (st s (.compactFailed r false)).1.code = failedCompactionCode r ∧
    (s.phase = .running → (∀ c ∈ s.calls, c.status = .done) →
      ∃ ins, .endTurn (failedCompactionCode r) ins "" ∈ (st s (.compactFailed r false)).2)) ∧
  (∀ (s : State) (q : Int64) (code : TurnCode), s.lost = false → s.seq < q → s.phase ≠ .idle →
    s.cancel ≠ .cancelled →
    (st s (.cancelApplied q s.turn code)).1.cancel = .cancelled ∧
    (st s (.cancelApplied q s.turn code)).1.code = code ∧
    (∀ id, .runTool id ∉ (st s (.cancelApplied q s.turn code)).2) ∧
    (s.phase = .running → (∀ c ∈ s.calls, c.status ≠ .started ∧ c.status ≠ .marking) →
      ∃ ins, .endTurn code ins "" ∈ (st s (.cancelApplied q s.turn code)).2))

/-- `ackAfterCommit`: the gateway's ack carries only the seq of the entry the input reached. -/
def AckAfterCommit (adm : Entry → Ack) : Prop :=
  ∀ e, (adm e).seq = e.seq ∧ (adm e).dup = e.dup

/-- `noStaleWrite`: a fenced write commits exactly under the head's epoch before its lease
expires: never with a lower (or any other) epoch, never at or after `expiresAt`. -/
def NoStaleWrite (acc : Head → Write → Int64 → Bool) : Prop :=
  ∀ h w now, acc h w now = true ↔ (w.epoch = h.epoch ∧ now < h.expiresAt)

end AgentSession
