import Engine.Proofs.R9.SilentReceipt
import Engine.Proofs.R9.SilentService
import Engine.Proofs.R9BSilent.WorkDrainResolution
import Engine.Proofs.FairContinuation.ClockFrame
import Engine.Proofs.R9BSilent.DrainProgress
import Engine.Proofs.R9BSilent.TypedConclusion
import Engine.Proofs.R9BSilent.RetainedSilence
import Engine.Proofs.R9BSilent.WorkWait
import Engine.Proofs.R9BSilent.ReceiptHistory
import Engine.Proofs.R9BSilent.NudgeRecords
import Engine.Proofs.R9.TypedDrainSupport
import Engine.Proofs.Outbox.GrantDrainCoverage
import Engine.Proofs.Outbox.StartDrainProgress
import Engine.Proofs.Outbox.DrainProgress
import Engine.Proofs.R9BSilent.ReplacementDebt
import Engine.Proofs.R9BSilent.ArchitectSlot
import Engine.Proofs.R9BSilent.OrdinaryCoverage
import Engine.Proofs.R9BSilent.TypedWindow
import Engine.Proofs.R9BSilent.WorkDutyCoverage
import Engine.Proofs.R9BSilent.DrainSlot
import Engine.Proofs.R9BSilent.ConclusionSlot
import Engine.Proofs.R9BSilent.AdmittedConclusion
import Engine.Proofs.R9BSilent.TerminalRelease
import Engine.Proofs.R9BSilent.PeripheralTypedSources
import Engine.Proofs.R9BSilent.TypedProvenance
import Engine.Proofs.R9BSilent.SilentFence
import Engine.Proofs.R9BSilent.RetentionClock
import Engine.Proofs.R9BSilent.AbortRetirement
import Engine.Proofs.R9ARecovery.PreTicketOutcome
import Engine.Proofs.R9BSilent.RefusalDutyCoverage
import Engine.Proofs.R9BSilent.ParentDutyCoverage

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- A continuously current native reader with the exact open duty cannot
remain unread. The scheduled intake itself sets its receipt and clock. -/
theorem persistentUnreadWorkGetsReceipt (r : Runner Original) (n id : Nat) (key : EscalationKey)
    (attempt : SessionId) (limits : Limits) (daemon : DaemonService r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (mode : (r.state n).keepsMode (timed (r.state n)))
    (persists : ∀ k ≥ n, DutyOpen (r.state k) key (.work id) ∧
      (timed (r.state k)).current key ∧ NativeSilentArchitect (r.state k) key attempt)
    (receiptOrUnread : ∀ k ≥ n, (r.state k).native.duties.reads (.work id, attempt) = none ∨
      ((r.state k).native.duties.reads (.work id, attempt) = some key ∧
        ∃ clock, (r.state k).native.firstDeliveryAt (.work id, attempt) = some clock)) :
    ∃ k ≥ n, (r.state k).native.duties.reads (.work id, attempt) = some key ∧
      ∃ clock, (r.state k).native.firstDeliveryAt (.work id, attempt) = some clock := by
  classical
  apply Classical.byContradiction
  intro missing
  obtain ⟨_, _, _, _, _, _, _, _, _, service, _⟩ := daemon
  have always : ∀ j ≥ n, ∃ k ≥ j, DutyDeliveryEnabled r k (.work id) attempt := by
    intro j lower
    obtain ⟨k, later, quiet⟩ := R9.nextQuietSample r limits j configured
    have after := Nat.le_trans lower later
    obtain ⟨opened, current, reader⟩ := persists k after
    have unread := (receiptOrUnread k after).resolve_right (fun receipt => missing ⟨k, after, receipt⟩)
    exact ⟨k, later, R9.workDutyDeliveryOffered r k id key attempt opened current reader unread quiet
      (R9.modeFramePersists r n mode k after)⟩
  obtain ⟨k, later, owner, selected, enabled⟩ := service id attempt n always
  exact missing ⟨k + 1, Nat.le_trans later (Nat.le_succ _),
    R9.selectedWorkDeliveryRecordsClock r k id key attempt owner selected enabled (persists k later).1⟩

private theorem clockMonotone (r : Runner Original) (n : Nat) :
    ∀ m ≥ n, (timed (r.state n)).now ≤ (timed (r.state m)).now := by
  intro m
  induction m with
  | zero =>
    intro h
    have eq : n = 0 := by omega
    subst n
    exact Nat.le_refl _
  | succ m ih =>
    intro later
    by_cases before : n ≤ m
    · exact Nat.le_trans (ih before) (FairContinuation.composedClockMonotone (r.valid m))
    · have eq : n = m + 1 := by omega
      rw [eq] <;> exact Nat.le_refl _

private theorem replacementFrame {rules : Rules} {s t : RuleRunner.State} {p id attempt}
    (step : RuleRunner.Step rules s p (.replaceSilent id attempt) t) :
    p = .daemon ∧ ∃ d nudge, (world s).dispatch.obligations id = some d ∧
      (world t).dispatch.obligations id = some d ∧
      (world s).daemon.nudged id = some nudge ∧ (world t).daemon.nudged id = some nudge ∧
      (fleet t).occupied = (fleet s).occupied ∧
      (world t).daemon.attempts attempt = some ⟨d.key, .architect, .ended⟩ := by
  cases step with
  | replaceSilent _ _ d _ nudge _ stored _ _ _ nudged _ _ _ _ _ =>
    refine ⟨rfl, d, nudge, stored, stored, nudged, nudged, rfl, ?_⟩
    change put _ attempt (some (⟨d.key, .architect, .ended⟩ : Attempt)) attempt = _
    simp [put]

/-- Once both clocks exist, replacement service waits for the later clock
and selects the exact old attempt, not some other architect's handler. -/
theorem persistentDeliveredDutySelectsReplacement (r : Runner Original) (n id : Nat)
    (d : OwedRecord) (attempt : SessionId) (nudge delivery : Nat) (limits : Limits)
    (daemon : DaemonService r) (clock : ClockRuns r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (persists : ∀ k ≥ n, (∀ j, n ≤ j → j < k → r.event j ≠ .replaceSilent id attempt) →
      (world (r.state k)).dispatch.obligations id = some d ∧
      (world (r.state k)).dispatch.decided id = none ∧ (timed (r.state k)).current d.key ∧
      NativeSilentArchitect (r.state k) d.key attempt ∧
      (world (r.state k)).daemon.nudged id = some nudge ∧
      ¬ (world (r.state k)).openPersonWait d.key ∧
      (r.state k).native.duties.reads (.work id, attempt) = some d.key ∧
      (r.state k).native.firstDeliveryAt (.work id, attempt) = some delivery ∧
      (r.state k).native.workers.retained (id, d.deadline) = none) :
    ∃ k ≥ n, r.owner k = .daemon ∧ r.event k = .replaceSilent id attempt := by
  classical
  apply Classical.byContradiction
  intro missing
  have notTaken : ∀ j ≥ n, r.event j ≠ .replaceSilent id attempt := by
    intro j later selected
    have edge := r.nativeStepAt j _ selected (by intro _ impossible; cases impossible)
    exact missing ⟨j, later, (replacementFrame edge).1, selected⟩
  obtain ⟨atDue, lower, elapsed⟩ := clock n (max nudge delivery + limits.replace d.key.issue)
  obtain ⟨_, _, _, _, _, _, _, _, service, _⟩ := daemon
  have recur : ∀ j ≥ atDue,
      ∃ k ≥ j, ∃ e t, e = .replaceSilent id attempt ∧
        RuleRunner.Step (r.policy k) (r.state k) .daemon e t ∧
        RuleRunner.NativeUrgency.permits (r.policy k) (r.state k) e := by
    intro j afterDue
    obtain ⟨k, later, quiet⟩ := R9.nextQuietSample r limits j configured
    have enough := Nat.le_trans afterDue later
    obtain ⟨stored, openDuty, current, reader, nudged, wait, received, sampled, retained⟩ :=
      persists k (Nat.le_trans lower enough) fun j after _ => notTaken j after
    obtain ⟨t, edge, priority, _⟩ :=
      R9.deliveredSilentReplacementOffered (r.state k) limits id d attempt nudge delivery
        (configured k) quiet stored openDuty current reader nudged wait received sampled
        (Nat.le_trans elapsed (clockMonotone r atDue k enough)) retained
    have pinned : r.policy k = Original := by simp [Runner.policy]
    exact ⟨k, later, _, t, rfl, pinned.symm ▸ edge, pinned.symm ▸ priority⟩
  obtain ⟨k, later, owner, selected⟩ := service id attempt atDue recur
  exact missing ⟨k, Nat.le_trans lower later, owner, selected⟩

/-- An actual selected replacement leaves the same debt, nudge and slot;
it ends the exact attempt named by the handler. -/
theorem selectedReplacementEndsAttempt (r : Runner Original) (k id : Nat) (attempt : SessionId)
    (selected : r.event k = .replaceSilent id attempt) :
    ∃ d nudge, (world (r.state k)).dispatch.obligations id = some d ∧
      (world (r.state (k + 1))).dispatch.obligations id = some d ∧
      (world (r.state k)).daemon.nudged id = some nudge ∧
      (world (r.state (k + 1))).daemon.nudged id = some nudge ∧
      (fleet (r.state (k + 1))).occupied = (fleet (r.state k)).occupied ∧
      (world (r.state (k + 1))).daemon.attempts attempt = some ⟨d.key, .architect, .ended⟩ := by
  have actual := r.nativeStepAt k _ selected (by intro _ impossible; cases impossible)
  exact (replacementFrame actual).2

/-- The selected replacement is a complete outcome for the original due
work, with its consumed grace, recorded end, and immediately owed architect. -/
theorem selectedReplacementSettlesDueWork (r : Runner Original) (boot : Boots r)
    (n m id : Nat) (owed : OwedRecord) (attempt : SessionId)
    (stored : (world (r.state n)).dispatch.obligations id = some owed)
    (later : n ≤ m) (selected : r.event m = .replaceSilent id attempt) :
    ∃ stamp, (world (r.state (m + 1))).daemon.nudged id = some stamp ∧ stamp ≤ (timed (r.state m)).now ∧
      stamp + (r.limits.replace owed.key.issue) ≤ (timed (r.state m)).now ∧
      (world (r.state (m + 1))).daemon.attempts attempt = some ⟨owed.key, .architect, .ended⟩ ∧
      ArchitectOwed (r.state (m + 1)) owed.key := by
  have still := (R9.recordedWakeRowsPersist r n m later).2.2 id owed stored
  have actual := r.nativeStepAt m _ selected (by intro _ impossible; cases impossible)
  have pinned : r.policy m = Original := by simp [Runner.policy]
  rw [pinned] at actual
  obtain ⟨d, limit, nudge, delivery, configured, before, _, _, nudged, _, _, elapsed⟩ :=
    actual.replacedDeliveredDuty
  have same := Option.some.inj (before.symm.trans still)
  subst d
  have initial : (r.state 0).native.limits = some limit := (r.configurationIsImmutable m).symm.trans configured
  have limitEq : r.limits = limit := by simp [Runner.limits, initial]
  have enough : nudge + limit.replace owed.key.issue ≤ (timed (r.state m)).now :=
    Nat.le_trans (Nat.add_le_add_right (Nat.le_max_left ..) _) elapsed
  obtain ⟨outcome, _, tied, _, _, _, _, ended⟩ := selectedReplacementEndsAttempt r m id attempt selected
  have same := Option.some.inj (tied.symm.trans still)
  subst outcome
  obtain ⟨liveOwed, known, current, reader⟩ := selectedReplacementHasCurrentReader r m id attempt selected
  have same := Option.some.inj (known.symm.trans still)
  subst liveOwed
  refine ⟨nudge, nudged, Nat.le_trans (Nat.le_add_right ..) enough, ?_, ended, ?_⟩
  · rwa [limitEq]
  · exact selectedReplacementOwesArchitect r boot m id attempt owed selected still
      (currentArchitectHasAdmittedSlot r boot m attempt owed.key current reader) reader


/-- A pending inherited nudge must keep offering service on one exact
cancelled attempt and successor, not a succession of unrelated rows. -/
def InheritedNudgeOffers (r : Runner Original) (n id : Nat) : Prop :=
  (∀ k ≥ n, (world (r.state k)).daemon.nudged id = none) →
  ∀ k ≥ n, (r.state k).pendingInheritedWorkerNudge id → ∃ worker,
    ∀ j ≥ k, ∃ m ≥ j, ∃ stamp, (r.state m).carriedWorkerNudgeEnabled worker id stamp ∧
      RuleRunner.NativeUrgency.permits (r.policy m) (r.state m) (.applyCarriedWorkerNudge worker id)

/-- If no intervening authorized outcome changes the installed reader,
the clock, nudge and receipt services select its exact replacement. The
stability assumptions apply only before that replacement is selected. -/
theorem stableReaderEventuallyReplaces (r : Runner Original) (boot : Boots r)
    (n id : Nat) (owed : OwedRecord) (attempt : SessionId) (limits : Limits)
    (service : Temporal r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (mode : (r.state n).keepsMode (r.state n).fleet)
    (due : owed.deadline ≤ (timed (r.state n)).now)
    (inheritedOffers : InheritedNudgeOffers r n id)
    (stable : ∀ k ≥ n, (∀ j, n ≤ j → j < k → r.event j ≠ .replaceSilent id attempt) →
      (world (r.state k)).dispatch.obligations id = some owed ∧
      (world (r.state k)).dispatch.decided id = none ∧ (timed (r.state k)).current owed.key ∧
      NativeSilentArchitect (r.state k) owed.key attempt ∧ ¬ (world (r.state k)).openPersonWait owed.key ∧
      (r.state k).native.workers.retained (id, owed.deadline) = none) :
    ∃ k ≥ n, r.event k = .replaceSilent id attempt := by
  apply Classical.byContradiction
  intro never
  have stays (k : Nat) (later : n ≤ k) := stable k later (fun j first _ chosen => never ⟨j, first, chosen⟩)
  have intake : ∀ k ≥ n, DutyOpen (r.state k) owed.key (.work id) ∧
      (timed (r.state k)).current owed.key ∧ NativeSilentArchitect (r.state k) owed.key attempt := by
    intro k later
    obtain ⟨stored, pending, current, live, _, _⟩ := stays k later
    exact ⟨⟨owed, stored, rfl, pending⟩, current, live⟩
  have consistent : ∀ k ≥ n, (r.state k).native.duties.reads (.work id, attempt) = none ∨
      ((r.state k).native.duties.reads (.work id, attempt) = some owed.key ∧
        ∃ stamp, (r.state k).native.firstDeliveryAt (.work id, attempt) = some stamp) := by
    intro k later
    cases found : (r.state k).native.duties.reads (.work id, attempt) with
    | none => exact Or.inl rfl
    | some key =>
      obtain ⟨⟨record, stored, belongs⟩, sampled⟩ := workReceiptKeepsClockAndSource r boot k id attempt key found
      have same := Option.some.inj (stored.symm.trans (stays k later).1)
      subst record
      subst key
      exact Or.inr ⟨rfl, sampled⟩
  obtain ⟨readAt, readLater, received, delivery, sampled⟩ :=
    persistentUnreadWorkGetsReceipt r n id owed.key attempt limits service.1 configured mode intake consistent
  have eventualNudge : ∃ k ≥ n, ∃ stamp, (world (r.state k)).daemon.nudged id = some stamp := by
    apply Classical.byContradiction
    intro absent
    have unwritten : ∀ k ≥ n, (world (r.state k)).daemon.nudged id = none := by
      intro k later
      cases known : (world (r.state k)).daemon.nudged id with
      | none => rfl
      | some t => exact (absent ⟨k, later, t, known⟩).elim
    obtain ⟨k, later, _, selected⟩ :=
      R9.persistentDueNudgeSelected r n id owed attempt limits service.1 service.2.2.1 configured mode (by
        intro k later _
        obtain ⟨stored, pending, current, live, _, _⟩ := stays k later
        refine ⟨stored, pending, Nat.le_trans due (clockMonotone r n k later), unwritten k later, current, live, ?_⟩
        intro inherited
        obtain ⟨worker, offers⟩ := inheritedOffers unwritten k later inherited
        obtain ⟨m, after, stamp, _, _, wrote⟩ :=
          R9ARecovery.recurringCarriedWorkerNudgeIsApplied r service.1 k worker id offers
        exact absent ⟨m+1, Nat.le_trans later (Nat.le_trans after (Nat.le_succ _)), stamp, wrote⟩)
    exact absent ⟨k + 1, Nat.le_trans later (Nat.le_succ k), _, (selectedNudgeUsesSample r k id limits (configured k) selected).1⟩
  obtain ⟨nudgeAt, nudgeLater, nudge, noted⟩ := eventualNudge
  let start := max readAt nudgeAt
  have since := Nat.le_trans readLater (Nat.le_max_left readAt nudgeAt)
  obtain ⟨k, later, _, chosen⟩ := persistentDeliveredDutySelectsReplacement r start id owed attempt nudge
    delivery limits service.1 service.2.2.2.1 configured (by
      intro k later _
      obtain ⟨stored, pending, current, live, wait, retained⟩ := stays k (Nat.le_trans since later)
      obtain ⟨read, sampledNow⟩ := workReceiptPersists r readAt id attempt owed.key delivery received sampled
        k (Nat.le_trans (Nat.le_max_left readAt nudgeAt) later)
      exact ⟨stored, pending, current, live,
        R9.recordedNudgePersists r nudgeAt id nudge noted k (Nat.le_trans (Nat.le_max_right readAt nudgeAt) later),
        wait, read, sampledNow, retained⟩)
  exact never ⟨k, Nat.le_trans since later, chosen⟩

/-- The stable-reader case proves the exact nudge-and-replacement outcome
of `SilentReplacement`, including the original boundary's replacement grace. -/
theorem stableReaderSettlesSilentDuty (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (n id : Nat) (owed : OwedRecord) (attempt : SessionId) (limits : Limits)
    (service : Temporal r)
    (configured : ∀ k, (r.state k).native.limits = some limits)
    (mode : (r.state n).keepsMode (r.state n).fleet)
    (due : owed.deadline ≤ (timed (r.state n)).now)
    (inheritedOffers : InheritedNudgeOffers r n id)
    (stable : ∀ k ≥ n, (∀ j, n ≤ j → j < k → r.event j ≠ .replaceSilent id attempt) →
      (world (r.state k)).dispatch.obligations id = some owed ∧
      (world (r.state k)).dispatch.decided id = none ∧ (timed (r.state k)).current owed.key ∧
      NativeSilentArchitect (r.state k) owed.key attempt ∧ ¬ (world (r.state k)).openPersonWait owed.key ∧
      (r.state k).native.workers.retained (id, owed.deadline) = none) :
    ∃ m ≥ n, ∃ stamp, (world (r.state (m + 1))).daemon.nudged id = some stamp ∧
      stamp ≤ (timed (r.state m)).now ∧
      stamp + (project r input).replaceLimit owed.key.issue ≤ (timed (r.state m)).now ∧
      (world (r.state (m + 1))).daemon.attempts attempt = some ⟨owed.key, .architect, .ended⟩ ∧
      ArchitectOwed (r.state (m + 1)) owed.key := by
  have initially := (stable n (Nat.le_refl _) (fun j lower earlier => (Nat.not_lt_of_ge lower earlier).elim)).1
  obtain ⟨m, after, selected⟩ := stableReaderEventuallyReplaces r boot n id owed attempt limits
    service configured mode due inheritedOffers stable
  obtain ⟨stamp, wrote, sampled, grace, ended, owedNext⟩ :=
    selectedReplacementSettlesDueWork r boot n m id owed attempt initially after selected
  exact ⟨m, after, stamp, wrote, sampled, grace, ended, owedNext⟩

#print axioms stableReaderSettlesSilentDuty

#print axioms stableReaderEventuallyReplaces
#print axioms selectedReplacementSettlesDueWork
#print axioms selectedReplacementEndsAttempt
#print axioms persistentDeliveredDutySelectsReplacement
#print axioms persistentUnreadWorkGetsReceipt

end Engine.V7.Contracts.Proofs.R9BSilent
