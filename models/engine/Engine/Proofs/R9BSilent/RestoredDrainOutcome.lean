import Engine.Proofs.R9BSilent.RetiredIncumbent
import Engine.Proofs.R9BSilent.WorkWait

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- The retirement that eventually runs between two fences leaves the
restored generation, exact reservation and original work clock in place.
Its released reader exposes either a new writer obligation or the precise
registered person wait. -/
theorem staleRetirementKeepsRestoredDebt (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r)
    (n reader duty epoch : Nat) (owed : OwedRecord) (res : Admission.Reservation)
    (selected : r.event n = .retireOlder reader)
    (current : (timed (r.state n)).current owed.key) (reading : (world (r.state n)).currentArchitect owed.key reader)
    (run : CutoverRunAt (r.state n) owed.key epoch res)
    (admitted : (fleet (r.state n)).hasAdmittedSlot owed.key)
    (owns : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) owed.key)
    (stored : (world (r.state n)).dispatch.obligations duty = some owed)
    (unhandled : (world (r.state n)).dispatch.decided duty = none) :
    CutoverRunAt (r.state (n+1)) owed.key epoch res ∧
    (world (r.state (n+1))).daemon.nudged duty = (world (r.state n)).daemon.nudged duty ∧
    DutyOpen (r.state (n+1)) owed.key (.work duty) ∧
    (ArchitectOwed (r.state (n+1)) owed.key ∨
      PermittedSilentWait r (project r input) (n+1) owed.key duty owed) := by
  have move := r.nativeStepAt n _ selected (by intro _ impossible; cases impossible)
  obtain ⟨_, _, _, native, occupied, replies, dispatch, _, nudged⟩ := move.runningRetirementFrame reading.2 rfl
  have rows : (world (r.state (n+1))).dispatch.issues = (world (r.state n)).dispatch.issues :=
    congrArg (fun d => d.issues) dispatch
  have ledger : ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) owed.key.issue) =
      ((r.state n).native.drain.ledger (timed (r.state n)) owed.key.issue) := by
    unfold timed NativeDrain.State.ledger
    rw [native, dispatch]
  have present : (timed (r.state (n+1))).current owed.key := by
    obtain ⟨row, found, keyEq, active⟩ := current
    exact ⟨row, (congrFun rows _).trans found, keyEq, active⟩
  have held : (fleet (r.state (n+1))).hasAdmittedSlot owed.key := by
    obtain ⟨reservation, found, belongs, status⟩ := admitted
    exact ⟨reservation, occupied.symm ▸ found, belongs, replies.symm ▸ status⟩
  have ownsAfter : RuleRunner.nativeDeciderOwns (r.state (n+1)).native.drain (timed (r.state (n+1))) owed.key := by
    obtain ⟨row, found, keyEq, stepless, phase, stamp⟩ := owns
    exact ⟨row, (congrFun rows _).trans found, keyEq, stepless,
      (congrArg (fun l : NativeDrain.Ledger => l.phase) ledger).trans phase,
      (congrArg (fun l : NativeDrain.Ledger => l.epoch) ledger).trans stamp⟩
  have saved : (world (r.state (n+1))).dispatch.obligations duty = some owed := by
    exact (congrFun (congrArg (fun d => d.obligations) dispatch) duty).trans stored
  have openNow : (world (r.state (n+1))).dispatch.decided duty = none := by
    exact (congrFun (congrArg (fun d => d.decided) dispatch) duty).trans unhandled
  obtain ⟨⟨row, found, keyEq, stamp⟩, reserved, belongs⟩ := run
  refine ⟨⟨⟨row, (congrFun rows _).trans found, keyEq, stamp⟩, occupied.symm ▸ reserved, belongs⟩,
    congrFun nudged duty, ⟨owed, saved, rfl, openNow⟩, ?_⟩
  rcases retiredIncumbentOwesOrWaits r boot n reader owed.key selected reading present held ownsAfter with next | ⟨ask, wait, unanswered⟩
  · exact Or.inl next
  · exact Or.inr (registeredWaitPermitsWorkSilence r input boot causal daemon (n+1) duty owed ask saved openNow wait unanswered)

#print axioms staleRetirementKeepsRestoredDebt

end Engine.V7.Contracts.Proofs.R9BSilent
