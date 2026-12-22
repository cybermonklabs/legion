import Cores.Workflow.Witnesses.Round

/-!
# ResetKeepsApprovedHead: a reset clears the approval's yes and keeps the head it approved

The planted fault of the approval's resets before c2101c3a (at 896d456b `Approval.Yes, ResetWhy = false, why`): a reset
event set the approval to no and left the rest of it as it was. With c2101c3a's approved head (`Approval.head`) that
leaves a cleared approval still naming a head, which `resetBy`'s exact-head rule and `approvalStands` read. Since
c2101c3a every reset clears both fields (`Approval{}`): the review event's and the change's (`resetOn`, Go
`core/workflow/approval.go:305-306` at c2101c3a) and the implementing gate's (`gatePull`, `core/workflow/held.go:14-16`).

- `ResetClearsHead`: a dismissal on task `a`'s own pull request `acme/app#7`, approved at `h2`, while `a` stands at its
  review, leaves the approval with no head. `fires`, `refutes`, `control`, `control_here` read `resetOn`.
- `GateClearsHead`: the implementing gate's event of a push to `h3` without a merge of main leaves the approval with no
  head. `fires_gate`, `refutes_gate`, `control_gate` read `gatePull`.
-/

namespace Workflow.Faults.ResetKeepsApprovedHead

open Workflow Workflow.Witnesses.Round

/-- The copy's `resetOn`, its reset clearing `yes` alone. -/
def resetOnOld (st : Stepping) (ti : Nat) (x : OwnEvent) : Stepping :=
  match resetBy x with
  | none => st
  | some (why, testing) =>
    let t := st.s.tasks.getD ti default
    let atMerge := standing t == Merging
    if st.s.pullRequest.approval.yes then
      let st := { st with s.pullRequest.approval.yes := false, s.pullRequest.resetWhy := why }
      if atMerge then rerunAgain st ti st.s.pullRequest.resetWhy (stalePlaces st.s t testing) testing else st
    else if !testing || !atMerge then st
    else
      let st := if st.s.pullRequest.resetWhy == "" then { st with s.pullRequest.resetWhy := why } else st
      rerunAgain st ti st.s.pullRequest.resetWhy (stalePlaces st.s t testing) testing

/-- The copy's `gatePull`, its reset clearing `yes` alone. -/
def gatePullOld (old : PullRequest) (p : PullRequestEvent) : PullRequest :=
  let pr := { p.pullRequest with approval := old.approval, resetWhy := old.resetWhy, mergerTold := old.mergerTold,
                                 seenAt := old.seenAt, seenId := old.seenId }
  match resetBy (.change old pr p.newWork) with
  | some (why, _) => if old.approval.yes then { pr with approval.yes := false, resetWhy := why } else pr
  | none => pr

/-- Task `a`'s own pull request open at `h2`, approved at `h2`. -/
def approvedPull : PullRequest := { pull "h2" MergeStateClean with approval := { yes := true, head := "h2" } }

/-- Task `a` at its review with `approvedPull`. -/
def approvedAtReview : Stepping := stepping { at_ 2 1 MergeStateClean with pullRequest := approvedPull }

/-- A dismissal of a review of `acme/app#7`. -/
def dismissal : OwnEvent := .review (appReview "dismissed" 1)

/-- c2101c3a: a reset leaves the approval with no head. -/
def ResetClearsHead (ro : Stepping → Nat → OwnEvent → Stepping) : Prop :=
  (ro approvedAtReview 0 dismissal).s.pullRequest.approval = { yes := false, head := "" }

/-- The fault fires: the old reset keeps `h2` on a cleared approval. -/
theorem fires :
    (resetOnOld approvedAtReview 0 dismissal).s.pullRequest.approval ≠ { yes := false, head := "" } ∧
      (resetOnOld approvedAtReview 0 dismissal).s.pullRequest.approval.head = "h2" := by
  decide +kernel

/-- CLOSED: `ResetClearsHead` refuses the old `resetOn`. -/
theorem refutes : ¬ ResetClearsHead resetOnOld := fun h => fires.1 h

/-- The control: the copy meets `ResetClearsHead`. -/
theorem control : ResetClearsHead resetOn := by
  unfold ResetClearsHead
  decide +kernel

