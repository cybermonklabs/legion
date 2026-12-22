import Engine.Witness
import Engine.Ownership

namespace Engine

inductive ClockBasis where
  | output | lifecycle
  deriving DecidableEq, Repr

inductive Disposition where
  | keepRunning | endSession | replaceSession
  deriving DecidableEq, Repr

structure TimerState where
  engine : State
  now : Nat := 0
  turnActive : Table SessionId Bool := fun _ => none
  waits : Table SessionId Bool := fun _ => none
  nudged : Table SessionId (Nat × Nat) := fun _ => none
  workerNotice : Table SessionId Nat := fun _ => none
  askOwed : Table IssueId Unit := fun _ => none
  lastOutput : Table SessionId Nat := fun _ => none
  lastLifecycle : Table SessionId Nat := fun _ => none
  dispositions : Table (SessionId × Nat) Disposition := fun _ => none

structure Watchdog where
  basis : ClockBasis
  limit : Nat
  nudgeArchitect : Bool := true
  notifyWorkerStall : Bool := true

def TimerState.output (s : TimerState) (a : SessionId) : TimerState :=
  { s with lastOutput := put s.lastOutput a (some s.now) }

def TimerState.lifecycle (s : TimerState) (a : SessionId) : TimerState :=
  { s.output a with lastLifecycle := put s.lastLifecycle a (some s.now) }

def Watchdog.baseline (w : Watchdog) (s : TimerState) (a : SessionId) : Nat :=
  match w.basis with
  | .output => (s.lastOutput a).getD 0
  | .lifecycle => (s.lastLifecycle a).getD 0

def Watchdog.workerDue (w : Watchdog) (s : TimerState) (a : SessionId) : Prop :=
  w.notifyWorkerStall = true ∧ w.baseline s a + w.limit ≤ s.now ∧
    s.workerNotice a ≠ some (w.baseline s a)

def Watchdog.nudgeDue (w : Watchdog) (s : TimerState) (a : SessionId) : Prop :=
  w.nudgeArchitect = true ∧ w.baseline s a + w.limit ≤ s.now ∧
    ∀ sent mark, s.nudged a = some (sent, mark) → w.baseline s a ≠ mark

def Watchdog.askDue (w : Watchdog) (s : TimerState) (a : SessionId) : Prop :=
  w.nudgeArchitect = true ∧ ∃ sent, s.nudged a = some (sent, w.baseline s a) ∧
    sent + w.limit ≤ s.now

def Watchdog.due (w : Watchdog) (s : TimerState) (a : SessionId) : Role → Prop
  | .architect => w.nudgeDue s a ∨ w.askDue s a
  | .worker => w.workerDue s a

inductive Lifecycle (a : SessionId) : Action → Prop where
  | report (value : Report) : Lifecycle a (.report a value)
  | requestSession (worker : SessionId) (i : IssueId) (wanted : Bool) :
      Lifecycle a (.wantSession a worker i wanted)
  | requestStatus (attempt : Nat) (r : StatusRequest) :
      Lifecycle a (.requestStatus ⟨.architect, a, attempt⟩ r)

inductive TimerAction where
  | tick | idle | output (a : SessionId) | lifecycle (a : SessionId) (event : Action)
  | declareWait (a : SessionId)
  | nudge (a : SessionId) | stalled (worker : SessionId) (issue : IssueId) (baseline : Nat)
  | resolve (architect worker : SessionId) (baseline : Nat) (decision : Disposition)
  | requestAsk (issue : IssueId) | openToldAsk (issue : IssueId)
  deriving Repr

