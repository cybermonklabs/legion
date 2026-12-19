import Cores.Workflow.MergeKept
import Cores.Workflow.Witnesses.Round

/-!
# RoundTakeThrough: an entry at the merge takes a merge already made while a rerun is owed

The entry before LEGION's decision of 2026-12-18 16:27Z ((b)): `enterReady` takes a merge already made at a merge step
whenever the state lets a move take it (`takesMergeAtMove`), without reading the task's reruns. A task at its merge
whose own pull request was merged by hand, its review step (2) owed again: the start of its merge step enters the merge,
the planted entry takes it, and the task is verifying with its rerun still owed: the stale step never runs again.

- `refutes`: `EntryKeepsMerge` refuses this entry.
- `control`: the copy meets it (`enterReady_keeps_merge`); `control_here` reads it on the same entry: task `a` stays at
  its merge.
- `takes_once_passed` and `main_rerun_passes` witness the rest of decision (b) on the whole step: once the owed rerun
  passed, the next start of the merge takes the merge already made; and at a rerun on work already on main, a request
  for changes passes the run as main's (R7), and the merger is told to hold while the approval reads no (A8).
-/

namespace Workflow.Faults.RoundTakeThrough

open Workflow Workflow.MergeKept Workflow.Witnesses.Round

/-- The copy's `takesMergeNow` before 16:27Z: the state's test only. -/
def takesMergeThrough (s : State) (_ : Task) : Bool := takesMergeAtMove s

/-- The copy's `enterReady` with the entry's test before 16:27Z (`takesMergeThrough`), every other line as the copy. -/
def enterReady (st : Stepping) (t : Task) (step : LineStep) (claim : String) (movedBack : Bool)
    (carried : Handoff) (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) :
    Stepping := Id.run do
  let mut st := st
  if !fromAgent then
    st := mootAgentTask st t.id Core.EntrySuperseded
    let (row, stands) := enteredRow st.s t step
    if stands then st := { st with s.rows := putRow st.s.rows row }
  else if step.role == Reviewer then
    let (row, stands) := rowOf st.s.rows t.id t.«at» step.role
    if stands && !row.decision.person && row.decision.state != "" then
      st := { st with s.rows := putRow st.s.rows { row with decision := default } }
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) Core.EntrySuperseded
  if step.phase == Merging && takesMergeThrough st.s t then
    return takeMerge st t step claim ended
  if step.phase == Merging && st.s.pullRequest.state == PullRequestMerged && st.s.pullRequest.mergedIntoIssueBase then
    return tellEnded st ended
  let entry := max (highestEntry st.s.runs step.role) (roleEntry st.s.entries step.role) + 1
  st := { st with s.runs := putRun st.s.runs { (default : Run) with task := t.id, place := t.«at», role := step.role,
                                                                    claim, entry, movedBack, given := true } }
  if step.role == Reviewer then
    st := { st with s.linked := withoutLinkedDecisions st.s.linked }
  st := owe st EffectOweTask { (default : Owe) with
    claim, role := step.role, task := t.id, place := t.«at», phase := step.phase, entry, movedBack, report := carried,
    reason, failed, fromAgentWait := fromAgent }
  st := rememberRunningAgent st t step claim
  st := tellEnded st ended
  if step.phase == Merging && st.s.pullRequest.state == PullRequestMerged && !st.s.pullRequest.mergedIntoIssueBase then
    st := (emit st { (default : Effect) with
      kind := EffectTellCloseHolds
      merge := { repo := st.s.pullRequest.repo, number := st.s.pullRequest.number } }).2
  return st

/-- Task `a` at its merge (3), its review step (2) owed again, its own pull request merged by hand (merged, not into
the issue base), no link holding the close. -/
def mergedByHand : State :=
  let s := at_ 3 1 MergeStateClean
  { s with
    tasks := s.tasks.map fun t => { t with reruns := [2] }
    pullRequest := { s.pullRequest with state := PullRequestMerged } }

def entered : Stepping := stepping mergedByHand

def T : Task := mergedByHand.tasks.getD 0 default

def mergeStep : LineStep := (stepAt T 3).1

/-- The fault fires: the planted entry takes the merge with task `a`'s rerun of place 2 still owed. -/
theorem fires :
    (taskIndex entered.s.tasks T.id).2 = true ∧ entered.s.tasks.getD (taskIndex entered.s.tasks T.id).1 default = T ∧
    standing T = Merging ∧ T.reruns ≠ [] ∧
    standing ((enterReady entered T mergeStep "c" false default "" default true default).s.tasks.getD
      (taskIndex entered.s.tasks T.id).1 default) ≠ Merging ∧
    ((enterReady entered T mergeStep "c" false default "" default true default).s.tasks.getD
      (taskIndex entered.s.tasks T.id).1 default).reruns = [2] := by
  decide +kernel

