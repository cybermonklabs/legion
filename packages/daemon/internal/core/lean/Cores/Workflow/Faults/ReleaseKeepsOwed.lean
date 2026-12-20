import Cores.Workflow.C5Settle

/-!
# ReleaseKeepsOwed: a Settle's release pass leaves a withdrawn task owed without an owe

`step` here is the copy's `step` with one change: a `Settle`'s release pass reads the owed tasks as they stood
before the run-end pass, so a task the run end withdrew stays owed though no owe of the step opened it. `refutes`
shows that `SettleRunEndOwes` does not hold of it: settling `overRun` ends task `a`'s run of generation 2 (entry 1)
and withdraws `a`'s implementer step as run end, and the faulty release leaves `a` owed for that run, with no owe
after the run's `end_step`. The copy leaves nothing owed (`unchanged`).
-/

namespace Workflow.Faults.ReleaseKeepsOwed

open C5Witness

/-- The copy's `settle` whose release pass starts from the owed tasks before the run end. -/
def settleKeep (s : State) (at_ : Core.Time) : State × List Effect :=
  let st0 : Stepping := { s, effects := [], «at» := at_ }
  let sa := settleAttestations st0
  let mid := endOverRuns sa none
  let st := joinCarried (releaseHeldRetro { mid with s.owed := sa.s.owed })
  (st.s, st.effects)

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSettle then settleKeep s e.«at» else Workflow.step s e

theorem unchanged : (Workflow.step overRun (NewSettle 300)).1.owed = [] := by
  decide +kernel

theorem refutes : ¬ SettleRunEndOwes step := by
  intro h
  have hlen : (step overRun (NewSettle 300)).2.length = 2 := by decide +kernel
  obtain ⟨j, g, hij, hj, -⟩ := h overRun (NewSettle 300) rfl 1 ((step overRun (NewSettle 300)).2.getD 1 default)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    ((step overRun (NewSettle 300)).1.owed.getD 0 default) (by decide +kernel) (by unfold OwedForRun; decide +kernel)
  rw [List.getElem?_eq_none (by omega)] at hj
  cases hj

/--
info: 'Workflow.Faults.ReleaseKeepsOwed.unchanged' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms unchanged
/--
info: 'Workflow.Faults.ReleaseKeepsOwed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes

end Workflow.Faults.ReleaseKeepsOwed
