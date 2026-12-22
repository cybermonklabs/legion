import Cores.Workflow.Witnesses.MergeStateAnswer

/-!
# ReadOnAnswer: the round asks a read of GitHub's merge state after a pull-request event

Since CoreDeletions-2's 4acf7572 (Go `approval.go:676-701` at ee7c1f79) the round asks no read of GitHub's merge state
after a pull-request event, at any fact: the engine's `askMergeState` asks each read a fact owes until S3b moves the read
request to the core (`read_merge_state`), and two askers would read GitHub twice. The one read the core asks is a
report's deferred technical read (`report`, Go `step.go:295-299`). Two old rules are planted here, each a `roundAfter`:

- `roundAfter` is the copy's with the ask it had before CoreDeletions gap 9: its last line is the round's wait on GitHub
  at every fact (`waitOnGitHub`), GitHub's own answer (`CauseMergeState`) among them. On the table cases of
  `Witnesses/MergeStateAnswer.lean`, a `blocked` and a `behind` answer, the planted step asks `read_merge_state` again,
  so the daemon's ladder would climb again at once (`mergeStateEnds`, `daemon/merge_state_reads.go:242-251`). The
  deleted engine asked no read on GitHub's own answer (`askMergeState`, 3e5132c7 `workflow/review.go:1926-1929`).
- `roundAfterWaits` is the copy's before 4acf7572 (Go `approval.go:642-651, 689-694` at fa84a527): GitHub's own answer
  ends the round's obligation alone (`endRound`), and any other fact ends it and asks the read where the round waits on
  GitHub (`waitOnGitHub`). On a change of the pull request's checks that leaves the round waiting, it asks the read.

- `refutes`, `refutes_waits`: `RoundAsksNoRead` refuses both: after a pull-request event `roundAfter` asks no
  `read_merge_state`, at any fact, whatever the round's settle does.
- `copy_asks_none`: the copy's `roundAfter` meets it over every stepping (`RoundObligation.roundAfter_asks_no_read`);
  `control_here` reads the copy on the stepping `fires` refutes on, where it asks no read; `control` reads it on the
  change of the checks `fires_waits` refutes on, where it tells the round stuck and asks no read.
-/

namespace Workflow.Faults.ReadOnAnswer

open Workflow Workflow.RoundObligation Workflow.Witnesses.MergeStateAnswer

/-- 4acf7572 over a `roundAfter`: after a pull-request event of any cause it asks no `read_merge_state`, whatever the
round's settle does. Restated from `AnswerAsksNoRead`, which held only at GitHub's own answer (`CauseMergeState`,
CoreDeletions gap 9). -/
def RoundAsksNoRead (after : Stepping → Nat → String → Stepping) : Prop :=
  ∀ st ti by_, ∀ f ∈ (after st ti by_).effects.drop st.effects.length, f.kind ≠ EffectReadMergeState

/-- The copy's `roundAfter` meets `RoundAsksNoRead`, over every stepping. -/
theorem copy_asks_none : RoundAsksNoRead Workflow.roundAfter := fun st ti by_ _ hf =>
  NoRead.not_read (roundAfter_asks_no_read st ti by_) (List.length_map _) hf

/-- The copy's `waitOnGitHub` before 4acf7572 (Go `approval.go:642-651` at fa84a527): the end of the round obligation,
then the read of GitHub's merge state where the round waits on GitHub. -/
def waitOnGitHub (st : Stepping) (ti : Nat) : Stepping :=
  let st := endRound st ti
  if roundWaits st.s (st.s.tasks.getD ti default) then
    (emit st { (default : Effect) with
      kind := EffectReadMergeState
      read := { repo := st.s.pullRequest.repo, number := st.s.pullRequest.number } }).2
  else st

