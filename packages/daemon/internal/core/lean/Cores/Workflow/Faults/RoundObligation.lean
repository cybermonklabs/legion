import Cores.Workflow.RoundObligation

/-!
# RoundObligation: a round obligation left open while the round waits on GitHub, or after a decision answered it

Three planted faults of INFRA-6532 spec R7, revised 2026-12-19: "A round that waits on GitHub's merge-state answer
holds no obligation"; the round's obligation closes when "the round is answered by a decision at the head, or it comes
to wait on GitHub's merge state, which closes the obligation (a moot close)".

- c2's `openRound` asks the round's open wherever the round is due, also where it waits on GitHub, and records no
  episode: at the deferred completion at a conflicting head the planted completion's lines ask `[EffectOpen]` (the
  open of the round obligation, `IsRound`; the copy's `EffectRound` before c2101c3a), the copy's nothing (its report
  asks the deferred read after them). `AsksNoWaitingRound` ((a)) and `CompletionOK` ((c) at the completion) refuse it.
- c2's `waitOnGitHub`, the read of the merge state with no end of the round obligation where the copy ends it
  (`endRound`): an open round (episode 7), then a review event that approves the head so the round waits on GitHub:
  the planted event keeps the episode and moots nothing; the copy moots and clears. `EndsWaitingRound` ((b)) and
  `PullRequestOK` ((c) at the pull request event) refuse it.
- `endRound` that moots only where the round waits on GitHub (no `!roundStands` disjunct): a review event at which a
  request for changes at the head returns the task keeps the episode and moots nothing; the copy moots.
  `EndsWaitingRound` and `PullRequestOK` refuse it. Its second control: a round that still runs unanswered keeps its
  episode, no moot, in the copy (`control_running_here`).

Since CoreDeletions-2's 4acf7572 the copy's round ends with `endRound` alone, where it ended with the round's wait on
GitHub (`waitOnGitHub`, the end and a read); (b) and (c) read the end of the obligation.

Each `control` is the copy's theorem; each `control_*_here` reads the copy on the same state.
-/

namespace Workflow.Faults.RoundObligation

open Workflow Workflow.RoundObligation Workflow.RoundObligation.Witness

/-! ## The properties -/

/-- (a) over an `openRound`: where the round waits on GitHub, it changes nothing. Since c2101c3a `openRound` takes no
run (its old `worked` argument is gone). -/
def AsksNoWaitingRound (openR : Stepping → Nat → Stepping) : Prop :=
  ∀ st ti, roundWaits st.s (st.s.tasks.getD ti default) = true → openR st ti = st

/-- (b) over the end of a round obligation (`finish`): where the round waits on GitHub or no longer stands, the task
holds no episode after, and the one it held is mooted among the new effects. -/
def EndsWaitingRound (finish : Stepping → Nat → Stepping) : Prop :=
  ∀ st ti, ti < st.s.tasks.length →
    roundWaits st.s (st.s.tasks.getD ti default) = true ∨ roundStands (st.s.tasks.getD ti default) = false →
    ((finish st ti).s.tasks.getD ti default).round = 0 ∧
    ((st.s.tasks.getD ti default).round ≠ 0 →
      Moots ((finish st ti).effects.drop st.effects.length) (roundMoot st.s.issue (st.s.tasks.getD ti default)))

/-- (c) at the reviewer's completion, over a `settleRound`; since c2101c3a `clearRound` hands back the episode it
answered beside the stepping, which the completion's lines settle (`.2`). -/
def CompletionOK
    (settle : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) : Prop :=
  ∀ st ti row «at» c n w, (st.s.tasks.map (·.id)).Nodup → ti < st.s.tasks.length →
    CompletionRoundOK st ti (endRound (settle (clearRound st ti).2 ti row byCompletion «at» c n w) ti)

