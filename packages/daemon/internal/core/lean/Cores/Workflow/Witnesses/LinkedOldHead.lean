import Cores.Workflow.Rows.Fixtures

/-!
# A linked review at an old head keeps the review marks it consumed (LEGION, 2026-12-18 22:53Z)

`reviewOn` consumes a review that decides, and Legion's own review at a head the pull request has left: it marks the
pull request's newest deciding review (`seenAt`, `seenId`; INFRA-3570 spec v109, R27: "Of two reviews that decide one
run, the later one decides, in GitHub's order"). A review the review App posted for the reviewer at a head the pull
request has left is consumed and then set aside at that head (`decision.refused`). For a linked pull request the copy
wrote that refusal on the pull request as it stood before the consumption, so the marks it had just written were lost,
and an older review could decide after it. The copy now writes the refusal on the pull request as the consumption left
it, as it does for the task's own pull request. A review that decides nothing is not consumed
(`Witnesses/ConsumeDeciding.lean`).

The case: task `a` at its review (place 2), the reviewer's run of entry 1, its own pull request `acme/app#7` open at
`h2`, and `acme/lib#3` linked, open at `l2`. The review App's approval of `acme/lib#3` for the reviewer's claim and
entry 1, review 21 submitted at 150, was posted at the old head `l1`. On the copy of `e1ee84e6` the case reads
`(0, 0, …)`: the marks are lost (red); on this copy it reads `(150, 21, …)` (green).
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

/-- The linked pull request keeps the marks of the review it consumed, and holds the refusal at the old head. -/
theorem keeps_marks :
    let o := reviewOn st0 0 old
    (o.s.linked.getD 0 default).seenAt = 150 ∧ (o.s.linked.getD 0 default).seenId = 21 ∧
      (o.s.linked.getD 0 default).decision.refused = "it was submitted at l1, not the head l2" ∧
      (o.s.linked.getD 0 default).decision.state = "" := by
  decide +kernel

/-- info: 'Workflow.Witnesses.LinkedOldHead.keeps_marks' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms keeps_marks

end Workflow.Witnesses.LinkedOldHead