/-- The round's settle of the copy's `roundAfter` (merged with main's a9cc8390: a task waiting for a verifying runs no
round), with its last line `last`. -/
def roundAfterWith (last : Stepping → Nat → String → Stepping) (st : Stepping) (ti : Nat) (by_ : String) :
    Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let mut st := st
  if roundStands t && !st.s.lingers then
    let place := rolePlace t Reviewer
    let row := rowAt st.s.rows t.id place Reviewer
    let pr := st.s.pullRequest
    let readEnds := by_ == CauseMergeState && deferredFor row pr &&
      (pr.mergeability == MergeabilityMergeable ||
        conflictRound pr && pr.mergeability == MergeabilityConflicting && pr.headChecks == HeadChecksConcluded)
    if readEnds then
      st := { st with s.rows := putRow st.s.rows (withoutDeferred row) }
    let row := rowAt st.s.rows t.id place Reviewer
    if t.wait == WaitVerifying then
      let r := reviewRound st.s t row st.«at»
      if readEnds && r.outcome == .roundStuck then
        st := tellStuck st t row r (summaryOf by_)
    else
      let (word, writer) := handoffOf Reviewing
      let word := if writer != row.role then "" else word
      let (entry, _) := entryRun st.s.runs t.id place Reviewer
      let (ended, worked) := endingOf st.s { t with «at» := place } Reviewing row entry
      st := settleRound st ti row (summaryOf by_) st.«at»
        { word, version := row.version, role := row.role, session := row.session, head := row.commit,
          verdict := row.verdict, summary := row.summary, body := row.report } ended worked
  return last st ti by_

/-- The copy's `roundAfter` with the ask it had before CoreDeletions gap 9: the round's wait on GitHub at every fact. -/
def roundAfter : Stepping → Nat → String → Stepping := roundAfterWith fun st ti _ => waitOnGitHub st ti

/-- The copy's `roundAfter` before 4acf7572: at GitHub's own answer the end of the round obligation alone, at any other
fact the round's wait on GitHub. -/
def roundAfterWaits : Stepping → Nat → String → Stepping :=
  roundAfterWith fun st ti by_ => if by_ == CauseMergeState then endRound st ti else waitOnGitHub st ti

/-- The copy's `roundEvent` (merged: the expiry through `deferredReviewExpired`, 08819779), through a planted
`roundAfter`. -/
def roundEventWith (after : Stepping → Nat → String → Stepping) (s : State) («at» : Core.Time) (p : PullRequestEvent) :
    State × List Effect := Id.run do
  let (ti, found) := taskIndex s.tasks p.task
  if !found then return (s, [])
  let t := s.tasks.getD ti default
  if p.cause == CauseDeferredReviewExpired then
    let st := deferredReviewExpired { s, effects := [], «at» } t p.pullRequest «at»
    return (st.s, st.effects)
  if (p.cause == CauseReview || roundOnly p.cause) && !roundStands t && !roundHeld t then return (s, [])
  if standing t == Implementing && p.cause != CauseReview then
    return pullRequestEvent s «at» p
  let row := rowAt s.rows t.id (rolePlace t Reviewer) Reviewer
  let answered := p.cause == CauseReview && p.review.byApp && !s.pullRequest.commentReviews &&
    p.review.claim == reviewerClaim s t && p.review.claim != "" && p.review.submitted != 0 &&
    (row.completed == 0 || p.review.submitted > row.completed + answerSkew)
  let st : Stepping := { s, effects := [], «at» }
  let st := if p.cause == CauseReview then reviewOn st ti p.review else changeOn st ti p
  let by_ := if p.cause == CauseReview then (if answered then byAnswer else byOtherReview) else p.cause
  let st := if onMain t && stepsPassed t then st else after st ti by_
  return (st.s, st.effects)

