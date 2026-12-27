import Cores.AgentSession.Step


namespace AgentSession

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

def StopInvariant (s : State) : Prop :=
  s.stops ≠ [] ∨ s.held ≠ [] →
    s.cancel ≠ .none ∨ s.phase = .idle ∨ s.phase = .ending

def StopInv (st : State → Event → State × List Effect) : Prop :=
  StopInvariant (default : State) ∧
    ∀ s e, StopInvariant s → StopInvariant (st s e).1

def Stopping (s : State) : Prop := s.stops ≠ [] ∨ s.held ≠ []

def StopAfterWork (st : State → Event → State × List Effect) : Prop :=
  (∀ s e r ins, StopInvariant s → .completeStop r ins ∈ (st s e).2 →
    (∃ x ∈ (st s e).1.stops, x.seq = r ∧ x.completing = true ∧ x.settled = ins) ∧
    (∀ x ∈ (st s e).1.stops, x.asked = true) ∧ (st s e).1.phase = .idle ∧
    anyOpen (st s e).1.calls = false ∧ (st s e).1.compacting = false ∧
    (st s e).1.awaitingEvidence = [] ∧ (st s e).1.awaiting = [] ∧ ∀ q ∈ ins, q < r) ∧
  (∀ s q id status, (st s (.toolResult q id status)).1.awaitingEvidence = s.awaitingEvidence)

def RefusedStopRetries (st : State → Event → State × List Effect) : Prop :=
  ∀ s r x, s.lost = false → x ∈ s.stops → x.seq = r → x.completing = true →
    (st s (.completeRefused r)).2 = [] ∧
    (∃ y ∈ (st s (.completeRefused r)).1.stops, y.seq = r) ∧
    (∀ y ∈ (st s (.completeRefused r)).1.stops, y.seq = r → y.completing = false) ∧
    ∀ q ∈ x.settled, q ∈ (st s (.completeRefused r)).1.waiting

def NoStaleEvidence (st : State → Event → State × List Effect) : Prop :=
  ∀ s w q i g c sc, w ∈ s.awaitingEvidence → w.incarnation = i →
    (c < w.lastStarted ∨ (w.lost = true ∧ sc = .generation)) →
    ∃ w' ∈ (st s (.processesEnded q i g c sc)).1.awaitingEvidence, w'.incarnation = i

def NoWorkWhileStopping (st : State → Event → State × List Effect) : Prop :=
  (∀ s e, StopInvariant s → Stopping (st s e).1 →
    (∀ id, .runTool id ∉ (st s e).2) ∧ (∀ t k, .callModel t k ∉ (st s e).2) ∧
    ∀ t ins, .startTurn t ins ∈ (st s e).2 → e.isRecovered = true ∧ t = s.turn) ∧
  (∀ s q origin other, other ∈ s.held → other ≠ origin →
    other ∈ (st s (.holdReleased q origin)).1.held)

def NoCompactWhileStopping (st : State → Event → State × List Effect) : Prop :=
  ∀ s e, Stopping (st s e).1 → ∀ m b, .compact m b ∉ (st s e).2

def InputStartsIdleSession (st : State → Event → State × List Effect) : Prop :=
  ∀ s q, s.lost = false → s.phase = .idle → s.stops = [] → s.held = [] → s.seq < q →
    ∃ t ins, (st s (.input q true)).2 = [.startTurn t ins] ∧ q ∈ ins

def ContinuesAfterStop (st : State → Event → State × List Effect) : Prop :=
  (∀ s q r, s.lost = false → s.phase = .idle → s.waiting ≠ [] → s.stops = [r] → s.held = [] →
    s.seq < q → ∃ t ins, (st s (.stopComplete q r.seq)).2 = [.startTurn t ins] ∧ s.waiting <:+ ins) ∧
  (∀ s q o, s.lost = false → s.phase = .idle → s.waiting ≠ [] → s.stops = [] → s.held = [o] →
    s.seq < q → ∃ t ins, (st s (.holdReleased q o)).2 = [.startTurn t ins] ∧ s.waiting <:+ ins) ∧
  (∀ s q o₁ o₂, s.held = [o₁, o₂] → o₁ ≠ o₂ →
    ∀ t ins, .startTurn t ins ∉ (st s (.holdReleased q o₁)).2)

def pending (s : State) : List Int64 :=
  s.started ++ (s.taken ++ (s.joined ++ (s.waiting ++ s.stops.flatMap (·.settled))))

def admits (s : State) : Event → List Int64
  | .input q wake => if wake && decide (s.seq < q) && !s.lost then [q] else []
  | _ => []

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

def NoLostInput (st : State → Event → State × List Effect) : Prop :=
  (∀ s e, e.isRecovered = false →
    (pending s ++ admits s e).Perm (listsAt s e ++ pending (st s e).1)) ∧
  (∀ s e code ins by_, .endTurn code ins by_ ∈ (st s e).2 → ins = endListed (st s e).1)

def CallStatus.settled : CallStatus → Bool
  | .started | .marking | .done => true
  | _ => false

