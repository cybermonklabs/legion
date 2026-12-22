import Cores.Workflow.Witnesses.Round

/-!
# GitHub delivery order does not decide the round

An outsider's approval, an outsider's request for changes, and an App approval for the implementer
are each inert. Even the App approval for the reviewer's own claim and entry is inert after them.
None can consume a review or prevent the authorized review completion from approving and advancing.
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

/-- The authorized approval after both webhooks. -/
def approvalAfter (stepFn : State → Event → State × List Effect) (first : Review) : State × List Effect :=
  stepFn (thenApproval stepFn first) (NewReport 400 (completion VerdictPass))

def WebhooksDoNotDecide (stepFn : State → Event → State × List Effect) (first : Review) : Prop :=
  stepFn state (reviewEvent first MergeStateClean) = (state, []) ∧
    stepFn (afterFirst stepFn first) (reviewEvent appApproval MergeStateClean) = (state, []) ∧
    let out := approvalAfter stepFn first
    let row := rowAt out.1.rows "a" 2 Reviewer
    (row.decision.state, row.decision.head, row.decision.entry, row.decision.review) =
      (DecisionApproved, "h2", 1, 0) ∧
      out.1.pullRequest.approval = { yes := true, head := "h2" } ∧
      out.1.tasks.map (·.«at») = [3]

def LaterDeliveredDecides (stepFn : State → Event → State × List Effect) : Prop :=
  ∀ first ∈ nonDeciding, WebhooksDoNotDecide stepFn first

theorem outsider_approval_then_app_decides : WebhooksDoNotDecide step (outsider DecisionApproved 21) := by
  unfold WebhooksDoNotDecide
  decide +kernel

theorem outsider_changes_then_app_decides : WebhooksDoNotDecide step (outsider DecisionChangesRequested 22) := by
  unfold WebhooksDoNotDecide
  decide +kernel

theorem other_app_then_app_decides : WebhooksDoNotDecide step otherApp := by
  unfold WebhooksDoNotDecide
  decide +kernel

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
