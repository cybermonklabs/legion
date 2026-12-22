import Cores.Workflow.Rows.Fixtures

/-!
# An old-head webhook for a linked pull request is inert

Task `a` is at its review with `acme/lib#3` linked at head `l2`. A review App webhook naming `l1` does not
consume a review, record a refusal, or affect any workflow state or effect. `reviewOn` below is exercised
separately as a historical reducer; the workflow step never calls it.
-/

namespace Workflow.Witnesses.LinkedOldHead

open Workflow Workflow.Rows.Fixtures

def reviewer : LineStep := lineStep Reviewing Reviewer false false TypeReview
def merger : LineStep := lineStep Merging Merger false false ""
def line : List LineStep := [implementer, reviewer, merger]
def claim : String := "LEG-7/" ++ Reviewer

def own : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "h2", repo := "acme/app", number := 7 }

def lib : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "l2", repo := "acme/lib", number := 3 }

def base : State := issue [task "a" line 2] [run "a" 1 Implementer 1, run "a" 2 Reviewer 1]

/-- Task `a` at its review, `acme/lib#3` linked, no review consumed on it yet. -/
def st0 : Stepping := { s := { base with pullRequest := own, linked := [lib] }, effects := [], «at» := 300 }

/-- The review App's approval of `acme/lib#3` for the reviewer's claim and entry 1, at the old head `l1`. -/
def old : Review :=
  { (default : Review) with repo := "acme/lib", number := 3, id := 21, state := DecisionApproved, head := "l1",
                            byApp := true, claim := claim, entry := 1, submitted := 150 }

def oldWebhook : Event :=
  NewPullRequest 300 { task := "a", tells := false, pullRequest := lib, cause := CauseReview, review := old }

/-- Nothing changes when the old-head webhook reaches the workflow step. -/
theorem keeps_marks : step st0.s oldWebhook = (st0.s, []) := by
  decide +kernel

/-- The historical reducer kept both consumption marks when it wrote an old-head refusal. -/
theorem historical_keeps_marks :
    let o := reviewOn st0 0 old
    (o.s.linked.getD 0 default).seenAt = 150 ∧ (o.s.linked.getD 0 default).seenId = 21 ∧
      (o.s.linked.getD 0 default).decision.refused = "it was submitted at l1, not the head l2" ∧
      (o.s.linked.getD 0 default).decision.state = "" := by
  decide +kernel

/-- info: 'Workflow.Witnesses.LinkedOldHead.keeps_marks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keeps_marks

end Workflow.Witnesses.LinkedOldHead
