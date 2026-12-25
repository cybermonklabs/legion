import Engine.Contracts
import Engine.TimedFleetWitness
import Engine.Proofs.R9A.ReleasePhase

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
    (gapDebt : (r.state n).native.releasePending id ≠ none ∨ (r.state n).native.releaseDebt.issued id) :
    ¬ (project r input).queueExpired n id := by
  intro expired
  obtain ⟨_, move⟩ := (projectedQueueExpiry r input n id).mp expired
  have outside {rules : Rules} {s t : RuleRunner.State} {p : Part} (step : RuleRunner.Step rules s p (.queueExpired id) t) :
      s.native.releasePending id = none ∧ ¬ s.native.releaseDebt.issued id := by
    cases step
    assumption
  rcases gapDebt with marked | inherited
  · exact marked (outside move).1
  · exact (outside move).2 inherited

theorem pendingOwesReleaseStart {s : RuleRunner.State} {id : SessionId} {ticket : StartClock}
    (pending : PendingStart s id ticket) (current : (timed s).current ticket.key) :
    (timed s).unsentStartOwed :=
  Or.inl ⟨id, ticket, ⟨pending.1, pending.2.2.1, pending.2.2.2⟩, pending.2.1, current⟩

theorem dueArchitectOwesReleaseStart {s : RuleRunner.State} {key : EscalationKey}
    (owed : ArchitectOwed s key)
    (due : ((fleet s).engine.retries key |>.getD {}).nextAt ≤ (timed s).now) :
    (timed s).unsentStartOwed := by
  obtain ⟨wanted, unique, row, found, current, stepless, _⟩ := owed
  exact Or.inr (Or.inl ⟨key, ⟨row, found, current, stepless⟩, wanted, unique, due⟩)

theorem workerOwesReleaseStart {s : RuleRunner.State} {key : EscalationKey} {id : SessionId}
    (owed : WorkerOwed s key id) : (timed s).unsentStartOwed := by
  obtain ⟨current, slot, fresh, ⟨row, found, same, stepless, _⟩, request, work, recorded, epoch, chosen, _⟩ := owed
  exact Or.inr (Or.inr ⟨key, request, work, ⟨row, found, same, stepless⟩, current, slot,
    recorded, epoch, chosen.symm ▸ fresh⟩)

#print axioms pendingOwesReleaseStart
#print axioms dueArchitectOwesReleaseStart
#print axioms workerOwesReleaseStart

/-- An owed eligible start holds the exact completed release gap open.
The interval includes the first step at which the launch may occur. -/
theorem owedStartHoldsReleaseInterval (r : Runner Original) (begin finish episode : Nat)
    (nonzero : 0 < episode)
    (ready : (fleet (r.state begin)).release = .ready episode)
    (owed : ∀ k, begin ≤ k → k < finish →
      (timed (r.state k)).drainReleaseStarts = true ∧ (timed (r.state k)).unsentStartOwed) :
    ∀ k, begin ≤ k → k ≤ finish → (fleet (r.state k)).release = .ready episode := by
  intro k lower upper
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le lower
  have advance (d : Nat) (within : begin + d ≤ finish) :
      (fleet (r.state (begin + d))).release = .ready episode := by
    induction d with
    | zero => exact ready
    | succ d old =>
      have due := owed (begin + d) (by omega) (by omega)
      have still := old (by omega)
      exact readyReleasePersistsUntilPause r (begin + d) episode still
        (fun next => laterPauseCannotOvertakeOwedStart r (begin + d) episode next nonzero still due.1 due.2)
  exact advance d upper

#print axioms owedStartHoldsReleaseInterval
#print axioms protectedGapTicketCannotExpire

#print axioms laterPauseCannotOvertakeOwedStart
#print axioms pausedCannotExpireQueue

end Engine.V7.Contracts.Proofs.R9A
