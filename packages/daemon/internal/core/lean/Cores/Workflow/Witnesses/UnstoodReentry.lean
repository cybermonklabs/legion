import Cores.Workflow.UnstoodRules
import Cores.Workflow.ProgressClose

/-!
# The unstood wait of a task that implements: ClassifyUnstood's cases (INFRA-6532, t-g1-rhb)

The route ClassifyUnstood classified as a SHARED stall (`origin/infra-6532/classify-unstood-implementing` 2573b1d3, the
engine test `TestAnImplementingTaskAtItsGateWhoseOwnApprovalIsDecidedOver`): `z`, the one task of its plan, implements
and merges; its line is its implementer, a reviewer whose step attests it, and its merge. The reviewer's own approval at
`h1` ended the review round before the reviewer reported, so `z` waits for its attestation at its merge's gate, at its
review, place 2. A person's approval of `z`'s pull request at the same head was then written over the reviewer's row
(the engine's review handler): the row holds a person's approval and no completion (`route`). Each case below is read
on the core's step:

1. `route_reached`: `z`'s work does not stand (`WorkUnstood`), `z` implements, its review does not let it through
   (`ReviewLets` asks a report for a person's approval), and nothing is owed.
2. `settle_reenters`: the settle enters `z`'s review again: running at place 2 and waiting for nothing, its pass count
   unchanged, its reviewer's start owed at place 2, nothing owed to its implementer, and its reviewer's row holding the
   person's approval and no completion (`keepHeldApproval`'s `awaitsReport` case).
3. `reviewer_reports`: the reviewer's report at `h1` after the settle is taken and the person's approval decides it:
   `z` passes its review and stands at its merge, place 3, its merger's start owed, its reviewer's row completed and
   still holding the person's approval. Before the settle the same report is refused, `ATTESTATION_WAITING`
   (`report_refused_waiting`): it is the report the re-entered review gives.
4. `own_approval_again`: the reviewer's own approval at `h1` written over the row (the engine's write): the settle
   moves `z` on to its merge.
5. `merged`, the on-main trace: a person merges `z`'s pull request at `h1` outside Legion, and the same fact writes the
   person's approval over the row: its work is on main, so the settle takes it past its review check and moves it on,
   its merge taken, by the merged-task rule (LEGION 2026-12-17 22:52Z).
6. `control_reported`: the reviewer reported before its own approval, so the row is completed when the person's
   approval is written over it: `z`'s work stands, and the settle moves `z` on to its merge.

`nonReview_waits`: at a step that is no review, a task that implements and whose work does not stand waits on, moved
past no step that has not reported (LEGION 2026-12-20 02:06:49Z); the state is in `WorkNotStanding`.

The person's request for changes, ClassifyUnstood's fourth later event, is the engine's review handler's move (the
round sends `z` back to its implementer), which this core does not hold; the Go engine test covers it.

`waiting_rejoins` and `onMain_rejoins` are the half of the rule for a task that implements nothing: the settle rejoins
the attester `w`, off main and on main, whose row there is not written (M5).
-/

namespace Workflow.Witnesses.UnstoodReentry

open Workflow Workflow.SettleAttest

instance (s : State) (t : Task) : Decidable (Progress.Close.WorkUnstood s t) := by
  unfold Progress.Close.WorkUnstood; infer_instance
instance (s : State) : Decidable (Progress.Close.WorkNotStanding s) := by
  unfold Progress.Close.WorkNotStanding; infer_instance

/-! ## The route -/

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }

/-- The reviewer's step attests `z` itself. -/
def reviewStep : LineStep :=
  { (default : LineStep) with phase := Reviewing, role := Reviewer, claim := "r", attests := true }

def mergeStep : LineStep := { (default : LineStep) with phase := Merging, role := Merger, claim := "m" }

/-- `z` implements and merges, passed its implementation at `h1`, joined at `h1`, and waits for its attestation at its
merge's gate at its review, place 2; its own pull request is open at `h1`. -/
def zWaits : Task :=
  { (default : Task) with
    id := "z", line := [implStep, reviewStep, mergeStep], «at» := 2, state := TaskRunning, wait := WaitAttestation,
    passedHead := "h1", joinedHead := "h1", joinedInputs := [{ key := "head:z", head := "h1" }],
    pullState := PullRequestOpen, pullHead := "h1", readComparedKnown := true }

