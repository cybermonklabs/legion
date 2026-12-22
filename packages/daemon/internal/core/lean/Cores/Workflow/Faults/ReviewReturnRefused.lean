import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Faults.ReviewReturnSol

/-!
# The re-check's mutants of row 5, refused by `ReturnWhole`

`Faults/ReviewReturnSol.lean` keeps the re-check's step functions that meet `ReturnRule`: a start corrupted
(`wrongReturnStarts`) and every start owed twice (`duplicateReturnStarts`). Each is refused here by the stronger
statement `ReturnWhole`, which `return_whole` proves of the copy.
-/

namespace Workflow.Faults.ReviewReturnRefused

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Faults.ReviewReturnSol

/-- The corrupted start names another place, role, claim and entry. -/
theorem wrong_starts_refused : ¬ ReturnWhole wrongReturnStarts := by
  intro h
  have hback := h.2 fixing 0 0 default "" default default (by decide) (by decide) (by decide)
    (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))
  simp only [fixing_goesOn, Bool.false_eq_true, ↓reduceIte] at hback
  exact absurd hback.2.1 (by decide)

/-- The start owed twice. -/
theorem duplicate_starts_refused : ¬ ReturnWhole duplicateReturnStarts := by
  intro h
  have hback := h.2 fixing 0 0 default "" default default (by decide) (by decide) (by decide)
    (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))
  simp only [fixing_goesOn, Bool.false_eq_true, ↓reduceIte] at hback
  exact absurd (hback.1 "b") (by decide)

/-- info: 'Workflow.Faults.ReviewReturnRefused.wrong_starts_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wrong_starts_refused
/--
info: 'Workflow.Faults.ReviewReturnRefused.duplicate_starts_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms duplicate_starts_refused

end Workflow.Faults.ReviewReturnRefused
