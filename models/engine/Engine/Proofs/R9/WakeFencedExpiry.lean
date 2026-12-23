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

private abbrev returnedIssue : Issue := {row := ⟨.in_progress, true, ⟨2, 0⟩⟩, modeEpoch := 2}

private noncomputable def fencedSent (s : RuleRunner.State) : RuleRunner.State :=
  let f := NativeDrain.reflect s.fleet 0 returnedIssue .a2 3
  { s with fleet := f, native := { s.native with
    drain := s.native.drain.setControl 0 { phase := .draining .a2 .a1, epoch := 3 }
    dutyDrain := Original.afterNativeDutyDrain s 0 f (.fence 0 .a1) } }

private theorem fenceSentStep (s : RuleRunner.State) (found : (world s).dispatch.issues 0 = some returnedIssue)
    (live : (s.native.drain.ledger s.fleet 0).process ≠ .crashed)
    (active : (s.native.drain.ledger s.fleet 0).phase = .active .a2)
    (epoch : (s.native.drain.ledger s.fleet 0).epoch = 2)
    (untracked : s.gap = none) (free : s.modeIssue = none) :
    RuleRunner.Step Original s .dispatch (.drain (.fence 0 .a1)) (fencedSent s) := by
  have routed : s.routesNativeDrain 0 (.fence 0 .a1) :=
    Or.inr (Or.inr (by intro attached; rw [free] at attached; cases attached))
  have edge := RuleRunner.Step.drain (rules := Original) s rfl
    (.fence _ _ 0 returnedIssue .a2 .a1 found live active rfl epoch (by decide))
    (by intro issue attached; rw [free] at attached; cases attached) routed trivial
  simpa only [fencedSent, untracked, Option.map_none] using edge

private def timerFired (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with
    fleet := s.fleet.afterFailure 4 ticket .firstTurnTimedOut
    results := put s.fleet.results 4 (some (.timedOut s.fleet.now)) }
  { s with fleet := f, native := s.native.captureFleet s.fleet (.timeout 4) f }

private theorem timerFires (s : RuleRunner.State) (free : s.modeIssue = none) (untracked : s.gap = none)
    (quiet : s.native.pendingInput = none) (configured : s.native.limits = some {})
    (pending : s.fleet.pending 4 ticket) (sent : s.fleet.sent 4 = some ())
    (due : ticket.dueAt ≤ s.fleet.now) (unprotected : ¬ s.protectedReady 4) :
    RuleRunner.Step Original s .daemon (.fleet (.timeout 4)) (timerFired s) := by
  have permit : Original.permitsNativeFleet s (.timeout 4) (timerFired s).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], sent, unprotected⟩
  have drain : Original.permitsDrainFleet s (.timeout 4) (timerFired s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  exact .fleet s (.native (.timeout s.fleet 4 ticket pending due))
    (by intro i attached; rw [free] at attached; cases attached) untracked trivial (Or.inl rfl) permit drain

/-- A sent wake ticket can also settle normally while a later fence
is still open. The first-turn timeout is not an authorized cancellation. -/
theorem wakeTicketCanTimeOutInsideDrain (merge : OpaqueMerge.State) :
    ∃ queued awake sent fenced due settled : RuleRunner.State, ∃ obligation,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) queued ∧
      RuleRunner.Step Original queued .daemon (.fleet wakeLabel) awake ∧
      (timed awake).pending 4 ticket ∧
      RuleRunner.Step Original awake .daemon (.fleet (.send 4)) sent ∧
      RuleRunner.Step Original sent .dispatch (.drain (.fence 0 .a1)) fenced ∧
      RuleRunner.Step Original fenced .daemon (.fleet .tick) due ∧
      (timed due).pending 4 ticket ∧ (timed due).sent 4 = some () ∧
      RuleRunner.Step Original due .daemon (.fleet (.timeout 4)) settled ∧
      (timed settled).starts 4 = some ticket ∧
      (timed settled).results 4 = some (.timedOut (timed due).now) ∧
      (fleet settled).engine.failures 4 = some .firstTurnTimedOut ∧
      (world settled).daemon.attempts 4 = some ⟨key, .architect, .ended⟩ ∧
      (timed settled).current key ∧ (fleet settled).hasAdmittedSlot key ∧
      (fleet settled).occupied = (fleet awake).occupied ∧
      (settled.native.drain.ledger (timed settled) 0).phase = .draining .a2 .a1 ∧
      (world settled).daemon.personWaits 0 = none ∧
      ¬ ArchitectOwed settled key ∧
      settled.native.duties.sources 7 = some (.answer 5, key) ∧
      (world awake).dispatch.obligations 7 = some obligation ∧
      (world settled).dispatch.obligations 7 = some obligation ∧ DutyOpen settled key (.work 7) := by
  obtain ⟨launch, wake, pending, _⟩ := cancelPendingStartAfterWakeControl merge
  obtain ⟨_, _, _, _, _, _, _, _, _, _, sends, _⟩ := wakeTicketSettlementControls merge
  obtain ⟨carry, conclude, _⟩ := answeredWaitCutoverControl merge
  have append {s t u : RuleRunner.State} (front : RuleRunner.Path Original s t)
      (back : RuleRunner.Path Original t u) : RuleRunner.Path Original s u := by
    induction back with
    | initial => exact front
    | next _ edge prior => exact .next prior edge
  have boot := append (fencedWakeNativeControl merge).1 carry
  refine ⟨_, _, _, fencedSent _, ticked _, timerFired _, _, .next (.next boot conclude) launch,
    wake, pending, sends, fenceSentStep _ rfl (by intro no; cases no) rfl rfl rfl rfl,
    ticks _ rfl rfl rfl rfl, ⟨rfl, rfl, rfl⟩, rfl,
    timerFires _ rfl rfl rfl rfl ⟨rfl, rfl, rfl⟩ rfl (by change 1 ≤ 1; decide) ?_,
    rfl, rfl, rfl, rfl, ⟨_, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
    rfl, rfl, rfl, ?_, rfl, rfl, rfl, ⟨_, rfl, rfl, rfl⟩⟩
  · rintro ⟨_, unset, _⟩
    cases unset
  · intro owed
    obtain ⟨_, _, _, _, impossible, _⟩ := owed.2.2
    cases impossible

