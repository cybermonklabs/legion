import Cores.Workflow.C5

/-!
# AwaitAgentAgain: a start found busy again opens a second start

`step` here is the copy's `step` with one change: an `AwaitAgent` holds the start it is handed without first looking
for a held start of that task, place and generation that is still valid. `refutes` shows that
`AwaitAgentHeldChangesNothing` does not hold of it: handing over again the start task `a` holds in `waiting`
(episode 1) withdraws that start and holds it again, a second `await_agent` with its own `Open`. The copy answers the
same hand-off with nothing (`unchanged`).
-/

namespace Workflow.Faults.AwaitAgentAgain

open C5Witness

/-- The copy's `awaitAgent` without its check for a held start. -/
def awaitAgentAgain (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect :=
  let t := s.tasks.getD (taskIndex s.tasks start.task).1 default
  let step := (stepAt t start.place).1
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  let st := forgetRunningAgent st t.id
  let st := waitAgent st t step start at_
  (st.s, st.effects)

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitAgentAgain s e.«at» e.agentStart
  else Workflow.step s e

theorem unchanged : Workflow.step waiting heldAgain = (waiting, []) := by
  decide +kernel

theorem refutes : ¬ AwaitAgentHeldChangesNothing step := by
  intro h
  have := congrArg (fun r => r.2.length) (h waiting heldAgain rfl
    ⟨waiting.agentWaiters.getD 0 default, by decide +kernel, by decide +kernel, by decide +kernel, by decide +kernel,
      by decide +kernel, by decide +kernel⟩)
  exact absurd this (by decide +kernel)

/--
info: 'Workflow.Faults.AwaitAgentAgain.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unchanged
/--
info: 'Workflow.Faults.AwaitAgentAgain.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes

end Workflow.Faults.AwaitAgentAgain
