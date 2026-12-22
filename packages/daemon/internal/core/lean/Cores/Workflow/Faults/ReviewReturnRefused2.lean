import Cores.Workflow.Faults.ReviewReturnWholeSol

/-!
# The second re-check's witness of row 5, refused by `ReturnWhole`

`Faults/ReviewReturnWholeSol.lean` keeps the second re-check's step function that meets `ReturnWholeR2`, the
statement it read: every open rewritten to a wrong kind, subject, owner, bound and deadline (`poisonedReturn`). It is
refused here by `ReturnWhole`, which `return_whole` proves of the copy, on the re-check's fix fixture.
-/

namespace Workflow.Faults.ReviewReturnRefused2

open Workflow Workflow.Rows Workflow.Rows.ReturnRule Workflow.Faults.ReviewReturnSol

theorem getElem?_getD {l : List Effect} {k : Nat} (h : k < l.length) : l[k]? = some (l.getD k default) := by
  rw [List.getD_eq_getElem?_getD, List.getElem?_eq_getElem h]
  rfl

/-- The open after the return's `owe_task` is of kind "wrong-kind", where doc.go words it of kind "step". -/
theorem poisoned_refused : ¬ ReturnWhole ReviewReturnWholeSol.poisonedReturn := by
  intro h
  have hback := h.2 fixing 0 0 default "" default default (by decide) (by decide)
    (by decide) (by decide) (by decide) (by unfold ImplementsAtSteps; decide) (by unfold Working; decide)
    (fun h => absurd h (by decide))
  simp only [fixing_goesOn, Bool.false_eq_true, ↓reduceIte] at hback
  have ho := hback.2.2.2.1
  generalize hL : (ReviewReturnWholeSol.poisonedReturn fixing 0 0 default "" default
    default).effects.drop fixing.effects.length = L at ho
  have hk : (L.getD 0 default).kind = EffectOweTask ∧ (L.getD 1 default).«open».kind = "wrong-kind" ∧
      1 < L.length := by
    rw [← hL]
    decide
  obtain ⟨o, ho1, hr⟩ := ho 0 (L.getD 0 default) (getElem?_getD (by omega)) (Or.inl hk.1)
  rw [getElem?_getD hk.2.2, Option.some.injEq] at ho1
  have hkind := (hr.2.2.2.2.1 hk.1).1
  rw [← ho1, hk.2.1] at hkind
  exact absurd hkind (by decide)

/-- info: 'Workflow.Faults.ReviewReturnRefused2.poisoned_refused' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms poisoned_refused

end Workflow.Faults.ReviewReturnRefused2
