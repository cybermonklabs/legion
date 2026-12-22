import Cores.Daemon.TableWitnesses
import Cores.Daemon.WorkflowProofs

/-!
Planted fault: today's controller notice at the controller point. At 0d2156a2 the table told the
project's controller at the controller point, the deadline minus (s/2 + n + 3r) of a budget of
s + 2n + 5r: the work point plus s/2 + n + 2r, the same time as the alert point now (the deadline
minus 2r of a budget of s/2 + n + 4r). This step answers that controller notice there in place of the
issue's alert, as 0d2156a2 did. R7, version of 2026-12-19: "No agent carries it, and the controller
is not told". `alert_once` refutes it in the table (its first clause: no step answers
`controller_notice`), and `workflow_alerted` refutes the same change in the routed step (its third
clause).
-/

namespace Daemon.Faults.TellControllerAtAlert

open Daemon Daemon.Witness

/-- An alert, told to the controller instead, as 0d2156a2's controller point told it. -/
def toController (a : TableEffect) : TableEffect :=
  if a.kind = "issue_alert" then { a with kind := "controller_notice" } else a

def stepTellController (l : Limits) (t : Table) (e : TableEvent) : Table × List TableEffect :=
  ((stepTable l t e).1, (stepTable l t e).2.map toController)

/-- `task`'s obligation, opened at 1000, at its alert point 2001000; the issue alone in its
project. -/
def holding : Table :=
  stateAt stepTable defaultLimits (alone stepTable defaultLimits [openEvent 1000 (deliver task)]) 1
def alertDue : TableEvent := pointEvent 2001000 task pointAlert

theorem tell_controller_breaks_alert_once : ¬ AlertOnce stepTellController := by
  rintro ⟨h1, -, -⟩
  exact (h1 defaultLimits holding alertDue { id := 4, kind := "controller_notice", ref := task }
    (by decide)).1 rfl

/-- Control: at the alert point the copy alerts the issue and tells no controller, and this step
tells the controller and alerts nothing. -/
theorem tell_controller_control :
    (stepTable defaultLimits holding alertDue).2.map (·.kind) = ["issue_alert"] ∧
    (stepTellController defaultLimits holding alertDue).2.map (·.kind) = ["controller_notice"] := by
  decide

/-- The same change in the routed step: each `issue_alert` told to the controller instead. -/
def tellControllerRoute (l : Limits) (s : WorkflowState) (e : WorkflowEvent) :
    WorkflowState × List WorkflowEffect :=
  ((stepWorkflow l s e).1, (stepWorkflow l s e).2.map fun f =>
    if f.part = partTable then { f with table := toController f.table } else f)

open WorkflowWitness in
theorem tell_controller_route_breaks_workflow_alerted : ¬ WorkflowAlerted tellControllerRoute := by
  intro h
  have hmem : ofTable { id := 4, kind := "controller_notice", ref := owedID } ∈
      (tellControllerRoute defaultLimits delivering alertPointDue).2 := by decide
  exact (h defaultLimits delivering alertPointDue).2.2 _ hmem rfl rfl

open WorkflowWitness in
/-- Control: at the implementer's obligation's alert point the routed copy alerts its issue, and
`tellControllerRoute` tells the controller. -/
theorem tell_controller_route_control :
    (stepWorkflow defaultLimits delivering alertPointDue).2.map (·.table.kind) = ["issue_alert"] ∧
    (tellControllerRoute defaultLimits delivering alertPointDue).2.map (·.table.kind) =
      ["controller_notice"] := by
  decide

/--
info: 'Daemon.Faults.TellControllerAtAlert.tell_controller_breaks_alert_once' depends on axioms: [propext]
-/
#guard_msgs in #print axioms tell_controller_breaks_alert_once
/-- info: 'Daemon.Faults.TellControllerAtAlert.tell_controller_control' depends on axioms: [propext] -/
#guard_msgs in #print axioms tell_controller_control
/--
info: 'Daemon.Faults.TellControllerAtAlert.tell_controller_route_breaks_workflow_alerted' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms tell_controller_route_breaks_workflow_alerted
/--
info: 'Daemon.Faults.TellControllerAtAlert.tell_controller_route_control' depends on axioms: [propext,
 Classical.choice,
 Quot.sound]
-/
#guard_msgs in #print axioms tell_controller_route_control

end Daemon.Faults.TellControllerAtAlert
