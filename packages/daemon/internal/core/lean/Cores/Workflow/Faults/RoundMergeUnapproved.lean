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

end Workflow.Faults.RoundMergeUnapproved