/-- The run of `z`'s review, entry 1. -/
def reviewRun : Run :=
  { (default : Run) with task := "z", place := 2, role := Reviewer, claim := "r", entry := 1, given := true,
                         phase := Reviewing }

def zPull : PullRequest :=
  { (default : PullRequest) with
    state := PullRequestOpen, head := "h1", repo := "o/r", number := 12, task := "z", mergeState := MergeStateClean }

/-- A person's approval of `z`'s pull request at `h1`. -/
def personsApproval : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionApproved, head := "h1", person := true }

/-- `z`'s reviewer's row: no report, the decision `d`. -/
def reviewRow (d : ReviewDecision) : Row :=
  { (default : Row) with task := "z", place := 2, role := Reviewer, decision := d }

/-- `z`'s own attestation of `h1` at its review, recorded with the review's run: the gate's attestation stands, and the
read of `z`'s head is answered (`joinedInputs`), so the gate waits for nothing but the move. -/
def zAttested : Attestation :=
  { (default : Attestation) with task := "z", attester := "z", position := 2, entry := 1, sourceHead := "h1",
                                 readHead := "h1", verdict := VerdictPass }

/-- The route's states: `z`'s reviewer's rows `rows`, its own pull request in the state `pull`. -/
def routeWith (rows : List Row) (pull : String := PullRequestOpen) : State :=
  { (default : State) with
    attests := true, runningAgentsKnown := true, generation := 3, pullRequest := zPull,
    tasks := [{ zWaits with pullState := pull }], runs := [reviewRun], evidence := [zAttested], rows }

/-- The route's state: the person's approval over the reviewer's row, no completion. -/
def route : State := routeWith [reviewRow personsApproval]

/-- The reviewer's report of its run at `h1`: the run the settle's re-entry owes, entry 2, or the first, entry 1. -/
def reviewerReport (entry : Int64) : Report :=
  { (default : Report) with
    key := s!"z-review-{entry}", claim := "r", role := Reviewer, task := "z", generation := 3, serving := 3, entry,
    commit := "h1", record := "z-review", body := "the review" }

/-- The state the settle leaves. -/
def settled : State := (settle route 300).1

/-! ## 1. The state is reached -/

/-- **Case 1.** `z`'s work does not stand (`WorkUnstood`): `z` waits ready for its attestation, its reviewer's row not
completed and holding a person's approval; it implements, its review does not let it through, and nothing is owed. It
waits at a review, so the state is outside `WorkNotStanding`, the configuration the settle leaves waiting. -/
theorem route_reached :
    Progress.Close.WorkUnstood route zWaits ∧ ¬ Progress.Close.WorkNotStanding route ∧ implements zWaits = true ∧
      WaitsReady route zWaits ∧ ¬ WorkStandsDoc route zWaits ∧ ¬ ReviewLets route zWaits ∧ route.owed = [] := by
  decide +kernel

/-! ## 2. The settle enters the review again -/

/-- **Case 2.** The settle enters `z`'s review again: running at place 2, waiting for nothing, its pass count
unchanged; its reviewer's start owed at place 2 and nothing owed to its implementer; its reviewer's row holding the
person's approval and no completion. -/
theorem settle_reenters :
    (settled.tasks.getD 0 default).state = TaskRunning ∧ (settled.tasks.getD 0 default).«at» = 2 ∧
      (settled.tasks.getD 0 default).wait = "" ∧ (settled.tasks.getD 0 default).pass = 0 ∧
      settled.owed.any (fun o => o.task == "z" && o.place == 2 && o.role == Reviewer) = true ∧
      settled.owed.any (fun o => o.role == Implementer) = false ∧
      (rowAt settled.rows "z" 2 Reviewer).decision = personsApproval ∧
      (rowAt settled.rows "z" 2 Reviewer).completed = 0 := by
  decide +kernel

