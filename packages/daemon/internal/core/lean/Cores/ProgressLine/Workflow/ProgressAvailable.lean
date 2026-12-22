import Cores.ProgressLine.Workflow.ProgressEvents

namespace ProgressLine
open _root_.Workflow

/-!
# An agent's hand-on keeps the invariant within a fact

INFRA-6532. `agentAvailable` (`Step.lean:729-768`), the core's `AgentAvailable` and its `WorkPoint` of a start, runs two
passes over the held starts. The first (for `AgentAvailable` alone) withdraws each held start that is stale
(`invalidAgentWait`); a stale start is no task's held start (`HeldStart` reads a valid one), so the withdrawal keeps the
invariant (`removeAgentWait_stale_keeps`). The second releases each held start that may start: its task waits for its
agent there, runs and stands at a step (`invalidAgentWait`, `agentWaitReady`); its wait ends, nothing holds its start
(`NoHolds`), and its start is entered as the release of a wait enters it (`enterReady` with `fromAgent`).
-/

namespace Workflow.ProgressAvailable

open Workflow Progress ProgressEntry ProgressSettle ProgressEvents

set_option linter.unusedSimpArgs false

/-! ## A loop over steppings -/

theorem keeps_forIn {α β : Type} {P : List (String × Int64)} (l : List α) (init : Stepping × β)
    (f : α → Stepping × β → Id (ForInStep (Stepping × β))) (h0 : ProgressEntry.Keeps P init.1)
    (hf : ∀ a ∈ l, ∀ b : Stepping × β, ProgressEntry.Keeps P b.1 → ProgressEntry.Keeps P (Id.run (f a b)).value.1) :
    ProgressEntry.Keeps P (Id.run (forIn l init f)).1 := by sorry

/-! ## The withdrawal of a stale held start -/

theorem mem_drop_one {α : Type} [Inhabited α] {l : List α} {i : Nat} {w : α} (hw : w ∈ l)
    (hne : w ≠ l.getD i default) : w ∈ l.take i ++ l.drop (i + 1) := by sorry

theorem mem_of_drop_one {α : Type} {l : List α} {i : Nat} {w : α} (h : w ∈ l.take i ++ l.drop (i + 1)) : w ∈ l := by sorry

/-- **The withdrawal of a stale held start keeps the invariant**: it was no task's held start. -/
theorem removeAgentWait_stale_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st)
    (i : Nat) (hi : invalidAgentWait st.s (st.s.agentWaiters.getD i default) ≠ "") :
    ProgressEntry.Keeps P (removeAgentWait st i) := by sorry

/-- `mootAgentWait` of a stale held start keeps the invariant. -/
theorem mootAgentWait_stale_keeps {P : List (String × Int64)} {st : Stepping} (h : ProgressEntry.Keeps P st)
    (i : Nat) (by_ : Core.Withdrawal) (hi : invalidAgentWait st.s (st.s.agentWaiters.getD i default) ≠ "") :
    ProgressEntry.Keeps P (mootAgentWait st i by_) := by sorry

/-! ## The first pass: the stale held starts withdrawn -/

/-- Each pass of the first loop keeps the invariant. -/
theorem moot_pass_keeps {P : List (String × Int64)} (b : Stepping × Nat) (h : ProgressEntry.Keeps P b.1) :
    ProgressEntry.Keeps P (Id.run
      (if ((b.1.s.agentWaiters.getD b.2 default).episode != 0) = true then
        if (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default) != "") = true then
          ForInStep.yield
            (mootAgentWait b.1 b.2 (invalidAgentWait b.1.s (b.1.s.agentWaiters.getD b.2 default)), b.2)
        else ForInStep.yield (b.1, b.2 + 1)
      else ForInStep.yield (b.1, b.2 + 1))).value.1 := by sorry

/-! ## What a held start that may start says of its task -/

