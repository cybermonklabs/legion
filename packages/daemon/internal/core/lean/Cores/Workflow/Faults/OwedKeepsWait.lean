import Cores.Workflow.HandOffEndsWait

/-!
# OwedKeepsWait: the wait ended only before `enterReady`, refuted by `handOff_backed`

`awaitAgent` here is the copy's with LEGION's rule of 2026-12-18 08:34Z at the place the sheet first named: the free
branch ends the task's wait just before `enterReady`, after its check of an owe that stands, so where the core owes the
start already the hand-off still changes nothing. On the owed trace (`owedStale1`: the sheet's `stale1` with `a`'s test
start owed, which a re-admission keeps) the hand-off leaves `a` waiting for its agent with its start owed and no held
start of the generation; the close withdraws the held start of generation 2, and `a` waits for its agent on nothing,
which M1 does not read as a move (it needs the task idle): no next move (`stall`). The coordinator widened the rule to
the whole free branch for this trace (2026-12-18).

`refutes` reads `HandOffBacked`, and `refutes_rule` the rule. `owed_differs` is the control: on the sheet's trace, with
no owe, the plant answers as the copy does; on the owed trace it changes nothing where the copy ends `a`'s wait.
-/

namespace Workflow.Faults.OwedKeepsWait

open Workflow Workflow.HandOffEndsWait

/-- The copy's `awaitAgent` with the wait ended only where it owes the start now. -/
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
    let t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enterReady st t step start.claim start.movedBack start.report start.reason default true start.failed
    return (st.s, st.effects)
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  st := waitAgent st t step start since
  return (st.s, st.effects)

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart else Workflow.step s e

/-- The control: with no owe (the sheet's trace) the plant answers as the copy; with the start owed it changes nothing,
where the copy ends `a`'s wait. -/
theorem owed_differs :
    step stale1 hand = Workflow.step stale1 hand ∧ step owedStale1 hand = (owedStale1, []) ∧
      Workflow.step owedStale1 hand = ({ owedStale1 with tasks := [{ staleTask with wait := "" }] }, []) := by
  decide +kernel

/-- The plant on the owed trace: `a` still waits for its agent, and the one held start is of generation 2. -/
theorem facts :
    (step owedStale1 hand).1.tasks = [staleTask] ∧ (step owedStale1 hand).1.agentWaiters = [staleWaiter] ∧
      (step owedStale1 hand).1.generation = 3 := by
  decide +kernel

/-- The owed trace's stall: after the close, `a` waits for its agent on no held start, its start owed. -/
theorem stall :
    (HandOffEndsWait.closeOf (step owedStale1 hand).1 101).tasks = [staleTask] ∧
      (HandOffEndsWait.closeOf (step owedStale1 hand).1 101).agentWaiters = [] ∧
      HandOffEndsWait.StartOwed (HandOffEndsWait.closeOf (step owedStale1 hand).1 101) staleTask ∧
      ¬ HandOffEndsWait.Idle staleTask := by
  decide +kernel

/-- `handOff_backed` refuses the plant: on the owed trace `a` waits for its agent, and no held start of generation 3
backs it. -/
theorem refutes : ¬ HandOffBacked step := by
  intro h
  obtain ⟨w, hw, -, -, -, hg, -⟩ := h owedStale1 hand rfl (by unfold C5Frames.DistinctTasks; decide +kernel) rfl
    (by decide +kernel) staleTask
    (by decide +kernel) rfl rfl rfl (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) staleTask (by rw [facts.1]; exact List.mem_singleton_self _) rfl rfl
  rw [facts.2.1] at hw
  rw [List.mem_singleton] at hw
  subst hw
  rw [facts.2.2] at hg
  exact absurd hg (by decide)

/-- The rule refuses the plant too: its hand-off of an owed start leaves the task's wait. -/
theorem refutes_rule : ¬ HandOffEndsWait step := by
  intro h
  have h1 := (h owedStale1 hand rfl (by unfold C5Frames.DistinctTasks; decide +kernel) staleTask (by decide +kernel) rfl
    rfl rfl (by decide +kernel)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    (by decide +kernel)).1
  rw [facts.1] at h1
  exact absurd h1 (by decide +kernel)

/-- info: 'Workflow.Faults.OwedKeepsWait.owed_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_differs
/-- info: 'Workflow.Faults.OwedKeepsWait.stall' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stall
/-- info: 'Workflow.Faults.OwedKeepsWait.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.OwedKeepsWait.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.OwedKeepsWait
