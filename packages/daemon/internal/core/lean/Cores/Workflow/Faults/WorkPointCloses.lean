import Cores.Workflow.C5

/-!
# WorkPointCloses: a work point closes the owed task its episode names

`step` here is the copy's `step` with one change: a `work_point` event closes the owed task whose
effect is the point's episode. `refutes` shows that `WorkPointClosesNothing` does not hold of this
`step`, by a work point of the implementer's owed task.
-/

namespace Workflow.Faults.WorkPointCloses

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) OutcomeDelivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestEvent s e.«at» e.pullRequest
  else if e.kind == EventWorkPoint then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.point.episode) OutcomeDelivered
    (st.s, st.effects)
  else (s, [])

open C5Witness in
/-- The work point of the implementer's owed task closes it. -/
theorem refutes : ¬ WorkPointClosesNothing step := by
  intro h
  exact absurd (h (owing (at_ 2) (owedAt 2 Implementer "i"))
    (NewWorkPoint 300 ObligationStep (subjectOf "L-7" "a" 2 Implementer 1) 9) rfl) (by decide)

/-- info: 'Workflow.Faults.WorkPointCloses.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.WorkPointCloses
