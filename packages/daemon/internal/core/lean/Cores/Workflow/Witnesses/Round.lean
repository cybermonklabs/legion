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
  NewPullRequest 300 { task := "a", pullRequest := pull "h2" mergeState, tells := false,
                       cause := CauseReview, review := rv }

/-- Task `a` at its merge, its own pull request open at `h2` on `main` with the approval `approval` (INFRA-3570 spec
v117, R13). -/
def atMerge (approval : Approval) : State :=
  { at_ 3 1 MergeStateClean with
    pullRequest := { pull "h2" MergeStateClean with approval, base := "main" } }

/-- The approval of task `a`'s own pull request, reading `yes`. -/
def approval (yes : Bool) : Approval := { yes }

/-- The stepping of `s` at time 300 with no effects. -/
def stepping (s : State) : Stepping := { s, effects := [], «at» := 300 }

/-- Task `a` at its review, its own pull request merged to main (`onMain`). -/
def mergedAtReview (decision : ReviewDecision) : State :=
  let s := withRow (at_ 2 1 MergeStateClean) decision
  { s with tasks := [{ task "a" line 2 with pullState := PullRequestMerged }] }

/-- No GitHub review can even settle a round that already has a completion. -/
def GitHubReviewInert (next : State → Event → State × List Effect) : Prop :=
  ∀ s e, e.kind = EventPullRequest → e.pullRequest.cause = CauseReview → next s e = (s, [])

theorem github_review_inert : GitHubReviewInert step := by
  intro s e hk hc
  simp [step, hk, pullRequestStep, roundEvent, hc, CauseReview, Id.run, pure]

/-- Plant dispatches the event to the former GitHub decision writer instead of ignoring it. -/
def githubWrites (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventPullRequest && e.pullRequest.cause == CauseReview then
    let st := reviewOn { s, effects := [], «at» := e.«at» } 0 e.pullRequest.review
    (st.s, st.effects)
  else step s e

theorem github_approval_refuted : ¬ GitHubReviewInert githubWrites := by
  intro h
  let s := at_ 2 1 MergeStateClean
  let e := reviewEvent (appReview DecisionApproved 1) MergeStateClean
  have he := h s e rfl rfl
  have hn : githubWrites s e ≠ (s, []) := by decide +kernel
  exact hn he

theorem github_dismissal_refuted : ¬ GitHubReviewInert githubWrites := by
  intro h
  let s := atMerge (approval true)
  let e := reviewEvent (appReview "dismissed" 1) MergeStateClean
  have he := h s e rfl rfl
  have hn : githubWrites s e ≠ (s, []) := by decide +kernel
  exact hn he

theorem github_changes_refuted : ¬ GitHubReviewInert githubWrites := by
  intro h
  let s := atMerge (approval true)
  let e := reviewEvent (appReview DecisionChangesRequested 1) MergeStateClean
  have he := h s e rfl rfl
  have hn : githubWrites s e ≠ (s, []) := by decide +kernel
  exact hn he

end Workflow.Witnesses.Round
