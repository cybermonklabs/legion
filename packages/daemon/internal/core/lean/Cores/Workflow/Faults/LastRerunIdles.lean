import Cores.Workflow.Faults.ResetReruns

/-!
# LastRerunIdles: the last rerun's pass leaves a merge already made untaken

The planted fault of `rerunPassed` before CoreDeletions-2's bc1627a4 (kept at 1d26d7c0; Go `core/workflow/approval.go`
`rerunPassed`, lines 224-247 at 1d26d7c0; tested by `TestTheLastRerunsPassTakesAMergeAlreadyMade`,
`approval_reset_rerun_test.go`, whose red `red-s3-takemerge2` answers its first case with `[end_step]` alone): the pass of
a stale step at the merge always owes the next stale step and tells the merger, so where the last rerun passes after the
task's own pull request was merged by hand, nothing takes that merge, which the move into the merge ran before (CHECK's
stall of 2026-12-20 22:09Z). Task `a` implements (1), tests (2), is reviewed (3) and merges (4); it stands at its merge,
the tester's step at 2 running again on entry 2, the approval reset by a new commit and the merger told to hold.

- `fires`: on (a)'s state, the pull request merged by hand while the tester's rerun ran (`tookByHand`), the old pass of
  that rerun leaves `a` idle at its merge, owing no rerun, its merge made: its only effect the run's end, nothing owed or
  held.
- `refutes`: the old pass breaks `LastRerunTakes`: after the last rerun's pass of a task whose own pull request merged
  to main, with no close held, at a step of its line, a `take_merge` is emitted and the task, verifying, leaves its
  merge.
- `control`: the copy meets it (`rerunPassed_last_takes`); `control_here`: on (a)'s state the copy ends the run and takes
  the merge, `a` verifying.
- `control_open` (case (b)): the pull request still open, the approval reading yes: the merger is told it may merge,
  nothing taken. `control_stale` (case (c)): the reviewer's step at 3 still stale: its start is owed, nothing taken.
  The leancopy test `TestStepAgreesWithLean` runs (b) and (c) through Go and the copy.
-/

namespace Workflow.Faults.LastRerunIdles

open Workflow Workflow.Faults.ResetReruns
open Workflow.Rows.Fixtures (run)

/-- The copy's `rerunPassed` before bc1627a4: the next stale step is owed and the merger told, at every pass (the start
told why the task's reruns are owed, `Task.rerunWhy`, as `oweRerun` tells it since 08819779). -/
def rerunPassedOld (st : Stepping) (ti : Nat) (place : Int64) (worked : StepRecord) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  if t.reruns.head? != some place then return st
  let t := { t with reruns := t.reruns.drop 1 }
  let st := { st with s.tasks := putTask st.s.tasks ti t }
  let st := forgetRunningAgent st t.id
  let st := (emit st { (default : Effect) with kind := EffectEndStep, step := { worked with result := ResultPassed } }).2
  return tellMerger (oweRerun st ti) ti

/-- bc1627a4: after the last rerun's pass of a task whose own pull request merged to main, with no close held, at a step
of its line, a `take_merge` is emitted and the task, verifying, leaves its merge. -/
def LastRerunTakes (pass : Stepping → Nat → Int64 → StepRecord → Stepping) : Prop :=
  ∀ st ti place w, (st.s.tasks.getD ti default).reruns = [place] →
    onMainByOwnPullRequest (st.s.tasks.getD ti default) = true → st.s.closeHeld = false →
    (stepAt (st.s.tasks.getD ti default) (st.s.tasks.getD ti default).«at»).2 = true →
    (∃ f ∈ (pass st ti place w).effects, f.kind = EffectTakeMerge) ∧
      ∃ u ∈ (pass st ti place w).s.tasks, u.id = (st.s.tasks.getD ti default).id ∧ u.state = TaskVerifying

