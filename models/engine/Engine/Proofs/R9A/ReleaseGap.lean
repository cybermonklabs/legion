import Engine.Contracts
import Engine.TimedFleetWitness

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem beginLabel {e : RuleRunner.Event} {episode : Nat}
    (seen : timedEvent e = some (.beginRelease episode)) :
    e = .fleet (.beginRelease episode) ∨ e = .gap (.fleet (.beginRelease episode)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun e => RuleRunner.Event.gap (.fleet e)) (Option.some.inj seen))
  case dutyInput duty attempt => cases duty <;> cases seen
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases seen
    | _ => cases seen
  case acceptReady => cases seen
  case recoverReady => cases seen
  case eligibility =>
    simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem beginOwner {s t : TimedFleet.State} {p episode}
    (step : TimedFleet.Step s p (.beginRelease episode) t) : p = .daemon := by
  cases step
  rfl

private theorem beginStep {s t : RuleRunner.State} {p e episode}
    (move : RuleRunner.Step Original s p e t) (seen : timedEvent e = some (.beginRelease episode)) :
    TimedFleet.Step s.fleet p (.beginRelease episode) t.fleet := by
  rcases beginLabel seen with rfl | rfl
  · cases move with
    | fleet => exact Audit.originalStep (by assumption)
    | admission =>
      cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
      | native next => exact next
      | observed => cases ‹AdmissionControls.DispatchObservation _ _ _›
      | _ => contradiction
    | parent =>
      rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with next | ⟨_, next⟩
      · exact next
      · cases next
  · cases move
    cases ‹GapControls.Step _ _ _ _ _›
    assumption

/-- A later pause cannot overtake the current gap's still-owed, eligible starts. -/
theorem laterPauseCannotOvertakeOwedStart (r : Runner Original) (n last episode : Nat)
    (postFirst : 0 < last) (gap : (fleet (r.state n)).release = .ready last)
    (rule : (timed (r.state n)).drainReleaseStarts = true)
    (owed : (timed (r.state n)).unsentStartOwed) : ¬ Seen r n (.beginRelease episode) := by
  intro seen
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro a impossible
    change timedEvent (r.event n) = some (.beginRelease episode) at seen
    rw [impossible] at seen
    cases seen)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at step
  have actual := beginStep step seen
  have daemon := beginOwner actual
  exact releaseCanPauseOnlyAfterOwedStartsAreSent rule postFirst gap owed (daemon ▸ actual)

private theorem queueExpiryNeedsOpen {rules : Rules} {s t : RuleRunner.State} {p id}
    (step : RuleRunner.Step rules s p (.queueExpired id) t) : (fleet s).startsOpen := by
  cases step
  assumption

/-- The actual queue expiry cannot consume a pending start during an active release. -/
theorem pausedCannotExpireQueue (r : Runner Original) (input : InputTrace) (n episode id : Nat)
    (active : (fleet (r.state n)).release = .active episode) : ¬ (project r input).queueExpired n id := by
  intro expired
  obtain ⟨_, step⟩ := (projectedQueueExpiry r input n id).mp expired
  obtain ⟨_, openGate⟩ := queueExpiryNeedsOpen step
  cases active.symm.trans openGate

/-- An unsent ticket protected by the ordered gap cannot be discharged by
queue expiry, even after the queue timer becomes due. -/
theorem protectedGapTicketCannotExpire (r : Runner Original) (input : InputTrace) (n id : Nat)
    (protected : (r.state n).native.releasePending id ≠ none ∨ (r.state n).native.releaseDebt.issued id) :
    ¬ (project r input).queueExpired n id := by
  intro expired
  obtain ⟨_, move⟩ := (projectedQueueExpiry r input n id).mp expired
  have outside {rules : Rules} {s t : RuleRunner.State} {p : Part} (step : RuleRunner.Step rules s p (.queueExpired id) t) :
      s.native.releasePending id = none ∧ ¬ s.native.releaseDebt.issued id := by
    cases step
    assumption
  rcases protected with marked | inherited
  · exact marked (outside move).1
  · exact (outside move).2 inherited

#print axioms protectedGapTicketCannotExpire

#print axioms laterPauseCannotOvertakeOwedStart
#print axioms pausedCannotExpireQueue

end Engine.V7.Contracts.Proofs.R9A