/-- (c) at the pull request event, over a `pullRequestStep`. -/
def PullRequestOK (prStep : State → Core.Time → PullRequestEvent → State × List Effect) : Prop :=
  ∀ s «at» p, (s.tasks.map (·.id)).Nodup → SettlesRound s p →
    PullRequestRoundOK s (taskIndex s.tasks p.task).1 (prStep s «at» p)

theorem control_a : AsksNoWaitingRound Workflow.openRound := openRound_no_round_while_waiting

theorem control_b : EndsWaitingRound Workflow.endRound := fun st ti hti hc => endRound_round_main st ti hti hc

theorem control_completion : CompletionOK Workflow.settleRound := fun st ti row at_ c n w hN hti =>
  completion_round st ti row at_ c n w hN hti

theorem control_pull : PullRequestOK Workflow.pullRequestStep := fun s at_ p hN h =>
  pullRequestStep_round s at_ p hN h

/-! ## Fault 1: c2's `openRound` asks a round where the round waits on GitHub -/

namespace AsksWhileWaiting

/-- c2's `openRound`: the round's open wherever the round is due, also where it waits on GitHub; no episode recorded.
The open is the copy's own since c2101c3a (`roundEffect`, the generic `EffectOpen` of kind `round`). -/
def openRound (st : Stepping) (ti : Nat) : Stepping :=
  if roundDue st ti then (emit st (roundEffect st.s (st.s.tasks.getD ti default))).2 else st

def roundOpens (st : Stepping) (ti : Nat) (by_ : String) : Stepping :=
  if by_ == byCompletion then openRound st ti else st

