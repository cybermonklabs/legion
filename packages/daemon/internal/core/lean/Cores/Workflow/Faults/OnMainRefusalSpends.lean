import Cores.Workflow.Witnesses.RevokeInputs
import Cores.Workflow.Faults.MergedFailureRefusedPlant

/-!
# OnMainRefusalSpends: the refusal of a failure that is main's, with the report's key spent, refuted by R7

`spends` is `Workflow.step` except at `RevokeInputs.allOnMain`'s state and report (`t`'s tester fails `a` and `c`, each
on main by its own merged pull request), where it refuses with #10082's FAILED_INPUTS_ON_MAIN but spends the report's
key, as a spent refusal does (`refuseSpent`). #10082's rule 14c refused that failure, recording nothing, and the plant
refused it with the key spent; INFRA-3570's spec v129 R7 takes it: the failure stands, a defect of `a` and of `c` is
recorded, and `t` goes on (`RevokeInputs.all_on_main_stands`). `refutes` refutes the plant by R7's guarantee
(`StepMergedNeverBack`, its no-refusal clause), and `refutes_rule` by the guarantee at the plant's one input;
`spend_differs` is the control: the copy takes the report where the plant refuses it.
-/

namespace Workflow.Faults.OnMainRefusalSpends

open Workflow Workflow.Witnesses.DoneInputs Workflow.Witnesses.RevokeInputs Workflow.MergedNeverBack

def spendsOut : State × List Effect :=
  refuseSpent { s := allOnMain, effects := [], «at» := 200 } tReport "FAILED_INPUTS_ON_MAIN"
    (Faults.RefusingAttestation.refusingOnMainWords "t" ["a", "c"])

def spends (s : State) (e : Event) : State × List Effect :=
  if s = allOnMain ∧ e = NewReport 200 tReport then spendsOut else step s e

theorem plant_at : spends allOnMain (NewReport 200 tReport) = spendsOut := by
  simp only [spends, and_self, ↓reduceIte]

/-- The control: R7's premises hold at the plant's input, the plant refuses there with the old code and spends the key,
and the copy takes the report: no refusal, its key applied, a defect of `a` and of `c`. -/
theorem spend_differs :
    Rows.Contract allOnMain ∧ Workflow.Taken allOnMain tReport ∧ Workflow.Current allOnMain tReport ∧
    Case.late allOnMain tReport = false ∧ SortedUniqueRows allOnMain ∧ SortedUniqueEvidence allOnMain ∧
    reportedFailureNames allOnMain tReport = ["a", "c"] ∧
    (∀ id ∈ reportedFailureNames allOnMain tReport, onMain (taskOf allOnMain.tasks id).1 = true) ∧
    spends allOnMain (NewReport 200 tReport) = spendsOut ∧ spendsOut ≠ step allOnMain (NewReport 200 tReport) ∧
    spendsOut.2.map (fun f => (f.kind, f.refuse.code)) = [(EffectRefuse, "FAILED_INPUTS_ON_MAIN")] ∧
    (step allOnMain (NewReport 200 tReport)).2.all (fun f => f.kind != EffectRefuse) = true ∧
    (step allOnMain (NewReport 200 tReport)).1.applied =
      putApplied allOnMain.applied { key := tReport.key, report := tReport.body } ∧
    ((step allOnMain (NewReport 200 tReport)).2.filter (fun f => f.kind == EffectRecordDefect)).map
      (fun f => f.defect.task) = ["a", "c"] := by
  refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, plant_at, ?_⟩
  · unfold Rows.Contract Rows.ImplementsAtSteps
    decide +kernel
  all_goals decide +kernel

/-- The guarantee at the plant's one input refuses it: the failure of `a` and `c`, both on main, must stand. -/
theorem refutes_rule :
    ¬ MergedNeverBack allOnMain (NewReport 200 tReport) (spends allOnMain (NewReport 200 tReport)) := by
  intro h
  obtain ⟨-, hT, hC, hl, hsr, hse, hn, hall, -, -, hk, -⟩ := spend_differs
  have hS := h.2 rfl hT hC hl hsr hse (by show reportedFailureNames allOnMain tReport ≠ []; rw [hn]; decide) hall
  have href := hS.1.1
  cases hout : spendsOut.2 with
  | nil => rw [hout] at hk; cases hk
  | cons f l =>
    rw [hout] at hk
    simp only [List.map_cons, List.cons.injEq, Prod.mk.injEq] at hk
    exact href f (by rw [plant_at, hout]; exact List.mem_cons_self) hk.1.1

/-- R7's guarantee over every event refuses it. -/
theorem refutes : ¬ StepMergedNeverBack spends := fun h => refutes_rule (h allOnMain _ spend_differs.1)

/-- info: 'Workflow.Faults.OnMainRefusalSpends.spend_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms spend_differs
/-- info: 'Workflow.Faults.OnMainRefusalSpends.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.OnMainRefusalSpends.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.OnMainRefusalSpends
