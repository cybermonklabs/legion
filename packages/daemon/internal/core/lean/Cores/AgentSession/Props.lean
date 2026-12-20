import Cores.AgentSession.Step

/-!
# `AgentSession.Props`: the six properties, each of any step, accept or admit

Each property takes the function it holds of, so a planted fault (`Faults/`) can state that its
faulted function breaks it, and `Proofs` that the copy's own holds it. The words are those of the
plan's contract.
-/

namespace AgentSession

/-- `e` is a log fact that call `id` started or finished. -/
def Event.reports : Event → String → Bool
  | .toolStarted _ c, id => c == id
  | .toolResult _ c _, id => c == id
  | _, _ => false

def Event.isCheckpoint : Event → Bool
  | .checkpoint .. => true
  | _ => false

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

/-- A checkpoint covering up to `b` would cover the call's reply and not its result. -/
def Splits (c : Call) (b : Int64) : Prop :=
  c.opened ≤ b ∧ (c.status ≠ .done ∨ b < c.closed)

/-- `checkpointKeepsPairs`: no `Compact.CoversTo` between a planned call and its result, and none
at or below the newest checkpoint's. -/

instance (c : Call) (b : Int64) : Decidable (Splits c b) := by unfold Splits; infer_instance
def CheckpointKeepsPairs (st : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (e : Event) (m : String) (b : Int64),
    .compact m b ∈ (st s e).2 → s.floor < b ∧ ∀ c ∈ s.calls, ¬ Splits c b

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

/-- `ackAfterCommit`: the gateway's ack carries only the seq of the entry the input reached. -/
def AckAfterCommit (adm : Entry → Ack) : Prop :=
  ∀ e, (adm e).seq = e.seq ∧ (adm e).dup = e.dup

/-- `noStaleWrite`: a fenced write commits exactly under the head's epoch before its lease
expires: never with a lower (or any other) epoch, never at or after `expiresAt`. -/
def NoStaleWrite (acc : Head → Write → Int64 → Bool) : Prop :=
  ∀ h w now, acc h w now = true ↔ (w.epoch = h.epoch ∧ now < h.expiresAt)

end AgentSession
