import Cores.Workflow.Rows.Fixtures

/-!
# The issue the review round's witnesses run on

Issue `LEG-7` (`Rows/Fixtures.lean`) with one task `a` on a line of three steps: implement (place 1), review (place 2,
role `reviewer`, type review) and merge (place 3, role `merger`). Its own pull request is `acme/app#7`, open at head
`h2`. The planted faults of `Faults/Round*.lean` and their controls read these states.
-/

namespace Workflow.Witnesses.Round

open Workflow Workflow.Rows.Fixtures

def reviewer : LineStep := lineStep Reviewing Reviewer false false TypeReview
def merger : LineStep := lineStep Merging Merger false false ""

/-- Implement (1), review (2), merge (3). -/
def line : List LineStep := [implementer, reviewer, merger]

/-- The reviewer's claim. -/
def reviewerClaim : String := "LEG-7/" ++ Reviewer

/-- Task `a`'s own pull request, open at `head`, GitHub's merge state of it `mergeState`. -/
def pull (head mergeState : String) : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head, repo := "acme/app", number := 7, mergeState }

/-- Task `a` at `place`, the implementer's run of entry 1 and the reviewer's of entry `entry`, its own pull request
open at `h2` with GitHub's merge state `mergeState`. -/
def at_ (place entry : Int64) (mergeState : String) : State :=
  { issue [task "a" line place] [run "a" 1 Implementer 1, run "a" 2 Reviewer entry] with
    pullRequest := pull "h2" mergeState }

/-- The reviewer's row at place 2, completed at `h2`, with `decision`. -/
def reviewRow (decision : ReviewDecision) : Row :=
  { (default : Row) with task := "a", place := 2, role := Reviewer, claim := reviewerClaim, commit := "h2",
                         record := "rec", decision }

/-- `s` with the reviewer's row holding `decision`. -/
def withRow (s : State) (decision : ReviewDecision) : State := { s with rows := [reviewRow decision] }

/-- A review of `acme/app#7` at `h2` of `state`, by the review App for the reviewer's claim and `entry`. -/
def appReview (state : String) (entry : Int64) : Review :=
  { (default : Review) with repo := "acme/app", number := 7, id := 11, state, head := "h2", byApp := true,
                            claim := reviewerClaim, entry, submitted := 100 }

/-- The review event of `rv` on task `a`'s own pull request, at `h2`, GitHub's merge state `mergeState`. -/
def reviewEvent (rv : Review) (mergeState : String) : Event :=
  NewPullRequest 300 { task := "a", pullRequest := pull "h2" mergeState, own := true, tells := false,
                       cause := CauseReview, review := rv }

/-- Task `a` at its merge, with the approval `approval` of its own pull request open at `h2`. -/
def atMerge (approval : Approval) : State :=
  { at_ 3 1 MergeStateClean with pullRequest := { pull "h2" MergeStateClean with approval, base := "main" } }

/-- An approval of `head` by the reviewer, in `state`, at `at_`, on `main`. -/
def approval (head state at_ : String) : Approval :=
  { (default : Approval) with head, base := "main", approver := reviewerClaim, state, «at» := at_ }

/-- The comparison's answer from `h1` to `h2` on `main`: `read`, `carries`, the commits by `authors`. -/
def answer (read carries : Bool) (authors : List String) : ForwardAnswer :=
  { repo := "acme/app", number := 7, «from» := "h1", head := "h2", base := "main", read, carries, authors }

/-- The stepping of `s` at time 300 with no effects. -/
def stepping (s : State) : Stepping := { s, effects := [], «at» := 300 }

/-- Task `a` at its review, its own pull request merged to main (`onMain`). -/
def mergedAtReview (decision : ReviewDecision) : State :=
  let s := withRow (at_ 2 1 MergeStateClean) decision
  { s with tasks := [{ task "a" line 2 with pullState := PullRequestMerged }] }

end Workflow.Witnesses.Round
