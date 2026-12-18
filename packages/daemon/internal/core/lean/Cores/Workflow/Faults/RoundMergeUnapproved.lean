import Cores.Workflow.Round
import Cores.Workflow.Witnesses.Round

/-!
# RoundMergeUnapproved: the approval counts where it does not stand

Three planted faults of G2 (INFRA-3570 R13, "an approval counts only for the commit it approves"; LEGION's Q1, Q4, Q7):

- `tellMerger` tells the merger to merge while the approval is pending: it drops `a.state == ""` from `merges`.
  `MergeToldOnlyWhereApproved` refuses it (`refutes_merge`).
- `forwardOn` ends the approval on an answer no read gave (#9524's B1): it drops `!f.read` from its guard.
  `UnreadComparisonKeepsPending` refuses it (`refutes_unread`).
- `forwardOn` carries the approval over a commit of its approver: it drops `!f.authors.contains a.approver`.
  `ApproverCommitEnds` refuses it (`refutes_approver`).

Each `control` is the copy's theorem; each `control_*_here` reads the copy on the same state.
-/

namespace Workflow.Faults.RoundMergeUnapproved

open Workflow Workflow.Round Workflow.Witnesses.Round

/-- The copy's `tellMerger`, telling merge whatever the approval's state. -/
def tellMerger (st : Stepping) (ti : Nat) : Stepping := Id.run do
  let t := st.s.tasks.getD ti default
  let pr := st.s.pullRequest
  let a := pr.approval
  if standing t != Merging || a.head == "" || pr.state != PullRequestOpen then return st
  let merges := t.reruns.isEmpty && (a.head == pr.head || carriedTo pr a.head)
  let status := if merges then "merge" else "hold"
  let told := status ++ "@" ++ pr.head
  if a.told == told then return st
  let st := { st with s.pullRequest.approval := { a with told } }
  let merger := claimOf st.s t t.«at»
  if merger == "" then return st
  let words := if merges then mergeMayWords pr pr.head else mergeHoldWords pr (holdWhy a t pr.head)
  return (emit st { (default : Effect) with
    kind := EffectRoleMessage, message := { «to» := merger, role := Merger, body := words } }).2

/-- The copy's `forwardOn`, reading an answer no read gave as a comparison that found a commit that is no forward
merge. -/
def forwardOnUnread (st : Stepping) (ti : Nat) (f : ForwardAnswer) : Stepping := Id.run do
  let pr := st.s.pullRequest
  let a := pr.approval
  if f.repo != pr.repo || f.number != pr.number || a.state != ApprovalPending || f.«from» != a.head ||
      f.head != a.«at» || f.head != pr.head || f.base != a.base then return st
  let st := (emit st { (default : Effect) with
    kind := EffectClose
    close := { kind := "comparison", subject := comparisonSubject st.s.issue pr, episode := a.asked,
               outcome := Core.Answered } }).2
  let st := { st with s.pullRequest.approval := { st.s.pullRequest.approval with asked := 0 } }
  let t := st.s.tasks.getD ti default
  if f.carries && !f.authors.contains a.approver then
    return Workflow.tellMerger st ti
  if f.carries then return endApproval st ti "a commit by the agent that approved" (stalePlaces st.s t false)
  return endApproval st ti "a commit that is no forward merge" (stalePlaces st.s t true)

/-- The copy's `forwardOn`, carrying the approval over every forward merge, its approver's commits included. -/
def forwardOnApprover (st : Stepping) (ti : Nat) (f : ForwardAnswer) : Stepping := Id.run do
  let pr := st.s.pullRequest
  let a := pr.approval
  if f.repo != pr.repo || f.number != pr.number || a.state != ApprovalPending || f.«from» != a.head ||
      f.head != a.«at» || f.head != pr.head || f.base != a.base || !f.read then return st
  let st := (emit st { (default : Effect) with
    kind := EffectClose
    close := { kind := "comparison", subject := comparisonSubject st.s.issue pr, episode := a.asked,
               outcome := Core.Answered } }).2
  let st := { st with s.pullRequest.approval := { st.s.pullRequest.approval with asked := 0 } }
  let t := st.s.tasks.getD ti default
  if f.carries then
    return Workflow.tellMerger { st with s.pullRequest.approval := { st.s.pullRequest.approval with state := "" } } ti
  return endApproval st ti "a commit that is no forward merge" (stalePlaces st.s t true)

/-- Task `a` at its merge, the approval of `h2` pending at `h2`. -/
def pendingHere : Stepping := stepping (atMerge (approval "h2" ApprovalPending "h2"))

/-- Task `a` at its merge, the approval of `h1` pending at `h2` on the comparison of episode 5. -/
def pending : Stepping := stepping (atMerge { approval "h1" ApprovalPending "h2" with asked := 5 })

/-- The answer of the comparison that no read gave. -/
def unread : ForwardAnswer := answer false false []

/-- The comparison's answer: every commit a forward merge, one of them by the approver. -/
def byApprover : ForwardAnswer := answer true true [Workflow.Witnesses.Round.reviewerClaim]

/-- The fault fires: the planted `tellMerger` tells merge at `h2` while the approval is pending. -/
theorem fires_merge :
    (tellMerger pendingHere 0).s.pullRequest.approval.told = "merge@" ++ pendingHere.s.pullRequest.head ∧
    pendingHere.s.pullRequest.approval.told ≠ "merge@" ++ pendingHere.s.pullRequest.head ∧
    pendingHere.s.pullRequest.approval.state ≠ "" := by
  decide +kernel

/-- CLOSED: `MergeToldOnlyWhereApproved` refuses a merger told to merge while the approval is pending. -/
theorem refutes_merge : ¬ MergeToldOnlyWhereApproved tellMerger := fun h =>
  fires_merge.2.2 (h pendingHere 0 fires_merge.1 fires_merge.2.1).1

theorem control_merge : MergeToldOnlyWhereApproved Workflow.tellMerger := tellMerger_merge_only_where_approved

/-- The control on the same state: the copy tells the merger to hold. -/
theorem control_merge_here : (Workflow.tellMerger pendingHere 0).s.pullRequest.approval.told = "hold@h2" := by
  decide +kernel

/-- The fault fires: the planted `forwardOn` ends the approval on the answer no read gave. -/
theorem fires_unread :
    unread.read = false ∧ (forwardOnUnread pending 0 unread).s.pullRequest.approval.state = ApprovalEnded ∧
    pending.s.pullRequest.approval.state = ApprovalPending := by
  decide +kernel

/-- CLOSED: `UnreadComparisonKeepsPending` refuses an approval ended on an unread comparison. -/
theorem refutes_unread : ¬ UnreadComparisonKeepsPending forwardOnUnread := fun h => by
  have e := h pending 0 unread fires_unread.1
  have f := fires_unread.2.1
  rw [e, fires_unread.2.2] at f
  exact absurd f (by decide)

theorem control_unread : UnreadComparisonKeepsPending forwardOn := forwardOn_unread_keeps_pending

/-- The control on the same state: the copy keeps the approval pending. -/
theorem control_unread_here : (forwardOn pending 0 unread).s.pullRequest.approval.state = ApprovalPending := by
  decide +kernel

/-- The fault fires: the planted `forwardOn` keeps the approval standing over the approver's own commit. -/
theorem fires_approver : (forwardOnApprover pending 0 byApprover).s.pullRequest.approval.state = "" := by
  decide +kernel

/-- CLOSED: `ApproverCommitEnds` refuses an approval carried over its approver's commit. -/
theorem refutes_approver : ¬ ApproverCommitEnds forwardOnApprover := fun h => by
  have e := h pending 0 byApprover rfl rfl rfl (by decide +kernel) rfl rfl rfl rfl rfl (by decide +kernel)
  rw [fires_approver] at e
  exact absurd e (by decide)

theorem control_approver : ApproverCommitEnds forwardOn := forwardOn_approver_commit_ends

/-- The control on the same state: the copy ends the approval. -/
theorem control_approver_here : (forwardOn pending 0 byApprover).s.pullRequest.approval.state = ApprovalEnded := by
  decide +kernel

/-- info: 'Workflow.Faults.RoundMergeUnapproved.fires_merge' depends on axioms: [propext] -/
#guard_msgs in #print axioms fires_merge
/-- info: 'Workflow.Faults.RoundMergeUnapproved.refutes_merge' depends on axioms: [propext] -/
#guard_msgs in #print axioms refutes_merge
/-- info: 'Workflow.Faults.RoundMergeUnapproved.control_merge' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_merge
/-- info: 'Workflow.Faults.RoundMergeUnapproved.control_merge_here' depends on axioms: [propext] -/
#guard_msgs in #print axioms control_merge_here
/-- info: 'Workflow.Faults.RoundMergeUnapproved.fires_unread' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_unread
/-- info: 'Workflow.Faults.RoundMergeUnapproved.refutes_unread' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_unread
/-- info: 'Workflow.Faults.RoundMergeUnapproved.control_unread' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_unread
/-- info: 'Workflow.Faults.RoundMergeUnapproved.control_unread_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_unread_here
/-- info: 'Workflow.Faults.RoundMergeUnapproved.fires_approver' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires_approver
/-- info: 'Workflow.Faults.RoundMergeUnapproved.refutes_approver' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_approver
/-- info: 'Workflow.Faults.RoundMergeUnapproved.control_approver' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_approver
/-- info: 'Workflow.Faults.RoundMergeUnapproved.control_approver_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_approver_here

end Workflow.Faults.RoundMergeUnapproved