-- A notice and its answer are distinct. Accepting "let it run" is a decision
-- by the architect; it does not reset the worker's progress clock or notice key.
inductive TimerStep (w : Watchdog) : TimerState → Part → TimerAction → TimerState → Prop where
  | tick (s : TimerState) : TimerStep w s .daemon .tick { s with now := s.now + 1 }
  | idle (s : TimerState)
      (quiet : ∀ a i role, s.engine.daemon.sessions a = some ⟨i, role, .running⟩ →
        s.waits a ≠ some true → ¬ w.due s a role) : TimerStep w s .daemon .idle s
  | output (s : TimerState) (a : SessionId) (busy : s.turnActive a = some true) :
      TimerStep w s .agent (.output a) (s.output a)
  | lifecycle (s : TimerState) (a : SessionId) (event : Action) (after : State)
      (kind : Lifecycle a event) (move : Step s.engine .agent event after) :
      TimerStep w s .agent (.lifecycle a event) { s.lifecycle a with engine := after }
  | declareWait (s : TimerState) (a : SessionId) (i : IssueId) (role : Role)
      (live : s.engine.daemon.sessions a = some ⟨i, role, .running⟩) :
      TimerStep w s .agent (.declareWait a) { s.lifecycle a with
        waits := put s.waits a (some true) }
  | workerStalled (s : TimerState) (a : SessionId) (i : IssueId)
      (live : s.engine.daemon.sessions a = some ⟨i, .worker, .running⟩)
      (noWait : s.waits a ≠ some true) (due : w.workerDue s a) :
      TimerStep w s .daemon (.stalled a i (w.baseline s a)) { s with
        workerNotice := put s.workerNotice a (some (w.baseline s a)) }
  | resolve (s : TimerState) (a worker : SessionId) (i : IssueId) (mark : Nat) (d : Disposition)
      (architect : s.engine.liveArchitect i a)
      (workerInIssue : s.engine.daemon.sessions worker = some ⟨i, .worker, .running⟩)
      (notice : s.workerNotice worker = some mark) (fresh : s.dispositions (worker, mark) = none) :
      TimerStep w s .agent (.resolve a worker mark d) { s.lifecycle a with
        dispositions := put s.dispositions (worker, mark) (some d) }
  | nudge (s : TimerState) (a : SessionId) (i : IssueId)
      (live : s.engine.liveArchitect i a) (noWait : s.waits a ≠ some true) (due : w.nudgeDue s a) :
      TimerStep w s .daemon (.nudge a) { s with
        nudged := put s.nudged a (some (s.now, w.baseline s a)) }
  | requestAsk (s : TimerState) (a : SessionId) (i : IssueId)
      (live : s.engine.liveArchitect i a) (noWait : s.waits a ≠ some true)
      (due : w.askDue s a) (fresh : s.askOwed i = none) :
      TimerStep w s .daemon (.requestAsk i) { s with askOwed := put s.askOwed i (some ()) }
  | openToldAsk (s : TimerState) (i : IssueId) (owed : s.askOwed i = some ())
      (newAsk : s.engine.dispatch.waitingForPerson i ≠ some true) :
      TimerStep w s .dispatch (.openToldAsk i) { s with engine := { s.engine with
        dispatch := s.engine.dispatch.applyChange (.personWait i true) } }

def TimerState.waitsForPerson (s : TimerState) (i : IssueId) : Bool :=
  s.engine.toldPersonWait i ||
    (s.askOwed i == some () && s.engine.dispatch.waitingForPerson i == some true)

def TimerWritesOnly (p : Part) (s t : TimerState) : Prop :=
  WritesOnly p s.engine t.engine ∧
  (p ≠ .daemon → t.now = s.now ∧ t.turnActive = s.turnActive ∧ t.nudged = s.nudged ∧
    t.workerNotice = s.workerNotice ∧ t.askOwed = s.askOwed) ∧
  (p ≠ .agent → t.waits = s.waits ∧ t.lastOutput = s.lastOutput ∧
    t.lastLifecycle = s.lastLifecycle ∧ t.dispositions = s.dispositions)

theorem watchdogSingleOwnership {w : Watchdog} {p : Part} {s t : TimerState} {e : TimerAction}
    (transition : TimerStep w s p e t) : TimerWritesOnly p s t := by
  cases transition <;> refine ⟨?_, ?_, ?_⟩ <;>
    first
    | exact singleOwnership (by assumption)
    | constructor <;> intro h <;> first | rfl | exact (h rfl).elim
    | intro h; first | exact (h rfl).elim | exact ⟨rfl, rfl, rfl, rfl⟩ | exact ⟨rfl, rfl, rfl, rfl, rfl⟩

end Engine
