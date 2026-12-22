import Cores.Workflow.Proofs
import Cores.Workflow.Faults.RevokeWaitKeepsOwed

/-!
# RevokeWhileVerifying: a revoke that returns an input while a task verifies

LEGION's rule and ruling (a): while a task verifies, nothing returns an input; the next change does it. Main's release
returns only a passed input (`workflow/attestation.go:448-449` at legion-v30.25.4), and the copy's `returnAttested`
holds each failed input while a task verifies (`holdInputs`, the hold Go's `returnInput` makes). The plant is the copy's
`returnAttested` before that hold: it returns each revocable failed input whatever verifies.

- `refutes`: `revoke_holds` (`HoldsWhileVerifying`) refuses the plant on `verifyingBase`, the stepping of
  `Faults/RevokeWaitKeepsOwed.lean` (`base`) with the issue's merging task `m` verifying: the plant moves a task.
- `control`: where nothing verifies (`base`), the plant and the copy leave the same tasks, and a task moves, `a` back at
  its implementation step.
-/

namespace Workflow.Faults.RevokeWhileVerifying

open Workflow Workflow.Faults.RevokeWaitKeepsOwed

/-- The copy's `returnAttested` before the hold: it returns each revocable failed input whatever verifies. -/
def returnHeldless (st : Stepping) (ti : Nat) (carried : Handoff) : Bool × Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  if !st.s.attests || implements t || (attestedInputs st.s t t.«at»).length == 0 then
    return (false, st)
  let role := (stepAt t t.«at»).1.role
  let row := rowAt st.s.rows t.id t.«at» role
  let (entry, _) := entryRun st.s.runs t.id t.«at» role
  let failed := failedInputs st.s t t.«at» entry.entry
  if failed.length == 0 then
    return (false, st)
  st := waitAttestation st ti
  for id in failed.filter (fun id => !onMain (taskOf st.s.tasks id).1) do
    let (a, _) := evidenceOf st.s.evidence id t.id t.«at»
    st := tellInputHead st id a.sourceHead "failed" a.readHead
  st := returnInputs st failed { (default : FailedInput) with
    task := t.id, place := t.«at», reviewHead := row.decision.head, reviewBody := row.decision.body } carried
  return (true, st)

/-- `base` with the issue's merging task `m` verifying. -/
def verifyingBase : Stepping :=
  { base with s.tasks := base.s.tasks ++ [{ (default : Task) with id := "m", state := TaskVerifying }] }

/-- The hypotheses of `HoldsWhileVerifying` on `verifyingBase` at `t`'s index, 2, and the plant moving a task there. -/
theorem fires :
    verifyingBase.s.attests = true ∧ implements (verifyingBase.s.tasks.getD 2 default) = false ∧
    attestedInputs verifyingBase.s (verifyingBase.s.tasks.getD 2 default)
      (verifyingBase.s.tasks.getD 2 default).«at» ≠ [] ∧
    failedFor verifyingBase 2 ≠ [] ∧ aTaskVerifies verifyingBase.s.tasks = true ∧
    (returnHeldless verifyingBase 2 default).2.s.tasks.map idStatePlace ≠ verifyingBase.s.tasks.map idStatePlace := by
  decide +kernel

/-- CLOSED: `HoldsWhileVerifying` refuses the revoke before the hold. -/
theorem refutes : ¬ HoldsWhileVerifying returnHeldless := fun h => by
  obtain ⟨ha, himp, hin, hf, hv, hmoves⟩ := fires
  exact hmoves (h verifyingBase 2 default ha himp hin hf hv)

/-- The control: where nothing verifies, the plant and the copy leave the same tasks, and a task moves (`a` back at its
implementation step). -/
theorem control :
    aTaskVerifies base.s.tasks = false ∧
    (returnHeldless base 2 default).2.s.tasks.map idStatePlace =
      (returnAttested base 2 default).2.s.tasks.map idStatePlace ∧
    (returnAttested base 2 default).2.s.tasks.map idStatePlace ≠ base.s.tasks.map idStatePlace := by
  decide +kernel

/-- info: 'Workflow.Faults.RevokeWhileVerifying.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RevokeWhileVerifying.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RevokeWhileVerifying.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.RevokeWhileVerifying
