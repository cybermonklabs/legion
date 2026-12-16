import Cores.Workflow.Faults.ReviewReturnOrderSol

/-!
# The second re-check's witnesses of row 5, refused by `ReturnWhole`

`Faults/ReviewReturnWholeSol.lean` and `Faults/ReviewReturnOrderSol.lean` keep the second re-check's step functions
that meet `ReturnWholeR2`, the statement it read: every open rewritten to a wrong kind, subject, owner, bound and
deadline (`poisonedReturn`), and the cap's post and pr-blocked notice swapped, their ids kept in place
(`reordered`). Each is refused here by `ReturnWhole`, which `return_whole` proves of the copy, on the re-check's
own capped-fix fixture.
-/

namespace Workflow.Faults.ReviewReturnRefused2

open Workflow Workflow.Rows Workflow.Rows.FailedFix Workflow.Rows.ReturnRule

theorem getElem?_getD {l : List Effect} {k : Nat} (h : k < l.length) : l[k]? = some (l.getD k default) := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h]
  rfl

/-- The open after the return's `owe_task` is of kind "wrong-kind", where doc.go words it of kind "step". -/
theorem poisoned_refused : ¬ ReturnWhole ReviewReturnWholeSol.poisonedReturn := by
  intro h
  have ho := (h.2 ReviewReturnWholeSol.capped 0 0 default "" false default default (by decide) (by decide)
    (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))).2.2.2.1
  generalize hL : (ReviewReturnWholeSol.poisonedReturn ReviewReturnWholeSol.capped 0 0 default "" false default
    default).effects.drop ReviewReturnWholeSol.capped.effects.length = L at ho
  have hk : (L.getD 0 default).kind = EffectOweTask ∧ (L.getD 1 default).«open».kind = "wrong-kind" ∧
      1 < L.length := by
    rw [← hL]
    decide
  obtain ⟨o, ho1, hr⟩ := ho 0 (L.getD 0 default) (getElem?_getD (by omega)) (Or.inl hk.1)
  rw [getElem?_getD hk.2.2, Option.some.injEq] at ho1
  have hkind := (hr.2.2.2.2.1 hk.1).1
  rw [← ho1, hk.2.1] at hkind
  exact absurd hkind (by decide)

/-- The capped fix's cap effects come pr-blocked notice first, where doc.go puts the post first. -/
theorem reordered_refused : ¬ ReturnWhole ReviewReturnOrderSol.reordered := by
  intro h
  have hdue : CapDue ReviewReturnOrderSol.fixture (ReviewReturnOrderSol.fixture.s.tasks.getD 0 default) 0 false :=
    ⟨Or.inr ⟨by decide, Or.inl (by decide)⟩, by decide, by decide⟩
  have hbad := ((returnExact_r3 h.2 ReviewReturnOrderSol.fixture 0 0 default "" false
    ReviewReturnOrderSol.ended default
    (by decide) (by decide) (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide)
    (by unfold Working; decide) (fun h => absurd h (by decide))).2.2.2.2 (by decide)).1 hdue
  have hgood := ((returnExact_r3 return_exact ReviewReturnOrderSol.fixture 0 0 default "" false
    ReviewReturnOrderSol.ended default
    (by decide) (by decide) (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide)
    (by unfold Working; decide) (fun h => absurd h (by decide))).2.2.2.2 (by decide)).1 hdue
  rw [ReviewReturnOrderSol.reordered_fixture] at hbad
  have hk := congrArg (List.map Effect.kind) (hbad.trans hgood.symm)
  exact absurd hk (by decide)

/-- info: 'Workflow.Faults.ReviewReturnRefused2.poisoned_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms poisoned_refused
/-- info: 'Workflow.Faults.ReviewReturnRefused2.reordered_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reordered_refused

end Workflow.Faults.ReviewReturnRefused2
