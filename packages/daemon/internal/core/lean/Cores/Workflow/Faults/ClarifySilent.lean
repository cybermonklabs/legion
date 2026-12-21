import Cores.Workflow.MergedRejectionRules
import Cores.Workflow.ClarifyFailure

/-!
# ClarifySilent: today's silence on a rejection that names no failed input

`rejectionTellSilent` is the copy's `rejectionTell` without the clarification (the line
`if decided && inputs.length != 1 then return some (ToldFailureClarification, inputs)`), which is S3's copy at
c7c0416bd312, before the engine's `clarifyAttestationFailure` (3e5132c7, `workflow/attestation.go:649-667`) was
ported; `tellSilent` is the copy's `tellRejection` through it. On integration task `c` reading `a` and `b`, a request
for changes that names no failed input, settled at a review (where the copy asks the clarification), the planted tell
tells no one and writes no told record.

- `refutes`: `MergedRejectionRules.TellRule` refuses it: the copy's `rejectionTell` names the clarification there
  (`ClarifyFailure.clarify_asked`), and no told record of its kind stands after the planted tell.
- `control`: the copy's `tellRejection` meets `TellRule` over every stepping (`tellRejection_rule`); `control_here`
  reads it on the same rejection, where the copy writes the told record, and on the rejection that names `a` failed,
  where both tell nothing.
-/

namespace Workflow.Faults.ClarifySilent

open Workflow Workflow.MergedRejectionRules Workflow.ClarifyFailure Workflow.ClarifyFailure.Witness

/-- The copy's `rejectionTell` without the clarification. -/
def rejectionTellSilent (s : State) (t : Task) (row : Row) (other : Nat) : Option (String × List String) := Id.run do
  if onMain t then
    return some (ToldFailureOnMain, [t.id])
  if implements t then
    return none
  let inputs := attestedInputs s t t.«at»
  if inputs.length == 0 then
    return none
  let (entry, _) := entryRun s.runs t.id (rolePlace t Reviewer) Reviewer
  let decided := decisionHeld row.decision
  let failed := failedInputs s t t.«at» entry.entry
  if failed.length > 0 && decided then
    return if onMainFailure s failed then some (ToldFailureOnMain, failed) else none
  if !decided && other > 0 then
    return some (ToldLinkedUndecided, [])
  if inputs.length == 1 && decided && onMainFailure s inputs then
    return some (ToldFailureOnMain, inputs)
  return none

/-- The copy's `tellRejection`, through the planted `rejectionTellSilent`. -/
def tellSilent (st : Stepping) (t : Task) (row : Row) (other : Nat) (by_ : String) : Stepping :=
  match rejectionTellSilent st.s t row other with
  | some (kind, failed) =>
    if kind == ToldFailureClarification then
      if by_ != byCompletion then tellClarification st t row failed else st
    else
      tellReviewerOnce st t row other kind (kind == ToldFailureOnMain && by_ != byCompletion) fun pull head =>
        if kind == ToldLinkedUndecided then linkedUndecidedWords pull head t.id else failureOnMainWords pull head t.id failed
  | none => st

/-- The planted `rejectionTellSilent` names nothing on the rejection that names no failed input, nor on the one that
names `a` failed; no told record stands before the tell. -/
theorem silent :
    rejectionTellSilent unnamed.s cTask rejected 0 = none ∧ rejectionTellSilent named.s cTask rejected 0 = none ∧
      unnamed.s.told = [] := by
  decide +kernel

/-- The fault fires: on the rejection that names no failed input, at a review, the planted tell changes nothing. -/
theorem fires : tellSilent unnamed cTask rejected 0 byOtherReview = unnamed := by
  unfold tellSilent
  rw [silent.1]

/-- CLOSED: `TellRule` refuses the planted tell: the copy's `rejectionTell` names the clarification, which a review
tells, and no told record stands after the planted tell. -/
theorem refutes : ¬ TellRule tellSilent := fun h => by
  obtain ⟨m, hm, -⟩ := h unnamed cTask rejected 0 byOtherReview _ clarify_asked.2.1 (fun _ => by decide)
  rw [fires, silent.2.2] at hm
  exact absurd hm List.not_mem_nil

/-- The control: the copy's tell meets `TellRule` over every stepping. -/
theorem control : TellRule tellRejection := tellRejection_rule

/-- The control on the same rejection: at a review the copy writes the told record of the clarification; on the
rejection that names `a` failed both tells change nothing. -/
theorem control_here :
    (tellRejection unnamed cTask rejected 0 byOtherReview).s.told.map (·.kind) = [ToldFailureClarification] ∧
      tellSilent named cTask rejected 0 byOtherReview = named ∧
      tellRejection named cTask rejected 0 byOtherReview = named := by
  refine ⟨?_, ?_, named_failure_asks_nothing.2.2.2.2 _⟩
  · rw [clarify_asked.2.2.2]
    rfl
  · unfold tellSilent
    rw [silent.2.1]

/-- info: 'Workflow.Faults.ClarifySilent.silent' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms silent
/-- info: 'Workflow.Faults.ClarifySilent.fires' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fires
/-- info: 'Workflow.Faults.ClarifySilent.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
/-- info: 'Workflow.Faults.ClarifySilent.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.ClarifySilent.control_here' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_here

end Workflow.Faults.ClarifySilent
