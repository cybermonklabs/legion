import Cores.Workflow.Round
import Cores.Workflow.Witnesses.Round

/-!
# RoundMergeUnapproved: the merger is told to merge while the approval reads no

A planted fault of G2 (INFRA-3570 spec v117, R13: "the merger reads it when it merges a head"; A8), as S3's Go
c2101c3a reads it (`core/workflow/approval.go:150` and `:156`: a line with no reviewer's step merges on no):

- `tellMerger` tells the merger to merge whatever the approval reads: it drops `pr.approval.yes` from `merges`, on a line
  with a reviewer's step too. `MergeOnlyOnYes` refuses it (`refutes_merge`).

S3's two faults of the read of new commits (an answer no read gave that ends the approval, `refutes_unread`; an
approval carried over a commit of its approver, `refutes_approver`) are gone with the comparison: since INFRA-3570 spec
v117, R13, with the owner's answer to D7, no read of new commits exists and no reset reads who approved.

`control_merge` is the copy's theorem; `control_merge_here` reads the copy on the same state. The state's approval
reads no after a reset (`resetWhy`): since c2101c3a a no that never reset tells the merger nothing
(`approval.go:151-155`), so the copy's hold is read where a reset left the no.
-/

namespace Workflow.Faults.RoundMergeUnapproved

open Workflow Workflow.Round Workflow.Witnesses.Round

/-- The copy's `tellMerger`, telling merge whatever the approval reads. -/
def tellMerger (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  if standing t != Merging || pr.state != PullRequestOpen then return st
  let merges := t.reruns.isEmpty
  let status := if merges then "merge" else "hold"
  let told := status ++ "@" ++ pr.head
  if pr.mergerTold == told then return st
  let st := { st with s.pullRequest.mergerTold := told }
  let merger := claimOf st.s t t.«at»
  if merger == "" then return st
  let words := if merges then mergeMayWords pr pr.head else mergeHoldWords pr (holdWhy pr t)
  return (emit st { (default : Effect) with
    kind := EffectRoleMessage, message := { «to» := merger, role := Merger, body := words } }).2

/-- Task `a` at its merge, the approval of its own pull request reading no after a dismissal, no stale step running
again. -/
def unapproved : Stepping :=
  stepping { atMerge (approval false) with
             pullRequest := { (atMerge (approval false)).pullRequest with resetWhy := "a review was dismissed" } }

/-- The fault fires: the planted `tellMerger` tells merge at `h2` while the approval reads no. -/
theorem fires_merge :
    (tellMerger unapproved 0).s.pullRequest.mergerTold = "merge@" ++ unapproved.s.pullRequest.head ∧
    unapproved.s.pullRequest.mergerTold ≠ "merge@" ++ unapproved.s.pullRequest.head ∧
    unapproved.s.pullRequest.approval.yes = false := by
  decide +kernel

/-- CLOSED: `MergeOnlyOnYes` refuses a merger told to merge while the approval reads no on a line with a reviewer's
step. -/
theorem refutes_merge : ¬ MergeOnlyOnYes tellMerger := fun h => by
  rcases (h unapproved 0 fires_merge.1 fires_merge.2.1).1 with hy | hz
  · exact Bool.false_ne_true (fires_merge.2.2.symm.trans hy)
  · exact absurd hz (by decide +kernel)

theorem control_merge : MergeOnlyOnYes Workflow.tellMerger := tellMerger_merges_only_on_yes

/-- The control on the same state: the copy tells the merger to hold. -/
theorem control_merge_here : (Workflow.tellMerger unapproved 0).s.pullRequest.mergerTold = "hold@h2" := by
  decide +kernel

/-! ## The old texts of G2 that S3's Go c2101c3a made false, on the copy

The plants that put back the old behaviour are `Faults/MergerHoldsWithoutReviewer.lean` (the merger held on a line
with no reviewer's step) and `Faults/LegacyApprovalDropped.lean` (no legacy carry). -/

open Workflow.Rows.Fixtures (task issue run implementer)

/-- Implement (1) and merge (2): no reviewer's step. -/
def unreviewedLine : List LineStep := [implementer, merger]

/-- Task `a` at its merge on `unreviewedLine`, its own pull request open at `h2`, the approval reading no. -/
def unreviewed : Stepping :=
  stepping { issue [task "a" unreviewedLine 2] [run "a" 1 Implementer 1] with
             pullRequest := pull "h2" MergeStateClean }

/-- `MergeOnlyOnYes` through `MergeMay` before c2101c3a: the approval reads yes, no exception. -/
def MergeOnlyOnYesOld (tell : Stepping → Nat → Stepping) : Prop :=
  ∀ st ti, (tell st ti).s.pullRequest.mergerTold = "merge@" ++ st.s.pullRequest.head →
    st.s.pullRequest.mergerTold ≠ "merge@" ++ st.s.pullRequest.head →
    st.s.pullRequest.approval.yes = true ∧ (st.s.tasks.getD ti default).reruns = []

/-- G2 (1)'s old `MergeMay` is false of the copy (Go `core/workflow/approval.go:150` and `:156` at c2101c3a): a line
with no reviewer's step merges on no. -/
theorem merge_may_old_false : ¬ MergeOnlyOnYesOld Workflow.tellMerger := fun h => by
  have hx : (Workflow.tellMerger unreviewed 0).s.pullRequest.mergerTold = "merge@" ++ unreviewed.s.pullRequest.head ∧
      unreviewed.s.pullRequest.mergerTold ≠ "merge@" ++ unreviewed.s.pullRequest.head ∧
      unreviewed.s.pullRequest.approval.yes = false := by
    decide +kernel
  have e := (h unreviewed 0 hx.1 hx.2.1).1
  rw [hx.2.2] at e
  cases e

/-- `tellMerger_told`'s old text is false of the copy on the same state: neither the old mark nor `hold`. -/
theorem tellMerger_told_old_false :
    ¬ ∀ st ti, (Workflow.tellMerger st ti).s.pullRequest.mergerTold = st.s.pullRequest.mergerTold ∨
      (Workflow.tellMerger st ti).s.pullRequest.mergerTold =
        (if (st.s.pullRequest.approval.yes && (st.s.tasks.getD ti default).reruns.isEmpty) = true then "merge"
         else "hold") ++ "@" ++ st.s.pullRequest.head := fun h => by
  have e := h unreviewed 0
  revert e
  decide +kernel

/-- A person's approval of `h2` on the reviewer's row. -/
def approvedH2 : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionApproved, head := "h2", person := true }

/-- Task `a` at its merge with no saved approval (a pre-upgrade task), the reviewer's row approving `h2`. -/
def legacy : Stepping := stepping (withRow (atMerge (approval false)) approvedH2)

/-- A forward move of `acme/app#7` to `h3`, no new work (a merge of main). -/
def forward : PullRequestEvent :=
  { task := "a", pullRequest := { pull "h3" MergeStateClean with base := "main" }, tells := false }

/-- `ChangeKeeps` before c2101c3a: a change that is no reset event leaves the approval as it was, no exception. -/
def ChangeKeepsOld (chg : Stepping → Nat → PullRequestEvent → Stepping) : Prop :=
  ∀ st ti p, State.ownsPullRequest st.s p.pullRequest = true →
    resetBy (.change st.s.pullRequest p.pullRequest p.newWork) = none →
    (chg st ti p).s.pullRequest.approval = st.s.pullRequest.approval

/-- G2 (3)'s old text is false of the copy (Go `carryLegacyApproval`, `core/workflow/approval.go:531-550`, called at
`:512-514`): the forward move carries the pre-upgrade approval to yes at `h2`. -/
theorem change_keeps_old_false : ¬ ChangeKeepsOld changeOn := fun h => by
  have e := h legacy 0 forward (by decide +kernel) (by decide +kernel)
  revert e
  decide +kernel

