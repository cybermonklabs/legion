import Engine.WakeCutoverControl

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev key : EscalationKey := ⟨0, 0⟩
private abbrev ticket : StartClock := ⟨key, .architect, 1⟩
private abbrev wakeLabel : TimedFleet.Event := .base (.engine (.engine (.wakePersonWait 0)))

private def ticked (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := s.native.captureFleet s.fleet .tick f }

private theorem ticks (s : RuleRunner.State) (free : s.modeIssue = none) (untracked : s.gap = none)
    (quiet : s.native.pendingInput = none) (configured : s.native.limits = some {}) :
    RuleRunner.Step Original s .daemon (.fleet .tick) (ticked s) := by
  have permits : Original.permitsNativeFleet s .tick (ticked s).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], trivial⟩
  have drain : Original.permitsDrainFleet s .tick (ticked s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  exact .fleet s (.native (.tick s.fleet)) (by intro i attached; rw [free] at attached; cases attached)
    untracked trivial (Or.inl rfl) permits drain

private def expired (s : RuleRunner.State) : RuleRunner.State :=
  let f := NativeTiming.expireQueue s.fleet 4 ticket
  { s with fleet := f, native := { s.native with duties := s.native.duties.captureFailedWorker s.fleet f .queueExpiry 4 } }

/-- The actual pending wake ticket can expire while the same admitted run is
still draining. This is a queue-expiry result, not start cancellation; the
old answer obligation stays open and keeps its original source and clock. -/
theorem wakeTicketCanExpireInsideDrain (merge : OpaqueMerge.State) :
    ∃ queued awake fenced due settled : RuleRunner.State, ∃ obligation,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) queued ∧
      RuleRunner.Step Original queued .daemon (.fleet wakeLabel) awake ∧
      (timed awake).pending 4 ticket ∧
      RuleRunner.Step Original awake .dispatch (.drain (.fence 0 .a1)) fenced ∧
      RuleRunner.Step Original fenced .daemon (.fleet .tick) due ∧
      (timed due).pending 4 ticket ∧
      RuleRunner.Step Original due .daemon (.queueExpired 4) settled ∧
      (timed settled).starts 4 = some ticket ∧
      (timed settled).results 4 = some (.queueExpired (timed due).now) ∧
      (world settled).daemon.attempts 4 = some ⟨key, .architect, .ended⟩ ∧
      (timed settled).current key ∧ (fleet settled).hasAdmittedSlot key ∧
      (fleet settled).occupied = (fleet awake).occupied ∧
      (settled.native.drain.ledger (timed settled) 0).phase = .draining .a2 .a1 ∧
      (world settled).daemon.personWaits 0 = none ∧
      ¬ ArchitectOwed settled key ∧
      settled.native.duties.sources 7 = some (.answer 5, key) ∧
      (world awake).dispatch.obligations 7 = some obligation ∧
      (world settled).dispatch.obligations 7 = some obligation ∧ DutyOpen settled key (.work 7) := by
  obtain ⟨launch, wake, pending, fence, _⟩ := cancelPendingStartAfterWakeControl merge
  obtain ⟨carry, conclude, _⟩ := answeredWaitCutoverControl merge
  have append {s t u : RuleRunner.State} (front : RuleRunner.Path Original s t)
      (back : RuleRunner.Path Original t u) : RuleRunner.Path Original s u := by
    induction back with
    | initial => exact front
    | next _ edge prior => exact .next prior edge
  have boot := append (fencedWakeNativeControl merge).1 carry
  refine ⟨_, _, _, _, expired _, _, .next (.next boot conclude) launch,
    wake, pending, fence, ticks _ rfl rfl rfl rfl, ⟨rfl, rfl, rfl⟩, ?_,
    rfl, rfl, rfl, ⟨_, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
    rfl, rfl, rfl, ?_, rfl, rfl, rfl, ⟨_, rfl, rfl, rfl⟩⟩
  · exact .expireQueue _ 4 ticket trivial ⟨_, rfl⟩ ⟨rfl, rfl, rfl⟩ rfl
      ⟨rfl, by rintro (previous | ⟨_, _, _, queued⟩)
               · rcases previous with absent | ⟨wrong, _⟩
                 · exact absent
                 · cases wrong
               · exact queued⟩ ⟨_, rfl, rfl, Or.inl rfl⟩ (by change 1 ≤ 1; decide)
  · intro owed
    obtain ⟨_, _, _, _, impossible, _⟩ := owed.2.2
    cases impossible

#print axioms wakeTicketCanExpireInsideDrain

end Engine.V7.Contracts.Proofs.R9
