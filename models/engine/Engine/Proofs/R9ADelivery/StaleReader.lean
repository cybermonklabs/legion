import Engine.Proofs.R9ADelivery.LiveDelivery
import Engine.Proofs.R9A.StartOrigin

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem noStaleReader {s : RuleRunner.State} {key : EscalationKey} {id old : Nat}
    {duty : NativeDuties.Duty}
    (native : RuleRunner.nativeDeciderOwns s.native.drain s.fleet key)
    (stamped : (s.native.drain.rows key.issue).effects (.start, id) = some ⟨id, .start, .a2, old⟩)
    (older : old < (s.native.drain.ledger s.fleet key.issue).epoch) :
    ¬ s.nativeDutyReader key duty id := by
  intro read
  rcases read with ⟨_, newest | ⟨_, untracked⟩⟩ | ⟨_, _, _, draining, _⟩
  · have equal := congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj (stamped.symm.trans newest))
    exact (Nat.ne_of_lt older) equal
  · cases stamped.symm.trans untracked
  · cases native.2.2.2.2.1.symm.trans draining

/-- A live stale reader in an active native generation cannot block the
same debt forever. The first interruption is either an actual new fence
or loss of the exact incumbent, with no receipt from that stale reader.
The mode and exact attempt stamp remain unchanged up to the chosen edge. -/
theorem staleReaderLeavesOrFence (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (id old : Nat) (ticket : StartClock)
    (current : (timed (r.state n)).current key) (running : (world (r.state n)).currentArchitect key id)
    (native : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (stored : (timed (r.state n)).starts id = some ticket) (sameKey : ticket.key = key)
    (role : ticket.role = .architect)
    (stamped : ((r.state n).native.drain.rows key.issue).effects (.start, id) = some ⟨id, .start, .a2, old⟩)
    (stale : old < ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch) :
    DeliveryOutcome r (project r input) n key duty ∨
      ∃ m ≥ n,
        ((∃ target, IssueFenceAt r key.issue
          ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch m .a2 target) ∨
          ((world (r.state m)).currentArchitect key id ∧
           (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .architect, .ended⟩ ∧
           (¬ (world (r.state (m + 1))).currentArchitect key id) ∧
           RuleRunner.nativeDeciderOwns (r.state (m + 1)).native.drain (timed (r.state (m + 1))) key ∧
           ∀ j, n ≤ j → j ≤ m → ¬ ReadDuty r (project r input) j duty key id)) := by
  by_cases settled : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl settled
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  let epoch := ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch
  let fences := fun j => ∃ target, IssueFenceAt r key.issue epoch j .a2 target
  let remains := fun j => ¬ fences j ∧ (world (r.state (j + 1))).currentArchitect key id
  have currentAt := R9A.noReplacementKeepsCurrent r n key current
    (fun j after replaced => settled (Or.inr ⟨j, after, Or.inr (Or.inl replaced)⟩))
  have ownerThrough (j : Nat) (later : n ≤ j) (no : ∀ h, n ≤ h → h < j → ¬ fences h) :=
    nativeOwnerThroughFenceFreeInterval r configured n j key later native
      (fun h lo _ => currentAt h lo) (fun h lo hi target actual => no h lo hi ⟨target, actual⟩)
  have durable (j : Nat) (later : n ≤ j) := R9.queuedEffectPersists r n key.issue (.start, id)
    ⟨id, .start, .a2, old⟩ stamped j later
  have liveThrough (j : Nat) (later : n ≤ j) (no : ∀ h, n ≤ h → h < j → remains h) :
      (world (r.state j)).currentArchitect key id := by
    by_cases initial : j = n
    · rwa [initial]
    · have atPrior := (no (j - 1) (by omega) (by omega)).2
      rwa [show j - 1 + 1 = j by omega] at atPrior
  have interrupt : ∃ j ≥ n, ¬ remains j := by
    apply Classical.byContradiction
    intro noEnd
    have forever (j : Nat) (later : n ≤ j) : remains j :=
      Classical.byContradiction (fun cut => noEnd ⟨j, later, cut⟩)
    have service := r.retireWhenRecurring n id daemon (by
      intro k lower
      obtain ⟨j, later, quiet⟩ := R9.nextQuietSample r input.limits k
        (fun h => (r.configurationIsImmutable h).trans configured)
      have since := Nat.le_trans lower later
      have live := liveThrough j since (fun h lo _ => forever h lo)
      obtain ⟨own, equal⟩ := ownerThrough j since (fun h lo _ => (forever h lo).1)
      have stampedAt := durable j since
      have pendingTicket := R9A.startTicketPersists r n id ticket stored j since
      have hasConfig : (r.state j).native.limits.isSome := by
        rw [(r.configurationIsImmutable j).trans configured]
        rfl
      have staleAt : (r.state j).staleNativeIncumbent id ⟨key, .architect, .running⟩ :=
        ⟨hasConfig, rfl, own, ticket, old, pendingTicket, sameKey, role, stampedAt, equal.symm ▸ stale⟩
      obtain ⟨row, found, _, _, _, _⟩ := own
      have original : r.policy j = Original := by simp [Runner.policy]
      let next := {r.state j with fleet := NativeTiming.retireOlder (timed (r.state j)) id ⟨key, .architect, .running⟩}
      refine ⟨j, later, next, ?_, ?_⟩
      · rw [original]
        exact .retireOlder _ _ _ row live.2 found (Or.inr staleAt) (by decide)
      · rw [original]
        exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])))
    obtain ⟨j, later, _, a, found, ended⟩ := service
    have live := liveThrough j later (fun h lo _ => forever h lo)
    have same := Option.some.inj (found.symm.trans live.2)
    subst a
    have impossible := congrArg Attempt.phase (Option.some.inj (ended.symm.trans (forever j later).2.2))
    cases impossible
  obtain ⟨j, later, cut⟩ := interrupt
  obtain ⟨m, after, no, before⟩ := firstFailure later cut
  refine Or.inr ⟨m, after, ?_⟩
  by_cases fence : fences m
  · exact Or.inl fence
  have live := liveThrough m after before
  have gone : ¬ (world (r.state (m + 1))).currentArchitect key id := fun still => no ⟨fence, still⟩
  have ended := architectLossEndsExactAttempt r boot m key id live gone
  refine Or.inr ⟨live, ended, gone, ?_, ?_⟩
  · exact (ownerThrough (m + 1) (by omega) (fun h lo hi => by
      by_cases same : h = m
      · rwa [same]
      · exact (before h lo (by omega)).1)).1
  · intro h lower upper read
    obtain ⟨own, equal⟩ := ownerThrough h lower (fun j lo hi => (before j lo (Nat.lt_of_lt_of_le hi upper)).1)
    exact noStaleReader own (durable h lower) (equal.symm ▸ stale)
      (configuredReadRequiresExactReader r input boot configured h duty key id read)

