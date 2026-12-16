import Cores.Workflow.Proofs
import Cores.Workflow.Faults.AttestingMoves

/-!
# Dropping failed reports on attesting plans

Both planted steps agree with the copy except on a valid failed report on an attesting plan. `dropNormal` drops the
failed test of an implementing task; `dropInputs` drops the failed test of an attesting task and does not return its
failed input. Both spend the key and emit nothing. Clauses 22 and 23 reject these steps, respectively.
-/

namespace Workflow.Faults.AttestingFail
open Workflow Workflow.Witness

def normalPlan : State := { at_ 3 with attests := true }
def normalReport : Report := tester VerdictFail

def dropNormal (s : State) (e : Event) : State × List Effect :=
  if s = normalPlan ∧ e = NewReport 200 normalReport then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body }, movedAt := e.at }, [])
  else step s e

def dropInputs (s : State) (e : Event) : State × List Effect :=
  if s = returnInputsCase ∧ e = NewReport 200 inputsFailReport then
    ({ s with applied := putApplied s.applied { key := e.report.key, report := e.report.body }, movedAt := e.at }, [])
  else step s e

/-- The dropped reports are valid adjacent examples, and the copy emits on each one. -/
theorem cases :
    (Valid normalPlan normalReport ∧ ¬ LateReviewed normalPlan normalReport ∧
      FailedAttest normalPlan 200 normalReport ∧ NormalReturnAttest normalPlan 200 normalReport ∧
      (dropNormal normalPlan (NewReport 200 normalReport)).2 = [] ∧
      (step normalPlan (NewReport 200 normalReport)).2 ≠ []) ∧
    (Valid returnInputsCase inputsFailReport ∧ ¬ LateReviewed returnInputsCase inputsFailReport ∧
      FailedAttest returnInputsCase 200 inputsFailReport ∧
      implements (failTask returnInputsCase 200 inputsFailReport) = false ∧
      attestedInputs (failBase returnInputsCase 200 inputsFailReport).s (failTask returnInputsCase 200 inputsFailReport)
        (failTask returnInputsCase 200 inputsFailReport).«at» ≠ [] ∧
      failedOf (failBase returnInputsCase 200 inputsFailReport) (Case.index returnInputsCase inputsFailReport) ≠ [] ∧
      (∀ id ∈ failedOf (failBase returnInputsCase 200 inputsFailReport) (Case.index returnInputsCase inputsFailReport),
        (failTask returnInputsCase 200 inputsFailReport).id ≠ id) ∧
      ¬ DefectAt (failBase returnInputsCase 200 inputsFailReport) (Case.index returnInputsCase inputsFailReport)
        (failRt returnInputsCase inputsFailReport) ∧
      (dropInputs returnInputsCase (NewReport 200 inputsFailReport)).2 = [] ∧
      (step returnInputsCase (NewReport 200 inputsFailReport)).2 ≠ []) := by
  decide +kernel

/-- Clause 22 fails: the normal return emits, and the settle only appends effects. The case keeps the runner's id
contract (no agent wait, `LastEffect` 0), and its failure records no defect. -/
theorem refutes_normal : ¬ ValidReportAdvances dropNormal := by
  intro h
  obtain ⟨⟨hv, hnl, hf, hn, he, _⟩, _⟩ := cases
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h22, _⟩ :=
    h.at normalPlan 200 normalReport
  obtain ⟨pre, hS, hR⟩ := h22 hv rfl hnl hf hn (by decide +kernel) (by decide +kernel)
  obtain ⟨m, hm⟩ := settle_grows pre
  have h2 := congrArg Prod.snd hS
  simp only at h2
  rw [he, hm] at h2
  exact returnsFrom_ne rfl hR (fun _ => by decide +kernel) (List.append_eq_nil_iff.mp h2.symm).1

