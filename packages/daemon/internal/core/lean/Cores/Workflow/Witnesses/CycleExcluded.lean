import Cores.Workflow.ProgressClose
import Cores.Workflow.Witnesses.AgentInputCycle

/-!
# The agent/input cycle against the close's hypotheses (INFRA-6532)

`progressing_of_settled` (`ProgressClose.lean`) gives `Progressing` from `Inv`, `Excluded`, `AttestSettled` and
`HeldBlocked`. The cycle's state (`AgentInputCycle.after`) keeps `Inv` and `HeldBlocked` (`configuration`) and has no
`Progressing` (`not_progressing`). Here: `AttestSettled` holds of it (`attestSettled`), so `Excluded` fails
(`not_excluded`), and of `Excluded`'s fields exactly one fails: `pending.attestingInput` (`attestingInput_fails`; every
other field holds, `other_fields`). The task it names is `w`, the idle attester whose input `u` has not passed
(`attestingInputStall_w`). The close leaves the state as it is (`close_fixed`): the settle does not move the cycle.
-/

namespace Workflow.Witnesses.AgentInputCycle

open Workflow Workflow.Progress Workflow.Progress.Close

instance (s : State) (t : Task) : Decidable (MergeAtClosedPull s t) := by unfold MergeAtClosedPull; infer_instance
instance (s : State) : Decidable (NoMergeAtClosedPull s) := by unfold NoMergeAtClosedPull; infer_instance
instance (s : State) (t : Task) : Decidable (WorkUnstood s t) := by unfold WorkUnstood; infer_instance
instance (s : State) : Decidable (WorkNotStanding s) := by unfold WorkNotStanding; infer_instance

/-- The close's hypotheses do not all hold of the cycle's state: `progressing_of_settled` would give `Progressing`
otherwise, against `not_progressing`; `HeldBlocked` holds (`configuration`). -/
theorem not_close_hyps : ¬ (Excluded after ∧ AttestSettled after) := by
  rintro ⟨hE, hA⟩
  have hB : HeldBlocked after := (configuration).2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1
  exact not_progressing (fun _ => True)
    (progressing_of_settled (fun _ => True) after (configuration).1 hE hA (fun _ _ _ => trivial) hB)

/-- info: 'Workflow.Witnesses.AgentInputCycle.not_close_hyps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_close_hyps

/-- The one attesting task of the cycle's state is `x`, which waits for its attestation. -/
theorem attesting_x : ∀ t ∈ after.tasks, Attesting t → t = after.tasks.getD 2 default := by decide +kernel

/-- info: 'Workflow.Witnesses.AgentInputCycle.attesting_x' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attesting_x

/-- **`AttestSettled` holds**: `x`, the one attesting task, waits for its input `u`, which has not passed, neither
attests nor has yet to start. -/
theorem attestSettled : AttestSettled after := by
  intro t ht _ ha
  obtain rfl := attesting_x t ht ha
  exact Or.inr ⟨uA, Progress.WaitsFor.input (by decide +kernel) (by decide +kernel) (Or.inl (by decide +kernel))
    (by decide +kernel), Or.inl ⟨by decide +kernel, by decide +kernel⟩⟩

/-- info: 'Workflow.Witnesses.AgentInputCycle.attestSettled' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestSettled

/-- So **`Excluded` fails** of the cycle's state. -/
theorem not_excluded : ¬ Excluded after := fun hE => not_close_hyps ⟨hE, attestSettled⟩

/-- info: 'Workflow.Witnesses.AgentInputCycle.not_excluded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms not_excluded

/-- `FinishedAttesterUncovered` reads a reach (`AttestReach`) that is not decided; it fails where no finished attester
other than an open attesting task leaves its inputs uncovered. -/
theorem not_finishedAttesterUncovered {s : State}
    (h : ∀ t ∈ s.tasks, ∀ u ∈ s.tasks, OpenAttesting s t → u.id ≠ t.id →
      u.line.any (fun step => step.attests) = true → attesterCovered s u = false → Finished u = false) :
    ¬ FinishedAttesterUncovered s := by
  rintro ⟨t, u, x, ht, hu, hne, ha, -, -, hc, hf, -⟩
  have := h t ht.1 u hu ht hne ha hc
  rw [hf] at this
  exact absurd this (by decide)

/--
info: 'Workflow.Witnesses.AgentInputCycle.not_finishedAttesterUncovered' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms not_finishedAttesterUncovered

/-- **Every field of `Excluded` but `pending.attestingInput` holds** of the cycle's state. -/
theorem other_fields :
    NoMergeAtClosedPull after ∧ ¬ OwnAttestationStale after ∧ ¬ FailedAtHead after ∧
      ¬ FinishedAttesterUncovered after ∧ ¬ WorkNotStanding after ∧ HeadsRecorded after ∧ NoNothingToMerge after ∧
      (NoReviewOnMainRefused after ∧ NoReviewInputsOnMainStall after) ∧ OpenRunCurrent after ∧
      NoImplementationPullStall after ∧ NoApprovalHeadlessStall after := by
  refine ⟨by decide +kernel, by decide +kernel, by decide +kernel, not_finishedAttesterUncovered (by decide +kernel),
    by decide +kernel, by decide +kernel, by decide +kernel, ⟨by decide +kernel, by decide +kernel⟩, by decide +kernel,
    by decide +kernel, by decide +kernel⟩

/-- info: 'Workflow.Witnesses.AgentInputCycle.other_fields' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms other_fields

/-- **The field that fails is `pending.attestingInput`.** -/
theorem attestingInput_fails : ¬ NoAttestingInputStall after := by decide +kernel

/-- info: 'Workflow.Witnesses.AgentInputCycle.attestingInput_fails' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestingInput_fails

/-- The task it names is `w`: idle at its attesting step, no start owed, its run's report owed, and an input not
passed. -/
theorem attestingInputStall_w : AttestingInputStall after wTask := by
  unfold AttestingInputStall OwedRefused
  decide +kernel

/-- info: 'Workflow.Witnesses.AgentInputCycle.attestingInputStall_w' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestingInputStall_w

/-- The close leaves the cycle's state as it is: a fact with no acts (the settle to its fixpoint, then the agent's
availability) changes nothing. -/
theorem close_fixed : factOf step after [] 300 [] [] = after := by decide +kernel

/-- info: 'Workflow.Witnesses.AgentInputCycle.close_fixed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms close_fixed

end Workflow.Witnesses.AgentInputCycle
