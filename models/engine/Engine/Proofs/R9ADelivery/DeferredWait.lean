import Engine.Proofs.R9ADelivery.LiveDelivery
import Engine.Proofs.R9.WaitAnswerFrame
import Engine.Proofs.R9.WaitRetentionFrame
import Engine.Proofs.R9.WakeRegistrationOrigin
import Engine.Proofs.R9.WakeSelected

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem registeredValue {s : RuleRunner.State} {key : EscalationKey} {ask : Nat}
    (wait : RegisteredWait s key ask) : (world s).daemon.personWaits key.issue = some ask := by
  obtain ⟨_, _, _, _, stored, _⟩ := wait
  exact stored

private theorem waitRegistrationDebt (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r)
    (n k : Nat) (key : EscalationKey) (duty : DutyId)
    (after : n ≤ k) (opened : DutyOpen (r.state n) key duty) :
    WaitDeliveryDebt r (project r input) k key duty := by
  refine ⟨?_, ?_, ?_⟩
  · intro m later _
    exact (dutyClockPersists r boot n m key duty opened (Nat.le_trans after later)).trans
      (dutyClockPersists r boot n k key duty opened after).symm
  · intro m _ ask _ registered answered
    exact R9.registeredWakeDischarges r input boot causal daemon m key ask registered answered
  · intro m _ attempt recurring
    exact R9A.recurringDeliveryOpportunitySettles r input boot daemon m key duty attempt recurring

