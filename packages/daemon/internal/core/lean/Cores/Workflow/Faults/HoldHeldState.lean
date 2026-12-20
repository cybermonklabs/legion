import Cores.Workflow.Faults.HoldRetroChildren

/-! # A stopped task with an obsolete cause

INFRA-3570 R42 removes the failed-claim hold. The loader's contract keeps owner and lost-role stops and reads a stop
whose cause is missing as `StopUnknown`; none of those is the failed-claim cause. -/
namespace Workflow.Faults.HoldHeldState
open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.Faults.HoldRetroChildren

def StopClaimFailed : StopCause := "claim_failed"

/-- The loader gives the selected running tasks the held state and the given cause. -/
def stoppedAs (cause : StopCause) (ids : List String) (s : State) : State :=
  { s with tasks := s.tasks.map fun t =>
      if ids.contains t.id && t.state == TaskRunning && t.wait == "" then
        { t with state := TaskHeld, stopCause := cause }
      else t }

/-- The planted loader admits a failed claim as a held task. -/
def TodayContract (s : State) : Prop := ∃ s' ids, HoldContract s' ∧ s = stoppedAs StopClaimFailed ids s'

def heldS : State := stoppedAs StopClaimFailed ["t"] s0

/-- The decided loader leaves this task running after its claim fails. -/
theorem control : NoObsoleteHold (fact1 step s0 (NewSettle 100)) ∧
    ((fact1 step s0 (NewSettle 100)).tasks.getD 0 default).state = TaskRunning := by
  decide +kernel

/-- The owner and lost-role causes are reasons for the held state. -/
theorem control_stopped :
    NoObsoleteHold (fact1 step (stoppedAs StopOwner ["t"] s0) (NewSettle 100)) ∧
    ((fact1 step (stoppedAs StopOwner ["t"] s0) (NewSettle 100)).tasks.getD 0 default).state = TaskHeld ∧
    NoObsoleteHold (fact1 step (stoppedAs StopLostRole ["t"] s0) (NewSettle 100)) ∧
    ((fact1 step (stoppedAs StopLostRole ["t"] s0) (NewSettle 100)).tasks.getD 0 default).state = TaskHeld := by
  decide +kernel

/-- An unknown stop remains held, has the unknown-stop reason, and leaves no obsolete hold. -/
theorem control_unknown :
    UnknownStopped ((fact1 step (stoppedAs StopUnknown ["t"] s0) (NewSettle 100)).tasks.getD 0 default) ∧
    NoObsoleteHold (fact1 step (stoppedAs StopUnknown ["t"] s0) (NewSettle 100)) := by
  decide +kernel

/-- The loader's actual contract refuses the failed-claim cause. -/
theorem contract_refuses : ¬ HoldContract heldS := by
  intro h
  have bad := h.stopped (heldS.tasks.getD 0 default) (by decide +kernel) (by decide +kernel)
  exact (by decide +kernel : ¬ ((heldS.tasks.getD 0 default).stopCause = StopOwner ∨
    (heldS.tasks.getD 0 default).stopCause = StopLostRole ∨
    (heldS.tasks.getD 0 default).stopCause = StopUnknown)) bad

/-- The planted cause leaves a held task without a reason or the unsettled exclusion. -/
theorem fires : ((fact1 step heldS (NewSettle 100)).tasks.getD 0 default).state = TaskHeld ∧
    ¬ NoObsoleteHoldExcept (fact1 step heldS (NewSettle 100)) := by
  decide +kernel

theorem refutes : ¬ FactKeepsUnder TodayContract ForeignRow NoObsoleteHoldExcept step :=
  refutes_under_of ⟨s0, ["t"], s0_contract, rfl⟩ (by decide) (by decide +kernel) (by decide)
    (by decide +kernel) (by decide +kernel) (by decide +kernel) fires.2

/-- info: 'Workflow.Faults.HoldHeldState.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldHeldState.control_stopped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_stopped
/-- info: 'Workflow.Faults.HoldHeldState.control_unknown' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_unknown
/-- info: 'Workflow.Faults.HoldHeldState.contract_refuses' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms contract_refuses
/-- info: 'Workflow.Faults.HoldHeldState.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes
end Workflow.Faults.HoldHeldState
