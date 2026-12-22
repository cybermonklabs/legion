import Cores.Workflow.PullRequestRules

/-!
# RecordedResetsApprovedHead: the gate's rule resets an approval on a return to the head it approved

The planted fault of `PullRequestRules.recorded` before S3's Go c2101c3a: new work (`newWork` at a head other than
PullRequest's) cleared an approval that read yes even where the new head is the exact head that approval approved, and
the cleared approval kept its head (`{ yes := false }`), in the old words. Since c2101c3a a return to the approved
head is no reset event (`core/workflow/approval.go:244-247`), a reset clears the whole approval (`Approval{}`,
`core/workflow/held.go:14-16`), and its words are "the head changed without a forward merge of main"; the rule is
`recorded`, which is the copy's `gatePull` (`recorded_eq`).

Task `a` of `PullRequestRules` at its merge (6), its own pull request moved on to `h3`, its approval reading yes at
`h2` (`atMergeAway`); the pull request returns to `h2` with new work.

- `RecordedIsGatePull`: the rule's PullRequest is the copy's `gatePull`, for every state and event.
- `fires`: on that return the old rule clears the approval. `refutes`: it breaks `RecordedIsGatePull`.
- `control`: the rule meets it (`recorded_eq`); `control_here`: on that return the rule keeps the approval at `h2`.
-/

namespace Workflow.Faults.RecordedResetsApprovedHead

open Workflow Workflow.PullRequestRules

/-- `PullRequestRules.recorded` before c2101c3a. -/
def recordedOld (s : State) (p : PullRequestEvent) : State :=
  { s with pullRequest :=
      if s.pullRequest.approval.yes = true ∧ (p.newWork = true ∧ p.pullRequest.head ≠ s.pullRequest.head) then
        { kept s p with approval := { yes := false }, resetWhy :=
            "a new commit that is no merge of main: a change of the task's work, a rebase or a force-push" }
      else kept s p }

/-- The rule's PullRequest is the copy's `gatePull`. -/
def RecordedIsGatePull (rec : State → PullRequestEvent → State) : Prop :=
  ∀ s p, rec s p = { s with pullRequest := gatePull s.pullRequest p }

/-- The return of task `a`'s own pull request to the approved head `h2`, with new work. -/
def back : PullRequestEvent := (mergeEvent "h2" true).pullRequest

/-- The fault fires: the old rule clears the approval on the return, where `gatePull` keeps it. -/
theorem fires :
    (recordedOld atMergeAway back).pullRequest.approval = { yes := false, head := "h2" } ∧
      (gatePull atMergeAway.pullRequest back).approval = { yes := true, head := "h2" } := by
  decide +kernel

/-- CLOSED: `RecordedIsGatePull` refuses the old rule. -/
theorem refutes : ¬ RecordedIsGatePull recordedOld := fun h => by
  have e : (recordedOld atMergeAway back).pullRequest.approval = (gatePull atMergeAway.pullRequest back).approval :=
    congrArg (fun s => s.pullRequest.approval) (h atMergeAway back)
  rw [fires.1, fires.2] at e
  exact absurd (congrArg Approval.yes e) (by decide)

/-- The control: the rule meets `RecordedIsGatePull`. -/
theorem control : RecordedIsGatePull recorded := recorded_eq

/-- The control on the same return: the rule keeps the approval at `h2` and why it last reset. -/
theorem control_here :
    (recorded atMergeAway back).pullRequest.approval = { yes := true, head := "h2" } ∧
      (recorded atMergeAway back).pullRequest.resetWhy = "" := by
  decide +kernel

/-- The old text of `PullRequestRules.NewWork` (`p.newWork = true ∧ p.pullRequest.head ≠ s.pullRequest.head`) is
false on this case: it reads the return to the approved head `h2` as new work, which the restated `NewWork` does not
(c2101c3a, `core/workflow/approval.go:244-247`). -/
theorem old_newWork_false :
    (back.newWork = true ∧ back.pullRequest.head ≠ atMergeAway.pullRequest.head) ∧ ¬ NewWork atMergeAway back := by
  decide +kernel

/-- The old text of `PullRequestRules.covers_new_work_resets` is false on its case: new work at the merge no longer
writes the old words as why the approval reset, and the cleared approval names no head (c2101c3a,
`core/workflow/approval.go:244-248`, `held.go:14-16`). -/
theorem old_covers_new_work_resets_false :
    (step atMergeYes (mergeEvent "h9" true)).1.pullRequest.resetWhy ≠
        "a new commit that is no merge of main: a change of the task's work, a rebase or a force-push" ∧
      (step atMergeYes (mergeEvent "h9" true)).1.pullRequest.approval ≠ { yes := false, head := "h2" } := by
  decide +kernel

/-- info: 'Workflow.Faults.RecordedResetsApprovedHead.fires' does not depend on any axioms -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.RecordedResetsApprovedHead.refutes' does not depend on any axioms -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.RecordedResetsApprovedHead.control' depends on axioms: [propext] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.RecordedResetsApprovedHead.control_here' does not depend on any axioms -/
#guard_msgs in #print axioms control_here
/-- info: 'Workflow.Faults.RecordedResetsApprovedHead.old_newWork_false' does not depend on any axioms -/
#guard_msgs in #print axioms old_newWork_false
/--
info: 'Workflow.Faults.RecordedResetsApprovedHead.old_covers_new_work_resets_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms old_covers_new_work_resets_false

end Workflow.Faults.RecordedResetsApprovedHead
