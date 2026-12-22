import Cores.Workflow.Round
import Cores.Workflow.Witnesses.ConflictRead

/-!
# ConflictArmStale: a read that confirms nothing ends a deferred technical read at a conflicting head

`roundAfter` is the copy's with the conflict arm it had before: a read of GitHub's merge state ends the deferral where
the record holds the conflict at the head (`conflictRound`) and the head's checks concluded, whatever the read answered.
`conflictRound` reads the conflict the record already held, and a read that answers `UNKNOWN` keeps that mark
(`workflow/review.go:310-329`), so on case (a) of `Witnesses/ConflictRead.lean` (mergeability `UNKNOWN`, merge state
`unknown`, the head's checks concluded) the planted step ends the deferral and tells the owner the round is stuck,
though the read confirmed nothing. INFRA-3570's review round, "A report at a conflicting head": "A read that GitHub
would merge from, or one that confirms the conflict once the head's checks concluded, ends that wait."

- `refutes`: `UnconfirmedKeepsDeferral` refuses the planted `roundAfter`: a read whose answer is neither `MERGEABLE` nor
  `CONFLICTING` tells nobody of a round stuck undecided on the task's own pull request whose technical read it defers.
- `copy_keeps`: the copy's `roundAfter` meets it, over every stepping; `control_here` reads the copy on case (a), where
  the deferral stays and nobody is told.
- `control`: a read that answers `MERGEABLE` still ends the deferral under both, and tells the owner once.
-/

namespace Workflow.Faults.ConflictArmStale

open Workflow Workflow.Witnesses.ConflictRead

/-! ## The property -/

/-- INFRA-3570's review round, "A report at a conflicting head", over a `roundAfter`: a read of GitHub's merge state
whose answer is neither `MERGEABLE` nor `CONFLICTING` ends no deferred technical read. Where the reviewer's row defers
its technical read to the head of the task's own pull request and the round is stuck undecided on that pull request,
the read tells nobody: no notice is among its new effects. -/
def UnconfirmedKeepsDeferral (after : Stepping → Nat → String → Stepping) : Prop :=
  ∀ st ti,
    let t := st.s.tasks.getD ti default
    let row := rowAt st.s.rows t.id (rolePlace t Reviewer) Reviewer
    let r := reviewRound st.s t row st.«at»
    st.s.pullRequest.mergeability ≠ MergeabilityMergeable → st.s.pullRequest.mergeability ≠ MergeabilityConflicting →
    row.decision.deferred ≠ default → deferredFor row st.s.pullRequest = true →
    r.outcome = .roundStuck → r.cause = .stuckUndecided → r.other = 0 →
    ∀ f ∈ (after st ti CauseMergeState).effects.drop st.effects.length, f.kind ≠ EffectNotice

/-! ## The copy meets it -/

/-- `endRound` adds at most a moot, no notice. -/
theorem endRound_tells_nothing (st : Stepping) (ti : Nat) :
    ∀ f ∈ (endRound st ti).effects.drop st.effects.length, f.kind ≠ EffectNotice := by
  intro f hf
  have hm : EffectMoot ≠ EffectNotice := by decide
  rw [RoundObligation.endRound_effects] at hf
  split at hf <;> simp at hf
  all_goals first
    | (subst hf; assumption)
    | (rw [hf]; assumption)

/-- A round stuck undecided on the task's own pull request, whose technical read the row defers to that pull request's
head, waits: `stuckRound` changes nothing, where the reviewer's own answer did not cause it. -/
theorem stuckRound_deferred (st : Stepping) (t : Task) (row : Row) (r : Round) (b : String)
    (hc : r.cause = .stuckUndecided) (ho : r.other = 0) (hb : b ≠ byAnswer)
    (hd : row.decision.deferred ≠ default) (hf : deferredFor row st.s.pullRequest = true) :
    stuckRound st t row r b = st := by
  have hopen : (st.s.pullRequest.state != "") = true := by
    have h := hf
    unfold deferredFor at h
    simp only [Bool.and_eq_true, beq_iff_eq] at h
    rw [h.1.1.1.1.1]
    decide
  have hans : (b == byAnswer) = false := by simpa using hb
  have hpos : ¬ r.other > 0 := by omega
  have hdd : (row.decision.deferred != default) = true := by simpa using hd
  have hcc : (r.cause == .stuckUndecided) = true := by rw [hc]; decide
  unfold stuckRound
  simp only [Id.run, hans, hpos, hcc, hopen, hdd, hf, Bool.not_false, Bool.and_true, ↓reduceIte] <;> rfl

/-- The round's answer at a fact other than the reviewer's completion opens nothing. Since c2101c3a `roundOpens` takes
no run (its old `worked` argument is gone). -/
theorem roundOpens_other (st : Stepping) (ti : Nat) (b : String) (h : b ≠ byCompletion) :
    roundOpens st ti b = st := by
  have hb : (b == byCompletion) = false := by simpa using h
  unfold roundOpens
  simp only [hb, Bool.false_eq_true, ↓reduceIte]

/-- `settleRound` on a round stuck other than on the merge state: since c2101c3a it tells through `tellStuck`, which
answers `stuckRound` there. -/
theorem settleRound_stuck_other (st : Stepping) (ti : Nat) (row : Row) (by_ : String) (at_ : Core.Time) (c : Handoff)
    (n : Notice) (w : StepRecord)
    (ho : (reviewRound st.s (st.s.tasks.getD ti default) row at_).outcome = .roundStuck)
    (hc : (reviewRound st.s (st.s.tasks.getD ti default) row at_).cause ≠ .stuckMergeState) :
    settleRound st ti row by_ at_ c n w =
      roundOpens (stuckRound st (st.s.tasks.getD ti default) row
        (reviewRound st.s (st.s.tasks.getD ti default) row at_) by_) ti by_ := by
  have e1 : (RoundOutcome.roundStuck == RoundOutcome.roundRejected) = false := by decide
  have e2 : (RoundOutcome.roundStuck == RoundOutcome.roundApproved) = false := by decide
  have e3 : (RoundOutcome.roundStuck == RoundOutcome.roundStuck) = true := by decide
  have hc' : ((reviewRound st.s (st.s.tasks.getD ti default) row at_).cause == .stuckMergeState) = false := by
    simpa using hc
  unfold settleRound tellStuck
  simp only [Id.run, ho, hc', e1, e2, e3, Bool.false_eq_true, ↓reduceIte]
  all_goals rfl

/-- At a read whose answer is neither `MERGEABLE` nor `CONFLICTING`, the copy's `roundAfter` ends no deferral: it is
the end of the round obligation (`endRound`; a read of the merge state asks no read) after its input, or after the
round settled from its input's reviewer's row. Since the merge with main's a9cc8390 a task waiting for a verifying runs
no round, and such a read, which ends no deferral, tells it nothing either: its input stands. -/
theorem roundAfter_unconfirmed (st : Stepping) (ti : Nat)
    (hm : (st.s.pullRequest.mergeability == MergeabilityMergeable) = false)
    (hc : (st.s.pullRequest.mergeability == MergeabilityConflicting) = false) :
    ∃ Z, Workflow.roundAfter st ti CauseMergeState = endRound Z ti ∧
      (Z = st ∨ ∃ c n w, Z = settleRound st ti
        (rowAt st.s.rows (st.s.tasks.getD ti default).id (rolePlace (st.s.tasks.getD ti default) Reviewer) Reviewer)
        (summaryOf CauseMergeState) st.«at» c n w) := by
  unfold Workflow.roundAfter
  dsimp only [Id.run]
  split
  · split
    · rename_i h
      simp only [hm, hc, Bool.or_false, Bool.and_false, Bool.false_and, Bool.false_eq_true] at h
    · split
      · split
        · rename_i h
          simp only [hm, hc, Bool.or_false, Bool.and_false, Bool.false_and, Bool.false_eq_true] at h
        · exact ⟨_, rfl, Or.inl rfl⟩
      · exact ⟨_, rfl, Or.inr ⟨_, _, _, rfl⟩⟩
  · exact ⟨_, rfl, Or.inl rfl⟩

/-- The copy's `roundAfter` meets `UnconfirmedKeepsDeferral`. -/
theorem copy_keeps : UnconfirmedKeepsDeferral Workflow.roundAfter := by
  intro st ti
  dsimp only
  intro hm hc hd hf ho hcause hother f hfm
  have hm' : (st.s.pullRequest.mergeability == MergeabilityMergeable) = false := by simpa using hm
  have hc' : (st.s.pullRequest.mergeability == MergeabilityConflicting) = false := by simpa using hc
  obtain ⟨Z, e, hZ⟩ := roundAfter_unconfirmed st ti hm' hc'
  rw [e] at hfm
  rcases hZ with hZ | ⟨c, n, w, hZ⟩
  · rw [hZ] at hfm
    exact endRound_tells_nothing st ti f hfm
  · rw [hZ, settleRound_stuck_other st ti _ (summaryOf CauseMergeState) st.«at» c n w ho (by rw [hcause]; decide),
      stuckRound_deferred st (st.s.tasks.getD ti default) _ _ (summaryOf CauseMergeState) hcause hother
        (by decide) hd hf,
      roundOpens_other st ti (summaryOf CauseMergeState) (by decide)] at hfm
    exact endRound_tells_nothing st ti f hfm

/-! ## The planted fault -/

/-- The copy's `roundAfter` with the conflict arm it had before: the conflict the record holds at the head and the
head's checks concluded end the deferral, whatever the read answered. The rest is the merged copy's (a task waiting for
a verifying runs no round, and only a read that ends its deferral tells why its round stands stuck, a9cc8390). -/
def roundAfter (st : Stepping) (ti : Nat) (by_ : String) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let mut st := st
  if roundStands t && !st.s.lingers then
    let place := rolePlace t Reviewer
    let row := rowAt st.s.rows t.id place Reviewer
    let pr := st.s.pullRequest
    let readEnds := by_ == CauseMergeState && deferredFor row pr &&
      (pr.mergeability == MergeabilityMergeable || conflictRound pr && pr.headChecks == HeadChecksConcluded)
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

/-- The copy's `roundEvent`, through the planted `roundAfter`; the rest as the merged copy's (the expiry of a deferred
merge-state read through `deferredReviewExpired`, 08819779, and a review outside any round changing nothing). -/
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

/-- The copy's `step`, with each widened pull request event through the planted `roundEvent`. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause != "" then
    let selected := taskIndex s.tasks e.pullRequest.task
    let st : Stepping := { s, effects := [], «at» := e.«at» }
    let st := if selected.2 then resetForReplacement st selected.1 else st
    let out := roundEvent st.s e.«at» e.pullRequest
    (out.1, st.effects ++ out.2)
  else Workflow.step s e

/-- The stepping (a)'s read hands the round: `before` with the read's pull request in place (`changeOn`). -/
def readAt : Stepping :=
  { s := { before with pullRequest := unknownRead.pullRequest.pullRequest }, effects := [], «at» := 300 }

/-- The fault fires on (a): the planted step ends the deferral and tells the owner the round is stuck. On the stepping
the read hands the round, the read answers neither `MERGEABLE` nor `CONFLICTING`, the row defers its technical read to
the head, the round is stuck undecided on the task's own pull request, and the planted `roundAfter` tells. -/
theorem fires :
    let out := step before unknownRead
    (reviewerRow out.1).decision.deferred = default ∧ notices out.2 = [NoticeReviewStuck] ∧
    (changeOn { s := before, effects := [], «at» := 300 } 0 unknownRead.pullRequest).s = readAt.s ∧
    (changeOn { s := before, effects := [], «at» := 300 } 0 unknownRead.pullRequest).effects = readAt.effects ∧
    let t := readAt.s.tasks.getD 0 default
    let row := rowAt readAt.s.rows t.id (rolePlace t Reviewer) Reviewer
    let r := reviewRound readAt.s t row readAt.«at»
    readAt.s.pullRequest.mergeability ≠ MergeabilityMergeable ∧
      readAt.s.pullRequest.mergeability ≠ MergeabilityConflicting ∧
      row.decision.deferred ≠ default ∧ deferredFor row readAt.s.pullRequest = true ∧
      r.outcome = .roundStuck ∧ r.cause = .stuckUndecided ∧ r.other = 0 ∧
      ((roundAfter readAt 0 CauseMergeState).effects.drop readAt.effects.length).any
        (fun f => f.kind == EffectNotice) = true := by
  decide +kernel

/-- CLOSED: `UnconfirmedKeepsDeferral` refuses the planted `roundAfter`. -/
theorem refutes : ¬ UnconfirmedKeepsDeferral roundAfter := fun h => by
  obtain ⟨-, -, -, -, h1, h2, h3, h4, h5, h6, h7, h8⟩ := fires
  obtain ⟨f, hf, hk⟩ := List.any_eq_true.mp h8
  exact h readAt 0 h1 h2 h3 h4 h5 h6 h7 f hf (by simpa using hk)

/-- The control on (a): the copy keeps the deferral and tells nobody. -/
theorem control_here :
    let out := Workflow.step before unknownRead
    (reviewerRow out.1).decision.deferred = (reviewerRow before).decision.deferred ∧ notices out.2 = [] := by
  decide +kernel

/-- The control: a read that answers `MERGEABLE` ends the deferral under both, and tells the owner once. -/
theorem control :
    (reviewerRow (step before mergeableRead).1).decision.deferred = default ∧
      notices (step before mergeableRead).2 = [NoticeReviewStuck] ∧
      (reviewerRow (Workflow.step before mergeableRead).1).decision.deferred = default ∧
      notices (Workflow.step before mergeableRead).2 = [NoticeReviewStuck] := by
  decide +kernel

/-- info: 'Workflow.Faults.ConflictArmStale.endRound_tells_nothing' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endRound_tells_nothing
/-- info: 'Workflow.Faults.ConflictArmStale.stuckRound_deferred' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuckRound_deferred
/-- info: 'Workflow.Faults.ConflictArmStale.roundOpens_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundOpens_other
/-- info: 'Workflow.Faults.ConflictArmStale.settleRound_stuck_other' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settleRound_stuck_other
/-- info: 'Workflow.Faults.ConflictArmStale.roundAfter_unconfirmed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms roundAfter_unconfirmed
/-- info: 'Workflow.Faults.ConflictArmStale.copy_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_keeps
/-- info: 'Workflow.Faults.ConflictArmStale.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ConflictArmStale.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ConflictArmStale.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here
/-- info: 'Workflow.Faults.ConflictArmStale.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.ConflictArmStale
