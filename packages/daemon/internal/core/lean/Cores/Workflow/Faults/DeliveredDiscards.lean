import Cores.Workflow.C5Answers

/-!
# DeliveredDiscards: a `Delivered` that drops an owed task its `Effect` does not name

`step` here is the copy's `step` with one change: at a `Delivered` it keeps only the owed tasks of
the delivered `Effect`'s own task, so an owed task of another task is discarded with no close and no
moot. `refutes` shows that `DeliveredCloses` does not hold of it: on `twoOwed`, task `a` is owed its
implementer step by effect 9 and task `b` its merger step by effect 8, and the delivery of effect 9
leaves `b`'s entry nowhere. `unchanged` is the control: the copy keeps it.

The acceptance worker's W-D3 (`infra-6532/accept-core` e1dda6a7, `AwaitDeliveredDrops`) is this
defect: the clause named the delivered task alone and said nothing of the rest of `Owed`.
-/

namespace Workflow.Faults.DeliveredDiscards

open C5Witness

/-- Task `a` owed its implementer step by effect 9, task `b` its merger step by effect 8. -/
def twoOwed : State :=
  { at_ 2 with
    owed := [{ effect := 9, claim := "i", task := "a", place := 2, role := Implementer, entry := 1 },
             { effect := 8, claim := "m", task := "b", place := 1, role := Merger, entry := 1 }],
    lastEffect := 9 }

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventDelivered then
    let named := ((s.owed.filter (·.effect == e.effect)).headD default).task
    let out := Workflow.step s e
    ({ out.1 with owed := out.1.owed.filter (·.task == named) }, out.2)
  else Workflow.step s e

/-- The control: the copy closes effect 9 and keeps `b`'s entry; the fault discards it. -/
theorem unchanged :
    (Workflow.step twoOwed (NewDelivered 300 9)).1.owed.map (·.effect) = [8] ∧
    (step twoOwed (NewDelivered 300 9)).1.owed = [] ∧
    (Workflow.step twoOwed (NewDelivered 300 9)).2.map (·.kind) = [EffectClose] ∧
    (step twoOwed (NewDelivered 300 9)).2.map (·.kind) = [EffectClose] := by
  decide +kernel

theorem refutes : ¬ DeliveredCloses step := by
  intro h
  obtain ⟨howed, -⟩ := h twoOwed (NewDelivered 300 9) rfl
  exact absurd howed (by decide +kernel)

/-- info: 'Workflow.Faults.DeliveredDiscards.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms unchanged
/-- info: 'Workflow.Faults.DeliveredDiscards.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.DeliveredDiscards