/-- CLOSED: `EntryKeepsMerge` refuses an entry that takes the merge while a rerun is owed. -/
theorem refutes : ¬ EntryKeepsMerge enterReady := fun h => by
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := fires
  rcases h entered T mergeStep "c" false default "" default true default h1 h2 h3 h4 with hm | hr
  · exact h5 hm
  · rw [h6] at hr
    exact absurd hr (by decide)

theorem control : EntryKeepsMerge Workflow.enterReady := enterReady_keeps_merge

/-- The control on the same entry: the copy keeps task `a` at its merge. -/
theorem control_here :
    standing ((Workflow.enterReady entered T mergeStep "c" false default "" default true default).s.tasks.getD
      (taskIndex entered.s.tasks T.id).1 default) = Merging := by
  decide +kernel

/-- The merger's start of task `a`'s merge, as the daemon reads it. -/
def mergeStart (s : State) : Owe :=
  let o : Owe := { (default : Owe) with task := "a", place := 3, role := Merger }
  { o with phase := Merging, claim := claimOf s (s.tasks.getD 0 default) 3 }

/-- Decision (b) on the whole step: while the rerun is owed, the merge's start keeps task `a` at its merge; once the
review App approves the rerun, the run passes and no rerun is owed; then the merge's start takes the merge already made
(`take_merge`), task `a` verifying. -/
theorem takes_once_passed :
    standing ((step mergedByHand (NewAwaitAgent 400 (mergeStart mergedByHand))).1.tasks.getD 0 default) = Merging ∧
    let after := (step mergedByHand (reviewEvent (appReview DecisionApproved 1) MergeStateClean)).1
    standing (after.tasks.getD 0 default) = Merging ∧ (after.tasks.getD 0 default).reruns = [] ∧
    let taken := step after (NewAwaitAgent 500 (mergeStart after))
    standing (taken.1.tasks.getD 0 default) = Verifying ∧ taken.2.map (·.kind) = [EffectTakeMerge] := by
  decide +kernel

/-- Task `a` at its merge (3), its review step (2) owed again, its work on main (its own pull request merged to main).
The rerun is owed because a dismissal reset the approval (INFRA-3570 spec v117, R13: only a reset joins stale steps to
the reruns, and it sets the approval to no with why), so the approval reads no, why it reset kept. -/
def onMainRerun : State :=
  let s := at_ 3 1 MergeStateClean
  { s with tasks := s.tasks.map fun t => { t with reruns := [2], pullState := PullRequestMerged }
           pullRequest := { s.pullRequest with resetWhy := "a review was dismissed" } }

/-- R7 at a rerun (LEGION 15:32Z): a request for changes on work already on main passes the run as main's: the reviewer
is told, the run ends passed, no rerun is owed, and the task stays at its merge. With no stale step left the merger is
told (A8): to hold, since the approval reads no and a request for changes sets no yes. Restated for the yes/no approval
(INFRA-3570 spec v117, R13; the owner's answer to D7): before it the merger was told nothing of a task with no approval
record; now the approval reads no, and the merger hears it once for the head. -/
theorem main_rerun_passes :
    let out := step onMainRerun (reviewEvent (appReview DecisionChangesRequested 1) MergeStateClean)
    onMainRerun.pullRequest.approval.yes = false ∧
    standing (out.1.tasks.getD 0 default) = Merging ∧ (out.1.tasks.getD 0 default).reruns = [] ∧
    out.2.map (fun f => (f.kind, f.message.role, f.step.result)) =
      [(EffectRoleMessage, Reviewer, ""), (EffectEndStep, "", ResultPassed), (EffectRoleMessage, Merger, "")] ∧
    out.1.pullRequest.approval.yes = false ∧ out.1.pullRequest.mergerTold = "hold@h2" := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundTakeThrough.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RoundTakeThrough.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RoundTakeThrough.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RoundTakeThrough.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here
/-- info: 'Workflow.Faults.RoundTakeThrough.takes_once_passed' depends on axioms: [propext, Classical.choice,
Quot.sound] -/
#guard_msgs in #print axioms takes_once_passed
/-- info: 'Workflow.Faults.RoundTakeThrough.main_rerun_passes' depends on axioms: [propext, Classical.choice,
Quot.sound] -/
#guard_msgs in #print axioms main_rerun_passes

end Workflow.Faults.RoundTakeThrough
