import Engine.Proofs.R9ADelivery.LiveDelivery
import Engine.Proofs.R9A.StartOrigin
import Engine.Proofs.R9ADelivery.SwitchExit
import Engine.Proofs.R9.HeldWorkingSlot
import Engine.Proofs.R9ADelivery.FreshDelivery
import Engine.Proofs.R9ARecovery.FenceSettlement

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

/-- A preserved ready frame cannot protect an outstanding ticket
after its exact execution-grant epoch has been surpassed. -/
theorem pendingStaleExecutionGrantIsUnprotected (s : RuleRunner.State) (id old : Nat) (ticket : StartClock)
    (pending : s.fleet.pending id ticket)
    (stamp : (s.native.drain.rows ticket.key.issue).effects (.executionGrant, id) =
      some ⟨id, .executionGrant, .a2, old⟩)
    (stale : old < (s.native.drain.ledger s.fleet ticket.key.issue).epoch) :
    ¬ s.protectedReady id := by
  rintro ⟨frame, _, valid⟩
  obtain ⟨framePending, _, _, _, frameStamp, _, _, _, frameEpoch, _⟩ := valid
  have sameTicket := Option.some.inj (framePending.1.symm.trans pending.1)
  rw [sameTicket] at frameStamp frameEpoch
  have sameStamp := Option.some.inj (frameStamp.symm.trans stamp)
  have exactStamp : frame.stamp.epoch = old := congrArg OpaqueModeDrain.Effect.epoch sameStamp
  have impossible := frameEpoch.trans exactStamp
  exact Nat.lt_irrefl _ (impossible ▸ stale)