#print axioms wakeTicketCanTimeOutInsideDrain

private def refusedInDrain (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with
    fleet := s.fleet.afterFailure 4 ticket .runtimeRefused
    results := put s.fleet.results 4 (some (.runtimeRefused s.fleet.now)) }
  { s with fleet := f, native := s.native.captureFleet s.fleet (.runtimeRefused 4) f }

private theorem refusedInDrainStep (s : RuleRunner.State) (free : s.modeIssue = none) (untracked : s.gap = none)
    (quiet : s.native.pendingInput = none) (configured : s.native.limits = some {})
    (pending : s.fleet.pending 4 ticket) (sent : s.fleet.sent 4 = some ()) (unprotected : ¬ s.protectedReady 4) :
    RuleRunner.Step Original s .daemon (.fleet (.runtimeRefused 4)) (refusedInDrain s) := by
  have permits : Original.permitsNativeFleet s (.runtimeRefused 4) (refusedInDrain s).fleet := by
    unfold RuleRunner.Rules.permitsNativeFleet
    rw [configured]
    exact ⟨by simp [RuleRunner.Rules.allowsNormal, quiet], unprotected⟩
  have drain : Original.permitsDrainFleet s (.runtimeRefused 4) (refusedInDrain s).fleet := by
    unfold RuleRunner.Rules.permitsDrainFleet
    rw [configured]
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  exact .fleet s (.native (.runtimeRefused s.fleet 4 ticket pending sent))
    (by intro i attached; rw [free] at attached; cases attached) untracked trivial (Or.inl rfl) permits drain

/-- A runtime refusal may settle that same sent ticket while the fence is
open, without consuming the answer debt or freeing its reservation. -/
theorem wakeTicketCanBeRefusedInsideDrain (merge : OpaqueMerge.State) :
    ∃ queued awake sent fenced settled : RuleRunner.State, ∃ obligation,
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) queued ∧
      RuleRunner.Step Original queued .daemon (.fleet wakeLabel) awake ∧
      (timed awake).pending 4 ticket ∧
      RuleRunner.Step Original awake .daemon (.fleet (.send 4)) sent ∧
      RuleRunner.Step Original sent .dispatch (.drain (.fence 0 .a1)) fenced ∧
      (timed fenced).pending 4 ticket ∧ (timed fenced).sent 4 = some () ∧
      RuleRunner.Step Original fenced .daemon (.fleet (.runtimeRefused 4)) settled ∧
      (timed settled).starts 4 = some ticket ∧
      (timed settled).results 4 = some (.runtimeRefused (timed fenced).now) ∧
      (fleet settled).engine.failures 4 = some .runtimeRefused ∧
      (world settled).daemon.attempts 4 = some ⟨key, .architect, .ended⟩ ∧
      (timed settled).current key ∧ (fleet settled).hasAdmittedSlot key ∧
      (fleet settled).occupied = (fleet awake).occupied ∧
      (settled.native.drain.ledger (timed settled) 0).phase = .draining .a2 .a1 ∧
      (world settled).daemon.personWaits 0 = none ∧
      ¬ ArchitectOwed settled key ∧
      settled.native.duties.sources 7 = some (.answer 5, key) ∧
      (world awake).dispatch.obligations 7 = some obligation ∧
      (world settled).dispatch.obligations 7 = some obligation ∧ DutyOpen settled key (.work 7) := by
  obtain ⟨launch, wake, pending, _⟩ := cancelPendingStartAfterWakeControl merge
  obtain ⟨_, _, _, _, _, _, _, _, _, _, sends, _⟩ := wakeTicketSettlementControls merge
  obtain ⟨carry, conclude, _⟩ := answeredWaitCutoverControl merge
  have append {s t u : RuleRunner.State} (front : RuleRunner.Path Original s t)
      (back : RuleRunner.Path Original t u) : RuleRunner.Path Original s u := by
    induction back with
    | initial => exact front
    | next _ edge prior => exact .next prior edge
  have boot := append (fencedWakeNativeControl merge).1 carry
  refine ⟨_, _, _, fencedSent _, refusedInDrain _, _, .next (.next boot conclude) launch,
    wake, pending, sends, fenceSentStep _ rfl (by intro no; cases no) rfl rfl rfl rfl,
    ⟨rfl, rfl, rfl⟩, rfl, refusedInDrainStep _ rfl rfl rfl rfl ⟨rfl, rfl, rfl⟩ rfl ?_,
    rfl, rfl, rfl, rfl, ⟨_, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
    rfl, rfl, rfl, ?_, rfl, rfl, rfl, ⟨_, rfl, rfl, rfl⟩⟩
  · rintro ⟨_, unset, _⟩
    cases unset
  · intro owed
    obtain ⟨_, _, _, _, impossible, _⟩ := owed.2.2
    cases impossible

#print axioms wakeTicketCanBeRefusedInsideDrain

end Engine.V7.Contracts.Proofs.R9
