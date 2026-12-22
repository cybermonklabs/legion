import Cores.Workflow.Faults.ResetReruns

/-!
# ResetJoinsWaiting: a reset joins the merge's reruns to a task waiting for its join

The planted fault of `resetApproval` before S3's 095e77b9 (Go `core/workflow/approval.go`; its test
`TestAResetJoinsNoRerunsToATaskWaitingForItsJoin`, red at 59223002, green at 095e77b9): the reset of an approval that
reads yes runs the stale steps again (`rerunAgain`) wherever the task stands. A task that left its merge to wait for its
join (`rejoinAttester`, which clears its reruns and keeps the approval yes) and then takes a new commit on its own pull
request gains reruns, so once it is back at its merge it runs the same steps a second time, though the rejoin already
runs them again from its first attesting place (CHECK's S3OnMain finding of 2026-12-20 17:21Z, `joining_gains_reruns`,
and its ruling: as `resetOn`'s branch for an approval that already reads no requires). Task `a` implements (1), tests
(2), is reviewed (3) and merges (4) (`Faults/ResetReruns.lean`'s stepping).

- `fires`: task `a` waits for its join at place 2 with no reruns, its approval reading yes; a new commit that is no
  merge of main resets the approval, and the planted reset joins the stale steps to its reruns.
- `refutes`: the planted reset breaks `ResetRerun.ResetJoinsOnlyAtMerge`.
- `control`: the copy meets it (`ResetRerun.resetApproval_joins_only_at_merge`); `control_here`: on the same state the
  copy's `resetOn` resets the approval to no, joins no reruns and owes nothing.
- `control_atMerge`: where the approval reads yes and the task stands at its merge, the copy's reset still joins the
  stale steps to its reruns (`StaleGate.resetApproval_reruns`); `control_atMerge_here`: the same new commit to task `a`
  standing at its merge joins the reruns and owes the first, the tester's step at 2 (the Go test's control).
-/

namespace Workflow.Faults.ResetJoinsWaiting

open Workflow Workflow.ResetRerun Workflow.Faults.ResetReruns

/-- `resetApproval` before 095e77b9: the stale steps run again wherever the task stands; the reset clears the whole
approval, as the copy's does since c2101c3a. -/
def resetAnywhere (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool) : Stepping :=
  if !st.s.pullRequest.approval.yes then st
  else
    rerunAgain { st with s.pullRequest.approval := { yes := false, head := "" }, s.pullRequest.resetWhy := why } ti why
      stale newCommit

/-- Task `a` rejoined (`rejoinAttester`): at its first attesting place 2, waiting for its join, no reruns; its approval
still reads yes (the rejoin leaves the approval as it is). -/
def joining : Stepping :=
  let st := here true [] runs [] []
  { st with s.tasks := st.s.tasks.map fun t => { t with «at» := 2, wait := WaitJoin, reruns := [] } }

/-- The steps the new commit makes stale at task `a` waiting for its join, as `resetOn` reads them. -/
def joiningStale : List Int64 := stalePlaces joining.s (joining.s.tasks.getD 0 default) true

/-- The fault fires: task `a` waits for its join off its merge with no reruns and its approval reads yes; the new commit
resets the approval, and the planted reset, given the steps the new commit makes stale, joins them to the reruns of the
task still waiting for its join. -/
theorem fires :
    resetBy newCommit = some (newWorkWhy, true) ∧ (joining.s.tasks.getD 0 default).wait = WaitJoin ∧
    standing (joining.s.tasks.getD 0 default) ≠ Merging ∧ (joining.s.tasks.getD 0 default).reruns = [] ∧
    joining.s.pullRequest.approval.yes = true ∧
    ((resetAnywhere joining 0 newWorkWhy joiningStale true).s.tasks.getD 0 default).wait = WaitJoin ∧
    ((resetAnywhere joining 0 newWorkWhy joiningStale true).s.tasks.getD 0 default).reruns ≠ [] := by
  decide +kernel

/-- CLOSED: `ResetJoinsOnlyAtMerge` refuses a reset that joins reruns to a task off its merge. -/
theorem refutes : ¬ ResetJoinsOnlyAtMerge resetAnywhere := fun h => by
  obtain ⟨-, -, h1, h2, -, -, h3⟩ := fires
  rw [(h joining 0 newWorkWhy joiningStale true h1).1, h2] at h3
  exact h3 rfl

theorem control : ResetJoinsOnlyAtMerge Workflow.resetApproval := resetApproval_joins_only_at_merge

/-- The control on the same state: the copy's `resetOn` of the new commit resets the approval to no, and the task still
waiting for its join keeps no reruns; nothing is owed. -/
theorem control_here :
    ((Workflow.resetOn joining 0 newCommit).s.tasks.getD 0 default).wait = WaitJoin ∧
    ((Workflow.resetOn joining 0 newCommit).s.tasks.getD 0 default).reruns = [] ∧
    (Workflow.resetOn joining 0 newCommit).s.pullRequest.approval.yes = false ∧
    (Workflow.resetOn joining 0 newCommit).effects = joining.effects := by
  decide +kernel

/-- Where the approval reads yes and the task stands at its merge, the copy's reset joins the stale steps to its
reruns. -/
theorem control_atMerge (st : Stepping) (ti : Nat) (why : String) (stale : List Int64) (newCommit : Bool)
    (hti : ti < st.s.tasks.length) (hyes : st.s.pullRequest.approval.yes = true)
    (hstand : standing (st.s.tasks.getD ti default) = Merging) :
    ((Workflow.resetApproval st ti why stale newCommit).s.tasks.getD ti default).reruns =
      joinReruns (st.s.tasks.getD ti default) stale :=
  StaleGate.resetApproval_reruns hti hyes hstand

/-- Task `a` at its merge with no reruns, its approval reading yes. -/
def atMergeYes : Stepping := here true [] runs [] []

/-- The at-merge control (the Go test's control): the same new commit to task `a` standing at its merge resets the
approval to no, joins the stale steps to its reruns and owes the first, the tester's step at 2. -/
theorem control_atMerge_here :
    standing (atMergeYes.s.tasks.getD 0 default) = Merging ∧ (atMergeYes.s.tasks.getD 0 default).reruns = [] ∧
    ((Workflow.resetOn atMergeYes 0 newCommit).s.tasks.getD 0 default).reruns ≠ [] ∧
    OwesRerunAt (Workflow.resetOn atMergeYes 0 newCommit).effects "a" 2 ∧
    (Workflow.resetOn atMergeYes 0 newCommit).s.pullRequest.approval.yes = false := by
  decide +kernel

/-- info: 'Workflow.Faults.ResetJoinsWaiting.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ResetJoinsWaiting.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ResetJoinsWaiting.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ResetJoinsWaiting.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here
/--
info: 'Workflow.Faults.ResetJoinsWaiting.control_atMerge' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_atMerge
/--
info: 'Workflow.Faults.ResetJoinsWaiting.control_atMerge_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_atMerge_here

end Workflow.Faults.ResetJoinsWaiting
