import Engine.Proofs.Ownership.Release
import Engine.Proofs.R9A.CurrentRunFrame
import Engine.Proofs.R9A.EndedFrame
import Engine.Proofs.R9A.FreshStart

namespace Engine.V7.Contracts.Proofs.R9AReady

open Engine.V6 TimedFleet R9A

theorem sendEventRoute {e : RuleRunner.Event} {id : SessionId}
    (seen : timedEvent e = some (.send id)) : e = .fleet (.send id) ∨ e = .gap (.fleet (.send id)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj seen))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun t => RuleRunner.Event.gap (.fleet t)) (Option.some.inj seen))
  case acceptReady => cases seen
  case recoverReady => cases seen
  case dutyInput duty attempt => cases duty <;> cases seen
  case duties e =>
    cases e with
    | delivery duty attempt => cases duty <;> cases seen
    | _ => cases seen
  case eligibility => simp [timedEvent, RuleRunner.Event.capturedFleet, RuleRunner.EligibilityVerdict.event] at seen

private theorem nativeSendGuard {s t : RuleRunner.State} {p e id limits}
    (cfg : s.native.limits = some limits) (step : RuleRunner.Step Original s p e t)
    (seen : timedEvent e = some (.send id)) : Original.permitsNativeFleet s (.send id) t.fleet := by
  rcases sendEventRoute seen with rfl | rfl
  · cases step <;> assumption
  · cases step
    expose_names
    simpa only [RuleRunner.Rules.permitsNativeGap, cfg] using native

/-- A configured, exact send could not precede the retirement of any
prior-run live attempt. -/
theorem exactSendPassesEpoch (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (stored : (timed (r.state n)).starts id = some ticket) (sent : StartSent r n id ticket.key) :
    (timed (r.state n)).pending id ticket ∧ (timed (r.state n)).current ticket.key ∧
      Original.permitsEpoch (timed (r.state n)) ticket.key := by
  have route := sendEventRoute sent.1
  have step := r.nativeStepAt n (r.event n) rfl (by
    intro action impossible
    rw [impossible] at route
    rcases route with impossible | impossible <;> cases impossible)
  have original : r.policy n = Original := by simp [Runner.policy]
  rw [original] at step
  have configured := (r.configurationIsImmutable n).trans cfg
  have gate := nativeSendGuard configured step sent.1
  have guards : Original.allowsNormal (r.state n).native ∧ Original.permitsCompetingStart (r.state n) ∧
      ∀ a, (world (r.state n)).daemon.attempts id = some a →
        Original.authorizesStartAction (timed (r.state n)) a.key a.role ∧
        Original.permitsEpoch (timed (r.state n)) a.key := by
    simpa only [RuleRunner.Rules.permitsNativeFleet, configured] using gate
  obtain ⟨actual, pending, _, _⟩ := Ownership.sendWrites r n id sent.1
  have same := Option.some.inj (pending.1.symm.trans stored)
  subst actual
  obtain ⟨current, allowed⟩ := guards.2.2 _ pending.2.2
  rcases current with active | fault
  · exact ⟨pending, active, allowed⟩
  · cases fault.1
 
/-- Any older attempt seen after an exact send was already present at the
send: newly authored attempts use the current, nondecreasing run epoch. -/
theorem exactSendEpochGatePersists (r : Runner Original) (boot : Boots r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n id : Nat) (ticket : StartClock)
    (stored : (timed (r.state n)).starts id = some ticket) (sent : StartSent r n id ticket.key) :
    ∀ m ≥ n, Original.permitsEpoch (timed (r.state m)) ticket.key := by
  obtain ⟨_, ⟨oldRow, oldRead, oldKey, _⟩, gate⟩ := exactSendPassesEpoch r cfg n id ticket stored sent
  rcases gate with retired | faulty
  · intro m later
    refine Or.inl ?_
    intro olderId attempt found issue earlier
    obtain ⟨itsTicket, ticketAt, hasKey, _⟩ := attemptTicketMatches r boot m olderId attempt found
    obtain ⟨authoredAt, _, written⟩ := startTicketOrigin r boot m olderId itsTicket ticketAt
    by_cases before : authoredAt < n
    · obtain ⟨atSend, atSendFound, eqKey, _⟩ :=
        attemptIdentityPersists r (authoredAt + 1) olderId _ written.2.2 n (by omega)
      have isOlder : atSend.key.epoch < ticket.key.epoch := by rw [eqKey, hasKey]; exact earlier
      have sameIssue : atSend.key.issue = ticket.key.issue := by rw [eqKey, hasKey]; exact issue
      have ended := endedAttemptPersists r n olderId atSend atSendFound
        (retired olderId atSend atSendFound sameIssue isOlder) m later
      rw [Option.some.inj (found.symm.trans ended)]
      exact retired olderId atSend atSendFound sameIssue isOlder
    · obtain ⟨row, read, key, _⟩ := Ownership.startIntentCurrent r authoredAt olderId itsTicket.key
        (startWrittenHasLabel r authoredAt olderId itsTicket written)
      have itsIssue : itsTicket.key.issue = ticket.key.issue := (congrArg EscalationKey.issue hasKey).trans issue
      rw [itsIssue] at read
      obtain ⟨newRow, newRead, increasing⟩ := issueRunEpochNeverDecreases r n ticket.key.issue oldRow oldRead
        authoredAt (Nat.le_of_not_gt before)
      have same := Option.some.inj (newRead.symm.trans read)
      rw [same] at increasing
      have oldEpoch : ticket.key.epoch = oldRow.row.basis.epoch := congrArg EscalationKey.epoch oldKey
      have newEpoch : attempt.key.epoch = row.row.basis.epoch := congrArg EscalationKey.epoch (hasKey.symm.trans key)
      have ordered : ticket.key.epoch ≤ attempt.key.epoch := by
        rw [oldEpoch, newEpoch]
        exact increasing
      exact (Nat.not_lt_of_ge ordered earlier).elim
  · cases faulty

#print axioms sendEventRoute
#print axioms exactSendPassesEpoch
#print axioms exactSendEpochGatePersists

end Engine.V7.Contracts.Proofs.R9AReady
