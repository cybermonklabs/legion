import Cores.Workflow.AwaitAgentRepeat
set_option maxErrors 100000

/-!
# AwaitAgentRetakes: an `AwaitAgent` that takes its start again while it holds it

doc.go "AwaitAgent at time t": where a valid core-owned wait of the start's task, place and Generation stands, nothing
changes. This step takes the start whenever its task and its place are found, without reading the waits it holds, so
the same `AwaitAgent` again writes a second `await_agent`. `await_agent_again_changes_nothing` refutes it.
-/

namespace Workflow.Faults.AwaitAgentRetakes

open Workflow AwaitAgentRepeat

/-- `step`, with an `AwaitAgent` that takes its start without reading the waits. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind = EventAwaitAgent then
    match taskIndex s.tasks e.agentStart.task with
    | (ti, true) =>
      match stepAt (s.tasks.getD ti default) e.agentStart.place with
      | (stp, true) => ((held s e.«at» e.agentStart ti stp e.«at»).s, (held s e.«at» e.agentStart ti stp e.«at»).effects)
      | _ => (s, [])
    | _ => (s, [])
  else Workflow.step s e

/-- On `C5Witness.at_ 2` the second `AwaitAgent` of task `a`'s implementer start writes effects again. -/
theorem refutes : ¬ AwaitAgentAgainChangesNothing step := by
  intro h
  have h1 := h (C5Witness.at_ 2) (NewAwaitAgent 300 C5Witness.implStart) rfl (by decide +kernel)
    (by decide +kernel) (by decide +kernel)
  have h2 : (step (step (C5Witness.at_ 2) (NewAwaitAgent 300 C5Witness.implStart)).1
      (NewAwaitAgent 300 C5Witness.implStart)).2 ≠ [] := by decide +kernel
  rw [h1] at h2
  exact h2 rfl

/-- info: 'Workflow.Faults.AwaitAgentRetakes.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.AwaitAgentRetakes
