import Cores.Workflow.Step

namespace Workflow.NoObsoleteHold

/-- The child-input check cannot suppress an explicit task's start, including retro and merge.
The worker and other inputs must still be ready for entry. -/
theorem explicit_start_no_child_wait (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff)
    (reason : String) (ended : Notice) (h : st.s.explicitPlan = true) :
    holdsStart st t movedBack carried ended reason = (false, st) := by
  simp [holdsStart, terminalHold, acceptanceHoldOf, childrenHold, childrenAreTaskInputs, h]

/-- Child work cannot hold a start once both pull requests are merged to main. -/
theorem own_merged_start_no_child_wait (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff)
    (reason : String) (ended : Notice) (hi : mergedToMain st.s.pullRequest = true)
    (ht : ownTaskPullMerged st.s t = true) :
    holdsStart st t movedBack carried ended reason = (false, st) := by
  simp [holdsStart, terminalHold, acceptanceHoldOf, childrenHold, childrenAreTaskInputs, hi, ht]

/-- A saved child start has not entered its step. -/
theorem saved_child_start_not_standing (t : Task) (h : t.state = TaskAwaitingChildren) :
    stepStanding t = (0, false) := by
  simp [stepStanding, h, TaskAwaitingChildren, TaskRunning]

end Workflow.NoObsoleteHold
