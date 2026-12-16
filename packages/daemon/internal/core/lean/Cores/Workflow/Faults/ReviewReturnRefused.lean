import Cores.Workflow.Rows.ReturnWhole
import Cores.Workflow.Faults.ReviewReturnSol
import Cores.Workflow.Faults.ReviewReturnRecipientsSol

/-!
# The re-check's mutants of row 5, refused by `ReturnWhole`

`Faults/ReviewReturnSol.lean` and `Faults/ReviewReturnRecipientsSol.lean` keep the re-check's step functions
that meet `ReturnRule`: a start and cap payloads corrupted (`wrongReturnStarts`), every start owed twice
(`duplicateReturnStarts`), and one more agent told (`extraRecipient`). Each is refused here by the stronger
statement `ReturnWhole`, which `return_whole` proves of the copy.
-/

namespace Workflow.Faults.ReviewReturnRefused

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.ReturnRule

/-- The corrupted start names another place, role, claim and entry. -/
theorem wrong_starts_refused : ¬ ReturnWhole ReviewReturnSol.wrongReturnStarts := by
  intro h
  have := (h.2 ReviewModelSol.capped 0 0 default "" false default default (by decide) (by decide) (by decide)
    (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))).2.1
  exact absurd this (by decide)

/-- The start owed twice. -/
theorem duplicate_starts_refused : ¬ ReturnWhole ReviewReturnSol.duplicateReturnStarts := by
  intro h
  have := (h.2 ReviewModelSol.capped 0 0 default "" false default default (by decide) (by decide) (by decide)
    (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))).1 "b"
  exact absurd this (by decide)

/-- One more agent told at the cap: refused by the count of the cap's effects the second re-check read, which
`ReturnExact` implies (`returnExact_r2`). -/
theorem extra_recipient_refused : ¬ ReturnWhole ReviewReturnRecipientsSol.extraRecipient := by
  intro h
  have hdue : CapDue ReviewModelSol.capped (ReviewModelSol.capped.s.tasks.getD 0 default) 0 false :=
    ⟨Or.inr ⟨by decide, Or.inl (by decide)⟩, by decide, by decide⟩
  have := (((returnExact_r2 h.2 ReviewModelSol.capped 0 0 default "" false default default (by decide) (by decide)
    (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))).2.2.2 (by decide)).1 hdue).1
  exact absurd this (by decide)

/-- info: 'Workflow.Faults.ReviewReturnRefused.wrong_starts_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wrong_starts_refused
/--
info: 'Workflow.Faults.ReviewReturnRefused.duplicate_starts_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms duplicate_starts_refused
/-- info: 'Workflow.Faults.ReviewReturnRefused.extra_recipient_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms extra_recipient_refused

end Workflow.Faults.ReviewReturnRefused