/-- The copy's `settleRound`, through the planted `roundOpens`. -/
def settleRound (st : Stepping) (ti : Nat) (row : Row) (by_ : String) («at» : Core.Time) (carried : Handoff)
    (ended : Notice) (worked : StepRecord) : Stepping := Id.run do
  let mut st := st
  let t := st.s.tasks.getD ti default
  let r := reviewRound st.s t row «at»
  if r.outcome == .roundRejected then
    if onMain t then
      let told := tellRejection st t row r.other by_
      if by_ != byCompletion then
        return told
      if reviewRerun t then
        return rerunPassed told ti (rolePlace t Reviewer) worked
      return moveOn told ti carried ended worked
    let (returns, st') := rejectedAttestation st t row
    st := st'
    if !returns then
      return roundOpens (tellRejection st t row r.other by_) ti by_
    if reviewRerun t then
      st := clearReruns st ti
    let carried := if row.commit == "" && row.record == "" then (default : Handoff) else carried
    st := returnWork st ti 0 carried r.body ended worked
    return if by_ != byCompletion && heldInput st.s ti then waitVerifying st ti else st
  else if r.outcome == .roundApproved then
    if reviewRerun t then
      return rerunPassed st ti (rolePlace t Reviewer) worked
    let (approves, st') := approveAttestation st t row
    st := st'
    if !approves then
      return roundOpens st ti by_
    return moveOnWithApproval st ti carried ended worked row.decision.head st.s.pullRequest.number
  else if r.outcome == .roundStuck then
    return roundOpens (tellStuck st t row r by_) ti by_
  return roundOpens st ti by_

/-- The reviewer's row, completed at `h2`, its technical read deferred to GitHub's merge state of the conflicting
head (the report's `deferredStuck`). -/
def deferredRow : Row :=
  { reviewRow with decision := { (default : ReviewDecision) with deferred := deferredStuck conflictPull reviewRow } }

/-- Task `a` at its review, its reviewer completed at the head GitHub reports conflicting, the read deferred. -/
def deferred : Stepping := { s := state 0 conflictPull [deferredRow], effects := [], «at» := 200 }

/-- The completion's lines of `report` (`clearRound`, `settleRound … byCompletion`, `endRound`) with `settle`. -/
def completion (settle : Stepping → Nat → Row → String → Core.Time → Handoff → Notice → StepRecord → Stepping) :
    Stepping :=
  endRound (settle (clearRound deferred 0).2 0 deferredRow byCompletion 200 default default default) 0

/-- The fault fires on (a): the round waits on GitHub, and the planted `openRound` asks the round's open. -/
theorem fires_a :
    roundWaits deferred.s (deferred.s.tasks.getD 0 default) = true ∧ (openRound deferred 0).effects.length = 1 := by
  decide +kernel

/-- CLOSED: (a) refuses c2's `openRound`. -/
theorem refutes_a : ¬ AsksNoWaitingRound openRound := fun h => by
  obtain ⟨hw, hl⟩ := fires_a
  rw [h deferred 0 hw] at hl
  exact absurd hl (by decide)

/-- The control on the same state: the copy's `openRound` changes nothing. -/
theorem control_a_here : (Workflow.openRound deferred 0).effects.length = 0 := by
  decide +kernel

/-- The fault fires on (c): the planted completion's lines ask `[EffectOpen]`, the round's open (`IsRound`) while the
round waits on GitHub. Restated for c2101c3a, which deleted `EffectRound` (old form: `= [EffectRound]` and
`∃ f ∈ …, f.kind = EffectRound`; the planted fault `Faults/RoundOpenRouted.lean`): the core's open of the round is
the generic `EffectOpen` of kind `round`. -/
theorem fires_completion :
    (completion settleRound).effects.map (·.kind) = [EffectOpen] ∧
      roundWaits (completion settleRound).s ((completion settleRound).s.tasks.getD 0 default) = true ∧
      Unanswered (completion settleRound).s 0 = false ∧
      ∃ f ∈ (completion settleRound).effects.drop deferred.effects.length, IsRound f := by
  decide +kernel

/-- CLOSED: (c) at the completion refuses the planted `settleRound`. -/
theorem refutes_completion : ¬ CompletionOK settleRound := fun h => by
  obtain ⟨-, -, hu, f, hf, hk⟩ := fires_completion
  have := (h deferred 0 deferredRow 200 default default default (by decide) (by decide)).2.2 f hf hk
  exact absurd (hu.symm.trans this.1) (by decide)

/-- The control on the same state: the copy's completion lines ask nothing (its report asks the deferred read after
them). -/
theorem control_completion_here :
    (completion Workflow.settleRound).effects.map (·.kind) = [] ∧
      ((completion Workflow.settleRound).s.tasks.getD 0 default).round = 0 := by
  decide +kernel

end AsksWhileWaiting

/-! ## Fault 2: `waitOnGitHub` without the moot -/

namespace KeptWhileWaiting

/-- c2's `waitOnGitHub`: the read of GitHub's merge state, no end of the round obligation. -/
def waitOnGitHub (st : Stepping) (ti : Nat) : Stepping :=
  if roundWaits st.s (st.s.tasks.getD ti default) then
    (emit st { (default : Effect) with
      kind := EffectReadMergeState
      read := { repo := st.s.pullRequest.repo, number := st.s.pullRequest.number } }).2
  else st

/-- The copy's `roundAfter`, through the planted `waitOnGitHub`; the rest as the merged copy's (a9cc8390: a task
waiting for a verifying runs no round). -/
def roundAfter (st : Stepping) (ti : Nat) (by_ : String) : Stepping := Id.run do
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
  return if by_ == CauseMergeState then endRound st ti else waitOnGitHub st ti

/-- The copy's `roundEvent`, through the planted `roundAfter`. -/
def roundEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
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
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  return (st.s, st.effects)

/-- The copy's `pullRequestStep` (08819779: a replacement's reset first), through the planted `roundEvent`. -/
def pullRequestStep (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  let selected := taskIndex s.tasks p.task
  let st : Stepping := { s, effects := [], «at» }
  let st := if selected.2 then resetForReplacement st selected.1 else st
  let out := if p.cause == "" then pullRequestEvent st.s «at» p else roundEvent st.s «at» p
  (out.1, st.effects ++ out.2)

/-- The reviewer's approval of `h2`. -/
def approvedRow : Row :=
  { reviewRow with decision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" } }

/-- Task `a` holding episode 7, its reviewer's approval of `h2` in its row, GitHub's merge state not read. -/
def approved : Stepping := { s := state 7 (pull "") [approvedRow], effects := [], «at» := 300 }

/-- The fault fires on (b): the round waits on GitHub, and the planted `waitOnGitHub` keeps episode 7. -/
theorem fires_b :
    0 < approved.s.tasks.length ∧ roundWaits approved.s (approved.s.tasks.getD 0 default) = true ∧
      ((waitOnGitHub approved 0).s.tasks.getD 0 default).round = 7 := by
  decide +kernel

/-- CLOSED: (b) refuses the planted `waitOnGitHub`. -/
theorem refutes_b : ¬ EndsWaitingRound waitOnGitHub := fun h => by
  obtain ⟨hl, hw, hr⟩ := fires_b
  exact absurd (hr.symm.trans (h approved 0 hl (Or.inl hw)).1) (by decide)

/-- The control on the same state: the copy's end of the round obligation moots episode 7 and clears it. -/
theorem control_b_here :
    ((Workflow.endRound approved 0).s.tasks.getD 0 default).round = 0 ∧
      Moots (Workflow.endRound approved 0).effects (roundMoot approved.s.issue (approved.s.tasks.getD 0 default)) := by
  decide +kernel

/-- The review event that approves the head. -/
def approve : PullRequestEvent := (reviewEvent (review DecisionApproved)).pullRequest

/-- The fault fires on (c): after a review event that approves the head, the round waits on GitHub, and the planted
event keeps episode 7 and moots nothing. -/
theorem fires_pull :
    let out := pullRequestStep open7 300 approve
    let ti := (taskIndex open7.tasks approve.task).1
    (open7.tasks.map (·.id)).Nodup ∧ SettlesRound open7 approve ∧
      roundWaits out.1 (out.1.tasks.getD ti default) = true ∧ Unanswered out.1 ti = false ∧
      (out.1.tasks.getD ti default).round = 7 ∧
      ¬ Moots out.2 (roundMoot open7.issue (open7.tasks.getD ti default)) := by
  decide +kernel

/-- CLOSED: (c) at the pull request event refuses the planted step. -/
theorem refutes_pull : ¬ PullRequestOK pullRequestStep := fun h => by
  obtain ⟨hN, hS, -, hu, hr, -⟩ := fires_pull
  exact absurd (hr.symm.trans ((h open7 300 approve hN hS).1 hu)) (by decide)

/-- The control on the same state: the copy's event moots episode 7 and clears it. -/
theorem control_pull_here :
    let out := Workflow.pullRequestStep open7 300 approve
    let ti := (taskIndex open7.tasks approve.task).1
    (out.1.tasks.getD ti default).round = 0 ∧ Moots out.2 (roundMoot open7.issue (open7.tasks.getD ti default)) := by
  decide +kernel

end KeptWhileWaiting

/-! ## Fault 3: a round answered by a decision at a pull request event keeps its obligation -/

namespace KeptAfterDecision

/-- `endRound` without its `!roundStands` disjunct: it moots only where the round waits on GitHub. -/
def endRound (st : Stepping) (ti : Nat) : Stepping :=
  let t := st.s.tasks.getD ti default
  if t.round != 0 && roundWaits st.s t then
    let st := (emit st { (default : Effect) with
      kind := EffectMoot
      moot := { kind := "round", subject := roundSubject st.s.issue t.id, episode := t.round,
                by_ := Core.NoLongerWanted } }).2
    { st with s.tasks := putTask st.s.tasks ti { t with round := 0 } }
  else st

/-- The copy's `roundAfter`, through the planted `endRound`; the rest as the merged copy's (a9cc8390). -/
def roundAfter (st : Stepping) (ti : Nat) (by_ : String) : Stepping := Id.run do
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
  return endRound st ti

/-- The copy's `roundEvent`, through the planted `roundAfter`. -/
def roundEvent (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect := Id.run do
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
  let st := if onMain t && stepsPassed t then st else roundAfter st ti by_
  return (st.s, st.effects)

/-- The copy's `pullRequestStep` (08819779: a replacement's reset first), through the planted `roundEvent`. -/
def pullRequestStep (s : State) («at» : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  let selected := taskIndex s.tasks p.task
  let st : Stepping := { s, effects := [], «at» }
  let st := if selected.2 then resetForReplacement st selected.1 else st
  let out := if p.cause == "" then pullRequestEvent st.s «at» p else roundEvent st.s «at» p
  (out.1, st.effects ++ out.2)

/-- Task `a` holding episode 7 after a decision returned it to its implementation step (place 1). -/
def returned : Stepping :=
  { s := { open7 with tasks := [{ task 7 with «at» := 1 }] }, effects := [], «at» := 300 }

/-- The fault fires on (b): the task no longer stands at its round, and the planted `endRound` keeps episode 7. -/
theorem fires_b :
    0 < returned.s.tasks.length ∧ roundStands (returned.s.tasks.getD 0 default) = false ∧
      ((endRound returned 0).s.tasks.getD 0 default).round = 7 := by
  decide +kernel

/-- CLOSED: (b) refuses the planted `endRound`. -/
theorem refutes_b : ¬ EndsWaitingRound endRound := fun h => by
  obtain ⟨hl, hs, hr⟩ := fires_b
  exact absurd (hr.symm.trans (h returned 0 hl (Or.inr hs)).1) (by decide)

/-- The control on the same state: the copy moots episode 7 and clears it. -/
theorem control_b_here :
    ((Workflow.endRound returned 0).s.tasks.getD 0 default).round = 0 ∧
      Moots (Workflow.endRound returned 0).effects (roundMoot returned.s.issue (returned.s.tasks.getD 0 default)) := by
  decide +kernel

/-- The review event at which a request for changes at the head returns the task. -/
def requestChanges : PullRequestEvent := (reviewEvent (review DecisionChangesRequested)).pullRequest

/-- The fault fires on (c): after the request for changes the task no longer stands at its round, and the planted
event keeps episode 7 and moots nothing. -/
theorem fires_pull :
    let out := pullRequestStep open7 300 requestChanges
    let ti := (taskIndex open7.tasks requestChanges.task).1
    (open7.tasks.map (·.id)).Nodup ∧ SettlesRound open7 requestChanges ∧
      roundStands (out.1.tasks.getD ti default) = false ∧ Unanswered out.1 ti = false ∧
      (out.1.tasks.getD ti default).round = 7 ∧
      ¬ Moots out.2 (roundMoot open7.issue (open7.tasks.getD ti default)) := by
  decide +kernel

/-- CLOSED: (c) at the pull request event refuses the planted step. -/
theorem refutes_pull : ¬ PullRequestOK pullRequestStep := fun h => by
  obtain ⟨hN, hS, -, hu, hr, -⟩ := fires_pull
  exact absurd (hr.symm.trans ((h open7 300 requestChanges hN hS).1 hu)) (by decide)

/-- The control on the same state: the copy's event moots episode 7 and clears it. -/
theorem control_pull_here :
    let out := Workflow.pullRequestStep open7 300 requestChanges
    let ti := (taskIndex open7.tasks requestChanges.task).1
    (out.1.tasks.getD ti default).round = 0 ∧ Moots out.2 (roundMoot open7.issue (open7.tasks.getD ti default)) := by
  decide +kernel

/-- The second control: a round that still runs unanswered (a change of the pull request that decides nothing) keeps
its obligation in the copy: the round stands and does not wait, the task keeps episode 7, and nothing moots it. -/
theorem control_running_here :
    let p := changeEvent.pullRequest
    let out := Workflow.pullRequestStep open7 300 p
    let ti := (taskIndex open7.tasks p.task).1
    SettlesRound open7 p ∧ roundStands (out.1.tasks.getD ti default) = true ∧
      roundWaits out.1 (out.1.tasks.getD ti default) = false ∧ Unanswered out.1 ti = true ∧
      (out.1.tasks.getD ti default).round = 7 ∧
      ¬ Moots out.2 (roundMoot open7.issue (open7.tasks.getD ti default)) := by
  decide +kernel

end KeptAfterDecision

/-- info: 'Workflow.Faults.RoundObligation.control_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_a
/-- info: 'Workflow.Faults.RoundObligation.control_b' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_b
/-- info: 'Workflow.Faults.RoundObligation.control_completion' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_completion
/-- info: 'Workflow.Faults.RoundObligation.control_pull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_pull
/-- info: 'Workflow.Faults.RoundObligation.AsksWhileWaiting.fires_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AsksWhileWaiting.fires_a
/-- info: 'Workflow.Faults.RoundObligation.AsksWhileWaiting.refutes_a' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms AsksWhileWaiting.refutes_a
/--
info: 'Workflow.Faults.RoundObligation.AsksWhileWaiting.control_a_here' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms AsksWhileWaiting.control_a_here
/--
info: 'Workflow.Faults.RoundObligation.AsksWhileWaiting.fires_completion' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms AsksWhileWaiting.fires_completion
/--
info: 'Workflow.Faults.RoundObligation.AsksWhileWaiting.refutes_completion' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms AsksWhileWaiting.refutes_completion
/--
info: 'Workflow.Faults.RoundObligation.AsksWhileWaiting.control_completion_here' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms AsksWhileWaiting.control_completion_here
/-- info: 'Workflow.Faults.RoundObligation.KeptWhileWaiting.fires_b' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeptWhileWaiting.fires_b
/-- info: 'Workflow.Faults.RoundObligation.KeptWhileWaiting.refutes_b' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeptWhileWaiting.refutes_b
/--
info: 'Workflow.Faults.RoundObligation.KeptWhileWaiting.control_b_here' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms KeptWhileWaiting.control_b_here
/-- info: 'Workflow.Faults.RoundObligation.KeptWhileWaiting.fires_pull' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeptWhileWaiting.fires_pull
/--
info: 'Workflow.Faults.RoundObligation.KeptWhileWaiting.refutes_pull' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms KeptWhileWaiting.refutes_pull
/--
info: 'Workflow.Faults.RoundObligation.KeptWhileWaiting.control_pull_here' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms KeptWhileWaiting.control_pull_here
/-- info: 'Workflow.Faults.RoundObligation.KeptAfterDecision.fires_b' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeptAfterDecision.fires_b
/-- info: 'Workflow.Faults.RoundObligation.KeptAfterDecision.refutes_b' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms KeptAfterDecision.refutes_b
/--
info: 'Workflow.Faults.RoundObligation.KeptAfterDecision.control_b_here' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms KeptAfterDecision.control_b_here
/--
info: 'Workflow.Faults.RoundObligation.KeptAfterDecision.fires_pull' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms KeptAfterDecision.fires_pull
/--
info: 'Workflow.Faults.RoundObligation.KeptAfterDecision.refutes_pull' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms KeptAfterDecision.refutes_pull
/--
info: 'Workflow.Faults.RoundObligation.KeptAfterDecision.control_pull_here' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms KeptAfterDecision.control_pull_here
/--
info: 'Workflow.Faults.RoundObligation.KeptAfterDecision.control_running_here' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms KeptAfterDecision.control_running_here

end Workflow.Faults.RoundObligation
