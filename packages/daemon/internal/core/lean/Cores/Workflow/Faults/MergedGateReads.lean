import Cores.Workflow.Main9982Rules
import Cores.Workflow.Witnesses.Main9982

/-!
# MergedGateReads: the merge's gate asks a read of merged work

Main's merged #9982 (22fa0ba1, `workflow/attestation.go:867-871`, read through `onMain`): the merge's gate asks no read
of a task whose work is on main: no read of its head can send merged work back. The copy before asked the read wherever
the gate was read (`oldMergeAttested`). On `shutCase` (`Witnesses.Main9982.shutGate PullRequestMerged`: `m`'s own pull
request merged to main, no read of its head, and `o` runs, so the gate stays shut) the plant's gate asks the read.

`refutes` reads `AsksNoMergedRead` (`Main9982Rules.merged_gate_asks_no_read`); `control`: `m`'s work is on main, the
copy's gate is the rounds alone, and the plant's adds an effect.
-/

namespace Workflow.Faults.MergedGateReads

open Workflow Workflow.Main9982Rules Workflow.Witnesses.Main9982

/-- The copy's `mergeAttested` before main's 22fa0ba1: the read asked wherever the gate is read. -/
def oldMergeAttested (st : Stepping) (ti : Nat) : Bool × Stepping := Id.run do
  let mut st := finishAttested st
  let t := st.s.tasks.getD ti default
  st := queueAttestationRead st st.s t
  for u in st.s.tasks do
    if u.id != t.id && !inputDone u then
      return (false, st)
  return ((onMain t || (passedHeadCurrent st.s t && inputsDone st.s.tasks t && joinedCurrent st.s.tasks t &&
    taskAttested st.s t.id && attesterCovered st.s t t.id && containsAttestationHeads st.s t)), st)

def shutCase : Stepping := { s := shutGate PullRequestMerged, effects := [], «at» := 100 }

/-- The control: `m`'s work is on main; the copy's gate emits nothing beyond the rounds; the plant's asks the read. -/
theorem control :
    onMain ((finishAttested shutCase).s.tasks.getD 1 default) = true ∧
    (mergeAttested shutCase 1).2.effects.length = (finishAttested shutCase).effects.length ∧
    (oldMergeAttested shutCase 1).2.effects.length = (finishAttested shutCase).effects.length + 1 := by
  decide +kernel

/-- `merged_gate_asks_no_read` refuses the plant. -/
theorem refutes : ¬ AsksNoMergedRead oldMergeAttested := by
  intro h
  obtain ⟨hm, -, ho⟩ := control
  have he : (oldMergeAttested shutCase 1).2.effects.length = (finishAttested shutCase).effects.length := by
    rw [h shutCase 1 hm]
  omega

/-- info: 'Workflow.Faults.MergedGateReads.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.MergedGateReads.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.MergedGateReads