/-- The take of a merge emits its `take_merge`. -/
theorem takeMerge_emits (st : Stepping) (t : Task) (step : LineStep) (claim : String) (n : Notice) :
    ∃ f ∈ (takeMerge st t step claim n).effects, f.kind = EffectTakeMerge := by
  unfold takeMerge
  simp only [Id.run_bind, Id.run_pure]
  repeat' split
  exact ⟨_, List.mem_append_right _ (List.mem_singleton_self _), rfl⟩

theorem rerunPassed_last_takes : LastRerunTakes rerunPassed := by
  intro st ti place w hr hon hch hok
  have hh : ¬ ((st.s.tasks.getD ti default).reruns.head? != some place) = true := by rw [hr]; simp
  have hlt := Rows.rerunPassed_lt hh
  have hc : (Rows.rerunEnded st ti w).s.closeHeld = st.s.closeHeld := by
    unfold Rows.rerunEnded forgetRunningAgent
    repeat' split
    all_goals rfl
  have ht : Rows.rerunTakes st ti w = true := by
    have h1 : (stepAt (Rows.passedRerun st ti) (Rows.passedRerun st ti).«at»).2 = true := hok
    have h2 : onMainByOwnPullRequest (Rows.passedRerun st ti) = true := hon
    have h3 : (Rows.passedRerun st ti).reruns = [] := by
      show (st.s.tasks.getD ti default).reruns.drop 1 = []
      rw [hr]; rfl
    unfold Rows.rerunTakes takesMergeNow takesMergeAtMove
    rw [h1, h2, hc, hch, h3]
    rfl
  rw [Rows.rerunPassed_eq, if_neg hh, if_pos ht]
  refine ⟨takeMerge_emits _ _ _ _ _, ?_⟩
  have hl : ti < (Rows.rerunEnded st ti w).s.tasks.length := by
    rw [Rows.rerunEnded_tasks]; simp only [putTask, List.length_set]; exact hlt
  have hget : (putTask st.s.tasks ti (Rows.passedRerun st ti)).getD ti default = Rows.passedRerun st ti := by
    simp [putTask, List.getD_eq_getElem?_getD, hlt]
  obtain ⟨hk, -⟩ := Rows.taskIndex_found_id hl
  rw [Rows.rerunEnded_tasks, hget] at hk
  rw [Rows.takeMerge_tasks, Rows.rerunEnded_tasks, putTask]
  exact ⟨_, List.mem_set hk _, rfl, rfl⟩

/-- The pull request merged by hand, the task's own pull request with it. -/
def byHand (st : Stepping) : Stepping :=
  { st with
    s.pullRequest := { st.s.pullRequest with state := PullRequestMerged, repo := "o/r", number := 7 }
    s.tasks := st.s.tasks.map fun t => { t with pullState := PullRequestMerged, pullRepo := "o/r", pullNumber := 7 } }

/-- The runs: the first pass's, and the tester's rerun on entry 2. -/
def rerunRuns : List Run := runs ++ [run "a" 2 Tester 2]

/-- Task `a` at its merge, its stale steps `reruns`, the tester's rerun in flight, the approval `yes`, reset by a new
commit, the merger told to hold at `h2`. -/
def atMerge (yes : Bool) (reruns : List Int64) : Stepping :=
  let st := here yes reruns rerunRuns [] []
  { st with s.pullRequest := { st.s.pullRequest with resetWhy := newWorkWhy, mergerTold := "hold@h2" } }

/-- (a): the pull request merged by hand while the tester's rerun ran. -/
def tookByHand : Stepping := byHand (atMerge false [2])

/-- (b): the pull request still open, the approval reading yes. -/
def stillOpen : Stepping := atMerge true [2]

/-- (c): the pull request merged by hand, the reviewer's step at 3 still stale. -/
def reviewerStale : Stepping := byHand (atMerge false [2, 3])

