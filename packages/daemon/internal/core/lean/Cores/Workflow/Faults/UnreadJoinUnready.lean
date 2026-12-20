import Cores.Workflow.Main9982Rules
import Cores.Workflow.Witnesses.Main9982

/-!
# UnreadJoinUnready: a task whose join is not ready is returned as unreadable

Main's merged #9982 (22fa0ba1, `workflow/attestation.go:1045-1047`): `unreadable` also needs the task's join to be ready
(`ReadInputs`): while an input it reads through a task that implements nothing still runs, no read could be asked, and
the task waits. The copy before read only the direct needs (`oldUnreadable`), and its settle (`directNeedsPass`)
returned such a task. On `transitiveCase` (`Witnesses.Main9982.throughAttester TaskRunning`: `t` implements and needs
`n`, done, which implements nothing and needs `i`, which runs again; `t` passed with no read and no run) the plant
returns `t`.

`refutes` reads `WaitsWhileJoinUnready` (`Main9982Rules.unread_waits_for_join`); `control`: `t`'s join is not ready, the
copy's pass leaves it, and the plant returns it.
-/

namespace Workflow.Faults.UnreadJoinUnready

open Workflow Workflow.Main9982Rules Workflow.Rows Workflow.Witnesses.Main9982

/-- The copy's `unreadable` before main's join-ready check. -/
def oldUnreadable (s : State) (t : Task) : Bool :=
  inputsDone s.tasks t && !readStands s t && !(latestRunAt s.runs t.id t.«at»).2

/-- The settle's last pass whose return case reads `oldUnreadable`. -/
def directNeedsPass (st : Stepping) : Stepping := Id.run do
  if !st.s.attests || st.s.lingers then
    return st
  let s0 := st.s
  let mut st := st
  for t in s0.tasks do
    let u := st.s.tasks.getD (taskIndex st.s.tasks t.id).1 default
    if s0.attests && !s0.lingers && !onMain t &&
        (t.state == TaskPassed || t.state == TaskRunning && t.wait == WaitAttestation && merges t) &&
        (readLacksInput s0 t || implements t && oldUnreadable s0 t) && lastImplementation u != 0 then
      st := returnInput st t.id (lastImplementation u) (lackingWhy s0 t u) default
  return st

def transitiveCase : Stepping := { s := throughAttester TaskRunning, effects := [], «at» := 100 }

theorem transitiveCase_contract : Contract transitiveCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- The control: `t`'s join is not ready and its pull request did not move; the copy's pass leaves `t`; the plant
returns it. -/
theorem control :
    (readInputs transitiveCase.s (transitiveCase.s.tasks.getD 2 default)).2 = false ∧
    pullMovedAfterPass (transitiveCase.s.tasks.getD 2 default) = false ∧
    (returnLacking transitiveCase).s.tasks.getD 2 default = tImpl ∧
    ((directNeedsPass transitiveCase).s.tasks.getD 2 default).state = TaskRunning ∧
    (transitiveCase.s.tasks.getD 2 default).state = TaskPassed := by
  decide +kernel

/-- `unread_waits_for_join` refuses the plant. -/
theorem refutes : ¬ WaitsWhileJoinUnready directNeedsPass := by
  intro h
  obtain ⟨hr, hm, -, hp, ht⟩ := control
  have := h transitiveCase transitiveCase_contract 2 (by decide) hr hm
  rw [this, ht] at hp
  exact absurd hp (by decide)

/-- info: 'Workflow.Faults.UnreadJoinUnready.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.UnreadJoinUnready.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.UnreadJoinUnready
