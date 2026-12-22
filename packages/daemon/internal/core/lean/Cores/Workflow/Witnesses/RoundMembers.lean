import Cores.Workflow.RoundMembers
import Cores.Workflow.Witnesses.Round

/-!
# The table of a linked pull request at the head of the task's own (W2; CoreDeletions' gap 8)

Task `a` of `Witnesses/Round.lean` stands at its review (place 2, the reviewer's run of entry 1), its own pull request
`acme/app#7` open at `h2` and clean, no reviewer row yet. `o/r#9` is linked, open at the same head `h2`, a draft or
not. Each case is read on the copy's step at a person's approval of `h2` (a review event at 300).

- `draft_review_decides_itself`: a person approves `o/r#9`, a draft. It is outside the round (`mergesInRound`), so it
  decides itself alone: no reviewer row is written, the own pull request's approval stays no, `o/r#9` holds the
  approval, and its approval asks no read of GitHub's merge state (no effect at all).
- `member_review_shares` (the control): the same with `o/r#9` no draft. It is a member, so its review decides the own
  pull request at the head too: the reviewer's row holds the approval, the own pull request's approval reads yes, and
  the step asks no read of GitHub's merge state (CoreDeletions-2's 4acf7572: the engine asks it; before, `o/r#9`'s
  approval waiting on its merge state had the round ask the read).
- `own_review_skips_draft`: a person approves the own pull request while `o/r#9`, a draft at the same head, is linked.
  The review decides the own pull request and leaves the draft undecided.
- `draft_approval_waits_nothing`, `member_approval_waits` (the control): a round whose only approval waiting on its
  merge state is `o/r#9`'s waits on GitHub where `o/r#9` is a member, and not where it is a draft.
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

/-- A linked draft at the head decides itself alone, and its approval asks no read of GitHub's merge state. -/
theorem draft_review_decides_itself :
    (linkedReview true).1.rows = [] ∧ (linkedReview true).1.pullRequest.approval.yes = false ∧
      (linkedReview true).1.linked.map (·.decision) = [approvedBy] ∧ (linkedReview true).2 = [] := by
  decide +kernel

/-- The control: a member of the round at the head decides the own pull request too; the step asks no read of GitHub's
merge state (4acf7572). -/
theorem member_review_shares :
    (linkedReview false).1.rows.map (·.decision) = [approvedBy] ∧
      (linkedReview false).1.pullRequest.approval.yes = true ∧
      (linkedReview false).1.linked.map (·.decision) = [approvedBy] ∧
      (linkedReview false).2 = [] := by
  decide +kernel

/-- The own pull request's review decides it, and leaves the linked draft at the same head undecided. -/
theorem own_review_skips_draft :
    ownReview.1.rows.map (·.decision) = [approvedBy] ∧ ownReview.1.pullRequest.approval.yes = true ∧
      ownReview.1.linked.map (·.decision) = [default] ∧ ownReview.2 = [] := by
  decide +kernel

/-- A linked draft's approval waiting on its merge state holds no wait on GitHub. -/
theorem draft_approval_waits_nothing :
    roundWaits (withLinked true approvedBy) ((withLinked true approvedBy).tasks.getD 0 default) = false := by
  decide +kernel

/-- The control: a member's approval waiting on its merge state holds the round's wait on GitHub. -/
theorem member_approval_waits :
    roundWaits (withLinked false approvedBy) ((withLinked false approvedBy).tasks.getD 0 default) = true := by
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
