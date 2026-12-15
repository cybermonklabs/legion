import Cores.Workflow.SettleAttest

/-!
# `WorkStands`: the copy's guard is not doc.go:653's rule

doc.go:653 says a step's work stands "once its row completed, or on a reviewer's own approval", and
doc.go:16 says a Completed time of 0 reads as not completed. `attest.go:851`, which the copy follows,
skips a task only where the row is a reviewer's, is not completed, and carries no approval of the
reviewer's own; for every other role it treats the work as standing even where the row is not
completed, and settles the task.

The two agree on a reviewer's row and differ everywhere else. `copy_settles_uncompleted` is the
difference, run by the kernel: task `x` waits for attestation at its implementing place, its
implementer row claimed and not completed; the copy ends `x`'s step and clears its wait, while the
rule of doc.go:653 leaves `x` waiting. `soloCase`, which has no row for `x` at all, splits the same
way.

This module states what the code does today, so the difference is recorded where the proofs are and
not only in a message. Which side moves is LEGION's: either `attest.go:851` drops its
`row.Role == Reviewer` condition, or doc.go:653 says that the guard is a reviewer's alone. The
attestation pass cannot be restated from doc.go until the copy and the rule agree.
-/

namespace Workflow.Witnesses.WorkStandsGap

open Workflow Workflow.SettleAttest SettleFrame

/-- doc.go:653 read as written: the row is completed, or it is a reviewer's own approval. -/
def WorkStandsDoc (s : State) (t : Task) : Prop :=
  (stepRow s t).completed ≠ 0 ∨
    (stepRow s t).role = Reviewer ∧ (stepRow s t).decision.state = DecisionApproved ∧
      (stepRow s t).decision.person = false

instance (s : State) (t : Task) : Decidable (WorkStandsDoc s t) := by unfold WorkStandsDoc; infer_instance

/-- `x` waits for attestation at its implementing place, its implementer row claimed, not completed. -/
def uncompleted : Stepping :=
  { soloCase with s.rows := [{ (default : Row) with task := "x", place := 1, role := Implementer, claim := "c" }] }

/-- The copy settles `x` where doc.go:653 leaves it waiting: it ends the step and clears the wait,
although the row is not completed and carries no reviewer's approval. -/
theorem copy_settles_uncompleted :
    WorkStands uncompleted.s (uncompleted.s.tasks.getD 0 default) ∧
    ¬ WorkStandsDoc uncompleted.s (uncompleted.s.tasks.getD 0 default) ∧
    (stepRow uncompleted.s (uncompleted.s.tasks.getD 0 default)).claim = "c" ∧
    (settleAttestations uncompleted).effects.any (fun f => f.kind == EffectEndStep && f.step.task == "x") = true ∧
    ((settleAttestations uncompleted).s.tasks.getD 0 default).wait = "" ∧
    WorkStands soloCase.s (soloCase.s.tasks.getD 0 default) ∧
    ¬ WorkStandsDoc soloCase.s (soloCase.s.tasks.getD 0 default) ∧
    (settleAttestations soloCase).effects.any (fun f => f.kind == EffectEndStep && f.step.task == "x") = true := by
  decide +kernel

/-- info: 'Workflow.Witnesses.WorkStandsGap.copy_settles_uncompleted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_settles_uncompleted

end Workflow.Witnesses.WorkStandsGap
