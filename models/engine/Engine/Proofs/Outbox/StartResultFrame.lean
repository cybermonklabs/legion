import Engine.Proofs.R9A.EndedFrame
import Engine.Proofs.R9A.AttemptDebt
import Engine.Proofs.Outbox.ReceiptEpoch

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem putAtFreshKeeps {rows : Table SessionId StartResult} {id other : SessionId}
    {before after : StartResult} (stored : rows id = some before) (fresh : rows other = none) :
    put rows other (some after) id = some before := by
  by_cases same : id = other
  · subst other
    cases stored.symm.trans fresh
  · simpa only [put, same, ite_false] using stored

private theorem timedPreserves {s t : TimedFleet.State} {p e id result}
    (move : TimedFleet.Step s p e t) (stored : s.results id = some result) : t.results id = some result := by
  cases move <;> try solve | exact stored
  case base => rw [afterBaseResults]; exact stored
  all_goals
    expose_names
    exact putAtFreshKeeps stored pending.2.1

private theorem observedPreserves {s t : TimedFleet.State} {e id result}
    (move : AdmissionControls.DispatchObservation s e t) (stored : s.results id = some result) :
    t.results id = some result := by
  cases move <;> exact stored

private theorem finalizationPreserves {flag z s p e next t id result}
    (move : NativeFinalization.StepWith flag z s p e next t) (stored : s.results id = some result) :
    t.results id = some result := by
  cases move <;> try exact stored
  · unfold NativeFinalization.observeOpenFleet; split <;> exact stored
  · unfold NativeFinalization.recordFleet; split <;> exact stored

private theorem nativePreserves {s t : RuleRunner.State} {p e id result}
    (move : RuleRunner.Step Original s p e t) (stored : s.fleet.results id = some result)
    (noPending : ∀ a, (world s).daemon.attempts id = some a → a.phase ≠ .pending) :
    t.fleet.results id = some result := by
  cases move <;> try solve | exact stored
  case fleet => exact timedPreserves (Audit.originalStep (by assumption)) stored
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedPreserves (by assumption) stored
    | exact observedPreserves (by assumption) stored
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact stored
    | exact timedPreserves (by assumption) stored
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with step | ⟨_, seen⟩
    · exact timedPreserves step stored
    · exact observedPreserves seen stored
  case acceptReady =>
    expose_names
    exact putAtFreshKeeps stored pending.2.1
  case recoverReady =>
    expose_names
    exact putAtFreshKeeps stored live.1.2.1
  case expireQueue =>
    expose_names
    exact putAtFreshKeeps stored pending.2.1
  case applyStop =>
    expose_names
    cases found : s.fleet.fleet.engine.world.daemon.attempts id with
    | none => simpa [NativeTiming.applyStop, found] using stored
    | some a =>
      have notPending := noPending a found
      simpa [NativeTiming.applyStop, found, notPending] using stored
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact stored
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact stored
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;>
      try solve | exact stored | exact timedPreserves (by assumption) stored | contradiction
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact stored
    case cancelStart =>
      expose_names
      exact putAtFreshKeeps stored pending.2.1
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try exact stored
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> exact stored
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, rfl⟩
    · exact finalizationPreserves actual stored
    · exact stored
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact stored
    case delivery => contradiction
    case finalized =>
      have unchanged := finalizationPreserves ‹NativeFinalization.Step _ _ _ _ _ _› stored
      exact unchanged
  case finalization => exact finalizationPreserves (by assumption) stored
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedPreserves (Audit.originalStep (by assumption)) stored
    · exact stored
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case retireOlder =>
    expose_names
    by_cases same : id = id_1
    · subst id_1
      simpa [NativeTiming.retireOlder, noPending attempt found] using stored
    · unfold NativeTiming.retireOlder
      split <;> simpa [put, same] using stored
  all_goals cases (‹RuleRunner.ChildFailureDrop Original _ _ _ _›).fault

/-- A durable result stays at its exact address once the same attempt has
left pending. A later retirement preserves a running result. -/
theorem exactStartResultPersists (r : Runner Original) (n id : Nat) (attempt : Attempt) (result : StartResult)
    (known : (world (r.state n)).daemon.attempts id = some attempt) (left : attempt.phase ≠ .pending)
    (stored : (timed (r.state n)).results id = some result) :
    ∀ m ≥ n, (timed (r.state m)).results id = some result := by
  intro m later
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact stored
  | succ d prior =>
    rw [← Nat.add_assoc]
    cases sender : r.senderEvent (n+d) with
    | some action => rw [((r.senderMoveAt (n+d) action).mp sender).2.1]; exact prior
    | none =>
      have valid := r.valid (n+d)
      rw [sender] at valid
      obtain ⟨latest, found, notPending⟩ := R9A.nonpendingAttemptNeverPending r n id attempt known left (n+d) (by omega)
      apply nativePreserves (by simpa only [Runner.policy, ite_self] using valid.1) prior
      intro a same
      cases Option.some.inj (same.symm.trans found)
      exact notPending

theorem startCompletionGuardPersists (r : Runner Original) (boot : Boots r) (limits : Limits)
    (cfg : (r.state 0).native.limits = some limits) (n issue : Nat) (effect : OpaqueModeDrain.Effect)
    (stamp : Nat) (ready : (r.state n).native.drain.mayCompleteStart (timed (r.state n)) issue effect stamp) :
    ∀ m ≥ n, (r.state m).native.drain.mayCompleteStart (timed (r.state m)) issue effect stamp := by
  intro m later kind
  obtain ⟨epoch, ticket, result, phase, ticketAt, scope, value, attemptAt, notPending, grant⟩ := ready kind
  let attempt : Attempt := ⟨ticket.key, ticket.role, phase⟩
  have currentTicket := R9A.startTicketPersists r n effect.id ticket ticketAt m later
  have valueAt := exactStartResultPersists r n effect.id attempt result attemptAt notPending value m later
  cases result with
  | running time =>
    obtain ⟨a, found, stable⟩ := R9A.nonpendingAttemptNeverPending r n effect.id attempt attemptAt notPending m later
    obtain ⟨t, stored, key, role⟩ := R9A.attemptTicketMatches r boot m effect.id a found
    have same := Option.some.inj (stored.symm.trans currentTicket)
    subst t
    have exactAttempt : a = ⟨ticket.key, ticket.role, a.phase⟩ := by
      obtain ⟨actualKey, actualRole, status⟩ := a
      change ticket.key = actualKey at key
      change ticket.role = actualRole at role
      rw [key, role]
    exact ⟨epoch, ticket, .running time, a.phase, currentTicket, scope, valueAt,
      found.trans (congrArg some exactAttempt), stable,
      nativeReceiptPersists r boot limits cfg n issue (.executionGrant, effect.id) _ grant m later⟩
  | _ =>
    have ended : attempt.phase = .ended := grant
    exact ⟨epoch, ticket, _, phase, currentTicket, scope, valueAt,
      R9A.endedAttemptPersists r n effect.id attempt attemptAt ended m later, notPending, ended⟩

#print axioms startCompletionGuardPersists

#print axioms exactStartResultPersists

end Engine.V7.Contracts.Proofs.Outbox