/-- The copy's `step`, with each widened pull request event through a planted `roundAfter`. -/
def stepWith (after : Stepping → Nat → String → Stepping) (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause != "" then
    let selected := taskIndex s.tasks e.pullRequest.task
    let st : Stepping := { s, effects := [], «at» := e.«at» }
    let st := if selected.2 then resetForReplacement st selected.1 else st
    let out := roundEventWith after st.s e.«at» e.pullRequest
    (out.1, st.effects ++ out.2)
  else Workflow.step s e

/-- The copy's `step` through the planted `roundAfter`. -/
def step : State → Event → State × List Effect := stepWith roundAfter

/-- The copy's `step` through the planted `roundAfterWaits`. -/
def stepWaits : State → Event → State × List Effect := stepWith roundAfterWaits

/-- GitHub's `blocked` answer, with a review request open. -/
def blockedRead : Event := event CauseMergeState (answered MergeStateBlocked)

/-- GitHub's `behind` answer. -/
def behindRead : Event := event CauseMergeState (answered "behind")

/-- A change of the pull request's checks, the round left waiting on GitHub's `blocked` answer. -/
def checksChange : Event := event "checks" (answered MergeStateBlocked)

/-- The stepping the `blocked` answer hands the round: `before` with the read's pull request in place (`changeOn`). -/
def readAt : Stepping := { s := { before with pullRequest := answered MergeStateBlocked }, effects := [], «at» := 300 }

/-- The first fault fires on the table cases: on the `blocked` and the `behind` answer the planted step asks the read of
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

/-- CLOSED: `RoundAsksNoRead` refuses the planted `roundAfter`. -/
theorem refutes : ¬ RoundAsksNoRead roundAfter := fun h => by
  obtain ⟨-, -, -, -, h5⟩ := fires
  obtain ⟨f, hf, hk⟩ := List.any_eq_true.mp h5
  exact h readAt 0 CauseMergeState f hf (by simpa using hk)

/-- The second fault fires: on a change of the pull request's checks that leaves the round waiting on GitHub, the copy
before 4acf7572 asks the read of GitHub's merge state after telling the round stuck; at GitHub's own answer it asks
none (gap 9). On the same stepping its `roundAfter` asks it at the change of the checks. -/
theorem fires_waits :
    (stepWaits before checksChange).2.map (·.kind) = [EffectRoleMessage, EffectNotice, EffectReadMergeState] ∧
    (stepWaits before blockedRead).2.map (·.kind) = [EffectRoleMessage, EffectNotice] ∧
    ((roundAfterWaits readAt 0 "checks").effects.drop readAt.effects.length).any
      (fun f => f.kind == EffectReadMergeState) = true := by
  decide +kernel

/-- CLOSED: `RoundAsksNoRead` refuses the planted `roundAfterWaits`. -/
theorem refutes_waits : ¬ RoundAsksNoRead roundAfterWaits := fun h => by
  obtain ⟨-, -, h3⟩ := fires_waits
  obtain ⟨f, hf, hk⟩ := List.any_eq_true.mp h3
  exact h readAt 0 "checks" f hf (by simpa using hk)

/-- The control on the same stepping and the same answers: the copy tells the round stuck and asks no read. -/
theorem control_here :
    (Workflow.roundAfter readAt 0 CauseMergeState).effects.map (·.kind) = [EffectRoleMessage, EffectNotice] ∧
    (Workflow.step before blockedRead).2.map (·.kind) = [EffectRoleMessage, EffectNotice] ∧
    (Workflow.step before behindRead).2.map (·.kind) = [EffectRoleMessage, EffectNotice] := by
  decide +kernel

/-- The control on the change of the checks: the copy tells the round stuck and asks no read, at the step and at its
`roundAfter`. Restated from the read the copy asked there before 4acf7572. -/
theorem control :
    (Workflow.step before checksChange).2.map (·.kind) = [EffectRoleMessage, EffectNotice] ∧
    ((Workflow.roundAfter readAt 0 "checks").effects.drop readAt.effects.length).any
      (fun f => f.kind == EffectReadMergeState) = false := by
  decide +kernel

/-- info: 'Workflow.Faults.ReadOnAnswer.copy_asks_none' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_asks_none
/-- info: 'Workflow.Faults.ReadOnAnswer.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ReadOnAnswer.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ReadOnAnswer.fires_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_waits
/-- info: 'Workflow.Faults.ReadOnAnswer.refutes_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_waits
/-- info: 'Workflow.Faults.ReadOnAnswer.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here
/-- info: 'Workflow.Faults.ReadOnAnswer.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ReadOnAnswer