/-! ## 3. The reviewer reports, and the person's approval decides it -/

/-- The report after the settle. -/
def reported : State × List Effect := report settled 301 (reviewerReport 2)

/-- **Case 3, and the person's approval decides the re-entered report.** The reviewer's report at `h1` after the settle
is taken: no refusal; `z` passes its review and stands at its merge, place 3, its merger's start owed; its reviewer's
row completed and still holding the person's approval, so it is that approval that let the round through. -/
theorem reviewer_reports :
    reported.2.any (fun f => f.kind == EffectRefuse) = false ∧
      (reported.1.tasks.getD 0 default).«at» = 3 ∧ (reported.1.tasks.getD 0 default).wait = "" ∧
      reported.1.owed.any (fun o => o.task == "z" && o.place == 3 && o.role == Merger) = true ∧
      (rowAt reported.1.rows "z" 2 Reviewer).completed ≠ 0 ∧
      (rowAt reported.1.rows "z" 2 Reviewer).decision = personsApproval := by
  decide +kernel

/-- Before the settle, `z` waits for its attestation and the same report is refused, `ATTESTATION_WAITING`. -/
theorem report_refused_waiting :
    (report route 301 (reviewerReport 1)).2.any
      (fun f => f.kind == EffectRefuse && f.refuse.code == "ATTESTATION_WAITING") = true ∧
      ((report route 301 (reviewerReport 1)).1.tasks.getD 0 default).wait = WaitAttestation := by
  decide +kernel

/-! ## 4. The reviewer's own approval again -/

/-- The reviewer's own approval at `h1` written over the row. -/
def ownAgain : State := routeWith [reviewRow { personsApproval with person := false }]

/-- **Case 4.** The settle moves `z` on: it passes its review and stands at its merge, place 3. -/
theorem own_approval_again :
    ((settle ownAgain 300).1.tasks.getD 0 default).«at» = 3 ∧
      ((settle ownAgain 300).1.tasks.getD 0 default).wait ≠ WaitAttestation := by
  decide +kernel

/-! ## 5. A person merges `z`'s pull request: the on-main trace -/

/-- A person merged `z`'s own pull request at `h1` outside Legion, and the fact that brought the merge also wrote the
person's approval over the reviewer's row: the loader holds it merged, the row unstood. -/
def mergedRoute : State := routeWith [reviewRow personsApproval] PullRequestMerged

/-- **Case 5, the on-main trace.** `z` waits at its review, which has not reported, its own pull request merged: its
work does not stand. It moves on by the merged-task rule (LEGION 2026-12-17 22:52Z: a task whose own pull request merged
moves on, the merge being the outcome), past its review check: its merge is taken and it stands verifying at its merge,
place 3. LEGION's rule of 2026-12-19 20:38:36Z, as he read it at 2026-12-20 02:06:49Z, moves no task past a step that
has not reported on the unstood fall-through alone; this move is the merge's. Kept waiting, `z` would have no next move
(`Faults.UnstoodWaits.refutes_mainWait`). -/
theorem merged :
    onMain (mergedRoute.tasks.getD 0 default) = true ∧ Progress.Close.WorkUnstood mergedRoute zWaits ∧
      ((settle mergedRoute 300).1.tasks.getD 0 default).«at» = 3 ∧
      ((settle mergedRoute 300).1.tasks.getD 0 default).state = TaskVerifying := by
  decide +kernel

/-! ## 6. The control: the reviewer reported first -/

/-- The reviewer reported at `h1` before its own approval; the person's approval is written over the completed row. -/
def reportedFirst : State :=
  routeWith [{ reviewRow personsApproval with completed := 250, commit := "h1", record := "z-review" }]

/-- **Case 6, the control.** The row is completed, so `z`'s work stands, and the settle moves `z` on to its merge, as
before the rule. -/
theorem control_reported :
    ¬ Progress.Close.WorkUnstood reportedFirst zWaits ∧
      ((settle reportedFirst 300).1.tasks.getD 0 default).«at» = 3 := by
  decide +kernel

/-! ## At a step that is no review -/

