import Cores.Workflow.Proofs

/-!
# Acceptance defect: a refusal, or a taken report, may change state the statement leaves free

`ValidReportAdvances` states "change nothing" as `Unchanged` (tasks, runs, rows, owed tasks,
`mergerOwed`, `movedAt`), and a taken report's outcome leaves other fields free too. Two steps that
differ from `Workflow.step` on one input each still satisfy it:

- `poisonReceipt`: a merger's report that serves no run, refused `HANDOFF_NO_RUN`, also writes a
  merger receipt. The same report sent again is then a receipt's repeat and has no effect, while the
  issue still waits for its merger (`mergerOwed`): a refusal that changed which later completion is
  taken.
- `resetAllocator`: a valid planner pass that sets `lastEffect` back to 0, so the next effect reuses
  the identity of the owed task's effect the pass just emitted.

Once the statement pins the whole next state of a refusal, and the effect identities and the
allocator of a taken report, `poisoned_refusal_satisfies` and `reset_allocator_satisfies` stop
building and both steps belong in `Faults/`.
-/

namespace Acceptance.RefusalWrites

open Workflow Workflow.Witness

def refusedMerger : Report := { merger with serving := 0 }

def poisonReceipt (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if s = verifying ∧ e = NewReport 200 refusedMerger then
    ({ out.1 with receipts := [{ claim := "m", commit := "h2", generation := 3, entry := 1 }] }, out.2)
  else out

theorem poisoned_refusal_satisfies : ValidReportAdvances poisonReceipt := by
  intro s t r
  by_cases h : s = verifying ∧ NewReport t r = NewReport 200 refusedMerger
  · obtain ⟨hs, he⟩ := h
    have ht : t = 200 := congrArg Event.at he
    have hr : r = refusedMerger := congrArg Event.report he
    subst s; subst t; subst r
    simp only [poisonReceipt, and_self, ↓reduceIte]
    have hc := valid_report_advances verifying 200 refusedMerger
    simp only [
      show ¬ InvalidReturnTo refusedMerger by decide,
      show ¬ AppliedSame verifying refusedMerger by decide,
      show ¬ RepeatsReceipt verifying refusedMerger by decide,
      show ¬ Taken verifying refusedMerger by decide,
      Valid, false_and, false_implies, implies_true, true_and] at hc ⊢
    simpa only [Unchanged, BehindOutcome] using hc
  · simpa only [poisonReceipt, h, ↓reduceIte] using valid_report_advances s t r

/-- The refusal's receipt makes the same report, sent again, a repeat with no effect, while the
merger is still owed; the copy refuses it again. -/
theorem refusal_changes_a_later_report :
    ¬ RepeatsReceipt verifying refusedMerger ∧
    RepeatsReceipt (poisonReceipt verifying (NewReport 200 refusedMerger)).1 refusedMerger ∧
    (poisonReceipt verifying (NewReport 200 refusedMerger)).1.mergerOwed = true ∧
    step (poisonReceipt verifying (NewReport 200 refusedMerger)).1 (NewReport 300 refusedMerger) =
      ((poisonReceipt verifying (NewReport 200 refusedMerger)).1, []) ∧
    (step (step verifying (NewReport 200 refusedMerger)).1 (NewReport 300 refusedMerger)).2 ≠ [] := by
  decide +kernel

def resetAllocator (s : State) (e : Event) : State × List Effect :=
  let out := step s e
  if s = at_ 1 ∧ e = NewReport 200 planner then ({ out.1 with lastEffect := 0 }, out.2) else out

theorem reset_allocator_satisfies : ValidReportAdvances resetAllocator := by
  intro s t r
  by_cases h : s = at_ 1 ∧ NewReport t r = NewReport 200 planner
  · obtain ⟨hs, he⟩ := h
    have ht : t = 200 := congrArg Event.at he
    have hr : r = planner := congrArg Event.report he
    subst s; subst t; subst r
    simp only [resetAllocator, and_self, ↓reduceIte]
    have hc := valid_report_advances (at_ 1) 200 planner
    simp only [
      show ¬ InvalidReturnTo planner by decide,
      show ¬ AppliedSame (at_ 1) planner by decide,
      show ¬ NoRun (at_ 1) planner by decide,
      false_implies, true_and] at hc ⊢
    simpa only [Unchanged, BehindOutcome, TakenBase, Advances, Enters, Returns, Stays, MergerOutcome, LeftOutcome]
      using hc
  · simpa only [resetAllocator, h, ↓reduceIte] using valid_report_advances s t r

/-- After the reset, the next step mints effect 1 again: the identity of the owed task's effect. -/
theorem reset_allocator_reuses_an_effect_id :
    let out := resetAllocator (at_ 1) (NewReport 200 planner)
    (out.2.getD 0 default).id = 1 ∧ (out.2.getD 0 default).kind = EffectOweTask ∧
    ((step out.1 (NewReport 201 { planner with returnTo := -1 })).2.getD 0 default).id = 1 := by
  decide +kernel

#print axioms poisoned_refusal_satisfies
#print axioms refusal_changes_a_later_report
#print axioms reset_allocator_satisfies
#print axioms reset_allocator_reuses_an_effect_id

end Acceptance.RefusalWrites
