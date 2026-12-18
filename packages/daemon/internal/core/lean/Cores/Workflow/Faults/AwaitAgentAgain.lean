import Cores.Workflow.HandOffEndsWait

/-!
# AwaitAgentAgain: a start found busy again opens a second start

`awaitAgentAgain` is the copy's `awaitAgent` (the free branch ending the task's wait, LEGION 2026-12-18 08:34Z) with one
change: it does not return where a held start of that task, place and generation is still valid, so it holds or owes
the start it is handed again. `refutes` shows that `AwaitAgentHeldChangesNothing` does not hold of it: handing over
again the start task `a` holds in `waiting` (episode 1) answers with a second start. The copy answers the same hand-off
with nothing (`unchanged`). `control` is the plant where no valid held start stands: on a fresh busy hand-off, on a free
one, and on the two stale traces of `HandOffEndsWait` (the free branch ending the wait, the start owed or not), it is the
copy.
-/

namespace Workflow.Faults.AwaitAgentAgain

open C5Witness

/-- The copy's `awaitAgent` without its check for a valid held start. -/
def awaitAgentAgain (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect := Id.run do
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
    if w.episode == 0 then
      since := w.since
  let mut st : Stepping := { s, effects := [], «at» := at_ }
  if !startBusy s t step start.claim then
    let t := { t with wait := "" }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    if s.owed.any (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role && o.claim == start.claim) then
      return (st.s, st.effects)
    st := enterReady st t step start.claim start.movedBack start.report start.reason default true start.failed
    return (st.s, st.effects)
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  st := forgetRunningAgent st t.id
  st := waitAgent st t step start since
  return (st.s, st.effects)

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitAgentAgain s e.«at» e.agentStart
  else Workflow.step s e

theorem unchanged : Workflow.step waiting heldAgain = (waiting, []) := by
  decide

/-- The control: where no valid held start stands, the plant is the copy, on a busy and a free hand-off and on the two
stale traces, whose free branch ends the task's wait. -/
theorem control :
    step busyAt2 (NewAwaitAgent 300 implStart) = Workflow.step busyAt2 (NewAwaitAgent 300 implStart) ∧
      step (C5Witness.at_ 2) (NewAwaitAgent 300 implStart) =
        Workflow.step (C5Witness.at_ 2) (NewAwaitAgent 300 implStart) ∧
      step HandOffEndsWait.stale1 HandOffEndsWait.hand = Workflow.step HandOffEndsWait.stale1 HandOffEndsWait.hand ∧
      step HandOffEndsWait.owedStale1 HandOffEndsWait.hand =
        Workflow.step HandOffEndsWait.owedStale1 HandOffEndsWait.hand := by
  decide +kernel

theorem refutes : ¬ AwaitAgentHeldChangesNothing step := by
  intro h
  have := congrArg (fun r => r.2.length) (h waiting heldAgain rfl
    ⟨waiting.agentWaiters.getD 0 default, by decide, by decide, by decide, by decide, by decide, by decide⟩)
  exact absurd this (by decide +kernel)

/--
info: 'Workflow.Faults.AwaitAgentAgain.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unchanged
/--
info: 'Workflow.Faults.AwaitAgentAgain.control' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.AwaitAgentAgain.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes

end Workflow.Faults.AwaitAgentAgain
