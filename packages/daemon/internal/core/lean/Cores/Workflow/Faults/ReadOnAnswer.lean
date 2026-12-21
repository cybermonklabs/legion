import Cores.Workflow.Witnesses.MergeStateAnswer

/-!
# ReadOnAnswer: GitHub's own answer asks the next read of GitHub's merge state

`roundAfter` is the copy's with the ask it had before: its last line is the round's wait on GitHub at every fact
(`waitOnGitHub`), GitHub's own answer (`CauseMergeState`) among them. On the table cases of
`Witnesses/MergeStateAnswer.lean`, a `blocked` and a `behind` answer, the planted step asks `read_merge_state` again, so
the daemon's ladder would climb again at once (`mergeStateEnds`, `daemon/merge_state_reads.go:242-251`) and read the
head for as long as GitHub answers the same. CoreDeletions gap 9: the deleted engine asked no read on GitHub's own
answer (`askMergeState`, 3e5132c7 `workflow/review.go:1926-1929`, and no case for the read's fact at `:1945-1984`).

- `refutes`: `AnswerAsksNoRead` refuses the planted `roundAfter`: at a read of GitHub's merge state, `roundAfter` asks
  no `read_merge_state`, whatever the round's settle does.
- `copy_asks_none`: the copy's `roundAfter` meets it over every stepping (`RoundObligation.roundAfter_answer_no_read`);
  `control_here` reads the copy on the stepping `fires` refutes on, where it asks no read.
- `control`: a change of another cause (the pull request's checks) still asks the read under both.
-/

namespace Workflow.Faults.ReadOnAnswer

open Workflow Workflow.RoundObligation Workflow.Witnesses.MergeStateAnswer

/-- CoreDeletions gap 9 over a `roundAfter`: at a read of GitHub's merge state (`CauseMergeState`) it asks no
`read_merge_state`, whatever the round's settle does. -/
def AnswerAsksNoRead (after : Stepping → Nat → String → Stepping) : Prop :=
  ∀ st ti, ∀ f ∈ (after st ti CauseMergeState).effects.drop st.effects.length, f.kind ≠ EffectReadMergeState

/-- The copy's `roundAfter` meets `AnswerAsksNoRead`, over every stepping. -/
theorem copy_asks_none : AnswerAsksNoRead Workflow.roundAfter := fun st ti _ hf =>
  NoRead.not_read (roundAfter_answer_no_read st ti) (List.length_map _) hf

/-- The copy's `roundAfter` with the ask it had before: the round's wait on GitHub at every fact. -/
def roundAfter (st : Stepping) (ti : Nat) (by_ : String) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let mut st := st
  if roundStands t && !st.s.lingers then
    let place := rolePlace t Reviewer
    let row := rowAt st.s.rows t.id place Reviewer
    let pr := st.s.pullRequest
    if by_ == CauseMergeState && deferredFor row pr &&
        (pr.mergeability == MergeabilityMergeable ||
          conflictRound pr && pr.mergeability == MergeabilityConflicting && pr.headChecks == HeadChecksConcluded) then
      st := { st with s.rows := putRow st.s.rows (withoutDeferred row) }
    let row := rowAt st.s.rows t.id place Reviewer
    let (word, writer) := handoffOf Reviewing
    let word := if writer != row.role then "" else word
    let (entry, _) := entryRun st.s.runs t.id place Reviewer
    let (ended, worked) := endingOf st.s { t with «at» := place } Reviewing row entry
    st := settleRound st ti row (summaryOf by_) st.«at»
      { word, version := row.version, role := row.role, session := row.session, head := row.commit,
        verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return waitOnGitHub st ti

/-- The copy's `roundEvent`, through the planted `roundAfter`. -/
def roundEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
  if roundOnly p.cause && !roundStands t && !roundHeld t then return (s, [])
  if standing t == Implementing && p.cause != CauseReview then
    return pullRequestEvent s «at» p
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  let answered := p.cause == CauseReview && p.review.byApp && p.review.claim == reviewerClaim s t &&
    p.review.claim != "" && row.completed != 0 && p.review.submitted > row.completed + answerSkew
  let st : Stepping := { s, effects := [], «at» }
  let st := if p.cause == CauseReview then reviewOn st ti p.review else changeOn st ti p
  let by_ := if p.cause == CauseReview then (if answered then byAnswer else byOtherReview) else p.cause
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  return (st.s, st.effects)

/-- The copy's `step`, with each widened pull request event through the planted `roundEvent`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause != "" then roundEvent s e.«at» e.pullRequest
  else Workflow.step s e

/-- GitHub's `blocked` answer, with a review request open. -/
def blockedRead : Event := event CauseMergeState (answered MergeStateBlocked)

/-- GitHub's `behind` answer. -/
def behindRead : Event := event CauseMergeState (answered "behind")

/-- The stepping the `blocked` answer hands the round: `before` with the read's pull request in place (`changeOn`). -/
def readAt : Stepping := { s := { before with pullRequest := answered MergeStateBlocked }, effects := [], «at» := 300 }

/-- The fault fires on the table cases: on the `blocked` and the `behind` answer the planted step asks the read of
GitHub's merge state after telling the round stuck. On the stepping the `blocked` answer hands the round, the planted
`roundAfter` asks it. -/
theorem fires :
    (step before blockedRead).2.map (·.kind) = [EffectRoleMessage, EffectNotice, EffectReadMergeState] ∧
    (step before behindRead).2.map (·.kind) = [EffectRoleMessage, EffectNotice, EffectReadMergeState] ∧
    (changeOn { s := before, effects := [], «at» := 300 } 0 blockedRead.pullRequest).s = readAt.s ∧
    (changeOn { s := before, effects := [], «at» := 300 } 0 blockedRead.pullRequest).effects = readAt.effects ∧
    ((roundAfter readAt 0 CauseMergeState).effects.drop readAt.effects.length).any
      (fun f => f.kind == EffectReadMergeState) = true := by
  decide +kernel

/-- CLOSED: `AnswerAsksNoRead` refuses the planted `roundAfter`. -/
theorem refutes : ¬ AnswerAsksNoRead roundAfter := fun h => by
  obtain ⟨-, -, -, -, h5⟩ := fires
  obtain ⟨f, hf, hk⟩ := List.any_eq_true.mp h5
  exact h readAt 0 f hf (by simpa using hk)

/-- The control on the same stepping and the same answers: the copy tells the round stuck and asks no read. -/
theorem control_here :
    (Workflow.roundAfter readAt 0 CauseMergeState).effects.map (·.kind) = [EffectRoleMessage, EffectNotice] ∧
    (Workflow.step before blockedRead).2.map (·.kind) = [EffectRoleMessage, EffectNotice] ∧
    (Workflow.step before behindRead).2.map (·.kind) = [EffectRoleMessage, EffectNotice] := by
  decide +kernel

/-- The control: a change of another cause (the pull request's checks) that leaves the round waiting asks the read
under both. -/
theorem control :
    (step before (event "checks" (answered MergeStateBlocked))).2.map (·.kind) =
      [EffectRoleMessage, EffectNotice, EffectReadMergeState] ∧
    (Workflow.step before (event "checks" (answered MergeStateBlocked))).2.map (·.kind) =
      [EffectRoleMessage, EffectNotice, EffectReadMergeState] := by
  decide +kernel

/-- info: 'Workflow.Faults.ReadOnAnswer.copy_asks_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_asks_none
/-- info: 'Workflow.Faults.ReadOnAnswer.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ReadOnAnswer.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReadOnAnswer.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here
/-- info: 'Workflow.Faults.ReadOnAnswer.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ReadOnAnswer
