import Engine.Proofs.R9.KeepPersonWait
import Engine.Proofs.R9.ParentProgress
import Engine.Proofs.R9.R9C
import Engine.Proofs.R9.WakeDrainService
import Engine.Proofs.R9.WakeProgress
import Engine.Proofs.R9.WorkingClassification
import Engine.Proofs.R9.WorkingReader
import Engine.Proofs.R9.WorkerRetention
import Engine.Proofs.Outbox.Progress

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The R9B conjunction follows from admitted drain service, exact duty
service for the current native reader, idle-choice service, and silent
replacement. Wake settlement uses the same drain service as Working. -/
theorem r9BOfExactServices (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r)
    (drains : ∀ n key, (timed (r.state n)).current key → (fleet (r.state n)).hasAdmittedSlot key →
      ∀ old target, IssueDrainPhase (r.state n) key.issue old target → CutoverOwed r n key)
    (reader : ∀ n key attempt, (timed (r.state n)).current key → (fleet (r.state n)).hasAdmittedSlot key →
      RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key →
      (world (r.state n)).currentArchitect key attempt →
      ∀ duty, DutyOpen (r.state n) key duty →
        DeliveryOutcome r (project r input) n key duty ∨ DepartedDuty r (project r input) n key duty attempt ∨
        DutyModeDisposition r n key duty ∨ LateDutyCutover r (project r input) n key duty ∨ LegacyCarriedDuty r n key duty)
    (choose : ∀ n key, NativeChoice.ready (timed (r.state n)) key → PendingChoice r n key)
    (silent : SilentReplacement r (project r input)) : r9B r (project r input) := by
  have config : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact configured
  have terminal := certifiedR9C r input boot causal service
  have wake : WakeProgress r (project r input) := by
    apply wakeProgressOfPendingContinuation r input boot causal service.1 terminal
    intro n m key ask _ exactWake id ticket owed record queued belongs role source stored recordKey
    exact wakePendingStartOfAdmittedDrainService r input boot causal service config n m id ask owed key ticket record
      exactWake queued belongs role recordKey source stored (fun j current admitted phase => drains j key current admitted .a2 .a1 phase)
  have outboxes := Outbox.outboxProgress r input boot causal service.2.1 service.1 input.limits config
  refine ⟨workingCasesOfDrainAndReaderService r input boot causal service config outboxes drains ?_,
    certifiedKeepPersonWait r input boot causal, wake, certifiedParentProgress r input boot causal service,
    silent, certifiedWorkerRetention r input boot⟩
  intro n key attempt current admitted native running
  exact workingReaderOfDutyAndIdleService r (project r input) boot wake terminal n key attempt current admitted
    running (reader n key attempt current admitted native running) (choose n key)

#print axioms r9BOfExactServices

end Engine.V7.Contracts.Proofs.R9
