import Cores.Workflow.Faults.HoldRetroChildren

/-!
# HoldHeldState: the `held` task state for a cause the spec does not keep (hold 7)

Today's rule (`TaskHeld`, `Types.lean:45` at `324e7d84`; Go `core/workflow/types.go:42-44`): "a task held for a cause
other than its children (its worker's claim failed, for one)": the engine writes the state `held` where a worker's
claim fails, the loader gives it, and the core reads it as standing held (`standing`), holding its agent
(`agentRunning`) and keeping its held start and its run (`invalidAgentWait`, `stepStanding`). INFRA-3570 R42 deletes
the failed claim's hold: a session is starting, running or failed to start, and the daemon restarts it; only a gone
role or model refuses a start, and the controller is told. LEGION's decision of 2026-12-17 22:45Z.

LEGION's decision of 2026-12-18 15:01Z keeps the state itself for two causes the loader reads, the owner's stop
(`StopOwner`) and the lost role's (`StopLostRole`), each a `HoldReason`; `HoldContract.stopped` allows no other. The
failed claim is one of the others, so the hold is still the loader's contract: `TodayContract` is `HoldContract` but
that a running task waiting for nothing whose worker's claim failed is given `held` with the cause
`StopClaimFailed`. From `HoldRetroChildren.s0` with `t`'s claim failed (`heldS`), a settle leaves `t` held with no
reason the spec names, under the copy's own step (`refutes`). The control: under the decided contract the same task
stays running, the daemon restarting its session, and the settle leaves no obsolete hold; a second control
(`control_stopped`) shows the two kept causes do leave a reason, so the refutation is the cause's, not the state's.
-/

namespace Workflow.Faults.HoldHeldState

open Workflow Workflow.NoObsoleteHold Workflow.Faults.HoldsToday Workflow.Faults.HoldRetroChildren

/-- The cause today's loader gives a task whose worker's claim failed: no cause the decided contract allows. -/
def StopClaimFailed : StopCause := "claim_failed"

/-- The tasks of `ids` that run and wait for nothing, given in the state `held` with the cause `cause`, as today's
loader gives a task whose worker's claim failed. -/
def stoppedAs (cause : StopCause) (ids : List String) (s : State) : State :=
  { s with tasks := s.tasks.map fun t =>
      if ids.contains t.id && t.state == TaskRunning && t.wait == "" then
        { t with state := TaskHeld, stopCause := cause }
      else t }

/-- Today's loader's contract: a state that meets `HoldContract` but for tasks whose claim failed, given `held`. -/
def TodayContract (s : State) : Prop := ∃ s' ids, HoldContract s' ∧ s = stoppedAs StopClaimFailed ids s'

def heldS : State := stoppedAs StopClaimFailed ["t"] s0

/-- The control: under the decided contract, `t`'s claim failure leaves it running, and the settle leaves no obsolete
hold. -/
theorem control : NoObsoleteHold (fact1 step s0 (NewSettle 100)) ∧
    ((fact1 step s0 (NewSettle 100)).tasks.getD 0 default).state = TaskRunning := by
  decide +kernel

/-- The second control: a task the owner stopped, and one its lost role stopped, are held with a reason the spec names
(LEGION 2026-12-18 15:01Z), so the state alone refutes nothing. -/
theorem control_stopped :
    NoObsoleteHold (fact1 step (stoppedAs StopOwner ["t"] s0) (NewSettle 100)) ∧
    ((fact1 step (stoppedAs StopOwner ["t"] s0) (NewSettle 100)).tasks.getD 0 default).state = TaskHeld ∧
    NoObsoleteHold (fact1 step (stoppedAs StopLostRole ["t"] s0) (NewSettle 100)) ∧
    ((fact1 step (stoppedAs StopLostRole ["t"] s0) (NewSettle 100)).tasks.getD 0 default).state = TaskHeld := by
  decide +kernel

/-- Under today's contract the settle leaves `t` held with no reason the spec names. -/
theorem fires : ((fact1 step heldS (NewSettle 100)).tasks.getD 0 default).state = TaskHeld ∧
    ¬ NoObsoleteHoldExcept (fact1 step heldS (NewSettle 100)) := by
  decide +kernel

theorem refutes : ¬ FactKeepsUnder TodayContract NoObsoleteHoldExcept step :=
  refutes_under_of ⟨s0, ["t"], s0_contract, rfl⟩ (by decide) (by decide) (by decide +kernel) (by decide +kernel)
    (by decide +kernel) fires.2

/-- info: 'Workflow.Faults.HoldHeldState.control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control
/-- info: 'Workflow.Faults.HoldHeldState.control_stopped' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_stopped
/-- info: 'Workflow.Faults.HoldHeldState.refutes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes

end Workflow.Faults.HoldHeldState
