import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem readyWritesAuthority {before after : World} {id : SessionId} {key : EscalationKey}
    (move : Move before .daemon (.receiveRunning id) after)
    (attempt : before.daemon.attempts id = some ⟨key, .architect, .pending⟩) :
    after.currentArchitect key id := by
  cases move
  expose_names
  have same := Option.some.inj (intent.symm.trans attempt)
  subst_vars
  simp [World.currentArchitect, put]

private theorem acceptWritesAuthority {rules : Rules} {s t : RuleRunner.State} {p id}
    {ticket : StartClock} (written : s.fleet.starts id = some ticket) (architect : ticket.role = .architect)
    (edge : RuleRunner.Step rules s p (.acceptReady id) t) : (world t).currentArchitect ticket.key id := by
  cases edge
  expose_names
  have same := Option.some.inj (pending.1.symm.trans written)
  subst_vars
  have authority := readyWritesAuthority receives (by simpa only [architect] using pending.2.2)
  simpa [NativeTiming.acceptReady, architect, world, timed, fleet] using authority

private theorem recoverWritesAuthority {rules : Rules} {s t : RuleRunner.State} {p id}
    {ticket : StartClock} (written : s.fleet.starts id = some ticket) (architect : ticket.role = .architect)
    (edge : RuleRunner.Step rules s p (.recoverReady id) t) : (world t).currentArchitect ticket.key id := by
  cases edge
  expose_names
  have same : frame.ticket = ticket := Option.some.inj (live.1.1.symm.trans written)
  have role : frame.ticket.role = .architect := by rw [same, architect]
  have authority := readyWritesAuthority receives (by simpa only [role] using live.1.2.2)
  rw [← same]
  simpa [NativeTiming.acceptReady, role, world, timed, fleet] using authority

/-- The native ready handlers establish authority for the same architect ticket and attempt,
not just a running row. Reading a buffered or saved input alone does not suffice. -/
theorem handledReadyMakesExactArchitect {rules : Rules} (r : Runner rules) (n id : Nat)
    (ticket : StartClock) (written : (timed (r.state n)).starts id = some ticket)
    (architect : ticket.role = .architect)
    (handled : r.event n = .acceptReady id ∨ r.event n = .recoverReady id) :
    Seen r n (.connected id) ∧ (world (r.state (n + 1))).currentArchitect ticket.key id := by
  rcases handled with accepted | recovered
  · refine ⟨by change timedEvent (r.event n) = _; rw [accepted]; rfl, ?_⟩
    exact acceptWritesAuthority written architect (r.nativeStepAt n _ accepted (by intro _ h; cases h))
  · refine ⟨by change timedEvent (r.event n) = _; rw [recovered]; rfl, ?_⟩
    exact recoverWritesAuthority written architect (r.nativeStepAt n _ recovered (by intro _ h; cases h))

private theorem connectedRoutes {e : RuleRunner.Event} {id : Nat}
    (seen : timedEvent e = some (.connected id)) :
    e = .acceptReady id ∨ e = .recoverReady id ∨
      e = .fleet (.connected id) ∨ e = .gap (.fleet (.connected id)) := by
  cases e <;> try contradiction
  case fleet actual => exact Or.inr (Or.inr (Or.inl (congrArg _ (Option.some.inj seen))))
  case gap actual =>
    cases actual <;> try contradiction
    exact Or.inr (Or.inr (Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj seen))))
  case acceptReady actual => exact Or.inl (congrArg _ (TimedFleet.Event.connected.inj (Option.some.inj seen)))
  case recoverReady actual => exact Or.inr (Or.inl (congrArg _ (TimedFleet.Event.connected.inj (Option.some.inj seen))))
  case eligibility => cases seen
  case dutyInput duty _ => cases duty <;> cases seen
  case duties actual =>
    cases actual <;> try cases seen
    cases ‹NativeDuties.Duty› <;> cases seen

private theorem noPlainConfiguredConnection {rules : Rules} {s t : RuleRunner.State} {p id limits}
    (step : RuleRunner.Step rules s p (.fleet (.connected id)) t)
    (configured : s.native.limits = some limits) : False := by
  have gate : ∃ u, rules.permitsNativeFleet s (.connected id) u := by
    cases step <;> exact ⟨_, by assumption⟩
  obtain ⟨_, impossible⟩ := gate
  simp [RuleRunner.Rules.permitsNativeFleet, configured] at impossible

private theorem noGapConfiguredConnection {rules : Rules} {s t : RuleRunner.State} {p id limits}
    (step : RuleRunner.Step rules s p (.gap (.fleet (.connected id))) t)
    (configured : s.native.limits = some limits) : False := by
  have gate : ∃ u, rules.permitsNativeGap s (.fleet (.connected id)) u := by
    cases step
    exact ⟨_, by assumption⟩
  obtain ⟨_, impossible⟩ := gate
  simp [RuleRunner.Rules.permitsNativeGap, RuleRunner.Rules.permitsNativeFleet, configured] at impossible

/-- In a configured run the raw Fleet and replay-routed labels cannot manufacture a
connection. Every observed connection has been accepted by an exact ready handler. -/
theorem configuredConnectionMakesExactArchitect {rules : Rules} (r : Runner rules) (n id : Nat)
    (limits : Limits) (configured : (r.state n).native.limits = some limits)
    (ticket : StartClock) (written : (timed (r.state n)).starts id = some ticket)
    (architect : ticket.role = .architect) (seen : Seen r n (.connected id)) :
    (world (r.state (n + 1))).currentArchitect ticket.key id := by
  rcases connectedRoutes seen with accepted | recovered | plain | gap
  · exact (handledReadyMakesExactArchitect r n id ticket written architect (Or.inl accepted)).2
  · exact (handledReadyMakesExactArchitect r n id ticket written architect (Or.inr recovered)).2
  · exact (noPlainConfiguredConnection (r.nativeStepAt n _ plain (by intro _ h; cases h)) configured).elim
  · exact (noGapConfiguredConnection (r.nativeStepAt n _ gap (by intro _ h; cases h)) configured).elim

/-- Name the resolution window guaranteed for the actual available start, with the exact
arrival strictly after send and the exclusions before the selected resolution. -/
theorem availableReadyResolution {rules : Rules} {r : Runner rules} {b : Boundary} {send id : Nat}
    {ticket : StartClock} (service : ReadyFrameService r b) (available : RuntimeAvailable r b send id ticket) :
    ∃ arrival settled, send < arrival ∧ arrival ≤ settled ∧
      (Seen r settled (.connected id) ∨ StartNoLongerOwed r b settled id ticket.key) ∧
      ∀ n, arrival ≤ n → n < settled →
        (¬ Seen r n (.timeout id) ∧ ¬ Seen r n (.runtimeRefused id) ∧ ¬ b.queueExpired n id) ∧
        ((timed (r.state n)).now < ticket.dueAt ∨
          ∃ frame, (r.state n).native.savedReady id = some frame ∧ frame.ticket = ticket ∧
            frame.arrival ≤ (timed (r.state arrival)).now) := by
  obtain ⟨written, sent, arrival, later, timely, ready, unanswered, current⟩ := available
  obtain ⟨settled, after, resolution, saved⟩ := service send arrival id ticket written sent later ready timely unanswered current
  exact ⟨arrival, settled, later, after, resolution, saved⟩

#print axioms handledReadyMakesExactArchitect
#print axioms configuredConnectionMakesExactArchitect
#print axioms availableReadyResolution

end Engine.V7.Contracts.Proofs.R9ADelivery
