import Cores.Workflow.Proofs
set_option maxErrors 100000

/-!
# Dropping an approved review held by the merge gate

`broken` agrees with the copy except on the valid approved reviewer report below, on an attesting plan. It takes the
report but leaves the task in place without waiting and emits nothing. Clause 25 requires it to wait for attestation,
then settle, which cannot silently leave it neither waiting nor done.
-/

namespace Workflow.Faults.AttestingReviewGate
open Workflow Workflow.Witness

def reviewPlan : State := { reviewing approved with attests := true }
def broken (s : State) (e : Event) : State × List Effect :=
  if s = reviewPlan ∧ e = NewReport 200 reviewer then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body }, movedAt := e.at }, [])
  else step s e

theorem adjacent : Valid reviewPlan reviewer ∧ ¬ LateReviewed reviewPlan reviewer ∧
    PassingStep reviewPlan 200 reviewer ∧ GateHoldsAny reviewPlan 200 reviewer ∧
    (broken reviewPlan (NewReport 200 reviewer)).2 = [] ∧
    (broken reviewPlan (NewReport 200 reviewer)).1.tasks = reviewPlan.tasks := by
  decide +kernel

theorem refutes : ¬ ValidReportAdvances broken := by
  intro h
  obtain ⟨hv, hnl, hp, hg, he, ht⟩ := adjacent
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h25, _⟩ :=
    h.at reviewPlan 200 reviewer (by decide +kernel)
  obtain ⟨pre, _, _, _, _, _, _, _, m, hm, hk⟩ := h25 hv rfl hnl hp hg
  rw [he] at hm
  have hm0 : m = [] := (List.append_eq_nil_iff.mp hm.symm).2
  have hk' := hk.resolve_left (by simp [hm0])
  rw [ht] at hk'
  exact absurd hk' (by decide +kernel)

/-- info: 'Workflow.Faults.AttestingReviewGate.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.AttestingReviewGate.adjacent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms adjacent

end Workflow.Faults.AttestingReviewGate