/-- The first hold after departure is immediate or is the actual first
unanswered acceptance. Earlier registrations have a real answered wake. -/
theorem waitAfterDepartureOfRegisteredWait (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    {n departed observed : Nat} {key : EscalationKey} {duty : DutyId}
    {res : Admission.Reservation} {ask : Nat}
    (lower : n ≤ departed) (after : departed + 1 ≤ observed) (opened : DutyOpen (r.state n) key duty)
    (debt : ∀ k, departed < k → k ≤ observed → (timed (r.state k)).current key ∧ DutyOpen (r.state k) key duty)
    (belongs : res.key = key)
    (slots : ∀ k, departed ≤ k → k ≤ observed → res ∈ (fleet (r.state k)).occupied)
    (registered : RegisteredWait (r.state observed) key ask)
    (unanswered : (world (r.state observed)).dispatch.personAnswers ask = none) :
    (∃ ask, RegisteredWait (r.state (departed + 1)) key ask ∧
      (world (r.state (departed + 1))).dispatch.personAnswers ask = none ∧
      (fleet (r.state (departed + 1))).hasAdmittedSlot key ∧
      WaitDeliveryDebt r (project r input) (departed + 1) key duty) ∨
      DeferredDepartureWait r (project r input) n departed key duty := by
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  let cfg (k : Nat) := (r.configurationIsImmutable k).trans configured
  let waits (k : Nat) := ∃ id, RegisteredWait (r.state k) key id ∧ (world (r.state k)).dispatch.personAnswers id = none
  obtain ⟨first, afterDeparture, bound, ⟨id, wait, noAnswer⟩, earliest⟩ :=
    R9ARecovery.earliestAtMost waits (departed + 1) observed ⟨observed, after, Nat.le_refl _, ask, registered, unanswered⟩
  have service := waitRegistrationDebt r input boot causal daemon n first key duty (by omega) opened
  by_cases immediate : first = departed + 1
  · subst first
    exact Or.inl ⟨id, wait, noAnswer, R9.registeredWaitHasAdmittedSlot r boot input.limits cfg _ key id wait, service⟩
  let accepted := first - 1
  have next : accepted + 1 = first := by dsimp [accepted]; omega
  have later : departed < accepted := by omega
  obtain ⟨payload, committed, payloadKey, authored, stored, _⟩ := wait
  have absentBefore : (world (r.state accepted)).dispatch.personAnswers id = none := by
    cases earlier : (world (r.state accepted)).dispatch.personAnswers id with
    | none => rfl
    | some unit =>
      cases unit
      exact (Option.noConfusion ((R9.configuredAnswerPersists r accepted id input.limits cfg earlier first (by omega)).symm.trans noAnswer))
  have different : (world (r.state accepted)).daemon.personWaits key.issue ≠ some id := by
    intro wasStored
    obtain ⟨writer, beforeFirst, label, wrote⟩ := R9.acceptedWaitHasWriter r boot first key.issue id stored
    obtain ⟨priorPayload, priorCommitted, _, _⟩ :=
      R9.selectedWaitAcceptanceFrame r writer key.issue id input.limits (cfg writer) label wrote
    have earlier : writer ≤ accepted := by omega
    have persists := (R9.recordedWakeRowsPersist r writer accepted earlier).1 id priorPayload priorCommitted
    have same := Option.some.inj (((R9.recordedWakeRowsPersist r accepted first (by omega)).1 id priorPayload persists).symm.trans committed)
    subst priorPayload
    have typed := R9.committedAskIsAuthored r boot accepted id payload persists
    exact earliest accepted (by omega) (by omega)
      ⟨id, ⟨payload, persists, payloadKey, typed, wasStored, (debt accepted later (by omega)).1⟩, absentBefore⟩
  obtain ⟨label, wasEmpty⟩ := R9.changedRegistrationHasAcceptance r accepted key.issue id different (by rwa [next])
  refine Or.inr ⟨accepted, later, id, res, label, wasEmpty, ?_, ?_, belongs, ?_, ?_, ?_, ?_⟩
  · rw [next]
    exact ⟨payload, committed, payloadKey, authored, stored, (debt first (by omega) bound).1⟩
  · rwa [next]
  · intro k lo hi
    exact slots k lo (by omega)
  · intro k lo hi
    obtain ⟨current, openAt⟩ := debt k lo (by omega)
    exact ⟨current, openAt, dutyClockPersists r boot n k key duty opened (by omega)⟩
  · intro k prior lo hi priorWait
    have answered : (world (r.state k)).dispatch.personAnswers prior = some () := by
      cases answer : (world (r.state k)).dispatch.personAnswers prior with
      | none => exact (earliest k (by omega) (by omega) ⟨prior, priorWait, answer⟩).elim
      | some unit => cases unit; rfl
    refine ⟨answered, ?_⟩
    let missing (j : Nat) := (world (r.state j)).daemon.personWaits key.issue ≠ some prior
    obtain ⟨gone, lowerGone, upperGone, lost, firstLost⟩ :=
      R9ARecovery.earliestAtMost missing k accepted ⟨accepted, hi, Nat.le_refl _, by rw [wasEmpty]; intro impossible; cases impossible⟩
    have strict : k < gone := by
      by_cases same : k = gone
      · subst gone; exact (lost (registeredValue priorWait)).elim
      · omega
    let clear := gone - 1
    have succ : clear + 1 = gone := by dsimp [clear]; omega
    have retained : (world (r.state clear)).daemon.personWaits key.issue = some prior :=
      Classical.byContradiction (firstLost clear (by omega) (by omega))
    have wake : Seen r clear (.base (.engine (.engine (.wakePersonWait key.issue)))) := by
      apply Classical.byContradiction
      intro noWake
      exact lost (by rw [← succ]; exact R9.registrationStaysWithoutWake r clear key.issue prior retained noWake)
    obtain ⟨_, answeredAt, blank, _, _⟩ := R9.selectedWakeFrame r clear key.issue prior wake retained
    obtain ⟨priorPayload, priorKnown, scope, priorAuthored, _, _⟩ := priorWait
    have carried := R9.recordedWakeRowsPersist r k clear (by omega)
    exact ⟨clear, by omega, by omega,
      ⟨priorPayload, carried.1 prior priorPayload priorKnown, scope, carried.2.1 prior priorPayload priorAuthored,
        retained, (debt clear (by omega) (by omega)).1⟩, answeredAt, wake, blank⟩
  · rwa [next]

#print axioms waitAfterDepartureOfRegisteredWait

end Engine.V7.Contracts.Proofs.R9ADelivery