/-- `z`'s line with its tester's step, attesting, where its review stood. -/
def zAtTest : Task :=
  { zWaits with line := [implStep, { (default : LineStep) with phase := Testing, role := Tester, claim := "t",
                                                               attests := true }, mergeStep] }

/-- `z` waits for its attestation at its test, place 2, whose row is not written. -/
def atTest : State :=
  { route with tasks := [zAtTest], rows := [],
               runs := [{ reviewRun with role := Tester, claim := "t", phase := Testing }] }

/-- **At a step that is no review `z` waits on** (LEGION 2026-12-20 02:06:49Z): the state is in `WorkNotStanding`, and
the settle leaves `z` waiting for its attestation at place 2, its pass count unchanged. -/
theorem nonReview_waits :
    Progress.Close.WorkNotStanding atTest ∧
      ((settle atTest 300).1.tasks.getD 0 default).wait = WaitAttestation ∧
      ((settle atTest 300).1.tasks.getD 0 default).«at» = 2 ∧
      ((settle atTest 300).1.tasks.getD 0 default).pass = 0 := by
  decide +kernel

/-! ## The half of the rule for a task that implements nothing -/

/-- Task `a` implements and is done at `ha`. -/
def doneImpl : Task :=
  { (default : Task) with id := "a", line := [implStep], «at» := 1, state := TaskDone, passedHead := "ha",
                          joinedHead := "ha" }

def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }

/-- The attester `w` implements nothing, needs `a`, and waits for its attestation at its test, place 1, whose row is
not written; its own pull request is in the state `pull`. -/
def testWaits (pull : String) : Task :=
  { (default : Task) with
    id := "w", line := [testStep, mergeStep], «at» := 1, state := TaskRunning, wait := WaitAttestation, needs := ["a"],
    pullState := pull, pullHead := "hw" }

def waitingState (pull : String) : State :=
  { (default : State) with attests := true, runningAgentsKnown := true, tasks := [doneImpl, testWaits pull] }

/-- Off main, the settle rejoins `w`: running at its test and waiting for the join of its next attempt (M5), its join
asked. -/
theorem waiting_rejoins :
    ¬ WorkStandsDoc (waitingState "") (testWaits "") ∧
      ((settle (waitingState "") 300).1.tasks.getD 1 default).wait = WaitJoin ∧
      ((settle (waitingState "") 300).1.tasks.getD 1 default).pass = 1 ∧
      (settle (waitingState "") 300).2.any (fun f => f.kind == EffectJoin && f.join.task == "w") = true := by
  decide +kernel

/-- On main, by its own merged pull request, the settle rejoins `w` too. -/
theorem onMain_rejoins :
    onMain (testWaits PullRequestMerged) = true ∧
      ((settle (waitingState PullRequestMerged) 300).1.tasks.getD 1 default).wait = WaitJoin ∧
      (settle (waitingState PullRequestMerged) 300).2.any (fun f => f.kind == EffectJoin && f.join.task == "w") =
        true := by
  decide +kernel

/-- info: 'Workflow.Witnesses.UnstoodReentry.route_reached' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms route_reached
/-- info: 'Workflow.Witnesses.UnstoodReentry.settle_reenters' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms settle_reenters
/-- info: 'Workflow.Witnesses.UnstoodReentry.reviewer_reports' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewer_reports
/--
info: 'Workflow.Witnesses.UnstoodReentry.report_refused_waiting' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms report_refused_waiting
/--
info: 'Workflow.Witnesses.UnstoodReentry.own_approval_again' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms own_approval_again
/-- info: 'Workflow.Witnesses.UnstoodReentry.merged' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms merged
/-- info: 'Workflow.Witnesses.UnstoodReentry.control_reported' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_reported
/-- info: 'Workflow.Witnesses.UnstoodReentry.nonReview_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms nonReview_waits
/-- info: 'Workflow.Witnesses.UnstoodReentry.waiting_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms waiting_rejoins
/-- info: 'Workflow.Witnesses.UnstoodReentry.onMain_rejoins' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms onMain_rejoins

end Workflow.Witnesses.UnstoodReentry
