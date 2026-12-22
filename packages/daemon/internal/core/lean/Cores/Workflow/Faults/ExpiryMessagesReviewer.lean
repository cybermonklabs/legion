import Cores.Workflow.Witnesses.Round

/-!
# ExpiryMessagesReviewer: the expiry of a deferred merge-state read messages the reviewer

The planted fault of `tellStuckMergeState` before c2101c3a (at 896d456b it always sent the reviewer
`stuckRoleMessageWords` and the owner's notice named no topic): told at the expiry of a deferred merge-state read, a
round stuck on GitHub's merge state messaged its reviewer, who can do nothing about GitHub's answer. Since c2101c3a, at
that expiry (`byDeferredReviewExpired`) the reviewer gets no role message and the owner's notice names the reviewer's
topic instead (Go `core/workflow/review.go:869-876` and `:887-888` at c2101c3a).

Task `a` of `Witnesses/Round.lean` at its review (2), its own pull request `acme/app#7` open at `h2`, the reviewer's
row approving `h2`; its round is stuck on GitHub's merge state (`BLOCKED` at `h2`), told nothing yet.

- `ExpiryTellsOwnerOnly`: told at the expiry, the round emits the owner's notice alone.
- `fires`: the old function also messages the reviewer. `refutes`: it breaks `ExpiryTellsOwnerOnly`.
- `control`: the copy meets it; `control_here`: the copy's notice names the reviewer's topic, and told at a read of the
  merge state the copy still messages the reviewer.
-/

namespace Workflow.Faults.ExpiryMessagesReviewer

open Workflow Workflow.Witnesses.Round

/-- The copy's `tellStuckMergeState` before c2101c3a: the reviewer is messaged whatever the fact. -/
def tellStuckMergeStateOld (st : Stepping) (t : Task) (row : Row) (r : Round) (by_ : String) : Stepping := Id.run do
  let mut st := st
  let mut row := row
  let mut d := row.decision
  if r.other > 0 then
    d := (st.s.linked.getD (r.other - 1) default).decision
  let mut finding : StuckTold := { state := r.state, hold := "" }
  if r.hold != "" then
    finding := { state := "", hold := r.hold }
  let findings := toldFindings d r.head
  if findings.contains finding then
    return st
  let reviewer := Workflow.reviewerClaim st.s t
  if reviewer != "" && isIssueKey st.s.issue then
    st := (emit st { (default : Effect) with
      kind := EffectRoleMessage
      message := { «to» := reviewer, role := Reviewer, body := stuckRoleMessageWords r.reason } }).2
  d := { d with toldHead := r.head, toldState := r.state, told := findings ++ [finding] }
  if r.other > 0 then
    let linked := st.s.linked
    st := { st with s.linked := linked.set (r.other - 1) { linked.getD (r.other - 1) default with decision := d } }
  else
    row := { row with decision := d }
    st := { st with s.rows := putRow st.s.rows row }
  st := (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at», summary := by_, why := r.reason } }).2
  return st

/-- The reviewer's approval of `h2`. -/
def approvesH2 : ReviewDecision := { (default : ReviewDecision) with state := DecisionApproved, head := "h2" }

/-- Task `a` at its review, the reviewer's row approving `h2`. -/
def atReview : Stepping := stepping (withRow (at_ 2 1 MergeStateClean) approvesH2)

/-- Task `a` at its review (2). -/
def reviewing : Task := atReview.s.tasks.getD 0 default

/-- The round stuck on GitHub's merge state, `BLOCKED` at `h2`. -/
def blocked : Round :=
  { outcome := .roundStuck, cause := .stuckMergeState, head := "h2", state := "BLOCKED", hold := "",
    reason := "GitHub reads head h2 blocked", body := "", other := 0 }

/-- c2101c3a: told at the expiry of a deferred merge-state read, the stuck round emits the owner's notice alone. -/
def ExpiryTellsOwnerOnly (tsm : Stepping → Task → Row → Round → String → Stepping) : Prop :=
  (tsm atReview reviewing (reviewRow approvesH2) blocked byDeferredReviewExpired).effects.map (·.kind) = [EffectNotice]

/-- The fault fires: the old function messages the reviewer too. -/
theorem fires :
    (tellStuckMergeStateOld atReview reviewing (reviewRow approvesH2) blocked byDeferredReviewExpired).effects.map
        (·.kind) ≠ [EffectNotice] ∧
      (tellStuckMergeStateOld atReview reviewing (reviewRow approvesH2) blocked byDeferredReviewExpired).effects.map
        (·.kind) = [EffectRoleMessage, EffectNotice] := by
  decide +kernel

/-- CLOSED: `ExpiryTellsOwnerOnly` refuses the old function. -/
theorem refutes : ¬ ExpiryTellsOwnerOnly tellStuckMergeStateOld := fun h => fires.1 h

/-- The control: the copy meets `ExpiryTellsOwnerOnly`. -/
theorem control : ExpiryTellsOwnerOnly tellStuckMergeState := by
  unfold ExpiryTellsOwnerOnly
  decide +kernel

/-- The control: the copy's notice names the reviewer's topic; at a read of the merge state it messages the reviewer. -/
theorem control_here :
    (tellStuckMergeState atReview reviewing (reviewRow approvesH2) blocked byDeferredReviewExpired).effects.map
        (·.notice.topic) = [roleTopicPrefix ++ "LEG-7/reviewer"] ∧
      (tellStuckMergeState atReview reviewing (reviewRow approvesH2) blocked byMergeState).effects.map (·.kind) =
        [EffectRoleMessage, EffectNotice] := by
  decide +kernel

/-- info: 'Workflow.Faults.ExpiryMessagesReviewer.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ExpiryMessagesReviewer.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ExpiryMessagesReviewer.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/--
info: 'Workflow.Faults.ExpiryMessagesReviewer.control_here' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ExpiryMessagesReviewer
