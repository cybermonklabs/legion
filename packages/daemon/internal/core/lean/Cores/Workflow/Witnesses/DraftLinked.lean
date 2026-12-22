import Cores.Workflow.Proofs

/-!
# Linked pull requests do not decide an authorized review completion

Task `a` completes its review by approving its own pull request `o/r#7` at `h2`. An open linked pull request
`o/r#9` with no verdict changes neither this result nor its effects, whether it is a draft or ready.
The merge-state and other-cause controls use the task's own pull request: a report on it cannot be
settled by a change of the linked pull request.
-/

namespace Workflow.Witnesses.DraftLinked

open Workflow Workflow.Witness

/-- Task `a` at its review, its own pull request `o/r#7` open at `h2` and clean. -/
def noLinked : State :=
  { at_ 4 with pullRequest := { (at_ 4).pullRequest with repo := "o/r", number := 7 } }

/-- o/r#9, open at `l1`, no review deciding it; a draft where `draft`. -/
def linked9 (draft : Bool) : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "l1", repo := "o/r", number := 9, draft }

/-- The run: the control with o/r#9 linked. -/
def withLinked (draft : Bool) : State := { noLinked with linked := [linked9 draft] }

/-- The reviewer's authorized approval at 200. -/
def completion (s : State) : State × List Effect :=
  step s (NewReport 200 { reviewer with verdict := VerdictPass })

/-- `a` moved to its retro: at place 5, the retro's start owed with its open, the phase-finished notice, the end of
the reviewer's step, and no review-stuck notice. -/
def MovesToRetro (o : State × List Effect) : Prop :=
  (o.1.tasks.getD 0 default).«at» = 5 ∧ o.2.map (·.kind) = [EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (o.2.getD 2 default).notice.kind = NoticePhaseFinished

instance (o : State × List Effect) : Decidable (MovesToRetro o) := by unfold MovesToRetro; infer_instance

theorem no_linked_moves : MovesToRetro (completion noLinked) := by
  decide +kernel

theorem draft_linked_moves :
    MovesToRetro (completion (withLinked true)) ∧ (completion (withLinked true)).2 = (completion noLinked).2 ∧
      (completion (withLinked true)).1 = { (completion noLinked).1 with linked := [linked9 true] } := by
  decide +kernel

theorem ready_linked_stuck :
    MovesToRetro (completion (withLinked false)) ∧ (completion (withLinked false)).2 = (completion noLinked).2 ∧
      (completion (withLinked false)).1 = { (completion noLinked).1 with linked := [linked9 false] } := by
  decide +kernel

/-- The authorized approval waits quietly until there is an answer for the task's own pull request. -/
def waiting : State :=
  (completion { withLinked false with pullRequest.mergeState := "" }).1

/-- Moving the linked head while the task waits for its own merge state only updates the link. -/
theorem linked_head_keeps_own_wait :
    let linked := { linked9 false with head := "l2" }
    let e := NewPullRequest 300 { task := "a", pullRequest := linked, tells := false, cause := CauseMergeState }
    step waiting e = ({ waiting with linked := [linked] }, []) := by
  decide +kernel

/-- The task's own head has an answer that blocks it, with the event cause `cause`. -/
def blockedAt (cause : String) : Event :=
  NewPullRequest 300 { task := "a", pullRequest := { waiting.pullRequest with mergeState := "behind", checks := "ci" },
                         tells := false, cause }

/-- The kind and the summary of the first notice among `effects`. -/
def firstNotice (effects : List Effect) : Option (String × String) :=
  (effects.find? (·.kind == EffectNotice)).map fun f => (f.notice.kind, f.notice.summary)

theorem merge_state_names_byMergeState :
    firstNotice (step waiting (blockedAt CauseMergeState)).2 =
      some (NoticeReviewStuck, byMergeState) := by
  decide +kernel

theorem other_cause_names_it :
    firstNotice (step waiting (blockedAt "synchronize")).2 =
      some (NoticeReviewStuck, "synchronize") := by
  decide +kernel

/-- info: 'Workflow.Witnesses.DraftLinked.no_linked_moves' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms no_linked_moves
/--
info: 'Workflow.Witnesses.DraftLinked.draft_linked_moves' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms draft_linked_moves
/--
info: 'Workflow.Witnesses.DraftLinked.ready_linked_stuck' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms ready_linked_stuck
/--
info: 'Workflow.Witnesses.DraftLinked.merge_state_names_byMergeState' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms merge_state_names_byMergeState
/--
info: 'Workflow.Witnesses.DraftLinked.other_cause_names_it' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms other_cause_names_it

end Workflow.Witnesses.DraftLinked
