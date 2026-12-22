import Cores.Workflow.C5Answers

/-!
# AwaitDropsOwed: an `AwaitAgent` that withdraws more than the rule withdraws

`step` here is the copy's `step` with one change: at an `AwaitAgent` it drops every task owed for the start's task,
not only the ones owed at the start's place and role, as `doc.go:389-398` says ("each task Owed still holds at that
place and role is mooted as entry superseded"). `refutes` shows that `AwaitAgentHoldsStart` does not hold of it: on
`owedElsewhere`, task `a` is owed its planner step at place 1 and its implementer start at place 2 is handed over, and
the faulted step leaves `Owed` empty where the rule leaves the planner's entry (`unchanged`, the control). The
deletion is unaccounted: no effect of the step withdraws that task.
-/

namespace Workflow.Faults.AwaitDropsOwed

open C5Witness

/-- Task `a` running its implementer step at place 2, with another task's claim running under its agent, owed its
planner step at place 1 beside it. -/
def owedElsewhere : State :=
  { busyAt2 with
    owed := [{ effect := 9, claim := "p", task := "a", place := 1, role := Planner, entry := 1 }],
    lastEffect := 9 }

/-- The copy's `awaitAgent`, dropping every owed task of the start's task. -/
def awaitDrops (s : State) (at_ : Core.Time) (start : Owe) : State × List Effect :=
  let out := Workflow.awaitAgent s at_ start
  ({ out.1 with owed := out.1.owed.filter (·.task != start.task) }, out.2)

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventAwaitAgent then awaitDrops s e.«at» e.agentStart else Workflow.step s e

/-- The control: the copy withdraws only the implementer's place and role, so task `a`'s planner entry stays owed,
and the faulted step leaves nothing owed. Both emit the same two effects. -/
theorem unchanged :
    (Workflow.step owedElsewhere (NewAwaitAgent 300 implStart)).1.owed =
      [{ effect := 9, claim := "p", task := "a", place := 1, role := Planner, entry := 1 }] ∧
    (step owedElsewhere (NewAwaitAgent 300 implStart)).1.owed = [] ∧
    (Workflow.step owedElsewhere (NewAwaitAgent 300 implStart)).2.map (·.kind) =
      [EffectAwaitAgent, EffectOpen] ∧
    (step owedElsewhere (NewAwaitAgent 300 implStart)).2.map (·.kind) = [EffectAwaitAgent, EffectOpen] := by
  decide +kernel

theorem refutes : ¬ AwaitAgentHoldsStart step := by
  intro h
  obtain ⟨-, -, -, howed, -⟩ :=
    h owedElsewhere (NewAwaitAgent 300 implStart) rfl (by unfold C5Frames.DistinctTasks; decide +kernel)
      (owedElsewhere.tasks.getD 0 default) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel) (by decide +kernel : (owedElsewhere.tasks.getD 0 default).wait ≠ WaitJoin)
      (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
      (by decide +kernel)
      (by show ∀ w ∈ owedElsewhere.agentWaiters, _; decide +kernel) (by decide +kernel)
  exact absurd howed (by decide +kernel)

/-- info: 'Workflow.Faults.AwaitDropsOwed.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.AwaitDropsOwed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.AwaitDropsOwed