def startedOrDone (calls : List Call) (id : String) : Bool :=
  calls.any fun c => c.id == id && c.status.settled

def NoSecondRun (st : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (pre : List Event) (e : Event) (id : String),
    (∀ x ∈ pre, x.isCheckpoint = false) →
    .runTool id ∈ (st (runWith st s pre).1 e).2 →
    startedOrDone s.calls id = false ∧ (∀ x ∈ pre, x.reports id = false) ∧ e.reports id = false

def NoEffectAfterLeaseLost (st : State → Event → State × List Effect) : Prop :=
  ∀ (s : State) (pre post : List Event),
    (runWith st s (pre ++ .leaseLost :: post)).2 = (runWith st s pre).2

def Splits (c : Call) (b : Int64) : Prop :=
  c.opened ≤ b ∧ (c.status ≠ .done ∨ b < c.closed)

instance (c : Call) (b : Int64) : Decidable (Splits c b) := by unfold Splits; infer_instance

def CheckpointKeepsPairs (st : State → Event → State × List Effect) : Prop :=
  (∀ (s : State) (e : Event) (m : String) (b : Int64),
    .compact m b ∈ (st s e).2 →
      s.floor < b ∧ b ≤ s.seq ∧ b ≤ s.shown ∧ ∀ c ∈ s.calls, ¬ Splits c b) ∧
  (∀ (s : State) (q t k r : Int64) (cs : List ToolCall) (f : Bool) (u : Fault) (id : String)
      (p : Placement),
    .planTool id p ∈ (st s (.reply q t k r cs f u)).2 →
    ∃ c ∈ (st s (.reply q t k r cs f u)).1.calls, c.id = id ∧ c.opened = q ∧ c.status = .planning)

def mayHaveProcess (c : Call) : Bool :=
  c.status == .planned || c.status == .started

def CancelKillsRunning (st : State → Event → State × List Effect) : Prop :=
  (∀ (s : State) (q : Int64), s.lost = false → s.seq < q →
      (s.phase = .starting ∨ s.phase = .running) → s.cancel = .none →
      (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (st s (.cancelRequested q)).2) ∧
      (st s (.cancelRequested q)).1.cancel ≠ .none) ∧
  (∀ (s : State) (e : Event) (id : String), s.cancel ≠ .none → .runTool id ∉ (st s e).2) ∧
  (∀ (s : State) (e : Event), s.cancel ≠ .none →
      (st s e).1.cancel ≠ .none ∨ ∃ t ins, (st s e).2 = [.startTurn t ins])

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

def failedCompactionCode (historyRefused : Bool) : TurnCode :=
  if historyRefused then .historyRefused else .contextOverflow

def LimitKillsRunning (st : State → Event → State × List Effect) : Prop :=
  (∀ s : State, s.lost = false → (s.phase = .starting ∨ s.phase = .running) → s.cancel = .none →
    (∃ ks, .applyCancel s.turn ks .costLimit ∈ (st s (.limitReached s.turn)).2) ∧
    (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (st s (.limitReached s.turn)).2) ∧
    (∀ id, .runTool id ∉ (st s (.limitReached s.turn)).2) ∧
    (st s (.limitReached s.turn)).1 = s) ∧
  (∀ (s : State) (r : Bool), s.lost = false → (s.phase = .starting ∨ s.phase = .running) →
    s.cancel = .none →
    (∃ ks, .applyCancel s.turn ks (failedCompactionCode r) ∈ (st s (.compactFailed r false false)).2) ∧
    (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (st s (.compactFailed r false false)).2) ∧
    (∀ id, .runTool id ∉ (st s (.compactFailed r false false)).2) ∧
    (st s (.compactFailed r false false)).1.cancel ≠ .none ∧
    (st s (.compactFailed r false false)).1.code = failedCompactionCode r ∧
    (s.phase = .running → (∀ c ∈ s.calls, c.status = .done) →
      ∃ ins, .endTurn (failedCompactionCode r) ins "" ∈ (st s (.compactFailed r false false)).2)) ∧
  (∀ (s : State) (q : Int64) (code : TurnCode), s.lost = false → s.seq < q → s.phase ≠ .idle →
    s.cancel ≠ .cancelled →
    (st s (.cancelApplied q s.turn code)).1.cancel = .cancelled ∧
    (st s (.cancelApplied q s.turn code)).1.code = code ∧
    (∀ id, .runTool id ∉ (st s (.cancelApplied q s.turn code)).2) ∧
    (s.phase = .running → (∀ c ∈ s.calls, c.status ≠ .started ∧ c.status ≠ .marking) →
      ∃ ins, .endTurn code ins "" ∈ (st s (.cancelApplied q s.turn code)).2))

def AckAfterCommit (adm : Entry → Ack) : Prop :=
  ∀ e, (adm e).seq = e.seq ∧ (adm e).dup = e.dup

def NoStaleWrite (acc : Head → Write → Int64 → Bool) : Prop :=
  ∀ h w now, acc h w now = true ↔ (w.epoch = h.epoch ∧ now < h.expiresAt)

end AgentSession
