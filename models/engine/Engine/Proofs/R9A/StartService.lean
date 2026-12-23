import Engine.Proofs.R9A.StartSettlement

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- The local timer is serviced by exact attempt ID. Its guards use the
recorded pending ticket, not a runtime response or joint drain availability. -/
def TimerOpportunity (s : RuleRunner.State) (id : SessionId) (ticket : StartClock) : Prop :=
  (timed s).pending id ticket ∧ (timed s).sent id = some () ∧ ticket.dueAt ≤ (timed s).now ∧
  ¬ s.protectedReady id ∧ s.native.pendingInput = none ∧ s.keepsMode s.fleet ∧
  ∀ cursor, s.gap = some cursor → cursor.connected = true

private theorem timeoutEnabled (s : RuleRunner.State) (id : SessionId) (ticket : StartClock)
    (ready : TimerOpportunity s id ticket) :
    ∃ e t, timedEvent e = some (.timeout id) ∧ RuleRunner.Step Original s .daemon e t ∧
      RuleRunner.NativeUrgency.permits Original s e := by
  obtain ⟨pending, sent, due, unprotected, quiet, keep, online⟩ := ready
  let t : TimedFleet.State := { s.fleet with
    fleet := s.fleet.afterFailure id ticket .firstTurnTimedOut
    results := put s.fleet.results id (some (.timedOut s.fleet.now)) }
  have timeout : TimedFleet.Step s.fleet .daemon (.timeout id) t := .timeout _ _ _ pending due
  have keepMode : s.keepsMode t := keep
  have native : Original.permitsNativeFleet s (.timeout id) t := by
    unfold RuleRunner.Rules.permitsNativeFleet
    split
    · trivial
    · exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], sent, unprotected⟩
  have drain : Original.permitsDrainFleet s (.timeout id) t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨fun i x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
      · rintro i ⟨kind, addr⟩ effect impossible
        cases kind <;> cases impossible
      · rintro i ⟨kind, addr⟩ impossible
        cases kind <;> cases impossible
  have urgency (e : RuleRunner.Event) : RuleRunner.NativeUrgency.permits Original s e :=
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))
  cases route : s.gap with
  | none =>
    exact ⟨.fleet _, _, rfl, .fleet s (.native timeout) keepMode route trivial (Or.inl rfl) native drain, urgency _⟩
  | some cursor =>
    let c := cursor.withFleet s.fleet
    have shape : GapControls.Step .original c .daemon (.fleet (.timeout id)) (c.afterFleet .daemon t) :=
      .native c timeout (Or.inr (online cursor route)) (Or.inl trivial)
    have ng : Original.permitsNativeGap s (.fleet (.timeout id)) t := by
      cases limits : s.native.limits <;> simp [RuleRunner.Rules.permitsNativeGap, limits, native]
    have dg : Original.permitsDrainGap s (.fleet (.timeout id)) t := by
      cases limits : s.native.limits <;> simp [RuleRunner.Rules.permitsDrainGap, limits, drain]
    exact ⟨.gap (.fleet _), _, rfl, .gap s route shape keepMode (Or.inl rfl) ng dg, urgency _⟩

/-- A sent ticket's recurring local timeout opportunities select its own
handler, including when its issue's drain stays crashed throughout. -/
theorem recurringSentTimerFires (r : Runner Original) (daemon : DaemonService r)
    (n id : Nat) (ticket : StartClock)
    (recurs : ∀ k ≥ n, ∃ m ≥ k, TimerOpportunity (r.state m) id ticket) :
    ∃ m ≥ n, Seen r m (.timeout id) := by
  obtain ⟨m, later, _, fired⟩ := daemon.1 (.timeout id) trivial n (by
    intro k after
    obtain ⟨sample, later, opportunity⟩ := recurs k after
    obtain ⟨e, t, label, step, urgent⟩ := timeoutEnabled _ id ticket opportunity
    have original : r.policy sample = Original := by simp [Runner.policy]
    exact ⟨sample, later, e, t, label, original.symm ▸ step, original.symm ▸ urgent⟩)
  exact ⟨m, later, fired⟩

#print axioms TimerOpportunity
#print axioms recurringSentTimerFires

end Engine.V7.Contracts.Proofs.R9A
