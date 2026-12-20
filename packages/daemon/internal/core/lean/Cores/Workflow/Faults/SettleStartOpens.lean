import Cores.Workflow.C5

/-!
# SettleStartOpens: a settle before a start owes the starting task its step

`step` here is the copy's `step` with one change: a `SettleStart`, after its run-end pass, owes the task about to
start its step there, with that owe's `Open`, as an entry would. `refutes` shows that `SettleStartOnlyEnds` does not
hold of it: settling `overRun` before task `b`'s start at place 9 emits an `owe_task`, which is no run-end effect. The
copy answers the same settle with the run end alone (`unchanged`).
-/

namespace Workflow.Faults.SettleStartOpens

open C5Witness

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSettleStart then
    let st := owe (endOverRuns { s, effects := [], «at» := e.«at» } (some e.starting)) EffectOweTask
      { (default : Owe) with task := e.starting.task, place := e.starting.place, role := Implementer, claim := "i" }
    (st.s, st.effects)
  else Workflow.step s e

theorem unchanged : (Workflow.step overRun startingElsewhere).2.all (fun f => f.kind != EffectOpen &&
    f.kind != EffectOweTask) = true := by
  decide

theorem refutes : ¬ SettleStartOnlyEnds step := by
  intro h
  have hm : (step overRun startingElsewhere).2.getD 2 default ∈ (step overRun startingElsewhere).2 := by decide
  have := h overRun startingElsewhere rfl _ hm
  unfold RunEndEffect at this
  exact absurd this (by decide)

/--
info: 'Workflow.Faults.SettleStartOpens.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unchanged
/--
info: 'Workflow.Faults.SettleStartOpens.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes

end Workflow.Faults.SettleStartOpens
