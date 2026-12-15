import Cores.Workflow.Rows.HeadFailedWhole
import Cores.Workflow.Faults.ReviewHeadFailedSol

/-!
# The second review's mutants of row 1, refused by `HeadFailedWhole` and `GuardRule`

`Faults/ReviewHeadFailedSol.lean` keeps the second review's step functions that meet `HeadFailedRule` and the
guard `FreesChange`. Each is refused here by the stronger statements: `HeadFailedWhole`, which
`head_failed_whole` proves of the copy, and `GuardRule`, which `changeMayStart_rule` proves of the guard over
every open run. `gap_outside_contract` shows the review's gap state is not a plan the validator accepts
(`ImplFirst`), so `ignoreGap` differs from the copy only outside the contract.
-/

namespace Workflow.Faults.ReviewHeadFailedRefused

open Workflow Workflow.Rows Workflow.Rows.HeadFailed Workflow.Rows.ChangeGuard Workflow.Faults.HeadFailedIgnored

theorem implementing_contract : PlanContract implementing := by
  unfold PlanContract Contract ImplementsAtSteps ImplFirst; decide

theorem integration_contract (a : Task) (h : PlanContract (integration a)) : PlanContract (integration a) := h

theorem on_main_contract : PlanContract (integration aOnMain) := by
  unfold PlanContract Contract ImplementsAtSteps ImplFirst; decide

/-- H1: a start with the wrong place, role, claim and entry. -/
theorem wrong_starts_refused : ¬ HeadFailedWhole ReviewHeadFailedSol.wrongStarts := by
  intro h
  have := (((h implementing 200 (ciAt "a" "a1") implementing_contract).2 (by decide)).2.1 (by decide)).2.2.2.2.2.2.2.2.1
  exact absurd this (by decide)

/-- H1: every start owed twice. -/
theorem extra_starts_refused : ¬ HeadFailedWhole ReviewHeadFailedSol.extraStarts := by
  intro h
  have := (((h implementing 200 (ciAt "a" "a1") implementing_contract).2 (by decide)).2.1 (by decide)).2.2.2.2.2.2.2.1 "a"
  exact absurd this (by decide)

/-- H1: the defect and the cancel name another place and reason. -/
theorem wrong_defect_refused : ¬ HeadFailedWhole ReviewHeadFailedSol.wrongStarts := by
  intro h
  have := (((h (integration aOnMain) 200 (ciAt "f" "f1") on_main_contract).2 (by decide)).2.2.1 (by decide)
    (by decide)).2.2.1
  exact absurd this (by decide)

/-- H2: the implementing task left passed, waiting, with its old head. -/
theorem stuck_implementer_refused : ¬ HeadFailedWhole ReviewHeadFailedSol.stuckImplementer := by
  intro h
  have := (((h implementing 200 (ciAt "a" "a1") implementing_contract).2 (by decide)).2.1 (by decide)).2.2.2.2.1
  exact absurd this (by decide)

/-- H3: the cancel ends no run. -/
theorem no_run_ends_refused : ¬ HeadFailedWhole ReviewHeadFailedSol.noRunEnds := by
  intro h
  have hrun : HasOpenRun (integration aOnMain) (named (integration aOnMain) (ciAt "f" "f1")) := by
    unfold HasOpenRun; decide
  obtain ⟨i, hi⟩ := ((h (integration aOnMain) 200 (ciAt "f" "f1") on_main_contract).2 (by decide)).1 hrun
  have hk : ((ReviewHeadFailedSol.noRunEnds (integration aOnMain) (NewHeadFailed 200 (ciAt "f" "f1"))).2.getLast?.map
      (·.kind)) = some EffectCancelTask := by decide
  rw [hi] at hk
  simp [endEffect, EffectEndStep, EffectCancelTask] at hk

/-- H4: the guard that never holds starts the change over an open run. -/
theorem never_holds_refused : ¬ GuardRule (mayStart ReviewHeadFailedSol.neverHolds) := by
  intro h
  exact absurd ((h orphanRun).mp (by decide)) (by decide)

/-- H5: the review's gap state puts the acceptance before the implementer, which the validator refuses. -/
theorem gap_outside_contract : ¬ PlanContract ReviewHeadFailedSol.gapState := by
  unfold PlanContract Contract ImplementsAtSteps ImplFirst; decide

/--
info: 'Workflow.Faults.ReviewHeadFailedRefused.wrong_starts_refused' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms wrong_starts_refused

end Workflow.Faults.ReviewHeadFailedRefused
