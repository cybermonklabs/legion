import Cores.Workflow.Proofs
import Cores.Workflow.Faults.AttestingMoves

/-!
# Dropping failed reports on attesting plans

The planted steps agree with the copy except on a valid failed report on an attesting plan. `dropNormal` drops the
failed test of an implementing task; `dropInputs` drops the failed test of an attesting task and does not return its
failed input; both spend the key and emit nothing. `wrongEmpty` moves every task one place on and emits nothing where
the failure holds no failed input. Clauses 22, 23 and 24 reject these steps, respectively.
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
      (dropInputs returnInputsCase (NewReport 200 inputsFailReport)).2 = [] ∧
      (step returnInputsCase (NewReport 200 inputsFailReport)).2 ≠ []) := by
  decide +kernel

/-- Clause 22 fails: the normal return emits, and the settle only appends effects. -/
theorem refutes_normal : ¬ ValidReportAdvances dropNormal := by
  intro h
  obtain ⟨⟨hv, hnl, hf, hn, he, _⟩, _⟩ := cases
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h22, _⟩ :=
    h.at normalPlan 200 normalReport (by decide +kernel)
  obtain ⟨pre, hS, hR⟩ := h22 hv rfl hnl hf hn
  obtain ⟨m, hm⟩ := settle_grows pre
  have h2 := congrArg Prod.snd hS
  simp only at h2
  rw [he, hm] at h2
  exact returnsFrom_ne rfl hR (List.append_eq_nil_iff.mp h2.symm).1

/-- Clause 23 fails: where no task verifies, the attester must wait or be done unless the settle emits; this step does
neither. No task of the case verifies, so the clause's first part applies (its second holds the inputs). -/
theorem refutes_inputs : ¬ ValidReportAdvances dropInputs := by
  intro h
  obtain ⟨_, ⟨hv, hnl, hf, himp, hin, hfailed, hd, he, _⟩⟩ := cases
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h23, _⟩ :=
    h.at returnInputsCase 200 inputsFailReport (by decide +kernel)
  obtain ⟨pre, hS, _, _, _, hwait, _, _, _, _⟩ :=
    (h23 hv rfl hnl hf himp hin hfailed).1 (by decide +kernel)
  obtain ⟨m, hm, hk⟩ := settle_soFarWait (Case.index returnInputsCase inputsFailReport) pre (Or.inl hwait)
  have h2 := congrArg Prod.snd hS
  have ht := congrArg (fun out : State × List Effect => out.1.tasks) hS
  simp only at h2 ht
  rw [he, hm] at h2
  have hm0 : m = [] := (List.append_eq_nil_iff.mp h2.symm).2
  have hk' := hk.resolve_left (by simp [hm0])
  rw [← ht] at hk'
  exact absurd hk' (by decide +kernel)

/-- A fault that moves every task one place on, with no effect, where the failed-evidence list is empty. -/
def wrongEmpty (s : State) (e : Event) : State × List Effect :=
  if s = laterEvidenceCase ∧ e = NewReport 200 inputsFailReport then
    AttestingMoves.moved s e.report
  else step s e

/-- The adjacent case is valid, its failed-evidence list empty; the faulty step emits nothing, and the copy emits. -/
theorem empty_case :
    Valid laterEvidenceCase inputsFailReport ∧ ¬ LateReviewed laterEvidenceCase inputsFailReport ∧
    FailedAttest laterEvidenceCase 200 inputsFailReport ∧ EmptyFailedAttest laterEvidenceCase 200 inputsFailReport ∧
    (wrongEmpty laterEvidenceCase (NewReport 200 inputsFailReport)).2 = [] ∧
    (step laterEvidenceCase (NewReport 200 inputsFailReport)).2 ≠ [] := by
  decide +kernel

/-- Clause 24 fails: a failure with no failed input returns its task, whose entry emits, and the settle only appends
effects; this step emits nothing. -/
theorem refutes_empty : ¬ ValidReportAdvances wrongEmpty := by
  intro h
  obtain ⟨hv, hnl, hf, he, hnil, -⟩ := empty_case
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, h24, _⟩ :=
    h.at laterEvidenceCase 200 inputsFailReport (by decide +kernel)
  obtain ⟨pre, hS, hR⟩ := h24 hv rfl hnl hf he
  obtain ⟨m, hm⟩ := settle_grows pre
  have h2 := congrArg Prod.snd hS
  simp only at h2
  rw [hnil, hm] at h2
  exact returnsFrom_ne rfl hR (List.append_eq_nil_iff.mp h2.symm).1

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
