import Cores.Workflow.HandOffEndsWait

/-!
# HandOffKeepsWait: a free hand-off that leaves its task waiting, refuted by `handOff_backed`

`awaitAgent` here is the copy's before LEGION's rule of 2026-12-18 08:34Z, which is Go's at daemon-cutover 3e5132c7
(`core/workflow/agent_wait.go:353-361`): its free branch owes the start (`enterReady` with `fromAgentWait`) and leaves
the task's wait as it was. On the sheet's trace (`stale1`, the re-admission of `stale0` into generation 3) the hand-off
of `a`'s test start leaves `a` waiting for its agent, with no held start of the generation; the close withdraws the
held start of generation 2, and `a` waits for its agent on nothing: no next move (`stall`, the sheet's `stale_end`).

`refutes` reads `HandOffBacked`, and `refutes_rule` the rule. `keeps_differs` is the control: on the same state the plant
gives the copy's effects and the copy's state, but for `a`'s wait.
-/

namespace Workflow.Faults.HandOffKeepsWait

open Workflow Workflow.HandOffEndsWait

/-- The copy's `awaitAgent` before LEGION's rule: the free branch does not end the task's wait. -/
def awaitAgent (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect := Id.run do
  let (ti, ok) := taskIndex s.tasks start.task
  if !ok then return (s, [])
  let t := s.tasks.getD ti default
  let (step, ok) := stepAt t start.place
  if !ok || t.«at» != start.place || t.state != TaskRunning || step.role != start.role || step.phase != start.phase ||
      claimOf s t start.place != start.claim then
    return (s, [])
  let mut since := at_
  for w in s.agentWaiters do
    if w.generation != s.generation || w.task != t.id || w.place != t.«at» then
      continue
    if w.episode != 0 && invalidAgentWait s w == "" then
      return (s, [])
    if w.episode == 0 then
      since := w.since
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  if !startBusy s t step start.claim then
    if s.owed.any (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role && o.claim == start.claim) then
      return (s, [])
    st := enterReady st t step start.claim start.movedBack start.report start.reason default true start.failed
    return (st.s, st.effects)
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  st := waitAgent st t step start since
  return (st.s, st.effects)

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart else Workflow.step s e

/-- The control: on the sheet's state the plant gives the copy's effects (the moots, the `owe_task` and its step
obligation), and the copy's state but for `a`, which still waits for its agent where the copy ended its wait. -/
theorem keeps_differs :
    (step stale1 hand).2 = (Workflow.step stale1 hand).2 ∧
      (step stale1 hand).1 = { (Workflow.step stale1 hand).1 with tasks := [staleTask] } ∧
      (Workflow.step stale1 hand).1.tasks = [{ staleTask with wait := "" }] := by
  decide +kernel

/-- The plant on the sheet's state: `a` still waits for its agent, and the one held start is of generation 2. -/
theorem facts :
    (step stale1 hand).1.tasks = [staleTask] ∧ (step stale1 hand).1.agentWaiters = [staleWaiter] ∧
      (step stale1 hand).1.generation = 3 := by
  decide +kernel

/-- The sheet's stall: after the close, `a` waits for its agent on no held start. -/
theorem stall :
    (HandOffEndsWait.closeOf (step stale1 hand).1 101).tasks = [staleTask] ∧
      (HandOffEndsWait.closeOf (step stale1 hand).1 101).agentWaiters = [] := by
  decide +kernel

/-- `handOff_backed` refuses the plant: on the sheet's state `a` waits for its agent, and no held start of generation 3
backs it. -/
theorem refutes : ¬ HandOffBacked step := by
  intro h
  obtain ⟨w, hw, -, -, -, hg, -⟩ := h stale1 hand rfl (by unfold C5Frames.DistinctTasks; decide +kernel) rfl
    (by decide +kernel) staleTask
    (by decide +kernel) rfl rfl rfl (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) staleTask (by rw [facts.1]; exact List.mem_singleton_self _) rfl rfl
  rw [facts.2.1] at hw
  rw [List.mem_singleton] at hw
  subst hw
  rw [facts.2.2] at hg
  exact absurd hg (by decide)

/-- The rule refuses the plant too: its free hand-off leaves the task's wait. -/
theorem refutes_rule : ¬ HandOffEndsWait step := by
  intro h
  have h1 := (h stale1 hand rfl (by unfold C5Frames.DistinctTasks; decide +kernel) staleTask (by decide +kernel) rfl rfl
    rfl (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)).1
  rw [facts.1] at h1
  exact absurd h1 (by decide +kernel)

/-- info: 'Workflow.Faults.HandOffKeepsWait.keeps_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keeps_differs
/-- info: 'Workflow.Faults.HandOffKeepsWait.stall' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stall
/-- info: 'Workflow.Faults.HandOffKeepsWait.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.HandOffKeepsWait.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.HandOffKeepsWait
