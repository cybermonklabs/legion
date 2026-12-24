import Engine.Proofs.R9.WakeSuccessor

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The wake itself does not need native restart or runtime success. This
composition point isolates the one successor that needs ticket settlement;
the other four successors, including an exact pending terminal envelope,
are proved directly from the actual wake. -/
theorem wakeProgressOfPendingContinuation (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r) (terminal : r9C r)
    (continues : ∀ (n m : Nat) (key : EscalationKey) (ask : Nat), n ≤ m → ExactNativeWake r n m key ask →
      ∀ id ticket owed record, (timed (r.state (m + 1))).pending id ticket → ticket.key = key →
      ticket.role = .architect → (r.state (m + 1)).native.duties.sources owed = some (.answer ask, key) →
      (world (r.state (m + 1))).dispatch.obligations owed = some record → record.key = key →
      WakePendingStart r (project r input) (m + 1) key ask) : WakeProgress r (project r input) := by
  intro n key ask waiting answer
  have initial : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, config⟩ := causal.1
    exact config
  rcases registeredWakeDischarges r input boot causal daemon n key ask waiting answer with exit | wake
  · exact Or.inl exit
  · refine Or.inr fun available => ?_
    obtain ⟨m, later, witnessed⟩ := wake available
    refine ⟨m, later, witnessed, ?_⟩
    rcases exactWakeSuccessor r input boot terminal n m key ask witnessed later input.limits initial with
      owed | reader | choice | pending | envelope
    · exact Or.inl owed
    · exact Or.inr (Or.inl reader)
    · exact Or.inr (Or.inr (Or.inl choice))
    · obtain ⟨id, ticket, owed, record, queued, belongs, role, source, stored, keyOfDebt⟩ := pending
      exact Or.inr (Or.inr (Or.inr (Or.inl (continues n m key ask later witnessed id ticket owed record
        queued belongs role source stored keyOfDebt))))
    · exact Or.inr (Or.inr (Or.inr (Or.inr envelope)))

#print axioms wakeProgressOfPendingContinuation

end Engine.V7.Contracts.Proofs.R9
