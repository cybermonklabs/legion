import Cores.Workflow.Witnesses.Round

/-!
# Only a review that decides is consumed

S3 rule sheet W1(c): a review decides only where "it is newer than the newest deciding review already consumed on that
pull request, by GitHub's order"; INFRA-3570 spec v109, R27: "Of two reviews that decide one run, the later one
decides, in GitHub's order". The engine refused a review whose author decides nothing before it consumed one
(`RefusesRound`, then `seeReview`: `workflow/review.go:1111-1127` and `:1159` at 3e5132c7). The copy consumed every
fresh review before it asked who decides, so a review that decides nothing marked the pull request (`seenAt`, `seenId`)
and an earlier-submitted deciding review delivered after it read as stale.

The table, on task `a` at its review (`Witnesses/Round.lean`'s `at_ 2 1`): a review that decides nothing, submitted at
200, is delivered first; then the review App's approval for the reviewer's claim and entry 1, submitted earlier at 100,
is delivered.

- `outsider_approval_then_app_decides`: the first is a person without write access approving.
- `outsider_changes_then_app_decides`: the first is the same person requesting changes.
- `other_app_then_app_decides`: the first is a review the review App posted for another claim (the implementer's).

In each the first consumes nothing (the pull request's marks stay 0) and leaves `a` at its review, and the approval
still decides: the reviewer's row holds it (review 11) and `a` moves on to its merge. `later_delivered_decides` is the
three together, the property `Faults/ConsumeBeforeDecides.lean` refutes of the old order.
-/

namespace Workflow.Witnesses.ConsumeDeciding

open Workflow Workflow.Rows.Fixtures Workflow.Witnesses.Round

/-- Task `a` at its review, the reviewer's run of entry 1, its own pull request `acme/app#7` open at `h2`. -/
def state : State := at_ 2 1 MergeStateClean

/-- A person without write access, at `h2`, review `id` of state `state`, submitted at 200. -/
def outsider (state : String) (id : Int64) : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id, state, head := "h2", author := "outsider",
                            submitted := 200 }

/-- The review App's approval at `h2`, review 23 submitted at 200, posted for the implementer's claim. -/
def otherApp : Review :=
  { appReview DecisionApproved 1 with id := 23, claim := "LEG-7/" ++ Implementer, submitted := 200 }

/-- A person with write access approving at `h2`, review 31 submitted at 200: a review that decides. -/
def writer : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id := 31, state := DecisionApproved, head := "h2",
                            author := "person", canWrite := true, submitted := 200 }

/-- The review App's approval at `h2` for the reviewer's claim and entry 1, review 11 submitted at 100. -/
def appApproval : Review := appReview DecisionApproved 1

/-- The three reviews that decide nothing. -/
def nonDeciding : List Review := [outsider DecisionApproved 21, outsider DecisionChangesRequested 22, otherApp]

/-- The state after `stepFn` takes the review event of `first`. -/
def afterFirst (stepFn : State → Event → State × List Effect) (first : Review) : State :=
  (stepFn state (reviewEvent first MergeStateClean)).1

/-- The state after `stepFn` then takes the review event of `appApproval`. -/
def thenApproval (stepFn : State → Event → State × List Effect) (first : Review) : State :=
  (stepFn (afterFirst stepFn first) (reviewEvent appApproval MergeStateClean)).1

/-- `first` consumes nothing, and leaves task `a` at its review. -/
def ConsumesNothing (stepFn : State → Event → State × List Effect) (first : Review) : Prop :=
  (afterFirst stepFn first).pullRequest.seenAt = 0 ∧ (afterFirst stepFn first).pullRequest.seenId = 0 ∧
    (afterFirst stepFn first).tasks.map (·.«at») = [2]

/-- After `first`, the approval decides: the reviewer's row holds review 11, and task `a` moves on to its merge. -/
def ApprovalDecides (stepFn : State → Event → State × List Effect) (first : Review) : Prop :=
  (rowAt (thenApproval stepFn first).rows "a" 2 Reviewer).decision.review = 11 ∧
    (thenApproval stepFn first).tasks.map (·.«at») = [3]

/-- After each review that decides nothing, the earlier-submitted approval delivered after it decides. -/
def LaterDeliveredDecides (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ first ∈ nonDeciding, ApprovalDecides stepFn first

theorem outsider_approval_then_app_decides :
    ConsumesNothing step (outsider DecisionApproved 21) ∧ ApprovalDecides step (outsider DecisionApproved 21) := by
  unfold ConsumesNothing ApprovalDecides
  decide +kernel

theorem outsider_changes_then_app_decides :
    ConsumesNothing step (outsider DecisionChangesRequested 22) ∧
      ApprovalDecides step (outsider DecisionChangesRequested 22) := by
  unfold ConsumesNothing ApprovalDecides
  decide +kernel

theorem other_app_then_app_decides : ConsumesNothing step otherApp ∧ ApprovalDecides step otherApp := by
  unfold ConsumesNothing ApprovalDecides
  decide +kernel

theorem later_delivered_decides : LaterDeliveredDecides step := by
  intro first h
  simp only [nonDeciding, List.mem_cons, List.mem_nil_iff, or_false] at h
  rcases h with rfl | rfl | rfl
  · exact outsider_approval_then_app_decides.2
  · exact outsider_changes_then_app_decides.2
  · exact other_app_then_app_decides.2

/--
info: 'Workflow.Witnesses.ConsumeDeciding.outsider_approval_then_app_decides' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms outsider_approval_then_app_decides
/--
info: 'Workflow.Witnesses.ConsumeDeciding.outsider_changes_then_app_decides' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms outsider_changes_then_app_decides
/--
info: 'Workflow.Witnesses.ConsumeDeciding.other_app_then_app_decides' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms other_app_then_app_decides
/--
info: 'Workflow.Witnesses.ConsumeDeciding.later_delivered_decides' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms later_delivered_decides

end Workflow.Witnesses.ConsumeDeciding