#print axioms staleReaderLeavesOrFence

/-- The stale attempt's actual departure retains the same admitted duty,
its original clock, and either an owed retry or an accepted wait.
An intervening fence is returned separately for typed disposition. -/
theorem staleNativeDepartureOrFence (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (id old : Nat) (ticket : StartClock)
    (opened : DutyOpen (r.state n) key duty) (held : (fleet (r.state n)).hasAdmittedSlot key)
    (current : (timed (r.state n)).current key) (running : (world (r.state n)).currentArchitect key id)
    (native : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (stored : (timed (r.state n)).starts id = some ticket) (sameKey : ticket.key = key) (role : ticket.role = .architect)
    (stamped : ((r.state n).native.drain.rows key.issue).effects (.start, id) = some ⟨id, .start, .a2, old⟩)
    (stale : old < ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch) :
    DeliveryOutcome r (project r input) n key duty ∨ DepartedDuty r (project r input) n key duty id ∨
      ∃ m ≥ n, ∃ target, IssueFenceAt r key.issue
        ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch m .a2 target := by
  by_cases settled : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl settled
  have stays := R9A.noReplacementKeepsCurrent r n key current
    (fun m after replaced => settled (Or.inr ⟨m, after, Or.inr (Or.inl replaced)⟩))
  rcases staleReaderLeavesOrFence r input boot causal daemon n key duty id old ticket current running native
    stored sameKey role stamped stale with delivered | ⟨m, later, fence | ⟨before, ended, _, stillOwned, noRead⟩⟩
  · exact Or.inl delivered
  · exact Or.inr (Or.inr ⟨m, later, fence⟩)
  · have after := Nat.le_trans later (Nat.le_succ m)
    rcases ordinaryNativeDepartureKeepsDebt r input boot causal daemon later opened before ended
      (fun h lo hi read => (noRead h lo hi read).elim) (stays _ after)
      (slotThroughCurrentRun r boot n key stays held _ after) stillOwned with outcome | departure
    · exact Or.inl outcome
    · exact Or.inr (Or.inl departure)

#print axioms staleNativeDepartureOrFence

end Engine.V7.Contracts.Proofs.R9ADelivery
