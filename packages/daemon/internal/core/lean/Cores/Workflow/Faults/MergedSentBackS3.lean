import Cores.Workflow.MergedNeverBackStep
import Cores.Workflow.Witnesses.Round

/-!
# MergedSentBackS3: three S3 paths that sent merged work back, refuted by the guarantee

S3's copy as it was merged onto S1 (INFRA-6532, 2026-12-18) had three paths that took no account of work on main.
`S3Sheet.MergedWalk` found them when it carried S1's walk over the merged copy, and LEGION's rules already decided each
one. Each plant is `Workflow.step` except at one input, where it answers as that copy did. The answer is the copy's own
answer on the input's not-on-main twin, with the merge written back into it: the same trick as `MergedSentBack`.

- `reviewReturns` (`reviewOn` at the merge): task `a` stands at its merge, its own pull request merged to main, and its
  approval reads yes. The review App requests changes after the round. The plant returns `a` to its implementation
  step (place 1) and counts the return. The fixed copy tells the reviewer that the failure is main's (LEGION
  2026-12-18 07:39Z, S3 rule 1: a request for changes on work already on main passes the step; 15:32Z). Since c2101c3a
  the copy's `reviewOn` has no branch for a review outside a round, and `roundEvent` refuses such a review whatever the
  merge (`Faults/ReviewOutsideRoundDecides.lean`): the plant's answer is that deleted branch's return on the twin
  (`oldReviewReturn`), and the copy keeps `a` at its merge on the twin too.
- `rerunReturns` (`report` at a rerun): task `a` stands at its merge, its own pull request merged to main, and its tester
  (place 2) runs again in place there. The tester fails. The plant returns `a` to place 1 and counts the return. The fixed
  copy passes the rerun (`rerunPassed`, LEGION 15:32Z (b): "its step passes" at a rerun means that run passes).
