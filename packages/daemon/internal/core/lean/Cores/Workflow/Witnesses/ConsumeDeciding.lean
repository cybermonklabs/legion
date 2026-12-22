import Cores.Workflow.Witnesses.Round

/-!
# Only a completed review decides

A raw GitHub review is inert, even when it belongs to the running reviewer. The reviewer's
completion records the decision at the completed run's head and moves the task once the round
can settle (`core/workflow/step_review_test.go:30,176`).

Each case delivers one outsider or other-claim review, then a raw approval for the current
reviewer's claim, then the authorized completion. The historical consume-before-decide plant
already violates this sequence on the first delivery.
-/

namespace Workflow.Witnesses.ConsumeDeciding

open Workflow Workflow.Rows.Fixtures Workflow.Witnesses.Round

/-- Task `a` at its review, the reviewer's run of entry 1, its own pull request `acme/app#7` open at `h2`. -/
def state : State := { at_ 2 1 MergeStateClean with pullRequest.task := "a" }

/-- A person without write access, at `h2`, review `id` of state `state`, submitted at 200. -/
def outsider (state : String) (id : Int64) : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id, state, head := "h2", author := "outsider",
                            submitted := 200 }

/-- The review App's approval at `h2`, review 23 submitted at 200, posted for the implementer's claim. -/
def otherApp : Review :=
  { appReview DecisionApproved 1 with id := 23, claim := "LEG-7/" ++ Implementer, submitted := 200 }

/-- A person with write access approving at `h2`, review 31 submitted at 200. -/
def writer : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id := 31, state := DecisionApproved, head := "h2",
                            author := "person", canWrite := true, submitted := 200 }

/-- The review App's approval at `h2` for the reviewer's claim and entry 1, review 11 submitted at 100. -/
def appApproval : Review := appReview DecisionApproved 1

/-- The three deliveries that precede the raw approval. -/
def nonDeciding : List Review := [outsider DecisionApproved 21, outsider DecisionChangesRequested 22, otherApp]

/-- The state after `stepFn` takes the review event of `first`. -/
def afterFirst (stepFn : State → Event → State × List Effect) (first : Review) : State :=
  (stepFn state (reviewEvent first MergeStateClean)).1

/-- The state after `stepFn` then takes the review event of `appApproval`. -/
def thenApproval (stepFn : State → Event → State × List Effect) (first : Review) : State :=
  (stepFn (afterFirst stepFn first) (reviewEvent appApproval MergeStateClean)).1

/-- The first raw review leaves both the state and the effects unchanged. -/
def ConsumesNothing (stepFn : State → Event → State × List Effect) (first : Review) : Prop :=
  stepFn state (reviewEvent first MergeStateClean) = (state, [])

def approvalReport : Report :=
  { reportOf "review-a" Reviewer "a" 1 VerdictPass "approved" with
    body := "ship it", record := "rec-a", version := 1, session := "s-review" }

/-- The raw App approval also changes nothing; only the authorized completion records an approval. -/
def ApprovalDecides (stepFn : State → Event → State × List Effect) (first : Review) : Prop :=
  let before := afterFirst stepFn first
  let out := (stepFn (thenApproval stepFn first) (NewReport 400 approvalReport)).1
  let row := rowAt out.rows "a" 2 Reviewer
  stepFn before (reviewEvent appApproval MergeStateClean) = (before, []) ∧
    row.completed = 400 ∧ row.commit = "h2" ∧ row.verdict = VerdictPass ∧
    row.decision = { (default : ReviewDecision) with
      state := DecisionApproved, head := "h2", body := "ship it", entry := 1 } ∧
    out.tasks.map (·.«at») = [3]

def LaterDeliveredDecides (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ first ∈ nonDeciding, ConsumesNothing stepFn first ∧ ApprovalDecides stepFn first

theorem outsider_approval_then_app_decides :
    ConsumesNothing step (outsider DecisionApproved 21) ∧ ApprovalDecides step (outsider DecisionApproved 21) := by
  unfold ConsumesNothing ApprovalDecides
  repeat' apply And.intro
  all_goals decide +kernel

theorem outsider_changes_then_app_decides :
    ConsumesNothing step (outsider DecisionChangesRequested 22) ∧
      ApprovalDecides step (outsider DecisionChangesRequested 22) := by
  unfold ConsumesNothing ApprovalDecides
  repeat' apply And.intro
  all_goals decide +kernel

theorem other_app_then_app_decides : ConsumesNothing step otherApp ∧ ApprovalDecides step otherApp := by
  unfold ConsumesNothing ApprovalDecides
  repeat' apply And.intro
  all_goals decide +kernel

theorem later_delivered_decides : LaterDeliveredDecides step := by
  intro first h
  simp only [nonDeciding, List.mem_cons, List.mem_nil_iff, or_false] at h
  rcases h with rfl | rfl | rfl
  · exact outsider_approval_then_app_decides
  · exact outsider_changes_then_app_decides
  · exact other_app_then_app_decides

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
