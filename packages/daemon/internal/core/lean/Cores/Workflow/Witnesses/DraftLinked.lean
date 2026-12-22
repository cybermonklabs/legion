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

- `no_linked_moves`, the control: with no linked pull request the approval moves `a` to its retro (place 5): since
  c2101c3a first the binding of the approval it moved on (`EffectBindApproval`, `moveOnWithApproval`), then the
  retro's start owed to the implementer with its open, the phase-finished notice, and the end of the reviewer's step.
- `draft_linked_moves`: o/r#9 a draft. It merges in no round, so the step answers as the control does, every effect and
  every field of the state but `linked`, which keeps o/r#9 as it was.
- `ready_linked_stuck`: o/r#9 not a draft, as today's loader gives every linked pull request (its `pullRequestOf` sets
  no draft): it merges in the round, no review decides it, so the round is stuck undecided, `a` stays at place 4, and
  the owner is told the run's review-stuck notice; the round, which answers nothing, then opens its round obligation
  (`openRound`, LEGION 2026-12-17 23:07Z, site ii; since c2101c3a the generic `EffectOpen` of kind `round`). This is
  the run before the ruling; with the draft carried, the same pull request is `draft_linked_moves`.
- `merge_state_names_byMergeState`: after that completion, a read of GitHub's merge state of o/r#9 at a new head `l2`
  leaves the round stuck undecided at `l2`, and the owner's review-stuck notice names the engine's words for the fact,
  `byMergeState` ("GitHub's merge state for the head", `internal/workflow/review.go:1337` at 0d2156a2), not the
  event's cause `merge_state`; `other_cause_names_it`, the control, carries another cause, which the notice names as it
  is.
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

/-- `a` moved to its retro: at place 5, the binding of the approval it moved on, the retro's start owed with its open,
the phase-finished notice, the end of the reviewer's step, and no review-stuck notice. Restated for c2101c3a (old form:
the kinds `[EffectOweTask, EffectOpen, EffectNotice, EffectEndStep]` and the notice at index 2): an approved round
moves on binding its approval first (`moveOnWithApproval`, Go `core/workflow/step.go:344-346`; the planted fault
`Faults/ApprovalUnbound.lean`). -/
def MovesToRetro (o : State × List Effect) : Prop :=
  (o.1.tasks.getD 0 default).«at» = 5 ∧
    o.2.map (·.kind) = [EffectBindApproval, EffectOweTask, EffectOpen, EffectNotice, EffectEndStep] ∧
    (o.2.getD 3 default).notice.kind = NoticePhaseFinished

instance (o : State × List Effect) : Decidable (MovesToRetro o) := by unfold MovesToRetro; infer_instance

theorem no_linked_moves : MovesToRetro (completion noLinked) := by
  decide +kernel

theorem draft_linked_moves :
    MovesToRetro (completion (withLinked true)) ∧ (completion (withLinked true)).2 = (completion noLinked).2 ∧
      (completion (withLinked true)).1 = { (completion noLinked).1 with linked := [linked9 true] } := by
  decide +kernel

/-- Restated for c2101c3a (old form: `(EffectRound, "")` last): the round's open is the generic `EffectOpen` of kind
`round` (the planted fault `Faults/RoundOpenRouted.lean`). -/
theorem ready_linked_stuck :
    ((completion (withLinked false)).1.tasks.getD 0 default).«at» = 4 ∧
      (completion (withLinked false)).2.map (fun f => (f.kind, f.notice.kind)) =
        [(EffectNotice, NoticeReviewStuck), (EffectOpen, "")] ∧
      ((completion (withLinked false)).2.getD 0 default).notice.why.startsWith
        "the reviewer completed its round on pull request o/r#9 with no review that decides it: only an APPROVE of head l1"
        = true := by
  decide +kernel

/-- A pull_request event of o/r#9 at head `l2`, of cause `cause`. -/
def linkedAt (cause : String) : Event :=
  NewPullRequest 300 { task := "a", pullRequest := { linked9 false with head := "l2" }, tells := false, cause }

/-- The kind and the summary of the first notice among `effects`. -/
def firstNotice (effects : List Effect) : Option (String × String) :=
  (effects.find? (·.kind == EffectNotice)).map fun f => (f.notice.kind, f.notice.summary)

theorem merge_state_names_byMergeState :
    firstNotice (step (completion (withLinked false)).1 (linkedAt CauseMergeState)).2 =
      some (NoticeReviewStuck, byMergeState) := by
  decide +kernel

theorem other_cause_names_it :
    firstNotice (step (completion (withLinked false)).1 (linkedAt "synchronize")).2 =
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
