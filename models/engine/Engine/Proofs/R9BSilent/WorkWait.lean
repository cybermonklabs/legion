import Engine.Proofs.R9.WakeDischarge
import Engine.Proofs.R9.WorkerNudgeFrame
import Engine.Proofs.R9A.ReceiptProgress

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- Waiting for a person keeps the same stored work clock and does not
cancel future receipt or wake responsibility. -/
theorem recordedWorkKeepsWaitDeliveryDebt (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r) (n id : Nat) (owed : OwedRecord)
    (stored : (world (r.state n)).dispatch.obligations id = some owed) :
    WaitDeliveryDebt r (project r input) n owed.key (.work id) := by
  refine ⟨?_, ?_, ?_⟩
  · intro m after _
    have now := (R9.recordedWakeRowsPersist r n m after).2.2 id owed stored
    simp only [DutyClock, now, stored]
  · intro m _ ask _ wait answer
    obtain ⟨payload, received, belongs, intent, registered, _, current⟩ := wait
    exact R9.registeredWakeDischarges r input boot causal daemon m owed.key ask
      ⟨payload, received, belongs, intent, registered, current⟩ answer
  · intro m _ attempt recurring
    exact R9A.recurringDeliveryOpportunitySettles r input boot daemon m owed.key (.work id) attempt recurring

/-- A durable unanswered registration on the current run explains an
otherwise overdue work duty, including any nudge already written for it. -/
theorem registeredWaitPermitsWorkSilence (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r) (n id : Nat) (owed : OwedRecord) (ask : Nat)
    (stored : (world (r.state n)).dispatch.obligations id = some owed)
    (openDuty : (world (r.state n)).dispatch.decided id = none)
    (wait : RegisteredWait (r.state n) owed.key ask)
    (unanswered : (world (r.state n)).dispatch.personAnswers ask = none) :
    PermittedSilentWait r (project r input) n owed.key id owed := by
  have initial : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, config⟩ := causal.1
    exact config
  have slot := R9.registeredWaitHasAdmittedSlot r boot input.limits
    (fun j => (r.configurationIsImmutable j).trans initial) n owed.key ask wait
  exact ⟨stored, rfl, openDuty, slot, recordedWorkKeepsWaitDeliveryDebt r input boot causal daemon n id owed stored,
    ask, wait, unanswered, fun stamp prior m later _ _ => R9.recordedNudgePersists r n id stamp prior m later⟩

#print axioms recordedWorkKeepsWaitDeliveryDebt
#print axioms registeredWaitPermitsWorkSilence

end Engine.V7.Contracts.Proofs.R9BSilent
