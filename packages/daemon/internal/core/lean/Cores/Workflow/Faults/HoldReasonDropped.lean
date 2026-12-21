import Cores.Workflow.Proofs
import Cores.Workflow.Witnesses.Round

/-!
# HoldReasonDropped: a children hold of a review's request for changes drops its words

The planted fault of `awaitChildren` before CoreDeletions-2's 59e7a828 and 839b3874 (Go `awaitChildren` and
`heldCause`, `core/workflow/tree.go` and `words_tree.go` at fa84a527): the hold read no reason of the move. A review's
request for changes that returned the task into a hold on its open children named only "a review asked for changes",
and the `await_children` owe carried no reason, where the engine's move on a rejected round named the request's words
(main's `awaiting_children.go`, `causeOf`). Since 59e7a828 `holdsStart` and `awaitChildren` take `reason` from `enter`,
`heldCause` names it, and since 839b3874 the owe carries it (`core/workflow/tree.go` at 1d26d7c0). The old function is
the copy's with the reason dropped: `heldCause` with no words is the old cause, and an owe with no reason the old owe.

Task `a` of `Witnesses/Round.lean`'s issue, returned to its implementation (1) by its reviewer's request for changes
"rename the widget", the step left reviewing, one child of the issue open (`LEG-8`, todo).

- `NamesReason`: a hold made from reviewing, moved back with words, emits an `await_children` owe carrying the words,
  and its wait names "a review asked for changes: " and the words.
- `fires`: the old hold emits no such owe and its wait names "a review asked for changes" alone.
- `refutes`: the old hold breaks `NamesReason`; `control`: the copy meets it (`awaitChildren_eq`).
- `control_here`: the copy's hold on the same stepping names the words; and the copy's settle of the reviewer's
  completion, the round rejected with those words, returns `a` to 1 awaiting its children, the wait naming the words
  and the `await_children` owe carrying them.
-/

namespace Workflow.Faults.HoldReasonDropped

open Workflow Workflow.Witnesses.Round
open Workflow.Rows.Fixtures (task)

/-- The copy's `awaitChildren` before 59e7a828 and 839b3874: the move's reason is dropped. -/
def awaitChildrenOld (st : Stepping) (ti : Nat) (t : Task) (movedBack : Bool) (carried : Handoff) (_reason : String)
    (ended : Notice) : Stepping :=
  Workflow.awaitChildren st ti t movedBack carried "" ended

/-- A hold made from reviewing, moved back with words (`reason`), emits an `await_children` owe carrying them, and its
wait names the request's words (Go 59e7a828 and 839b3874). -/
def NamesReason (aw : Stepping → Nat → Task → Bool → Handoff → String → Notice → Stepping) : Prop :=
  ∀ st ti t c reason ended, ended.phase = Reviewing → reason ≠ "" →
    (aw st ti t true c reason ended).effects.any
        (fun f => f.kind == EffectAwaitChildren && f.owe.reason == reason) = true ∧
      (aw st ti t true c reason ended).s.childrenWait.reason =
        childrenWaitReason st.s.issue ("a review asked for changes: " ++ reason) st.s.openChildren

/-- The words of the reviewer's request for changes. -/
def words : String := "rename the widget"

/-- The child of the issue that is open. -/
def child : OpenChild := { key := "LEG-8", status := "todo", cycle := "" }

/-- The reviewer's step ended: the move left reviewing. -/
def reviewEnded : Notice := { (default : Notice) with kind := "phase-finished", phase := Reviewing, role := Reviewer }

/-- The request for changes recorded by the reviewer's first completion at `h2`. -/
def rejected : ReviewDecision :=
  { (default : ReviewDecision) with state := DecisionChangesRequested, head := "h2", body := words, entry := 1 }

def row : Row := { Workflow.Witnesses.Round.reviewRow rejected with completed := 200, verdict := VerdictFail }

/-- Task `a` at its review (2), the reviewer's row holding `rejected`, `child` open. -/
def atReviewOpen : Stepping :=
  stepping { at_ 2 1 MergeStateClean with rows := [row], openChildren := [child] }

/-- Task `a` returned to its implementation (1), its count of returns raised. -/
def returned : Task := { task "a" line 1 with pass := 1 }

/-- The fault fires: the old hold of the returned task emits no `await_children` owe carrying the words, and its wait
names the request for changes without them. -/
theorem fires :
    (awaitChildrenOld atReviewOpen 0 returned true default words reviewEnded).effects.any
        (fun f => f.kind == EffectAwaitChildren && f.owe.reason == words) = false ∧
      (awaitChildrenOld atReviewOpen 0 returned true default words reviewEnded).s.childrenWait.reason =
        childrenWaitReason atReviewOpen.s.issue "a review asked for changes" atReviewOpen.s.openChildren := by
  decide +kernel

/-- CLOSED: `NamesReason` refuses the old hold. -/
theorem refutes : ¬ NamesReason awaitChildrenOld := fun h => by
  obtain ⟨h1, -⟩ := h atReviewOpen 0 returned default words reviewEnded rfl (by decide)
  exact absurd (h1.symm.trans fires.1) (by decide)

/-- The control: the copy meets `NamesReason` (`awaitChildren_eq`). -/
theorem control : NamesReason Workflow.awaitChildren := by
  intro st ti t c reason ended hph hr
  obtain ⟨cs, h⟩ := awaitChildren_eq st ti t true c reason ended
  rw [h]
  constructor
  · simp
  · simp [heldCause, hph, hr]

/-- The control on the same stepping: the copy's hold names the words. And the copy's settle of the reviewer's
completion at `atReviewOpen`, the round rejected in `words`, returns `a` to 1 awaiting its children, its wait naming the
words and its `await_children` owe carrying them. -/
theorem control_here :
    (Workflow.awaitChildren atReviewOpen 0 returned true default words reviewEnded).effects.any
        (fun f => f.kind == EffectAwaitChildren && f.owe.reason == words) = true ∧
      (Workflow.awaitChildren atReviewOpen 0 returned true default words reviewEnded).s.childrenWait.reason =
        childrenWaitReason atReviewOpen.s.issue ("a review asked for changes: " ++ words) atReviewOpen.s.openChildren ∧
      (Workflow.settleRound atReviewOpen 0 row byCompletion 300 default reviewEnded default 1).s.tasks.map
        (fun u => (u.«at», u.state)) = [(1, TaskAwaitingChildren)] ∧
      (Workflow.settleRound atReviewOpen 0 row byCompletion 300 default reviewEnded default 1).s.childrenWait.reason =
        childrenWaitReason atReviewOpen.s.issue ("a review asked for changes: " ++ words) atReviewOpen.s.openChildren ∧
      (Workflow.settleRound atReviewOpen 0 row byCompletion 300 default reviewEnded default 1).effects.any
        (fun f => f.kind == EffectAwaitChildren && f.owe.reason == words) = true := by
  decide +kernel

/-- info: 'Workflow.Faults.HoldReasonDropped.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.HoldReasonDropped.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.HoldReasonDropped.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldReasonDropped.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.HoldReasonDropped
