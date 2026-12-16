import Cores.Workflow.Faults.HeadFailedIgnored
import Cores.Workflow.Rows.HeadFailedWhole

/-!
# The planted fault: a red settlement repeated at the same head returns the task again

Before LEGION's decision of 00:01Z the core read no task's last return: a second `head_failed` at the head it had
already returned for, with the start of that return not yet delivered, withdrew the start, counted another round and
owed a new start. `twiceStep` is that core: past the guard, every failure at the task's current head takes the
first-return arms (`branches`, the copy at 37303647 restricted to this event; the arms also record the return, which
`twiceStep` never reads). SettleWake's sequence runs on it: two red settlements of head `a1` on task `a`, with the start
of the first return not delivered between them (`afterFirst`).

`twice_refuted` refutes `HeadFailedWhole` for it on that state; `twice_returns_twice` is the control: the fault makes
two returns (rounds 2, two `owe_task`s over the two events) where the copy makes one. The last two examples run the
copy's repeat when the second settlement names a check the first did not: the check joins the last return, and the
claim of `a`'s step is told only once the start is delivered.
-/

namespace Workflow.Faults.HeadFailedTwice

open Workflow Workflow.Rows Workflow.Rows.HeadFailed Workflow.Faults.HeadFailedIgnored

/-- Today's double return: past the guard, every failure at the task's current head is a first return. -/
def twiceStep : StepFn := fun s ev =>
  if ev.kind = EventHeadFailed ∧ CurrentHead s ev.headFailed then branches s ev.«at» ev.headFailed else step s ev

/-- The first red settlement of head `a1` on `a`. -/
def firstRed : Event := NewHeadFailed 200 (ciAt "a" "a1")

/-- The second red settlement of the same head, naming the same checks. -/
def secondRed : Event := NewHeadFailed 201 (ciAt "a" "a1")

/-- The state after the first settlement: `a` returned, its start owed and not yet delivered. -/
def afterFirst : State := (step implementing firstRed).1

theorem afterFirst_contract : PlanContract afterFirst := by
  unfold PlanContract Contract ImplementsAtSteps ImplFirst; decide

/-- The fault breaks the repeat: at the head of `a`'s last return, naming no new check, it changes the state. -/
theorem twice_refuted : ¬ HeadFailedWhole twiceStep := by
  intro h
  have hrep := (h afterFirst 201 (ciAt "a" "a1") afterFirst_contract).2.2 (by decide) (by decide)
  exact absurd (hrep.1 (by decide)) (by decide)

/-- Control: on the first settlement the fault and the copy agree; on the second, with the start still owed, the
fault returns `a` again (rounds 2, a second `owe_task`), where the copy changes nothing. -/
theorem twice_returns_twice :
    let first := step implementing firstRed
    let fault := twiceStep afterFirst secondRed
    let copy := step afterFirst secondRed
    twiceStep implementing firstRed = first ∧ afterFirst.owed.map (·.task) = ["a"] ∧
      (afterFirst.tasks.getD 0 default).rounds = 1 ∧
      (fault.1.tasks.getD 0 default).rounds = 2 ∧
      ((first.2 ++ fault.2).filter (·.kind = EffectOweTask)).length = 2 ∧
      (copy.1.tasks.getD 0 default).rounds = 1 ∧ copy = (afterFirst, []) ∧
      ((first.2 ++ copy.2).filter (·.kind = EffectOweTask)).length = 1 := by
  decide

/-- Reachable: a second settlement naming a new check while the start is owed joins the check to the last return and
emits nothing; the runner delivers the start naming both. -/
theorem new_check_joins_while_owed :
    let out := step afterFirst (NewHeadFailed 201 { ciAt "a" "a1" with failing := ["lint"] })
    out.1 = { afterFirst with tasks := afterFirst.tasks.set 0 { afterFirst.tasks.getD 0 default with
                                                                 lastReturn := { head := "a1", failing := ["lint"] } } } ∧
      out.2 = [] := by
  decide

/-- Reachable: once the start is delivered (its owed row gone), the new check is told to the claim of `a`'s step, in
one tell, and nothing else is emitted. -/
theorem new_check_told_once_delivered :
    let s := { afterFirst with owed := [] }
    (step s (NewHeadFailed 201 { ciAt "a" "a1" with failing := ["lint"] })).2.map
        (fun e => (e.kind, e.tell.claim, e.tell.role, e.tell.task, e.tell.why)) =
      [(EffectTell, "LEG-7/implementer", "implementer", "a", "more checks fail at head a1 of task a of LEG-7: lint")] := by
  decide

/-- info: 'Workflow.Faults.HeadFailedTwice.twice_refuted' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms twice_refuted
/-- info: 'Workflow.Faults.HeadFailedTwice.twice_returns_twice' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms twice_returns_twice

end Workflow.Faults.HeadFailedTwice
