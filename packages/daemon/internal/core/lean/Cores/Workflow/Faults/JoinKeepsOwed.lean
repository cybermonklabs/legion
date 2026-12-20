import Cores.Workflow.C5Settle
import Cores.Workflow.Faults.HoldsToday

/-!
# A join pass that keeps a withdrawn owed task

`SettleRunEndOwes` requires an owed task for an ended run to have a later owe of this settle. The plant gives
`joinCarried` the owed tasks from before the run-end pass. On `C5Witness.overRun`, the run end withdraws the
implementer start and ends its run, but the plant restores that start without an owe. The copy leaves no owed task.
-/

namespace Workflow.Faults.JoinKeepsOwed

open C5Witness

/-- The join pass reads owed tasks as they stood before the run end. -/
def settleKeep (s : State) (at_ : Core.Time) : State × List Effect :=
  let st0 : Stepping := { s, effects := [], «at» := at_ }
  let sa := settleAttestations st0
  let mid := endOverRuns sa none
  let st := returnLacking (joinCarried { mid with s.owed := sa.s.owed })
  (st.s, st.effects)

def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventSettle then settleKeep s e.«at» else Workflow.step s e

/-- The copy withdraws the owed task of the ended run. -/
theorem control : (Workflow.step overRun (NewSettle 300)).1.owed = [] := by
  decide +kernel

theorem refutes : ¬ SettleRunEndOwes step := by
  intro h
  have hlen : (step overRun (NewSettle 300)).2.length = 2 := by decide +kernel
  obtain ⟨j, g, hij, hj, -⟩ := h overRun (NewSettle 300) rfl 1 ((step overRun (NewSettle 300)).2.getD 1 default)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) (by decide +kernel)
    ((step overRun (NewSettle 300)).1.owed.getD 0 default) (by decide +kernel) (by unfold OwedForRun; decide +kernel)
  rw [List.getElem?_eq_none (by omega)] at hj
  cases hj

/-- info: 'Workflow.Faults.JoinKeepsOwed.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.JoinKeepsOwed.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.JoinKeepsOwed
