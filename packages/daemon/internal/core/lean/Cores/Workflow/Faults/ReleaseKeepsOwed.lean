import Cores.Workflow.C5Settle

/-!
# Planted fault: a settle restores work after ending its run

The plant restores the owed list from before the run-end pass without writing an owe.
`refutes` shows that `SettleRunEndOwes` rejects it. The copy leaves the ended run's work
withdrawn (`unchanged`).
-/

namespace Workflow.Faults.ReleaseKeepsOwed

open C5Witness

/-- Restore the old owed list after ending the runs, before continuing the ordinary settle. -/
def settleKeep (s : State) (at_ : Core.Time) : State × List Effect :=
  let st0 : Stepping := { s, effects := [], «at» := at_ }
  let sa := settleAttestations (releaseVerifying st0)
  let mid := endOverRuns sa none
  let st := returnLacking (joinCarried { mid with s.owed := sa.s.owed })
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