/-- Clause 23 fails: the attester must wait or be done unless the settle emits; this step does neither. -/
theorem refutes_inputs : ¬ ValidReportAdvances dropInputs := by
  intro h
  obtain ⟨_, ⟨hv, hnl, hf, himp, hin, hfailed, hd, hnd, he, _⟩⟩ := cases
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h23, _⟩ :=
    h.at returnInputsCase 200 inputsFailReport
  obtain ⟨pre, hS, _, _, _, hwait, _, _, _, _⟩ := h23 hv rfl hnl hf himp hin hfailed hnd
  obtain ⟨m, hm, hk⟩ := settle_soFar (Case.index returnInputsCase inputsFailReport) pre (Or.inl hwait)
  have h2 := congrArg Prod.snd hS
  have ht := congrArg (fun out : State × List Effect => out.1.tasks) hS
  simp only at h2 ht
  rw [he, hm] at h2
  have hm0 : m = [] := (List.append_eq_nil_iff.mp h2.symm).2
  have hk' := hk.resolve_left (by simp [hm0])
  rw [← ht] at hk'
  exact absurd hk' (by decide +kernel)

/-- A fault that returns an input even though the failed-evidence list is empty. -/
def wrongEmpty (s : State) (e : Event) : State × List Effect :=
  if s = laterEvidenceCase ∧ e = NewReport 200 inputsFailReport then
    AttestingMoves.moved s e.report
  else step s e

/-- The adjacent case is valid, its failed-evidence list empty, and the faulty step moves an input. -/
theorem empty_case :
    Valid laterEvidenceCase inputsFailReport ∧ ¬ LateReviewed laterEvidenceCase inputsFailReport ∧
    FailedAttest laterEvidenceCase 200 inputsFailReport ∧ EmptyFailedAttest laterEvidenceCase 200 inputsFailReport ∧
    (laterEvidenceCase.tasks.map (·.id)).Nodup ∧
    ((AttestingMoves.moved laterEvidenceCase inputsFailReport).1.tasks.getD 0 default).«at» =
      (laterEvidenceCase.tasks.getD 0 default).«at» + 1 ∧
    (laterEvidenceCase.tasks.getD 0 default).«at» + 1 ≠ (laterEvidenceCase.tasks.getD 0 default).«at» ∧
    ((AttestingMoves.moved laterEvidenceCase inputsFailReport).1.tasks.getD 0 default).state ≠ TaskDone ∧
    ((AttestingMoves.moved laterEvidenceCase inputsFailReport).1.tasks.getD 0 default).wait ≠ WaitAttestation := by
  decide +kernel

/-- Clause 24 fails: no input returns before settling, and this step silently moves one. -/
theorem refutes_empty : ¬ ValidReportAdvances wrongEmpty := by
  intro h
  obtain ⟨hv, hnl, hf, he, hN, hat, hne, hst, hw⟩ := empty_case
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h24, _⟩ :=
    h.at laterEvidenceCase 200 inputsFailReport
  obtain ⟨pre, _, _, _, _, _, hNT, _, hSF⟩ := h24 hv rfl hnl hf he
  have hout : wrongEmpty laterEvidenceCase (NewReport 200 inputsFailReport) =
      AttestingMoves.moved laterEvidenceCase inputsFailReport := by
    simp only [wrongEmpty, and_self, ↓reduceIte]
    rfl
  rw [hout] at hSF
  exact AttestingMoves.moved_breaks hNT (hSF hN) hat hne hst hw

/-- info: 'Workflow.Faults.AttestingFail.refutes_empty' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_empty
/-- info: 'Workflow.Faults.AttestingFail.empty_case' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms empty_case

/-- info: 'Workflow.Faults.AttestingFail.refutes_normal' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_normal
/-- info: 'Workflow.Faults.AttestingFail.refutes_inputs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_inputs
/-- info: 'Workflow.Faults.AttestingFail.cases' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cases

end Workflow.Faults.AttestingFail