/-- `changeOn_own`'s old text is false of the copy on the same move: the old right side leaves the approval no. -/
theorem changeOn_own_old_false :
    ¬ ∀ st ti p, State.ownsPullRequest st.s p.pullRequest = true →
      changeOn st ti p = Workflow.tellMerger (resetOn (ownTaken st p) ti
        (.change st.s.pullRequest (ownTaken st p).s.pullRequest p.newWork)) ti := fun h => by
  have e := congrArg (fun x : Stepping => x.s.pullRequest.approval) (h legacy 0 forward (by decide +kernel))
  revert e
  decide +kernel

/-- info: 'Workflow.Faults.RoundMergeUnapproved.fires_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_merge
/--
info: 'Workflow.Faults.RoundMergeUnapproved.refutes_merge' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms refutes_merge
/-- info: 'Workflow.Faults.RoundMergeUnapproved.control_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_merge
/--
info: 'Workflow.Faults.RoundMergeUnapproved.control_merge_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_merge_here
/--
info: 'Workflow.Faults.RoundMergeUnapproved.merge_may_old_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms merge_may_old_false
/--
info: 'Workflow.Faults.RoundMergeUnapproved.tellMerger_told_old_false' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms tellMerger_told_old_false
/--
info: 'Workflow.Faults.RoundMergeUnapproved.change_keeps_old_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms change_keeps_old_false
/--
info: 'Workflow.Faults.RoundMergeUnapproved.changeOn_own_old_false' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms changeOn_own_old_false

end Workflow.Faults.RoundMergeUnapproved
