import Cores.AgentSession.Step

/-!
# `AgentSession.Props`: properties of the step, accept and admit functions

Each property takes the function it holds of, so a planted fault (`Faults/`) can state that its
faulted function breaks it, and `Proofs` can show that the copy holds it.
-/

namespace AgentSession

/-- `e` is a log fact that call `id` started or finished. -/
def Event.reports : Event → String → Bool
  | .toolStarted _ c, id => c == id
  | .toolResult _ c _, id => c == id
  | _, _ => false

def Event.isCheckpoint : Event → Bool
  | .checkpoint .. => true
  | .rewound .. => true
  | _ => false

def Event.isRecovered : Event → Bool
  | .recovered .. => true
  | _ => false

def Event.isRewound : Event → Bool
  | .rewound .. => true
  | _ => false

/-- The inputs the session still holds: those that started the turn (`started`), those a reply's
request held (`taken`), those a later model call took whose reply is not in (`joined`), and those
waiting for a call. -/
def pending (s : State) : List Int64 :=
  s.started ++ (s.taken ++ (s.joined ++ s.waiting))

/-- The input an event adds to the session: a committed wake input of an open session. -/
def admits (s : State) : Event → List Int64
  | .input q wake => if wake && decide (s.seq < q) && s.session == .active && !s.lost then [q] else []
  | _ => []

/-- The inputs a log record lists as a turn's: a `turn_ended` of the current turn lists those its
`EndTurn` settled (`started ++ taken` while it is ending), and otherwise what its code's rule
lists, since no `EndTurn` came first. -/
def listsAt (s : State) : Event → List Int64
  | .turnEnded q t code =>
    if !s.lost && decide (s.seq < q) && s.phase != .idle && t == s.turn then
      endListed (if s.phase == .ending then s else settleInputs s code)
    else []
  | .rewound q _ _ cleared _ =>
    if !s.lost && decide (s.seq < q) then s.waiting.filter cleared.contains else []
  | _ => []

/-- `noLostInput`: after any event but `Recovered`, held and admitted inputs equal listed and
still-held inputs, counting multiplicity. `EndTurn` lists the inputs due under its code's rule.
`Rewind` lists exactly the waiting inputs, and `Rewound` removes exactly those the record lists.
The copies named by a rewind are admitted by their own input events. -/
def NoLostInput (st : State → Event → State × List Effect) : Prop :=
  ((∀ s e, e.isRecovered = false →
    (pending s ++ admits s e).Perm (listsAt s e ++ pending (st s e).1)) ∧
   (∀ s e r t c, .rewind r t c ∈ (st s e).2 → c = (st s e).1.waiting) ∧
   (∀ s q r k c a, s.lost = false → s.seq < q →
      (st s (.rewound q r k c a)).1.waiting = s.waiting.filter (fun i => !c.contains i))) ∧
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

/-- `continuesTurn`: running a tool, calling the model, or starting a different turn. -/
def Effect.continuesTurn (turn : Int64) : Effect → Bool
  | .runTool _ | .callModel _ _ => true
  | .startTurn t _ => t != turn
  | _ => false

/-- `rewindStopsTurn`: a rewind of a starting or running turn kills every call that may have
a process and leaves a standing cancel. A queued rewind bars tool runs, model calls and starts
of a different turn. -/
def RewindStopsTurn (st : State → Event → State × List Effect) : Prop :=
  (∀ s q t, s.lost = false → s.seq < q → s.session = .active → s.parent = "" →
    s.oneTurn = false → (s.phase = .starting ∨ s.phase = .running) → s.cancel = .none →
    (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (st s (.rewindRequested q t)).2) ∧
    (∀ id, .runTool id ∉ (st s (.rewindRequested q t)).2) ∧
    (st s (.rewindRequested q t)).1.cancel ≠ .none) ∧
  (∀ s e, s.rewinds ≠ [] → ∀ x ∈ (st s e).2, x.continuesTurn s.turn = false)

/-- `rewindWithdrawsStarting`: when no turn start has committed, an eligible rewind withdraws
that turn without giving back its number or dropping the inputs it held. -/
def RewindWithdrawsStarting (st : State → Event → State × List Effect) : Prop :=
  ∀ s q t, s.lost = false → s.seq < q → s.session = .active → s.parent = "" →
    s.oneTurn = false → s.phase = .starting →
    let (after, effects) := st s (.rewindRequested q t)
    after.phase = .idle ∧ after.turn = s.turn ∧ after.cancel ≠ .none ∧ after.calling = false ∧
      after.started = [] ∧ after.taken = [] ∧ after.joined = [] ∧ after.waiting = pending s ∧
      (∀ x ∈ effects, (∃ id, x = .killTool id) ∨ ∃ request target inputs, x = .rewind request target inputs)

/-- `rewindOnlyWhenIdle`: a rewind write requires an idle turn, no open calls or compaction,
and no outstanding copies from a previous rewind. -/
def RewindOnlyWhenIdle (st : State → Event → State × List Effect) : Prop :=
  ∀ s e r t c, .rewind r t c ∈ (st s e).2 →
    let after := (st s e).1
    after.phase = .idle ∧ after.compacting = false ∧
      (∀ call ∈ after.calls, call.status = .done) ∧
      after.reappending = [] ∧ after.rewindWriting = true

/-- `rewoundDropsAbandoned`: a rewind checkpoint advances the floor, removes the listed waiting
inputs and records the copies still to be read. -/
def RewoundDropsAbandoned (st : State → Event → State × List Effect) : Prop :=
  ∀ s q r k c a, s.lost = false → s.seq < q →
    let after := (st s (.rewound q r k c a)).1
    k ≤ after.floor ∧ after.waiting = s.waiting.filter (fun i => !c.contains i) ∧
      after.reappending = a

/-- `oneTurnEnds`: a one-turn root ends its session instead of taking another turn. -/
def OneTurnEnds (st : State → Event → State × List Effect) : Prop :=
  ∀ s q code, s.lost = false → s.seq < q → s.phase ≠ .idle →
    s.session = .active → s.parent = "" → s.oneTurn = true →
    (st s (.turnEnded q s.turn code)).2 = [.endSession code]

/-- `endedHasNoPendingRewind`: committing a session's end leaves no pending rewind or input copy. -/
def EndedHasNoPendingRewind (st : State → Event → State × List Effect) : Prop :=
  ∀ s q code, s.lost = false → s.seq < q → s.session = .ending →
    let after := (st s (.sessionEnded q code)).1
    after.rewinds = [] ∧ after.rewindWriting = false ∧ after.reappending = [] ∧
      (after.session = .closed ∨ after.session = .publishing)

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
    (∃ ks, .applyCancel s.turn ks (failedCompactionCode r) ∈ (st s (.compactFailed r)).2) ∧
    (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (st s (.compactFailed r)).2) ∧
    (∀ id, .runTool id ∉ (st s (.compactFailed r)).2) ∧
    (st s (.compactFailed r)).1.cancel ≠ .none ∧
    (st s (.compactFailed r)).1.code = failedCompactionCode r ∧
    (s.phase = .running → (∀ c ∈ s.calls, c.status = .done) →
      ∃ ins, .endTurn (failedCompactionCode r) ins "" ∈ (st s (.compactFailed r)).2)) ∧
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
expires: never with a lower (or any other) epoch, never at or after `expiresAt`.
For a task child creation or delivery, the head is the parent's lease row, not the child's. -/
def NoStaleWrite (acc : Head → Write → Int64 → Bool) : Prop :=
  ∀ h w now, acc h w now = true ↔ (w.epoch = h.epoch ∧ now < h.expiresAt)

end AgentSession
