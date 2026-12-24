import Engine.Proofs.R9.KeepPersonWait
import Engine.Proofs.R9.AdmittedDrainService
import Engine.Proofs.R9.ParentProgress
import Engine.Proofs.R9.R9C
import Engine.Proofs.R9.WakeDrainService
import Engine.Proofs.R9.WakeProgress
import Engine.Proofs.R9.WorkingClassification
import Engine.Proofs.R9.WorkingReader
import Engine.Proofs.R9.WorkingReaderFence
import Engine.Proofs.R9.ChoiceScope
import Engine.Proofs.R9.WorkerRetention
import Engine.Proofs.Outbox.Progress

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- Wake settlement and the active Working reader use the same admitted
drain service. Idle choice, outbox progress, and the remaining local
service clauses are derived from the fitted temporal run. -/
theorem r9BOfExactServices (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r)
    (drains : ∀ n key, (timed (r.state n)).current key → (fleet (r.state n)).hasAdmittedSlot key →
      ∀ old target, IssueDrainPhase (r.state n) key.issue old target → CutoverOwed r n key)
    (silent : SilentReplacement r (project r input)) : r9B r (project r input) := by
  have config : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    exact configured
  have terminal := certifiedR9C r input boot causal ⟨service.2.1, service.2.2.1⟩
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
  apply workingReaderOfDutyAndIdleService r (project r input) boot wake terminal n key attempt current admitted
    running _ (admittedIdleChoiceProgress r boot service config n key)
  intro duty opened
  rcases workingReaderOfAdmittedDrainService r input boot causal service.1 config drains n key attempt duty current admitted native
    running opened with delivery | departure | disposition
  · exact Or.inl delivery
  · exact Or.inr (Or.inl departure)
  · exact Or.inr (Or.inr (Or.inl disposition))

#print axioms r9BOfExactServices

/-- The audited admitted-drain theorem supplies both wake and Working
service on the same fitted run. Only silent replacement remains. -/
theorem r9BOfSilentReplacement (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r)
    (silent : SilentReplacement r (project r input)) : r9B r (project r input) :=
  r9BOfExactServices r input boot causal service (admittedDrainService r input boot causal service) silent

#print axioms r9BOfSilentReplacement

end Engine.V7.Contracts.Proofs.R9
