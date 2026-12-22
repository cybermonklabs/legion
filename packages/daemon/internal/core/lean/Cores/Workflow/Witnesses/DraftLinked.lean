import Cores.Workflow.Proofs

/-!
# The table of a linked draft at the reviewer's completion (LEGION, 2026-12-17 23:05Z)

The engine leaves a linked draft out of the review round (`mergesInRound`, `workflow/review.go`), and LEGION ruled at
2026-12-17 23:05Z (INFRA-3570) that the core keeps the engine's rule: a core test run showed the core judging a linked
draft, so the reviewer's completion told a false review-stuck notice ("the reviewer completed its round on pull
request o/r#9 with no review that decides it") and the task stayed at its place. Each case is read on the copy's step
at the reviewer's completion, `Witness.reviewer` at 200.

The fixture is that run: task `a` at reviewing, the reviewer's row holding a person's approval of `h2`, its own pull
request o/r#7 open at `h2` and clean, and o/r#9 linked, open at `l1`, no review deciding it.

- `no_linked_moves`, the control: with no linked pull request the approval moves `a` to its retro (place 5): the
  retro's start owed to the implementer with its open, the phase-finished notice, and the end of the reviewer's step.
- `draft_linked_moves`: o/r#9 a draft. It merges in no round, so the step answers as the control does, every effect and
  every field of the state but `linked`, which keeps o/r#9 as it was.
- `ready_linked_stuck`: o/r#9 not a draft, as today's loader gives every linked pull request (its `pullRequestOf` sets
  no draft): it merges in the round, no review decides it, so the round is stuck undecided, `a` stays at place 4, the
  owner is told the run's review-stuck notice, and, as the round answers nothing, the reviewer is told of the round
  (`EffectRound`, LEGION's 23:07Z rule, `Faults/SilentRound.lean`). This is the run before the ruling; with the draft
  carried, the same pull request is `draft_linked_moves`.
-/

namespace Workflow.Witnesses.DraftLinked

open Workflow Workflow.Witness

/-- A person's approval of `h2`, the head the reviewer completes at. -/
def personApproved : ReviewDecision := { approved with person := true }

/-- The control: task `a` at reviewing, the reviewer's row holding a person's approval of `h2`, its own pull request
o/r#7 open at `h2` and clean, and no linked pull request. -/
def noLinked : State :=
  { reviewing personApproved with
    pullRequest := { (reviewing personApproved).pullRequest with repo := "o/r", number := 7 } }

/-- o/r#9, open at `l1`, no review deciding it; a draft where `draft`. -/
def linked9 (draft : Bool) : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "l1", repo := "o/r", number := 9, draft }

/-- The run: the control with o/r#9 linked. -/
def withLinked (draft : Bool) : State := { noLinked with linked := [linked9 draft] }

/-- The reviewer's completion at 200. -/
def completion (s : State) : State × List Effect := step s (NewReport 200 reviewer)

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
    ((completion (withLinked false)).1.tasks.getD 0 default).«at» = 4 ∧
      (completion (withLinked false)).2.map (fun f => (f.kind, f.notice.kind)) =
        [(EffectNotice, NoticeReviewStuck), (EffectRound, "")] ∧
      ((completion (withLinked false)).2.getD 0 default).notice.why.startsWith
        "the reviewer completed its round on pull request o/r#9 with no review that decides it: only an APPROVE of head l1"
        = true := by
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

end Workflow.Witnesses.DraftLinked
