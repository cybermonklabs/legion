import Cores.ProgressLine.Workflow.Rows.Frame

namespace ProgressLine
open _root_.Workflow

/-!
# What entering a task leaves of its state, wait and passed head

`enter_fields`: entering `t`, written at its index, at a step that is neither its retro nor its merge,
leaves there a task with `t`'s passed head, `t`'s state or the wait on open children
(`TaskAwaitingChildren`), and `t`'s wait or the wait on a busy agent (`WaitAgent`).
-/

namespace Workflow.Rows

open Workflow

set_option linter.unusedSimpArgs false

/-- `u` is `t` as an entry leaves it: the same passed head, state or the children's wait, wait or the
agent's wait. -/
def Entered (t u : Task) : Prop :=
  u.passedHead = t.passedHead ∧ (u.state = t.state ∨ u.state = TaskAwaitingChildren) ∧
    (u.wait = t.wait ∨ u.wait = WaitAgent)

theorem Entered.refl (t : Task) : Entered t t := by sorry

theorem enterReady_tasks_eq (st : Stepping) (t : Task) (step : LineStep) (claim : String) (mb : Bool) (c : Handoff)
    (reason : String) (ended : Notice) (fromAgent : Bool) (failed : FailedInput) (hm : step.phase ≠ Merging) :
    (enterReady st t step claim mb c reason ended fromAgent failed).s.tasks = st.s.tasks := by sorry

theorem putTask_getD_same {l : List Task} {k : Nat} {u : Task} (h : k < l.length) : (putTask l k u).getD k default = u := by sorry

/-- Entering `t`, written at its index `k`, at a step that is neither its retro nor its merge. -/
theorem enter_fields (st : Stepping) (t : Task) (mb : Bool) (c : Handoff) (reason : String) (ended : Notice)
    (k : Nat) (hkk : (taskIndex st.s.tasks t.id).1 = k) (hkl : k < st.s.tasks.length)
    (hget : st.s.tasks.getD k default = t)
    (hr : (stepAt t t.«at»).1.phase ≠ Retro) (hm : (stepAt t t.«at»).1.phase ≠ Merging) :
    Entered t ((enter st t mb c reason ended).s.tasks.getD k default) := by sorry

end Workflow.Rows

end ProgressLine