/-- A valid held start: of the generation, its task found by its id, waiting for its agent at the wait's place, where
its line has the wait's step on the wait's claim. -/
theorem valid_wait {s : State} {w : AgentWaiter} (h : invalidAgentWait s w = "") :
    w.generation = s.generation ∧ (taskIndex s.tasks w.task).2 = true ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).wait = WaitAgent ∧
      (s.tasks.getD (taskIndex s.tasks w.task).1 default).«at» = w.place ∧
      (stepAt (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place).2 = true ∧
      claimOf s (s.tasks.getD (taskIndex s.tasks w.task).1 default) w.place = w.claim := by sorry

/-- A held start that may start: its task is found by its id and runs. -/
theorem ready_running {s : State} {i : Nat} (h : agentWaitReady s i = true) :
    (taskIndex s.tasks (s.agentWaiters.getD i default).task).2 = true ∧
      (s.tasks.getD (taskIndex s.tasks (s.agentWaiters.getD i default).task).1 default).state = TaskRunning := by sorry

/-! ## The second pass: the release of each held start that may start -/

/-- The held start at index `i`. -/
abbrev heldW (st : Stepping) (i : Nat) : AgentWaiter := st.s.agentWaiters.getD i default

/-- The index of the task it holds. -/
abbrev heldIdx (st : Stepping) (i : Nat) : Nat := (taskIndex st.s.tasks (heldW st i).task).1

/-- The task it holds. -/
abbrev heldT (st : Stepping) (i : Nat) : Task := st.s.tasks.getD (heldIdx st i) default

/-- The release's first writes (`Step.lean:755-760`): the start's close, its wait withdrawn, its task's wait ended. -/
def released (st : Stepping) (i : Nat) : Stepping :=
  let st1 := removeAgentWait (emit st { (default : Effect) with
    kind := EffectClose
    close := { kind := "start", subject := agentWaitSubject st.s.issue (heldW st i), episode := (heldW st i).episode,
               outcome := Core.Started } }).2 i
  { st1 with s.tasks := putTask st1.s.tasks (heldIdx st i) { heldT st i with wait := "" } }

/-- The hold's read of the released start (`Step.lean:761`). -/
abbrev heldHold (st : Stepping) (i : Nat) : Bool × Stepping :=
  holdsStart (released st i) { heldT st i with wait := "" } (heldW st i).start.movedBack (heldW st i).start.report
    default

/-- The release where a hold holds the start (`Step.lean:763-765`). -/
abbrev releaseHeld (st : Stepping) (i : Nat) : Stepping :=
  rememberHeldRetroAgent (heldHold st i).2 { heldT st i with wait := "" }.id

/-- The release where nothing holds it: its entry from the wait (`Step.lean:766-767`). -/
abbrev releaseFree (st : Stepping) (i : Nat) : Stepping :=
  enterReady (heldHold st i).2 ((heldHold st i).2.s.tasks.getD (heldIdx st i) default)
    (stepAt (heldT st i) (heldT st i).«at»).1 (heldW st i).claim (heldW st i).start.movedBack
    (heldW st i).start.report (heldW st i).start.reason default true (heldW st i).start.failed

theorem grows_released (st : Stepping) (i : Nat) : ProgressEntry.Grows st (released st i) := by sorry

/-- The released task: its wait ended. -/
abbrev releasedT (st : Stepping) (i : Nat) : Task := { heldT st i with wait := "" }

/-- What the invariant and a release's guard say of the released task. -/
structure ReleaseFacts (st : Stepping) (i : Nat) : Prop where
  lt : heldIdx st i < st.s.tasks.length
  mem : heldT st i ∈ st.s.tasks
  index : taskIndex st.s.tasks (heldT st i).id = (heldIdx st i, true)
  id : (heldT st i).id = (heldW st i).task
  running : (heldT st i).state = TaskRunning
  waits : (heldT st i).wait = WaitAgent
  place : (heldT st i).«at» = (heldW st i).place
  step : (stepAt (heldT st i) (heldT st i).«at»).2 = true
  claim : claimOf st.s (heldT st i) (heldT st i).«at» = (heldW st i).claim
  unheld : (heldT st i).state ≠ TaskHeld ∧ (heldT st i).state ≠ TaskHeldForChildren ∧
    (heldT st i).state ≠ TaskAwaitingChildren ∧ (heldT st i).agentHeldByChildren = false
  alone : ∀ u ∈ st.s.tasks, u.id = (heldT st i).id → u = heldT st i
  noOccupant : ∀ o ∈ st.s.runningAgents, o.task ≠ (heldT st i).id

theorem releaseFacts {P : List (String × Int64)} {st : Stepping} {i : Nat} (h : InvAt P st.s)
    (hval : invalidAgentWait st.s (heldW st i) = "") (hready : agentWaitReady st.s i = true) : ReleaseFacts st i := by sorry

theorem released_tasks (st : Stepping) (i : Nat) :
    (released st i).s.tasks = putTask st.s.tasks (heldIdx st i) (releasedT st i) := by sorry

/-- The index of the released task, where the tasks' ids are distinct: found again by its id. -/
theorem released_index {P : List (String × Int64)} {st : Stepping} {i : Nat} (h : InvAt P st.s)
    (hlt : heldIdx st i < st.s.tasks.length) :
    taskIndex (released st i).s.tasks (releasedT st i).id = (heldIdx st i, true) := by sorry

/-- The hold reads nothing under the invariant, and writes at most the released task's told holds. -/
theorem heldHold_task {P : List (String × Int64)} {st : Stepping} {i : Nat} (h : InvAt P st.s)
    (hlt : heldIdx st i < st.s.tasks.length) :
    (heldHold st i).1 = false ∧ Fr (released st i) (heldHold st i).2 ∧
      view ((heldHold st i).2.s.tasks.getD (heldIdx st i) default) = view (releasedT st i) ∧
      (heldHold st i).2.s.tasks.length = st.s.tasks.length := by sorry

/-- **A release where a hold holds the start keeps the invariant**: under the invariant no hold holds it; on a wrapped
counter the release only adds effects. -/
theorem releaseHeld_keeps {P : List (String × Int64)} {st : Stepping} {i : Nat} (hb : ProgressEntry.Keeps P st)
    (hval : invalidAgentWait st.s (heldW st i) = "") (hready : agentWaitReady st.s i = true)
    (hh : (heldHold st i).1 = true) : ProgressEntry.Keeps P (releaseHeld st i) := by sorry

/-- **An agent's hand-on keeps the invariant within a fact**, given what a release keeps where nothing holds its
start. -/
theorem agentAvailable_keeps_of {P : List (String × Int64)} {s : State} {at_ : Core.Time} {g : Int64}
    {point : Option WorkPoint} (h : InvAt P s)
    (hfree : ∀ (st : Stepping) (i : Nat), ProgressEntry.Keeps P st →
      invalidAgentWait st.s (heldW st i) = "" → agentWaitReady st.s i = true → (heldHold st i).1 = false →
      ProgressEntry.Keeps P (releaseFree st i)) :
    ∃ st : Stepping, agentAvailable s at_ g point = (st.s, st.effects) ∧ ProgressEntry.Keeps P st := by sorry

/-! ## `AgentAvailable` and a `WorkPoint` -/

theorem step_agentAvailable {s : State} {e : Event} (hk : e.kind = EventAgentAvailable) :
    step s e = agentAvailable s e.«at» e.agentGeneration none := by sorry

theorem step_workPoint {s : State} {e : Event} (hk : e.kind = EventWorkPoint) :
    step s e = if e.point.kind = "start" then agentAvailable s e.«at» s.generation (some e.point) else (s, []) := by sorry

/-- The release where nothing holds the start keeps the invariant, for every list of starts still owed. -/
def ReleasesKeep : Prop :=
  ∀ (P : List (String × Int64)) (st : Stepping) (i : Nat), ProgressEntry.Keeps P st →
    invalidAgentWait st.s (heldW st i) = "" → agentWaitReady st.s i = true → (heldHold st i).1 = false →
    ProgressEntry.Keeps P (releaseFree st i)

theorem eventKeeps_agentAvailable_of (hR : ReleasesKeep) : EventKeeps step EventAgentAvailable := by sorry

theorem eventKeeps_workPoint_of (hR : ReleasesKeep) : EventKeeps step EventWorkPoint := by sorry

end Workflow.ProgressAvailable

end ProgressLine
