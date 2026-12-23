import Engine.Proofs.R9.WorkerRetentionFrame
import Engine.Proofs.R9.WorkerNudgeFrame
import Engine.Proofs.R9.WorkerSourceHistory

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- A retained worker owns the exact durable duty and remaining budget. The
runner neither retains it twice at that deadline nor writes a new nudge. -/
theorem certifiedWorkerRetention (r : Runner Original) (input : InputTrace) (boot : Boots r) :
    WorkerRetention r (project r input) := by
  constructor
  · intro n id record kept
    obtain ⟨limits, owed, nudge, seq, configured, found, debtOpen, architect, deadline, reason,
      nudged, live, source, budget, _, _, fleetFrame⟩ := retentionAt kept
    obtain ⟨m, prior, origin⟩ := workerSessionSourceHasHistory r input boot n id record.worker seq owed found source
    refine ⟨⟨owed, record, kept, rfl, deadline, reason, architect, live, found, debtOpen,
      ⟨nudge, nudged⟩, ⟨m, prior, seq, origin⟩,
      ?_, ?_, ?_, ?_⟩, ?_⟩
    · have initial : (r.state 0).native.limits = some limits :=
        (r.configurationIsImmutable n).symm.trans configured
      simpa only [project, Runner.limits, initial, Option.getD_some] using budget
    · change (NativeDuties.world (r.state (n + 1)).fleet).dispatch.obligations id = some owed
      rw [fleetFrame]
      exact found
    · change (NativeDuties.world (r.state (n + 1)).fleet).dispatch.decided id = none
      rw [fleetFrame]
      exact debtOpen
    · change (NativeDuties.world (r.state (n + 1)).fleet).daemon.clocks record.worker = _
      rw [fleetFrame]
    · intro m other alsoKept sameClock
      exact sameDeadlineRetainedOnce r input kept alsoKept sameClock
  · intro n m id d e _ _ _ nudge another
    exact obligationNudgedOnce r nudge another

#print axioms certifiedWorkerRetention

end Engine.V7.Contracts.Proofs.R9
