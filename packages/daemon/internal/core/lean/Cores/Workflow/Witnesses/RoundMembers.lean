import Cores.Workflow.RoundMembers
import Cores.Workflow.Witnesses.Round

/-!
# Linked pull requests cannot decide the task's review round

The fixtures vary whether the linked pull request at the same head is a draft. Raw reviews of either
pull request leave the state and effects unchanged. A linked approval cannot hold the round's wait.
-/

namespace Workflow.Witnesses.RoundMembers

open Workflow Workflow.Witnesses.Round

/-- `o/r#9`, open at `h2`, a draft where `draft`, with the decision `d`. -/
def linked9 (draft : Bool) (d : ReviewDecision := default) : PullRequest :=
  { (default : PullRequest) with state := PullRequestOpen, head := "h2", repo := "o/r", number := 9, draft, decision := d }

/-- Task `a` at its review, its own pull request open at `h2` and clean, no reviewer row, `o/r#9` linked. -/
def withLinked (draft : Bool) (d : ReviewDecision := default) : State :=
  { at_ 2 1 MergeStateClean with linked := [linked9 draft d] }

/-- A person's approval of `repo`#`number` at `h2`. -/
def personApproval (repo : String) (number : Int64) : Review :=
  { (default : Review) with repo, number, id := 21, state := DecisionApproved, head := "h2", canWrite := true,
                            submitted := 100 }

/-- The review event of `rv` on task `a`. -/
def reviewOf (rv : Review) : Event :=
  NewPullRequest 300 { task := "a", pullRequest := pull "h2" MergeStateClean, tells := false, cause := CauseReview,
                       review := rv }

/-- The decision the person's approval writes. -/
def approvedBy : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionApproved, head := "h2", person := true, review := 21, entry := 1 }

/-- The step at a person's approval of `o/r#9` at `h2`, `o/r#9` a draft where `draft`. -/
def linkedReview (draft : Bool) : State × List Effect := step (withLinked draft) (reviewOf (personApproval "o/r" 9))

/-- The step at a person's approval of the own pull request at `h2`, `o/r#9` a draft. -/
def ownReview : State × List Effect := step (withLinked true) (reviewOf (personApproval "acme/app" 7))

/-- A review of a linked draft leaves both pull requests and their decision rows untouched. -/
theorem draft_review_decides_itself :
    linkedReview true = (withLinked true, []) := by
  decide +kernel

/-- An open linked pull request does not share a webhook decision at the same head. -/
theorem member_review_shares :
    linkedReview false = (withLinked false, []) := by
  decide +kernel

/-- A review of the task's own pull request is also inert. -/
theorem own_review_skips_draft :
    ownReview = (withLinked true, []) := by
  decide +kernel

/-- A linked draft's approval waiting on its merge state holds no wait on GitHub. -/
theorem draft_approval_waits_nothing :
    roundWaits (withLinked true approvedBy) ((withLinked true approvedBy).tasks.getD 0 default) = false := by
  decide +kernel

/-- A linked approval holds no wait even when the linked pull request is not a draft. -/
theorem member_approval_waits :
    roundWaits (withLinked false approvedBy) ((withLinked false approvedBy).tasks.getD 0 default) = false := by
  decide +kernel

/-- info: 'Workflow.Witnesses.RoundMembers.draft_review_decides_itself' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms draft_review_decides_itself
/-- info: 'Workflow.Witnesses.RoundMembers.member_review_shares' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_review_shares
/-- info: 'Workflow.Witnesses.RoundMembers.own_review_skips_draft' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms own_review_skips_draft
/--
info: 'Workflow.Witnesses.RoundMembers.draft_approval_waits_nothing' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms draft_approval_waits_nothing
/-- info: 'Workflow.Witnesses.RoundMembers.member_approval_waits' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms member_approval_waits

end Workflow.Witnesses.RoundMembers