/-- The control on the same event: the copy names why the approval reset, and owes no rerun off the merge. -/
theorem control_here :
    (resetOn approvedAtReview 0 dismissal).s.pullRequest.resetWhy = "a review was dismissed" ∧
      (resetOn approvedAtReview 0 dismissal).s.tasks.map (·.reruns) = [[]] ∧
      (resetOn approvedAtReview 0 dismissal).effects = [] := by
  decide +kernel

/-- The implementing gate's event of a push to `h3` without a merge of main. -/
def pushedAway : PullRequestEvent := { task := "a", pullRequest := pull "h3" MergeStateClean, tells := false, newWork := true }

/-- c2101c3a: the implementing gate's reset leaves the approval with no head. -/
def GateClearsHead (gp : PullRequest → PullRequestEvent → PullRequest) : Prop :=
  (gp approvedPull pushedAway).approval = { yes := false, head := "" }

/-- The fault fires on the gate: the old `gatePull` keeps `h2` on a cleared approval. -/
theorem fires_gate : (gatePullOld approvedPull pushedAway).approval ≠ { yes := false, head := "" } := by
  decide +kernel

/-- CLOSED: `GateClearsHead` refuses the old `gatePull`. -/
theorem refutes_gate : ¬ GateClearsHead gatePullOld := fun h => fires_gate h

/-- The control: the copy's `gatePull` meets `GateClearsHead`. -/
theorem control_gate : GateClearsHead gatePull := by
  unfold GateClearsHead
  decide +kernel

/-- Task `a` at its merge (3), its own pull request's approval reading yes at `h2`. -/
def approvedAtMerge : Stepping :=
  stepping (atMerge { yes := true, head := "h2" })

/-- The old text of `Rows.resetApproval_merging` is false on this case: where the approval reads yes and the task
stands at its merge, the copy's reset is no longer the old write (`approval.yes := false`, its head kept) followed by
the rerun, because the copy clears the whole approval (c2101c3a, `core/workflow/approval.go:305-306`). -/
theorem old_merging_false :
    approvedAtMerge.s.pullRequest.approval.yes = true ∧
      standing (approvedAtMerge.s.tasks.getD 0 default) = Merging ∧
      (resetApproval approvedAtMerge 0 "why" [2] false).s.pullRequest.approval ≠
        (rerunAgain { approvedAtMerge with s.pullRequest.approval.yes := false, s.pullRequest.resetWhy := "why" } 0
          "why" [2] false).s.pullRequest.approval := by
  decide +kernel

/-- The old text of `Rows.resetApproval_off` is false on this case: off the merge, where the approval reads yes, the
copy's reset leaves an approval that neither the stepping as it was (yes at `h2`) nor the old write (no, its head `h2`
kept) has. -/
theorem old_off_false :
    standing (approvedAtReview.s.tasks.getD 0 default) ≠ Merging ∧
      (resetApproval approvedAtReview 0 "why" [2] false).s.pullRequest.approval ≠
        approvedAtReview.s.pullRequest.approval ∧
      (resetApproval approvedAtReview 0 "why" [2] false).s.pullRequest.approval ≠ { yes := false, head := "h2" } := by
  decide +kernel

/-- info: 'Workflow.Faults.ResetKeepsApprovedHead.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ResetKeepsApprovedHead.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ResetKeepsApprovedHead.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ResetKeepsApprovedHead.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here
/-- info: 'Workflow.Faults.ResetKeepsApprovedHead.fires_gate' does not depend on any axioms -/
#guard_msgs in #print axioms fires_gate
/-- info: 'Workflow.Faults.ResetKeepsApprovedHead.refutes_gate' does not depend on any axioms -/
#guard_msgs in #print axioms refutes_gate
/-- info: 'Workflow.Faults.ResetKeepsApprovedHead.control_gate' does not depend on any axioms -/
#guard_msgs in #print axioms control_gate
/-- info: 'Workflow.Faults.ResetKeepsApprovedHead.old_merging_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_merging_false
/-- info: 'Workflow.Faults.ResetKeepsApprovedHead.old_off_false' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms old_off_false

end Workflow.Faults.ResetKeepsApprovedHead
