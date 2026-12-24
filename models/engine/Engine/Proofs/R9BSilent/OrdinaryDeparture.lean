import Engine.Proofs.R9BSilent.ArchitectSlot
import Engine.Proofs.R9BSilent.DrainNudgeFrame
import Engine.Proofs.R9BSilent.WorkWait
import Engine.Proofs.R9ADelivery.AttemptVacancy
import Engine.Proofs.R9ADelivery.RegisteredWait

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem ordinaryDepartureKeepsNudge (r : Runner Original) (n id : Nat) (reader : SessionId)
    (departure : Seen r n (.base (.engine (.engine (.attemptEnded reader)))) ∨
      Seen r n (.base (.engine (.failedAttempt reader)))) :
    (world (r.state (n+1))).daemon.nudged id = (world (r.state n)).daemon.nudged id := by
  apply Classical.byContradiction
  intro changed
  rcases workNudgeChangeHasWriter r n id changed with written | ⟨_, inherited⟩
  · rcases departure with label | label <;> cases label.symm.trans written
  · rcases departure with label | label <;> unfold Seen at label <;> rw [inherited] at label <;> cases label

/-- An actual ordinary departure ends the named architect, not its due
work. The original admitted reservation still owes an architect or holds
its exact accepted unanswered registration. -/
theorem departureKeepsOriginalSilenceDebt (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r) (n id : Nat) (owed : OwedRecord) (reader : SessionId)
    (departure : Seen r n (.base (.engine (.engine (.attemptEnded reader)))) ∨
      Seen r n (.base (.engine (.failedAttempt reader))))
    (before : NativeSilentArchitect (r.state n) owed.key reader)
    (ended : (world (r.state (n+1))).daemon.attempts reader = some ⟨owed.key, .architect, .ended⟩)
    (stored : (world (r.state n)).dispatch.obligations id = some owed)
    (pending : (world (r.state (n+1))).dispatch.decided id = none)
    (current : (timed (r.state (n+1))).current owed.key)
    (native : RuleRunner.nativeDeciderOwns (r.state (n+1)).native.drain (timed (r.state (n+1))) owed.key) :
    (world (r.state (n+1))).dispatch.obligations id = some owed ∧
    (world (r.state (n+1))).daemon.nudged id = (world (r.state n)).daemon.nudged id ∧
    (ArchitectOwed (r.state (n+1)) owed.key ∨ PermittedSilentWait r (project r input) (n+1) owed.key id owed) := by
  have originalRun := nativeSilentReaderHasCurrentRun r boot n reader owed.key before
  obtain ⟨res, occupied, sameKey, admitted⟩ := currentArchitectHasAdmittedSlot r boot n reader owed.key originalRun before.1
  obtain ⟨held, stillGranted⟩ := R9.currentAdmittedReservationStays r boot n owed.key res
    originalRun sameKey occupied admitted
  have sameDuty := (R9.recordedWakeRowsPersist r n (n+1) (Nat.le_succ _)).2.2 id owed stored
  have vacant := R9ADelivery.exactArchitectEndLeavesVacancy r boot n owed.key reader before.1 ended
  refine ⟨sameDuty, ordinaryDepartureKeepsNudge r n id reader departure, ?_⟩
  rcases R9ADelivery.vacantNativeIssueOwesOrWaits r boot (n+1) owed.key current
    ⟨res, held, sameKey, stillGranted⟩ native vacant with next | ⟨ask, waiting, unanswered⟩
  · exact Or.inl next
  · exact Or.inr (registeredWaitPermitsWorkSilence r input boot causal daemon (n+1) id owed ask
      sameDuty pending waiting unanswered)

#print axioms departureKeepsOriginalSilenceDebt

end Engine.V7.Contracts.Proofs.R9BSilent