/-- The tester's rerun at 2, entry 2. -/
def worked : StepRecord :=
  { (default : StepRecord) with task := "a", place := 2, role := Tester, claim := "LEG-7/" ++ Tester, entry := 2 }

/-- The fault fires: on (a), the last rerun's pass of a task whose own pull request merged to main leaves it idle at its
merge, owing no rerun: its only effect the run's end, nothing owed or held. -/
theorem fires :
    (tookByHand.s.tasks.getD 0 default).reruns = [2] ∧
    onMainByOwnPullRequest (tookByHand.s.tasks.getD 0 default) = true ∧ tookByHand.s.closeHeld = false ∧
    (stepAt (tookByHand.s.tasks.getD 0 default) (tookByHand.s.tasks.getD 0 default).«at»).2 = true ∧
    (rerunPassedOld tookByHand 0 2 worked).effects.map (·.kind) = [EffectEndStep] ∧
    (rerunPassedOld tookByHand 0 2 worked).s.tasks.map (fun t => (t.id, t.«at», t.state, t.reruns)) =
      [("a", 4, TaskRunning, [])] ∧
    (rerunPassedOld tookByHand 0 2 worked).s.owed = [] ∧
    (rerunPassedOld tookByHand 0 2 worked).s.agentWaiters = [] := by
  decide +kernel

/-- CLOSED: `LastRerunTakes` refuses the old pass. -/
theorem refutes : ¬ LastRerunTakes rerunPassedOld := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, -⟩ := fires
  obtain ⟨⟨f, hf, hk⟩, -⟩ := h tookByHand 0 2 worked h1 h2 h3 h4
  have hm : f.kind ∈ (rerunPassedOld tookByHand 0 2 worked).effects.map (·.kind) := List.mem_map_of_mem hf
  rw [h5, hk] at hm
  exact absurd hm (by decide)

/-- The control: the copy's last rerun's pass takes the merge already made. -/
theorem control : LastRerunTakes rerunPassed := rerunPassed_last_takes

/-- The control on (a): the copy ends the run and takes the merge, `a` verifying. -/
theorem control_here :
    (rerunPassed tookByHand 0 2 worked).effects.map (·.kind) = [EffectEndStep, EffectTakeMerge] ∧
    (rerunPassed tookByHand 0 2 worked).s.tasks.map (fun t => (t.id, t.state, t.reruns)) =
      [("a", TaskVerifying, [])] := by
  decide +kernel

/-- (b): the pull request still open: the merger is told it may merge, nothing taken, `a` running at its merge. -/
theorem control_open :
    (rerunPassed stillOpen 0 2 worked).effects.any (·.kind == EffectTakeMerge) = false ∧
    (rerunPassed stillOpen 0 2 worked).effects.any
      (fun f => f.kind == EffectRoleMessage && f.message.to == "LEG-7/" ++ Merger) = true ∧
    ((rerunPassed stillOpen 0 2 worked).s.tasks.getD 0 default).state = TaskRunning := by
  decide +kernel

/-- (c): the reviewer's step still stale: its start at 3 is owed, nothing taken, `a` running at its merge. -/
theorem control_stale :
    (rerunPassed reviewerStale 0 2 worked).effects.any (·.kind == EffectTakeMerge) = false ∧
    (rerunPassed reviewerStale 0 2 worked).effects.any
      (fun f => f.kind == EffectOweTask && f.owe.place == 3 && f.owe.role == Reviewer) = true ∧
    ((rerunPassed reviewerStale 0 2 worked).s.tasks.getD 0 default).state = TaskRunning := by
  decide +kernel

/-- info: 'Workflow.Faults.LastRerunIdles.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.LastRerunIdles.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.LastRerunIdles.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.LastRerunIdles.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here
/-- info: 'Workflow.Faults.LastRerunIdles.control_open' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_open
/-- info: 'Workflow.Faults.LastRerunIdles.control_stale' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_stale

end Workflow.Faults.LastRerunIdles
