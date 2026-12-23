import Engine.Proofs.R9A.ComposedPendingExit
import Engine.Proofs.R9A.FailureFrame
import Engine.Proofs.R9A.SendOrigin
import Engine.Proofs.R9A.StartService
import Engine.Proofs.R9A.StartSettlement
import Engine.Proofs.R9A.StopCausality

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem configuredConnectedLabel {s t : RuleRunner.State} {p e id limits}
    (cfg : s.native.limits = some limits) (move : RuleRunner.Step Original s p e t)
    (label : timedEvent e = some (.connected id)) : e = .acceptReady id ∨ e = .recoverReady id := by
  cases e <;> try contradiction
  case fleet e =>
    cases Option.some.inj label
    cases move <;>
      (have gate : Original.permitsNativeFleet s (.connected id) _ := by assumption
       have none : Original.allowsNormal s.native ∧ False := by
         simpa only [RuleRunner.Rules.permitsNativeFleet, cfg] using gate
       exact none.2.elim)
  case gap e =>
    cases e <;> try contradiction
    cases Option.some.inj label
    cases move
    have gate : Original.permitsNativeGap s (.fleet (.connected id)) _ := by assumption
    have none : Original.allowsNormal s.native ∧ False := by
      simpa only [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsNativeFleet, cfg] using gate
    exact none.2.elim
  case acceptReady other => exact Or.inl (congrArg RuleRunner.Event.acceptReady (TimedFleet.Event.connected.inj (Option.some.inj label)))
  case recoverReady other => exact Or.inr (congrArg RuleRunner.Event.recoverReady (TimedFleet.Event.connected.inj (Option.some.inj label)))
  case dutyInput duty attempt => cases duty <;> cases label
  case duties e => cases e <;> try cases label; cases ‹NativeDuties.Duty› <;> cases label
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at label

private theorem exactSentExit (r : Runner Original) (input : InputTrace) (boot : Boots r) (causal : CausalInputs r input)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (sent : (timed (r.state n)).sent id = some ())
    (exit : PendingExit id ticket (r.event n)) : StartSettled r (project r input) n id ticket := by
  have fresh := pendingHasNoEarlierFailure r boot n id ticket pending
  rcases exit with ⟨e, label, exact⟩ | expired | older | ⟨stop, applied, retires⟩ | ⟨issue, cancelled⟩
  · rcases exact with rfl | rfl | rfl | rfl
    · have step := r.nativeStepAt n (r.event n) rfl (by intro action no; rw [no] at label; cases label)
      have plain : r.policy n = Original := by simp [Runner.policy]
      rw [plain] at step
      have handler := configuredConnectedLabel ((r.configurationIsImmutable n).trans cfg) step label
      obtain ⟨actual, before, settled⟩ := handler.elim (readyReceiptSettlesSent r input n id) (recoveredReadySettlesSent r input n id)
      cases Option.some.inj (before.1.symm.trans pending.1)
      exact settled
    · exact timeoutSettlesExactTicket r input n id ticket pending.1 sent fresh label
    · exact refusalSettlesExactTicket r input n id ticket pending.1 sent fresh label
    · exact ordinaryRetirementSettlesExactTicket r input n id ticket pending.1 label
  · obtain ⟨actual, before, _⟩ := queueExpirySettlesUnsent r input n id ((projectedQueueExpiry r input n id).2
      ⟨expired, by
        have step := r.nativeStepAt n _ expired (by intro action no; cases no)
        simpa only [Runner.policy, ite_self] using step⟩)
    cases sent.symm.trans before.2.1
  · exact olderRetirementSettlesExactTicket r input n id ticket pending older
  · exact stopReceiptSettlesExactTicket r input n id ticket stop pending retires
      (Or.inl (appliedStopAlreadyInvalidates r input boot causal n stop _ applied retires)) applied
  · obtain ⟨actual, before, _⟩ := cancellationSettlesUnsent r input n id ⟨issue, cancelled⟩
    cases sent.symm.trans before.2.1

/-- If a sent ticket ever stops being pending, its first departure was
one of the exact settlement transitions. Late input cannot substitute an
ordinary end or a different attempt's result. -/
theorem sentPendingExitSettles (r : Runner Original) (input : InputTrace) (boot : Boots r) (causal : CausalInputs r input)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (pending : (timed (r.state n)).pending id ticket) (sent : (timed (r.state n)).sent id = some ())
    (leaves : ∃ j ≥ n, ¬ (timed (r.state j)).pending id ticket) : ∃ m ≥ n, StartSettled r (project r input) m id ticket := by
  apply Classical.byContradiction
  intro no
  obtain ⟨j, later, ended⟩ := leaves
  have stays (d : Nat) : (timed (r.state (n + d))).pending id ticket := by
    induction d with
    | zero => exact pending
    | succ d prior =>
      rcases pendingOrExactExit r (n+d) id ticket prior with still | lost
      · exact still
      · exact (no ⟨n+d, Nat.le_add_right _ _, exactSentExit r input boot causal cfg _ _ ticket prior
          (sentBitPersists r n id sent _ (Nat.le_add_right _ _)) lost⟩).elim
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  exact ended (stays d)

#print axioms sentPendingExitSettles

end Engine.V7.Contracts.Proofs.R9A
