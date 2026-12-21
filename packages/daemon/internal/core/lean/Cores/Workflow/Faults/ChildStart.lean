import Cores.Workflow.ChildStart

namespace Workflow.ChildStart.Faults

def ignoreStatus (phase : Phase) (_ : String) : Bool := phase == Admitted

def ignorePhase (_ : Phase) (status : String) : Bool := status == "todo"

theorem refutes_ignore_status :
    ignoreStatus Admitted "backlog" = true ∧ childFirstStartPending Admitted "backlog" = false :=
  ⟨rfl, rfl⟩

theorem refutes_ignore_phase :
    ignorePhase Planning "todo" = true ∧ childFirstStartPending Planning "todo" = false :=
  ⟨rfl, rfl⟩

/-- info: 'Workflow.ChildStart.Faults.refutes_ignore_status' does not depend on any axioms -/
#guard_msgs in #print axioms refutes_ignore_status
/-- info: 'Workflow.ChildStart.Faults.refutes_ignore_phase' does not depend on any axioms -/
#guard_msgs in #print axioms refutes_ignore_phase

end Workflow.ChildStart.Faults
