import Cores.Workflow.ChildStart

namespace Workflow.ChildStart.Faults

def ignorePhase (_ : Phase) (_ _ : Bool) : ChildTodo := .firstStart

def architectAsPerson (phase : Phase) (_ inWorkflow : Bool) : ChildTodo :=
  childTodoOf phase false inWorkflow

theorem refutes_ignore_phase :
    ignorePhase Planning true true = .firstStart ∧ childTodoOf Planning true true = .keep :=
  ⟨rfl, rfl⟩

theorem refutes_architect_as_person :
    architectAsPerson Planning true true = .reenter ∧ childTodoOf Planning true true = .keep :=
  ⟨rfl, rfl⟩

/-- info: 'Workflow.ChildStart.Faults.refutes_ignore_phase' does not depend on any axioms -/
#guard_msgs in #print axioms refutes_ignore_phase
/-- info: 'Workflow.ChildStart.Faults.refutes_architect_as_person' does not depend on any axioms -/
#guard_msgs in #print axioms refutes_architect_as_person

end Workflow.ChildStart.Faults