#print axioms pendingStaleExecutionGrantIsUnprotected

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
  · obtain ⟨_, _, _, _, phase, _⟩ := native
    cases phase.symm.trans draining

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
        (∀ k, n ≤ k → k ≤ m →
          RuleRunner.nativeDeciderOwns (r.state k).native.drain (timed (r.state k)) key ∧
          ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch =
            ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch) ∧
        ((∃ target, IssueFenceAt r key.issue
          ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch m .a2 target) ∨
          ((world (r.state m)).currentArchitect key id ∧
           (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .architect, .ended⟩ ∧
           (¬ (world (r.state (m + 1))).currentArchitect key id) ∧
           RuleRunner.nativeDeciderOwns (r.state (m + 1)).native.drain (timed (r.state (m + 1))) key ∧
           ((r.state (m + 1)).native.drain.ledger (timed (r.state (m + 1))) key.issue).epoch =
            ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch ∧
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
        exact .retireOlder _ id ⟨key, .architect, .running⟩ row live.2 found (Or.inr staleAt)
          (by decide : AttemptPhase.running ≠ .ended)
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
  refine Or.inr ⟨m, after, fun k lo hi => ownerThrough k lo
    (fun h lo' hi' => (before h lo' (Nat.lt_of_lt_of_le hi' hi)).1), ?_⟩
  by_cases fence : fences m
  · exact Or.inl fence
  have live := liveThrough m after before
  have gone : ¬ (world (r.state (m + 1))).currentArchitect key id := fun still => no ⟨fence, still⟩
  have ended := architectLossEndsExactAttempt r boot m key id live gone
  have ⟨owns, epochAt⟩ := ownerThrough (m + 1) (by omega) (fun h lo hi => by
    by_cases same : h = m
    · rwa [same]
    · exact (before h lo (by omega)).1)
  refine Or.inr ⟨live, ended, gone, owns, epochAt, ?_⟩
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
    stored sameKey role stamped stale with delivered | ⟨m, later, _, fence | ⟨before, ended, _, stillOwned, _, noRead⟩⟩
  · exact Or.inl delivered
  · exact Or.inr (Or.inr ⟨m, later, fence⟩)
  · have after := Nat.le_trans later (Nat.le_succ m)
    rcases ordinaryNativeDepartureKeepsDebt r input boot causal daemon later opened before ended
      (fun h lo hi read => (noRead h lo hi read).elim) (stays _ after)
      (slotThroughCurrentRun r boot n key stays held _ after) stillOwned with outcome | departure
    · exact Or.inl outcome
    · exact Or.inr (Or.inl departure)

#print axioms staleNativeDepartureOrFence

/-- Retiring a stale incumbent resumes the installed generation on its
original reservation. The only remaining case returns the actual onward
fence, its exact frozen debt, and the interval needed to settle it. -/
theorem staleInstalledDutySettlesOrFences (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (id old epoch : Nat) (ticket : StartClock)
    (res : Admission.Reservation) (debt : NativeDutyDrain.Debt)
    (clock : DutyClock (r.state n) duty = some (debt.since, debt.deadline))
    (opened : DutyOpen (r.state n) key duty) (current : (timed (r.state n)).current key)
    (run : CutoverRunAt (r.state n) key epoch res)
    (grant : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state n)).grantReplies res.id = some (.committed grant))
    (running : (world (r.state n)).currentArchitect key id)
    (native : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (generation : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch = epoch)
    (stored : (timed (r.state n)).starts id = some ticket) (sameKey : ticket.key = key) (role : ticket.role = .architect)
    (stamped : ((r.state n).native.drain.rows key.issue).effects (.start, id) = some ⟨id, .start, .a2, old⟩)
    (stale : old < epoch) :
    DeliveryOutcome r (project r input) n key duty ∨
    InstalledNativeDutySettlement r (project r input) n key duty epoch res debt ∨
    ∃ fence ≥ n, DutyFenceAt r key.issue epoch fence ∧
      (∀ j, n ≤ j → j ≤ fence → NativeDutyGenerationAt (r.state j) key epoch res ∧
        DutyOpen (r.state j) key duty ∧ DutyClock (r.state j) duty = some (debt.since, debt.deadline)) ∧
      ∃ snapshot, (r.state (fence + 1)).native.dutyDrain.snapshots (key.issue, epoch, duty.native) = some snapshot ∧
        snapshot.key = key ∧ snapshot.since = debt.since ∧ snapshot.deadline = debt.deadline := by
  by_cases delivered : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl delivered
  have stays := R9A.noReplacementKeepsCurrent r n key current
    (fun j after replaced => delivered (Or.inr ⟨j, after, Or.inr (Or.inl replaced)⟩))
  have openAt (j : Nat) (later : n ≤ j) : DutyOpen (r.state j) key duty :=
    Classical.byContradiction fun closed => delivered (Or.inr ⟨j, later, Or.inr (Or.inr closed)⟩)
  have held (j : Nat) (later : n ≤ j) : res ∈ (fleet (r.state j)).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ result, (fleet (r.state j)).grantReplies res.id = some (.committed result)) := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction k with
    | zero => exact ⟨run.2.1, grant⟩
    | succ k prior =>
      exact R9.currentAdmittedReservationStays r boot (n + k) key res (stays _ (by omega)) run.2.2 prior.1 prior.2
  have interval (j : Nat) (later : n ≤ j)
      (owns : RuleRunner.nativeDeciderOwns (r.state j).native.drain (timed (r.state j)) key)
      (stamp : ((r.state j).native.drain.ledger (timed (r.state j)) key.issue).epoch = epoch) :
      NativeDutyGenerationAt (r.state j) key epoch res ∧ DutyOpen (r.state j) key duty ∧
      DutyClock (r.state j) duty = some (debt.since, debt.deadline) := by
    obtain ⟨row, found, belongs, _, phase, aligned⟩ := owns
    exact ⟨⟨⟨⟨row, found, belongs.symm, aligned.symm.trans stamp⟩, (held j later).1, run.2.2⟩, phase, stamp⟩,
      openAt j later, (dutyClockPersists r boot n j key duty opened later).trans clock⟩
  rcases staleReaderLeavesOrFence r input boot causal daemon n key duty id old ticket current running native
    stored sameKey role stamped (generation.symm ▸ stale) with settled | ⟨m, later, prefixWindow, interrupt⟩
  · exact Or.inl settled
  rcases interrupt with ⟨target, fence⟩ | ⟨before, ended, _, owns, stamp, _⟩
  · have actual : DutyFenceAt r key.issue epoch m := ⟨fence.1, fence.2.1.trans generation, target, fence.2.2⟩
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, config⟩ := causal.1
    obtain ⟨snapshot, same, sameClock, saved⟩ :=
      nativeFenceSnapshotsExactDuty r ((r.configurationIsImmutable m).trans config) actual (stays m later) (openAt m later)
    have epochs := (dutyClockPersists r boot n m key duty opened later).trans clock
    have clocks := Prod.mk.inj (Option.some.inj (sameClock.symm.trans epochs))
    refine Or.inr (Or.inr ⟨m, later, actual, ?_, snapshot, saved, same, clocks.1, clocks.2⟩)
    intro j lo hi
    obtain ⟨own, eq⟩ := prefixWindow j lo hi
    exact interval j lo own (eq.trans generation)
  · have after := Nat.le_trans later (Nat.le_succ m)
    refine Or.inr (Or.inl (vacantInstalledGenerationSettles r input boot causal daemon n (m + 1) key duty epoch res debt after
      ?_ (stays _ after) ⟨res, (held _ after).1, run.2.2, (held _ after).2⟩ owns
      (exactArchitectEndLeavesVacancy r boot m key id before ended)))
    intro j lo hi
    by_cases same : j = m + 1
    · subst j
      exact interval _ lo owns (stamp.trans generation)
    · obtain ⟨own, eq⟩ := prefixWindow j lo (by omega)
      exact interval j lo own (eq.trans generation)

#print axioms staleInstalledDutySettlesOrFences

/-- A running architect seen immediately after an installing switch
was authored before its fence. The surviving ticket is strictly older
than the installed mode, in either direction and on either outcome. -/
theorem architectAtSwitchInstallHasOldStamp (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) {fence settled old id : Nat} {key : EscalationKey}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (fenced : IssueFenceAt r key.issue old fence owner target)
    (during : ∀ k, fence < k → k ≤ settled → IssueDrainPhase (r.state k) key.issue owner target)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (running : (world (r.state (settled + 1))).currentArchitect key id) :
    ∃ ticket stamp, (timed (r.state (settled + 1))).starts id = some ticket ∧
      ticket.key = key ∧ ticket.role = .architect ∧
      ((r.state (settled + 1)).native.drain.rows key.issue).effects (.start, id) = some ⟨id, .start, .a2, stamp⟩ ∧
      stamp < ((r.state (settled + 1)).native.drain.ledger (timed (r.state (settled + 1))) key.issue).epoch := by
  obtain ⟨ticket, stored, sameKey, role⟩ :=
    R9A.attemptTicketMatches r boot (settled + 1) id ⟨key, .architect, .running⟩ running.2
  change ticket.key = key at sameKey
  change ticket.role = .architect at role
  obtain ⟨authored, earlier, original, written, native, _, _, _, _, stamped⟩ :=
    storedTicketHasOwnedNativeStamp r input boot causal (settled + 1) id ticket stored
  rw [sameKey] at written native stamped
  have beforeFence : authored ≤ fence := by
    apply Classical.byContradiction
    intro late
    obtain ⟨_, _, _, _, active, _⟩ := native
    cases active.symm.trans (during authored (Nat.lt_of_not_ge late) (by omega))
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  obtain ⟨row, found, atFence⟩ :=
    fenceReadsAlignedRow r ((r.configurationIsImmutable fence).trans configured) fenced
  obtain ⟨laterRow, visible, grows⟩ := R9.issueModeEpochNeverBackwards r input.limits configured authored key.issue
    original written fence beforeFence
  have sameRow := Option.some.inj (visible.symm.trans found)
  subst laterRow
  refine ⟨ticket, original.modeEpoch, stored, sameKey, role, stamped, ?_⟩
  rw [atFence] at grows
  rw [cutover.2.2.2.2.2.2.1]
  cases abort <;> simp <;> omega

#print axioms architectAtSwitchInstallHasOldStamp

private theorem startDispositionRoute {e : RuleRunner.Event} {issue id : Nat}
    (ordinary : R9ARecovery.OrdinaryDispositionEvent issue (.start, id) e) :
    e = .drain (.cancelStart issue id) ∨ e = .drain (.cancel issue (.start, id)) ∨
      e = .drain (.complete issue (.start, id)) ∨ ∃ next, e = .drain (.transfer issue (.start, id) next) := by
  cases e <;> try contradiction
  case drain action =>
    cases action <;> try contradiction
    case cancelStart i j =>
      obtain ⟨rfl, address⟩ := ordinary
      have same := (Prod.mk.inj address).2
      subst j
      exact Or.inl rfl
    case cancel i address => obtain ⟨rfl, rfl⟩ := ordinary; exact Or.inr (Or.inl rfl)
    case complete i address => obtain ⟨rfl, rfl⟩ := ordinary; exact Or.inr (Or.inr (Or.inl rfl))
    case transfer i address next => obtain ⟨rfl, rfl⟩ := ordinary; exact Or.inr (Or.inr (Or.inr ⟨next, rfl⟩))

private theorem writtenStartDispositionEndsPending (r : Runner Original) {m id : Nat} {ticket : StartClock}
    (event : R9ARecovery.OrdinaryDispositionEvent ticket.key.issue (.start, id) (r.event m)) :
    ¬ (timed (r.state (m + 1))).pending id ticket := by
  change ¬ (r.state (m + 1)).fleet.pending id ticket
  rcases startDispositionRoute event with retired | cancelled | complete | ⟨next, transfer⟩
  · have step := (r.nativeStepAt m _ retired (by intro _ h; cases h)).drainEffect
    generalize hs : (r.state m).fleet = before at step
    generalize ht : (r.state (m + 1)).fleet = after at step ⊢
    generalize (r.owner m) = actor at step
    generalize (r.state m).native.drain = beforeDrain at step
    generalize (r.state (m + 1)).native.drain = afterDrain at step
    cases step
    intro pending
    have missing := pending.2.1
    simp [NativeDrain.retireStart, put] at missing
  · have step := (r.nativeStepAt m _ cancelled (by intro _ h; cases h)).drainEffect
    generalize hs : (r.state m).fleet = before at step
    generalize ht : (r.state (m + 1)).fleet = after at step ⊢
    generalize (r.owner m) = actor at step
    generalize (r.state m).native.drain = beforeDrain at step
    generalize (r.state (m + 1)).native.drain = afterDrain at step
    cases step
    intro pending
    exact (‹NativeDrain.NoLiveStart _ _ _› (Or.inl rfl) ticket pending) rfl
  · have step := (r.nativeStepAt m _ complete (by intro _ h; cases h)).drainEffect
    generalize hs : (r.state m).fleet = before at step
    generalize ht : (r.state (m + 1)).fleet = after at step ⊢
    generalize (r.owner m) = actor at step
    generalize (r.state m).native.drain = beforeDrain at step
    generalize (r.state (m + 1)).native.drain = afterDrain at step
    cases step
    expose_names
    intro pending
    have address := openRow.2.1
    change (effect.kind, effect.id) = (.start, id) at address
    obtain ⟨kind, exactId⟩ := Prod.mk.inj address
    obtain ⟨_, _, result, _, _, _, present, _⟩ := settled kind
    rw [exactId, pending.2.1] at present
    cases present
  · have step := (r.nativeStepAt m _ transfer (by intro _ h; cases h)).drainEffect
    generalize hs : (r.state m).fleet = before at step
    generalize ht : (r.state (m + 1)).fleet = after at step ⊢
    generalize (r.owner m) = actor at step
    generalize (r.state m).native.drain = beforeDrain at step
    generalize (r.state (m + 1)).native.drain = afterDrain at step
    cases step
    intro pending
    exact (‹NativeDrain.NoLiveStart _ _ _› (Or.inl rfl) ticket pending) rfl

/-- A covered conclusion cannot leave an old ticket pending. Read the
actual first disposition of its stamped `.start` row, not a later
execution grant or a mode mismatch. -/
theorem coveredSwitchLeavesNoPendingTicket (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) {fence settled old id : Nat} {key : EscalationKey} {ticket : StartClock}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (ordered : fence < settled)
    (during : ∀ k, fence < k → k ≤ settled → IssueDrainPhase (r.state k) key.issue owner target)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (scope : ticket.key = key) :
    ¬ (timed (r.state (settled + 1))).pending id ticket := by
  intro pending
  obtain ⟨authored, earlier, row, _, native, written, fresh, queued, _, _⟩ :=
    storedTicketHasOwnedNativeStamp r input boot causal (settled + 1) id ticket pending.1
  rw [scope] at native fresh queued
  have before : authored ≤ fence := by
    apply Classical.byContradiction
    intro late
    obtain ⟨_, _, _, _, active, _⟩ := native
    cases active.symm.trans (during authored (Nat.lt_of_not_ge late) (by omega))
  let address : NativeDrain.Addr := (.start, id)
  let stamp : OpaqueModeDrain.Effect := ⟨id, .start, .a2, row.modeEpoch⟩
  have notGrant : ∀ gen, address.1 ≠ .admissionGrant gen := by intro _ impossible; cases impossible
  have stored := R9.queuedEffectPersists r (authored + 1) key.issue address stamp queued settled (by omega)
  obtain ⟨_, saved⟩ := R9ARecovery.ordinaryEffectDisposedBeforeConclusion settled key.issue (old + 1)
    owner target abort address stamp cutover stored notGrant
  obtain ⟨m, beforeInstall, _, now, selected⟩ :=
    R9ARecovery.ordinaryDispositionHasFirstEdge r boot settled key.issue address notGrant
      (fun missing => by rw [saved] at missing; cases missing)
  have originBlank := (R9.nativeRowsHaveProvenance r boot authored key.issue address fresh).2
  have beforeWrite : authored < m + 1 := by
    apply Classical.byContradiction
    intro tooEarly
    cases rowAtWrite : ((r.state (m + 1)).native.drain.rows key.issue).dispositions address with
    | none => exact now rowAtWrite
    | some row =>
      have retained := Outbox.nativeDispositionPersists r (m + 1) key.issue address row rowAtWrite authored (by omega)
      rw [originBlank] at retained
      cases retained
  have known := R9A.startTicketPersists r (authored + 1) id ticket written.2.1 (m + 1) (by omega)
  have exactLabel : R9ARecovery.OrdinaryDispositionEvent ticket.key.issue (.start, id) (r.event m) := by
    simpa only [scope] using selected
  have noPending := writtenStartDispositionEndsPending r (m := m) (id := id) (ticket := ticket) exactLabel
  exact noPendingAfterExactTicketExit r boot known noPending (settled + 1) (by omega) ticket pending

#print axioms coveredSwitchLeavesNoPendingTicket

/-- Loss of the actual pre-installation reader leaves a vacancy at the
first such edge. No fresh architect can have been authorized inside the
same drain to hide that vacancy at its conclusion. -/
theorem coveredSwitchHasReaderOrVacancy (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) {fence observation settled old incumbent : Nat} {key : EscalationKey}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (atDrain : fence < observation) (beforeInstall : observation ≤ settled)
    (during : ∀ k, fence < k → k ≤ settled → IssueDrainPhase (r.state k) key.issue owner target)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (reader : (world (r.state observation)).currentArchitect key incumbent) :
    (∃ id, (world (r.state (settled + 1))).currentArchitect key id) ∨
      ¬ LiveOrReplacing (world (r.state (settled + 1))) key := by
  let installed := settled + 1
  by_cases live : ∃ id, (world (r.state installed)).currentArchitect key id
  · exact Or.inl live
  refine Or.inr ?_
  let absent (k : Nat) := ¬ (world (r.state k)).currentArchitect key incumbent
  obtain ⟨gone, lower, upper, notReader, first⟩ := R9ARecovery.earliestAtMost absent observation installed
    ⟨installed, by omega, Nat.le_refl _, fun active => live ⟨incumbent, active⟩⟩
  have strictly : observation < gone := by
    by_cases eq : gone = observation
    · subst gone; exact (notReader reader).elim
    · omega
  let edge := gone - 1
  have next : edge + 1 = gone := by dsimp [edge]; omega
  have atEdge : (world (r.state edge)).currentArchitect key incumbent :=
    Classical.byContradiction (first edge (by dsimp [edge]; omega) (by dsimp [edge]; omega))
  have departed := architectLossEndsExactAttempt r boot edge key incumbent atEdge (by rwa [next])
  have vacancy := exactArchitectEndLeavesVacancy r boot edge key incumbent atEdge departed
  rw [next] at vacancy
  rintro ⟨id, attempt, found, exactKey, exactRole, status⟩
  obtain ⟨ticket, stored, ticketKey, ticketRole⟩ := R9A.attemptTicketMatches r boot installed id attempt found
  have scope := ticketKey.trans exactKey
  have architect := ticketRole.trans exactRole
  rcases status with running | pending
  · obtain ⟨authored, earlier, _, _, owns, written, _, _, _, _⟩ :=
      storedTicketHasOwnedNativeStamp r input boot causal installed id ticket stored
    rw [scope] at owns
    have byFence : authored ≤ fence := by
      apply Classical.byContradiction
      intro late
      have before : authored ≤ settled := Nat.le_of_lt_succ earlier
      obtain ⟨_, _, _, _, active, _⟩ := owns
      cases active.symm.trans (during authored (Nat.lt_of_not_ge late) before)
    obtain ⟨prior, atGone, oldKey, oldRole⟩ :=
      R9A.attemptIdentityPersists r (authored + 1) id _ written.2.2 gone (by omega)
    have stillLive : prior.phase = .running ∨ prior.phase = .pending := by
      cases phase : prior.phase with
      | running => exact Or.inl rfl
      | pending => exact Or.inr rfl
      | ended =>
        have retained := R9A.endedAttemptPersists r gone id prior atGone phase installed upper
        have same := Option.some.inj (retained.symm.trans found)
        have impossible := phase.symm.trans ((congrArg Attempt.phase same).trans running)
        cases impossible
    exact vacancy ⟨id, prior, atGone, oldKey.trans scope, oldRole.trans architect, stillLive⟩
  · have row : attempt = ⟨ticket.key, ticket.role, .pending⟩ := by
      cases attempt
      simp_all
    exact coveredSwitchLeavesNoPendingTicket r input boot causal (by omega) during cutover scope
      ⟨stored, R9.bootedPendingResultsEmpty r boot installed id attempt found pending, row ▸ found⟩

#print axioms coveredSwitchHasReaderOrVacancy

/-- An installed A2 generation serves either its stale incumbent or its
real vacancy; a first onward fence is returned with the exact same debt. -/
theorem installedNativeDeliveryResumesOrFences (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r)
    {fence observation settled old incumbent : Nat} {key : EscalationKey} {duty : DutyId} {res : Admission.Reservation}
    {debt : NativeDutyDrain.Debt} {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (fenced : IssueFenceAt r key.issue old fence owner target)
    (atDrain : fence < observation) (beforeInstall : observation ≤ settled)
    (priorReader : (world (r.state observation)).currentArchitect key incumbent)
    (during : ∀ k, fence < k → k ≤ settled → IssueDrainPhase (r.state k) key.issue owner target)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (toNative : (if abort then owner else target) = .a2)
    (run : CutoverRunAt (r.state (settled + 1)) key (if abort then old + 2 else old + 1) res)
    (current : (timed (r.state (settled + 1))).current key)
    (grant : res.route = .alreadyWorking ∨
      ∃ grant, (fleet (r.state (settled + 1))).grantReplies res.id = some (.committed grant))
    (opened : DutyOpen (r.state (settled + 1)) key duty)
    (source : NativeDutyDrain.source (timed (r.state (settled + 1))) duty.native = some debt) :
    let installed := settled + 1
    let epoch := if abort then old + 2 else old + 1
    DeliveryOutcome r (project r input) installed key duty ∨
    InstalledNativeDutySettlement r (project r input) installed key duty epoch res debt ∨
    ∃ onward ≥ installed, DutyFenceAt r key.issue epoch onward ∧
      (∀ j, installed ≤ j → j ≤ onward →
        NativeDutyGenerationAt (r.state j) key epoch res ∧
        DutyOpen (r.state j) key duty ∧ DutyClock (r.state j) duty = some (debt.since, debt.deadline)) ∧
      ∃ snapshot, (r.state (onward + 1)).native.dutyDrain.snapshots (key.issue, epoch, duty.native) = some snapshot ∧
        snapshot.key = key ∧ snapshot.since = debt.since ∧ snapshot.deadline = debt.deadline := by
  let installed := settled + 1
  let epoch := if abort then old + 2 else old + 1
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  obtain ⟨row, found, exactKey, rowEpoch, mode⟩ :=
    conclusionReflectsExactRun r ((r.configurationIsImmutable settled).trans configured) cutover run
  have stepless : row.stepless = true := by
    have active := mode.trans toNative
    cases h : row.stepless
    · simp [NativeDrain.issueMode, h] at active
    · rfl
  have phase := cutover.2.2.2.2.2.1.trans (congrArg OpaqueModeDrain.Phase.active toNative)
  have stamp : ((r.state installed).native.drain.ledger (timed (r.state installed)) key.issue).epoch = epoch :=
    cutover.2.2.2.2.2.2.1
  have owns : RuleRunner.nativeDeciderOwns (r.state installed).native.drain (timed (r.state installed)) key :=
    ⟨row, found, exactKey.symm, stepless, phase, stamp.trans rowEpoch.symm⟩
  have clock : DutyClock (r.state installed) duty = some (debt.since, debt.deadline) := by
    have clock := dutyClockReadsSource (r.state installed) duty
    rw [source] at clock
    exact clock.symm
  rcases coveredSwitchHasReaderOrVacancy r input boot causal atDrain beforeInstall during cutover priorReader with
    ⟨id, reader⟩ | vacant
  · obtain ⟨ticket, oldStamp, stored, sameKey, role, marked, stale⟩ :=
      architectAtSwitchInstallHasOldStamp r input boot causal fenced during cutover reader
    rw [stamp] at stale
    exact staleInstalledDutySettlesOrFences r input boot causal daemon installed key duty id oldStamp epoch ticket
      res debt clock opened current run grant reader owns stamp stored sameKey role marked stale
  · refine Or.inr (Or.inl (vacantInstalledGenerationSettles r input boot causal daemon installed installed key duty epoch
      res debt (Nat.le_refl _) ?_ current ⟨res, run.2.1, run.2.2, grant⟩ owns vacant))
    intro k lower upper
    have same : k = installed := Nat.le_antisymm upper lower
    subst k
    exact ⟨⟨run, phase, stamp⟩, opened, clock⟩

#print axioms installedNativeDeliveryResumesOrFences

/-- A prior read by a surviving old reader cannot satisfy delivery at
the new installation. Every valid delivery outcome there is at or after
the installation, and also settles an earlier observation of that duty. -/
theorem installedOutcomeAlsoDischargesEarlierDuty (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) {n fence settled old : Nat} {key : EscalationKey} {duty : DutyId}
    {owner target : OpaqueModeDrain.Mode} {abort : Bool}
    (fenced : IssueFenceAt r key.issue old fence owner target) (earlier : n ≤ settled + 1)
    (during : ∀ k, fence < k → k ≤ settled → IssueDrainPhase (r.state k) key.issue owner target)
    (cutover : CutoverConclusion r settled key.issue (old + 1) owner target abort)
    (outcome : DeliveryOutcome r (project r input) (settled + 1) key duty) :
    DeliveryOutcome r (project r input) n key duty := by
  rcases outcome with ⟨_, _, id, _, running, receipt⟩ | ⟨m, later, facts⟩
  · obtain ⟨_, stamp, _, _, _, marked, older⟩ :=
      architectAtSwitchInstallHasOldStamp r input boot causal fenced during cutover running
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    rcases receipt with unconfigured | active
    · rw [(r.configurationIsImmutable (settled + 1)).trans configured] at unconfigured
      cases unconfigured
    · exact (noStaleReader (duty := duty.native) active.1 marked older (Or.inl active)).elim
  · exact Or.inr ⟨m, Nat.le_trans earlier later, facts⟩

#print axioms installedOutcomeAlsoDischargesEarlierDuty

end Engine.V7.Contracts.Proofs.R9ADelivery