- `roundMoves` (`roundEvent`, the round after a pull request's event): task `a` passed, stands at its review, its own pull
  request merged to main, and issue `LEG-8` waits beneath it. A change of the pull request settles the approved round.
  The plant moves `a` into its merge, where it is held for its children: its pass is gone. The fixed copy moves nothing,
  as S1's `pullRequestEvent` does (LEGION 2026-12-17 22:52Z: no step changes such a task except to close it).

Each input meets the one contract the statement reads (`Rows.Contract`). Each `fires` theorem is the control that the
plant's answer sends `a` back. Each `twin_` theorem is the control that the copy still returns or moves the task on the
not-on-main twin, so the fix reads only the merge. Each `copy_` theorem is the control that the copy keeps `a` on the
merged input, so the plant differs from the copy. `control` is the copy meeting the guarantee over every event
(`step_merged_never_back`).
-/

namespace Workflow.Faults.MergedSentBackS3

open Workflow Workflow.MergedNeverBack Workflow.Rows.Fixtures Workflow.Witnesses.Round

/-- The control: the copy meets the guarantee over every event. -/
theorem control : StepMergedNeverBack Workflow.step := step_merged_never_back

/-- `s` with every task's own pull request in state `ps`. -/
def pulled (s : State) (ps : String) : State := { s with tasks := s.tasks.map fun t => { t with pullState := ps } }

/-- `out` with every task's own pull request merged to main: the merge written back into a twin's answer. -/
def merged (out : State × List Effect) : State × List Effect :=
  ({ out.1 with tasks := out.1.tasks.map fun t => { t with pullState := PullRequestMerged } }, out.2)

/-! ## The review event at the merge -/

/-- Task `a` at its merge (3), its own pull request in state `ps`, its approval reading yes. -/
def atMergeOf (ps : String) : State := pulled (atMerge (approval true)) ps

/-- The review App requests changes on `acme/app#7` at `h2`, after the round. -/
def reviewEv : Event := reviewEvent (appReview DecisionChangesRequested 1) MergeStateClean

theorem review_contract : Rows.Contract (atMergeOf PullRequestMerged) := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

/-- 896d456b's answer to a request for changes after the round at the merge, through its `reviewOn`'s branch for a
review outside a round, which c2101c3a deleted: the review consumed, the approval reset, the reruns cleared, and the
task returned from its merge as its merger's run fails; then the round's settle (`roundAfter`), as its `roundEvent` ran
it. The rest is the copy's functions at c2101c3a. -/
def oldReviewReturn (s : State) (at_ : Core.Time) (p : PullRequestEvent) : State × List Effect :=
  let ti := (taskIndex s.tasks p.task).1
  let t := s.tasks.getD ti default
  let rv := p.review
  let st : Stepping := { s, effects := [], «at» := at_ }
  let st := { st with s.pullRequest := seenBy st.s.pullRequest rv }
  let st := startApproval st default rv
  let merger := (entryRun st.s.runs t.id t.«at» Merger).1
  let st := clearReruns st ti
  let st := returnWork st ti 0 default rv.body default
    { (default : StepRecord) with task := t.id, place := t.«at», role := Merger, claim := merger.claim,
                                  entry := merger.entry }
  let st := roundAfter st ti byOtherReview
  (st.s, st.effects)

/-- 896d456b's answer on the not-on-main twin, the merge written back. -/
def reviewOut : State × List Effect := merged (oldReviewReturn (atMergeOf PullRequestOpen) 300 reviewEv.pullRequest)

def reviewReturns (s : State) (e : Event) : State × List Effect :=
  if s = atMergeOf PullRequestMerged ∧ e = reviewEv then reviewOut else step s e

theorem review_at : reviewReturns (atMergeOf PullRequestMerged) reviewEv = reviewOut := by
  simp only [reviewReturns, and_self, ↓reduceIte]

/-- The twin: on work not on main the 896d456b branch returns `a` to place 1, its count of returns 1; since c2101c3a the
copy keeps `a` at its merge there too, a review outside a round changing nothing. Restated for c2101c3a (old form: the
copy's own answer on the twin, `step (atMergeOf PullRequestOpen) reviewEv`, at place 1 with its count of returns 1;
c2101c3a's `roundEvent` refuses that review, the planted fault `Faults/ReviewOutsideRoundDecides.lean`). -/
theorem twin_review :
    ((oldReviewReturn (atMergeOf PullRequestOpen) 300 reviewEv.pullRequest).1.tasks.getD 0 default).«at» = 1 ∧
    ((oldReviewReturn (atMergeOf PullRequestOpen) 300 reviewEv.pullRequest).1.tasks.getD 0 default).pass = 1 ∧
    ((step (atMergeOf PullRequestOpen) reviewEv).1.tasks.getD 0 default).«at» = 3 ∧
    ((step (atMergeOf PullRequestOpen) reviewEv).1.tasks.getD 0 default).pass = 0 := by
  decide +kernel

/-- The plant fires: it sends `a`, merged to main, back to place 1, its count of returns 1. -/
theorem review_fires :
    onMainByOwnPullRequest ((atMergeOf PullRequestMerged).tasks.getD 0 default) = true ∧
    (reviewOut.1.tasks.getD 0 default).«at» = 1 ∧ (reviewOut.1.tasks.getD 0 default).pass = 1 ∧
    ¬ NoneSentBack (atMergeOf PullRequestMerged) reviewOut := by
  decide +kernel

/-- The copy keeps `a` at its merge, its count of returns 0. -/
theorem copy_review :
    NoneSentBack (atMergeOf PullRequestMerged) (step (atMergeOf PullRequestMerged) reviewEv) ∧
    ((step (atMergeOf PullRequestMerged) reviewEv).1.tasks.getD 0 default).«at» = 3 ∧
    ((step (atMergeOf PullRequestMerged) reviewEv).1.tasks.getD 0 default).pass = 0 := by
  decide +kernel

theorem review_refuted : ¬ StepMergedNeverBack reviewReturns := by
  intro h
  have hn := (h _ reviewEv review_contract).1
  rw [review_at] at hn
  exact review_fires.2.2.2 hn

/-! ## The fail of a rerun at the merge -/

/-- Implement (1), test (2), review (3), merge (4). -/
def rerunLine : List LineStep := [implementer, tester, reviewer, merger]

/-- Task `a` at its merge (4), its tester (2) owed again and entered there, its own pull request in state `ps`. -/
def rerunOf (ps : String) : State :=
  { issue [{ task "a" rerunLine 4 with reruns := [2], pullState := ps }]
      [run "a" 1 Implementer 1, run "a" 2 Tester 1, run "a" 3 Reviewer 1, run "a" 4 Merger 1] with
    pullRequest := pull "h2" MergeStateClean }

/-- The tester's failing report of its rerun, entry 1. -/
def rerunEv : Event :=
  { (default : Event) with kind := EventReport, «at» := 300,
                           report := { reportOf "k1" Tester "a" 1 VerdictFail "fails" with body := "x" } }

theorem rerun_contract : Rows.Contract (rerunOf PullRequestMerged) := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

def rerunOut : State × List Effect := merged (step (rerunOf PullRequestOpen) rerunEv)

def rerunReturns (s : State) (e : Event) : State × List Effect :=
  if s = rerunOf PullRequestMerged ∧ e = rerunEv then rerunOut else step s e

theorem rerun_at : rerunReturns (rerunOf PullRequestMerged) rerunEv = rerunOut := by
  simp only [rerunReturns, and_self, ↓reduceIte]

/-- The twin: on work not on main the rerun's fail returns `a` to place 1, its count of returns 1, its reruns left. -/
theorem twin_rerun :
    ((step (rerunOf PullRequestOpen) rerunEv).1.tasks.getD 0 default).«at» = 1 ∧
    ((step (rerunOf PullRequestOpen) rerunEv).1.tasks.getD 0 default).pass = 1 ∧
    ((step (rerunOf PullRequestOpen) rerunEv).1.tasks.getD 0 default).reruns = [] := by
  decide +kernel

/-- The plant fires: it sends `a`, merged to main, back to place 1, its count of returns 1. -/
theorem rerun_fires :
    onMainByOwnPullRequest ((rerunOf PullRequestMerged).tasks.getD 0 default) = true ∧
    (rerunOut.1.tasks.getD 0 default).«at» = 1 ∧ (rerunOut.1.tasks.getD 0 default).pass = 1 ∧
    ¬ NoneSentBack (rerunOf PullRequestMerged) rerunOut := by
  decide +kernel

/-- The copy passes the rerun: `a` stays at its merge, no rerun owed, its count of returns 0. -/
theorem copy_rerun :
    NoneSentBack (rerunOf PullRequestMerged) (step (rerunOf PullRequestMerged) rerunEv) ∧
    ((step (rerunOf PullRequestMerged) rerunEv).1.tasks.getD 0 default).«at» = 4 ∧
    ((step (rerunOf PullRequestMerged) rerunEv).1.tasks.getD 0 default).pass = 0 ∧
    ((step (rerunOf PullRequestMerged) rerunEv).1.tasks.getD 0 default).reruns = [] := by
  decide +kernel

theorem rerun_refuted : ¬ StepMergedNeverBack rerunReturns := by
  intro h
  have hn := (h _ rerunEv rerun_contract).1
  rw [rerun_at] at hn
  exact rerun_fires.2.2.2 hn

/-! ## The round after a pull request's event, of a passed task -/

/-- Task `a` passed at its review (2), its review step's decision approving `h2`, its own pull request in state `ps`,
issue `LEG-8` beneath it. -/
def passedOf (ps : String) : State :=
  let s := withRow (at_ 2 1 MergeStateClean) { (default : ReviewDecision) with state := DecisionApproved, head := "h2" }
  { s with tasks := [{ task "a" line 2 with state := TaskPassed, pullState := ps }], beneath := ["LEG-8"] }

/-- A change of `acme/app#7`, at `h2`. -/
def changeEv : Event :=
  NewPullRequest 300 { (default : PullRequestEvent) with task := "a", pullRequest := pull "h2" MergeStateClean,
                                                         cause := "edited" }

theorem round_contract : Rows.Contract (passedOf PullRequestMerged) := by
  unfold Rows.Contract Rows.ImplementsAtSteps
  decide +kernel

def roundOut : State × List Effect := merged (step (passedOf PullRequestOpen) changeEv)

def roundMoves (s : State) (e : Event) : State × List Effect :=
  if s = passedOf PullRequestMerged ∧ e = changeEv then roundOut else step s e

theorem round_at : roundMoves (passedOf PullRequestMerged) changeEv = roundOut := by
  simp only [roundMoves, and_self, ↓reduceIte]

/-- The twin: on work not on main the approved round moves `a` into its merge (3), held for its children. -/
theorem twin_round :
    ((step (passedOf PullRequestOpen) changeEv).1.tasks.getD 0 default).«at» = 3 ∧
    ((step (passedOf PullRequestOpen) changeEv).1.tasks.getD 0 default).state = TaskHeldForChildren := by
  decide +kernel

/-- The plant fires: `a`, passed and merged to main, loses its pass. -/
theorem round_fires :
    onMainByOwnPullRequest ((passedOf PullRequestMerged).tasks.getD 0 default) = true ∧
    stepsPassed ((passedOf PullRequestMerged).tasks.getD 0 default) = true ∧
    stepsPassed (roundOut.1.tasks.getD 0 default) = false ∧
    ¬ NoneSentBack (passedOf PullRequestMerged) roundOut := by
  decide +kernel

/-- The copy moves nothing: `a` stays passed at its review. -/
theorem copy_round :
    NoneSentBack (passedOf PullRequestMerged) (step (passedOf PullRequestMerged) changeEv) ∧
    ((step (passedOf PullRequestMerged) changeEv).1.tasks.getD 0 default).«at» = 2 ∧
    ((step (passedOf PullRequestMerged) changeEv).1.tasks.getD 0 default).state = TaskPassed := by
  decide +kernel

theorem round_refuted : ¬ StepMergedNeverBack roundMoves := by
  intro h
  have hn := (h _ changeEv round_contract).1
  rw [round_at] at hn
  exact round_fires.2.2.2 hn

/-- info: 'Workflow.Faults.MergedSentBackS3.review_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms review_refuted
/-- info: 'Workflow.Faults.MergedSentBackS3.twin_review' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms twin_review
/-- info: 'Workflow.Faults.MergedSentBackS3.copy_review' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_review
/-- info: 'Workflow.Faults.MergedSentBackS3.rerun_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_refuted
/-- info: 'Workflow.Faults.MergedSentBackS3.twin_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms twin_rerun
/-- info: 'Workflow.Faults.MergedSentBackS3.copy_rerun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_rerun
/-- info: 'Workflow.Faults.MergedSentBackS3.round_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms round_refuted
/-- info: 'Workflow.Faults.MergedSentBackS3.twin_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms twin_round
/-- info: 'Workflow.Faults.MergedSentBackS3.copy_round' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_round
/-- info: 'Workflow.Faults.MergedSentBackS3.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control

end Workflow.Faults.MergedSentBackS3
