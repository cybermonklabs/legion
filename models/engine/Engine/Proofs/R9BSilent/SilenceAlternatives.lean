import Engine.Proofs.R9BSilent.ArchitectUniqueness
import Engine.Proofs.R9BSilent.RetentionClock
import Engine.Proofs.R9BSilent.WorkWait
import Engine.Proofs.R9ADelivery.RegisteredWait

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- The actual accepted unanswered wait is the silence exception on this
current work duty; a later declaration does not need to match the ask. -/
theorem currentOpenWaitDischargesWorkSilence (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    (n id : Nat) (d : OwedRecord)
    (owed : (world (r.state n)).dispatch.obligations id = some d)
    (pending : (world (r.state n)).dispatch.decided id = none)
    (current : (timed (r.state n)).current d.key)
    (wait : (world (r.state n)).openPersonWait d.key) :
    PermittedSilentWait r (project r input) n d.key id d := by
  obtain ⟨ask, registered, unanswered⟩ := R9ADelivery.openPersonWaitHasRegisteredAsk r boot n d.key current wait
  exact registeredWaitPermitsWorkSilence r input boot causal daemon n id d ask owed pending registered unanswered

/-- A retention write in the same reader interval counts for precisely
that architect, and keeps the earlier daemon nudge on the original duty. -/
theorem retainedWhileReaderRunsDischargesWorkSilence (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (limits : Limits) (config : ∀ n, (r.state n).native.limits = some limits)
    (n id : Nat) (d : OwedRecord) (reader : SessionId)
    (atStart : (world (r.state n)).dispatch.obligations id = some d)
    (running : (world (r.state n)).currentArchitect d.key reader)
    (record : NativeTiming.RetentionRecord)
    (wrote : (project r input).retained n id = some record) :
    (∃ t, (world (r.state (n + 1))).daemon.nudged id = some t ∧ t ≤ (timed (r.state n)).now) ∧
    RetainedOn r (project r input) n id d reader := by
  obtain ⟨⟨actual, kept⟩, _⟩ := (R9.certifiedWorkerRetention r input boot).1 n id record wrote
  have facts := kept
  obtain ⟨_, _, _, _, _, otherRunning, _, stored, _⟩ := facts
  have sameDuty := Option.some.inj (stored.symm.trans atStart)
  subst actual
  have sameReader := bootedArchitectAttemptsUnique r boot n d.key record.architect reader .running .running
    otherRunning.2 (by decide) running.2 (by decide)
  exact ⟨retentionProvidesSilentNudge r input boot limits config n id d record.architect kept, by
    simpa only [sameReader] using kept⟩

#print axioms currentOpenWaitDischargesWorkSilence
#print axioms retainedWhileReaderRunsDischargesWorkSilence

end Engine.V7.Contracts.Proofs.R9BSilent
