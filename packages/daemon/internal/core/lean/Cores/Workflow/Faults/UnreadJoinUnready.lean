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

/-- The control: `t`'s join is not ready; the copy's pass leaves `t`; the plant returns it. -/
theorem control :
    (readInputs transitiveCase.s (transitiveCase.s.tasks.getD 2 default)).2 = false ∧
    (returnLacking transitiveCase).s.tasks.getD 2 default = tImpl ∧
    ((directNeedsPass transitiveCase).s.tasks.getD 2 default).state = TaskRunning ∧
    (transitiveCase.s.tasks.getD 2 default).state = TaskPassed := by
  decide +kernel

/-- `unread_waits_for_join` refuses the plant. -/
theorem refutes : ¬ WaitsWhileJoinUnready directNeedsPass := by
  intro h
  obtain ⟨hr, -, hp, ht⟩ := control
  have := h transitiveCase transitiveCase_contract 2 (by decide) hr (by decide +kernel)
  rw [this, ht] at hp
  exact absurd hp (by decide)

/-! ## Rows 8b and 5 as they read before the pull-moved return joined them -/

/-- Row 8b as main's #9982 states it (68f353c6): the settle's last pass leaves each task whose join is not ready. -/
def WaitsWhileJoinUnreadyAny (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, Contract st.s → ∀ j < st.s.tasks.length, (readInputs st.s (st.s.tasks.getD j default)).2 = false →
    (pass st).s.tasks.getD j default = st.s.tasks.getD j default

/-- Row 5 as main's #9982 states it (68f353c6): where the read lacks nothing, the start says no run stands. -/
def NamesLackingTwo (why : State → Task → Task → FailedInput) : Prop :=
  ∀ s t u,
    (readLacksInput s t = true →
      (why s t u).lacking = lackingInputs s t ∧ (why s t u).unread = false ∧ (why s t u).head = u.joinedHead) ∧
    (readLacksInput s t = false →
      (why s t u).unread = true ∧ (why s t u).lacking = [] ∧ (why s t u).head = u.passedHead)

/-- `transitiveCase` with `t`'s own head read at `head-t` and its own pull request pushed to `head-t2` after its pass
(`pullMovedAfterPass`, LEGION 2026-12-18 08:34Z). -/
def tMoved : Task :=
  { tImpl with joinedInputs := [{ key := "head:t", head := "head-t" }], pullHead := "head-t2" }

def movedCase : Stepping :=
  { s := { throughAttester TaskRunning with tasks := [iTask TaskRunning, nTask, tMoved] }, effects := [], «at» := 100 }

theorem movedCase_contract : Contract movedCase.s := by
  unfold Contract ImplementsAtSteps
  decide +kernel

/-- **Row 8b before the pull-moved return is false on the combined copy.** At `movedCase`, `t`'s join is not ready
(`i` runs again) and its own pull request moved after its pass: the copy's last pass returns `t` to its implementation
(running at place 1), so it does not leave it. -/
theorem row8b_counterexample : ¬ WaitsWhileJoinUnreadyAny returnLacking := by
  intro h
  have hj := h movedCase movedCase_contract 2 (by decide) (by decide +kernel)
  have hn : (returnLacking movedCase).s.tasks.getD 2 default ≠ movedCase.s.tasks.getD 2 default := by decide +kernel
  exact hn hj

/-- **Row 5 before the pull-moved return is false on the combined copy.** A task that implements nothing, whose need is
not in the plan (so its needs are not done and no read is due), is neither lacking nor unreadable: its return, the
pull-moved return, carries its passed head and says nothing of a run. -/
theorem row5_counterexample : ¬ NamesLackingTwo lackingWhy := by
  intro h
  have := (h (default : State) { (default : Task) with needs := ["x"] } default).2 (by decide +kernel)
  exact absurd this.1 (by decide +kernel)

/-- info: 'Workflow.Faults.UnreadJoinUnready.row8b_counterexample' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms row8b_counterexample
/-- info: 'Workflow.Faults.UnreadJoinUnready.row5_counterexample' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms row5_counterexample

/-- info: 'Workflow.Faults.UnreadJoinUnready.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.UnreadJoinUnready.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.UnreadJoinUnready
