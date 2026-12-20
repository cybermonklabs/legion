import Cores.Workflow.Witnesses.RevokeInputs
import Cores.Workflow.Faults.RefusingAttestation

/-!
# OnMainRefusalSpends: the refusal of a failure that is main's, with the report's key spent, refuted by rule 14c

`spends` is `Workflow.step` except at `RevokeInputs.all_on_main_refused`'s state and report, where it refuses with
FAILED_INPUTS_ON_MAIN but spends the report's key, as a spent refusal does (`refuseSpent`): the state changes, and a
retry of the same report would be answered as applied. Rule 14c's refusals record nothing: `valid_report_advances` reads
`Refused`, the whole state as it was but for the effect allocator. `refutes` reads that clause; `spend_differs` is the
control.
-/

namespace Workflow.Faults.OnMainRefusalSpends

open Workflow Workflow.Witnesses.DoneInputs Workflow.Witnesses.RevokeInputs

def spendsOut : State × List Effect :=
  refuseSpent { s := allOnMain, effects := [], «at» := 200 } tReport "FAILED_INPUTS_ON_MAIN"
    (Faults.RefusingAttestation.refusingOnMainWords "t" ["a", "c"])

def spends (s : State) (e : Event) : State × List Effect :=
  if s = allOnMain ∧ e = NewReport 200 tReport then spendsOut else step s e

theorem plant_at : spends allOnMain (NewReport 200 tReport) = spendsOut := by
  simp only [spends, and_self, ↓reduceIte]

/-- The control: the plant refuses with the same code but spends the key; the copy's refusal leaves `applied` as it was. -/
theorem spend_differs :
    spends allOnMain (NewReport 200 tReport) = spendsOut ∧ spendsOut ≠ step allOnMain (NewReport 200 tReport) ∧
    spendsOut.2.map (·.refuse.code) = ["FAILED_INPUTS_ON_MAIN"] ∧ spendsOut.1.applied ≠ allOnMain.applied ∧
    (step allOnMain (NewReport 200 tReport)).1.applied = allOnMain.applied := by
  refine ⟨plant_at, ?_⟩
  decide +kernel

/-- Rule 14c's clause refuses the plant: its refusal changes no field but the allocator, and the plant spends the key. -/
theorem refutes : ¬ ValidReportAdvances spends := by
  intro h
  obtain ⟨hA, -⟩ := all_on_main_refused
  obtain ⟨-, -, -, hne, -⟩ := spend_differs
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, h14c, _⟩ := h.at allOnMain 200 tReport
  obtain ⟨hs, -⟩ := h14c hA
  have happ := congrArg State.applied hs
  rw [plant_at] at happ
  exact hne happ

/-- The statement with its cases read from doc.go refuses it too. -/
theorem refutes_rule : ¬ ValidReportAdvancesRule spends := fun h =>
  refutes ((validReportAdvancesRule_iff spends).1 h)

/-- info: 'Workflow.Faults.OnMainRefusalSpends.spend_differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms spend_differs
/-- info: 'Workflow.Faults.OnMainRefusalSpends.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.OnMainRefusalSpends.refutes_rule' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_rule

end Workflow.Faults.OnMainRefusalSpends
