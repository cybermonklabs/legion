import Cores.Workflow.Step

namespace Workflow.NoObsoleteHold

/-- The child-input check cannot suppress an explicit task's start at any place, including retro
and merge, regardless of which children are open or still in the workflow. This is about the
child-input check, not whether the worker or another input is ready. -/
theorem explicit_start_no_child_wait (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff)
    (reason : String) (ended : Notice) (h : st.s.explicitPlan = true) :
    holdsStart st t movedBack carried reason ended = (false, st) := by
  unfold holdsStart
  cases taskIndex st.s.tasks t.id
  simp [terminalHold, acceptanceHoldOf, childrenHold, childrenAreTaskInputs, h]

/-- When both the issue's and the selected task's pull requests are merged to main, neither
child-input check can hold the start. Merging into another issue's branch does not qualify. -/
theorem own_merged_start_no_child_wait (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff)
    (reason : String) (ended : Notice) (hi : mergedToMain st.s.pullRequest = true)
    (ht : ownTaskPullMerged st.s t = true) :
    holdsStart st t movedBack carried reason ended = (false, st) := by
  unfold holdsStart
  cases taskIndex st.s.tasks t.id
  simp [terminalHold, acceptanceHoldOf, childrenHold, childrenAreTaskInputs, hi, ht]

/-- A saved child start does not stand in an opened step. An already-entered retro has no
such wait and keeps the same entry through settle and delivery (`MigratedTerminal`). -/
theorem saved_child_start_not_standing (t : Task) (h : t.state = TaskAwaitingChildren) :
    stepStanding t = (0, false) := by
  simp [stepStanding, h, TaskAwaitingChildren, TaskRunning]

end Workflow.NoObsoleteHold
