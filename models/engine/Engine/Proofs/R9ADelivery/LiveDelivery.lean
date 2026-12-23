import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9A.EndedFrame
import Engine.Proofs.R9ADelivery.ReceiptHistory
import Engine.Proofs.Outbox.DrainAlignment
import Engine.Proofs.R9.NativeStampFrame
import Engine.Proofs.R9A.DutyClockFrame
import Engine.Proofs.R9A.CurrentRunFrame
import Engine.Proofs.R9ADelivery.FirstFence
import Engine.Proofs.R9ADelivery.RegisteredWait
import Engine.Proofs.R9ADelivery.AttemptVacancy
import Engine.Proofs.R9ADelivery.ParentClock
import Engine.Proofs.R9ADelivery.AuthorityExit
import Engine.Proofs.R9A.AdmittedSlotFrame
import Engine.Proofs.R9ADelivery.RefusalClock

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private theorem serviceFor (r : Runner Original) (service : DaemonService r) (duty : DutyId) (attempt : SessionId) :
    DutyService r duty.native attempt := by
  obtain ⟨_, _, _, _, _, _, _, _, _, work, refusal, _, parent, _⟩ := service
  cases duty with
  | work id => exact work id attempt
  | refusal id => exact refusal id attempt
  | parent id => exact parent id attempt

private theorem lawfulExactOffer (r : Runner Original) (boot : Boots r) {m : Nat} {key : EscalationKey}
    {duty : DutyId} {attempt : SessionId}
    (owed : DutyOpen (r.state m) key duty) (current : (timed (r.state m)).current key)
    (reader : (world (r.state m)).currentArchitect key attempt)
    (active : ActiveDeliveryReader (r.state m) key attempt)
    (intake : NativeDuties.Intake (r.state m).native.duties (timed (r.state m)) duty.native attempt)
    (quiet : (r.state m).native.pendingInput = none) : DutyDeliveryEnabled r m duty.native attempt := by
  have exactDuty : NativeDuties.Open (timed (r.state m)) key duty.native := by cases duty <;> exact owed
  obtain ⟨row, found, _⟩ := (show ∃ row, (world (r.state m)).dispatch.issues key.issue = some row ∧
      key = row.key key.issue ∧ row.active from current)
  have keeps := R9A.existingIssueKeepsMode r boot m key.issue row found
  have deliverKeeps : (r.state m).keepsMode (NativeDuties.deliver (timed (r.state m)) duty.native attempt) := by
    cases duty <;> exact keeps
  refine ⟨⟨_, _, _, .delivery _ _ _ _ _ key exactDuty current reader intake, deliverKeeps, ?_⟩, ?_⟩
  · intro observed recorded
    have exactKey : key = observed := Option.some.inj (by simpa [put] using recorded)
    subst observed
    exact active
  · have uniform : r.policy m = Original := by simp [Runner.policy]
    rw [uniform]
    exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))

/-- If the exact architect remains accountable, an admitted-wait flag is not
needed to manufacture a service opportunity: the native intake guard reads
only the current, open duty and its exact unread reader. Closure remains a
separate outcome, not an intake receipt. -/
private theorem stableUnreadReaderSettles (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (fair : DaemonService r)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (attempt : SessionId)
    (stable : ∀ m ≥ n, (timed (r.state m)).current key ∧ (world (r.state m)).currentArchitect key attempt ∧
      ActiveDeliveryReader (r.state m) key attempt ∧
      NativeDuties.Intake (r.state m).native.duties (timed (r.state m)) duty.native attempt) :
    DeliveryOutcome r (project r input) n key duty := by
  by_cases closed : ∃ m ≥ n, ¬ DutyOpen (r.state m) key duty
  · obtain ⟨m, after, missing⟩ := closed
    exact Or.inr ⟨m, after, Or.inr (Or.inr missing)⟩
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  apply R9A.recurringAccountableDutyDelivered r input n key duty attempt (serviceFor r fair duty attempt)
  intro k later
  obtain ⟨m, afterward, quiet⟩ := R9.nextQuietSample r input.limits k
    (fun j => (r.configurationIsImmutable j).trans configured)
  have after := Nat.le_trans later afterward
  obtain ⟨current, reader, accountable, intake⟩ := stable m after
  have openHere : DutyOpen (r.state m) key duty := Classical.byContradiction (fun no => closed ⟨m, after, no⟩)
  exact ⟨m, afterward, lawfulExactOffer r boot openHere current reader accountable intake quiet⟩

theorem firstFailure {holds : Nat → Prop} {start finish : Nat}
    (later : start ≤ finish) (no : ¬ holds finish) :
    ∃ m ≥ start, ¬ holds m ∧ ∀ k, start ≤ k → k < m → holds k := by
  induction finish using Nat.strongRecOn with
  | ind finish prior =>
    by_cases before : ∃ k, start ≤ k ∧ k < finish ∧ ¬ holds k
    · obtain ⟨k, after, earlier, missing⟩ := before
      exact prior k earlier after missing
    · exact ⟨finish, later, no, fun k after earlier =>
        Classical.byContradiction (fun missing => before ⟨k, after, earlier, missing⟩)⟩

#print axioms firstFailure

/-- If no delivery outcome occurs, there is a first cut where the exact
native reader's intake is not available. The cut can be the initial cut
itself, for example when a duty first becomes executable during a fence. -/
theorem deliveryOrFirstReaderCut (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (fair : DaemonService r)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (attempt : SessionId) :
    let intact := fun m =>
      (timed (r.state m)).current key ∧ (world (r.state m)).currentArchitect key attempt ∧
      ActiveDeliveryReader (r.state m) key attempt ∧
      NativeDuties.Intake (r.state m).native.duties (timed (r.state m)) duty.native attempt
    DeliveryOutcome r (project r input) n key duty ∨
      ∃ m ≥ n, ¬ intact m ∧ ∀ k, n ≤ k → k < m → intact k := by
  dsimp only
  by_cases delivered : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl delivered
  refine Or.inr ?_
  by_cases bad : ∃ m ≥ n, ¬ ((timed (r.state m)).current key ∧
      (world (r.state m)).currentArchitect key attempt ∧ ActiveDeliveryReader (r.state m) key attempt ∧
      NativeDuties.Intake (r.state m).native.duties (timed (r.state m)) duty.native attempt)
  · obtain ⟨m, after, missing⟩ := bad
    exact firstFailure after missing
  · exact (delivered (stableUnreadReaderSettles r input boot causal fair n key duty attempt
      (fun m after => Classical.byContradiction (fun h => bad ⟨m, after, h⟩)))).elim

/-- A work duty's admitted reader can depart, but that does not change
the clock of the exact Dispatch source row. -/
theorem workDutyClockPersists (r : Runner Original) (n m : Nat) (key : EscalationKey) (id : Nat)
    (opened : DutyOpen (r.state n) key (.work id)) (later : n ≤ m) :
    DutyClock (r.state m) (.work id) = DutyClock (r.state n) (.work id) := by
  obtain ⟨record, present, _, _⟩ := opened
  have stable : ∀ k, (world (r.state (n + k))).dispatch.obligations id = some record := by
    intro k
    induction k with
    | zero => exact present
    | succ k prior => exact R9A.workDeadlineStable r (n + k) id record prior
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  change ((world (r.state (n + k))).dispatch.obligations id).map _ =
    ((world (r.state n)).dispatch.obligations id).map _
  rw [stable k, present]

#print axioms workDutyClockPersists

/-- Each duty class takes its clock from a durable source row.
Ending an attempt or switching deciders does not rewrite that row. -/
theorem dutyClockPersists (r : Runner Original) (boot : Boots r) (n m : Nat)
    (key : EscalationKey) (duty : DutyId) (opened : DutyOpen (r.state n) key duty) (later : n ≤ m) :
    DutyClock (r.state m) duty = DutyClock (r.state n) duty := by
  cases duty with
  | work id => exact workDutyClockPersists r n m key id opened later
  | parent id => exact parentDutyClockPersists r n m key id opened later
  | refusal id => exact refusalDutyClockPersists r boot n m key id opened later

#print axioms dutyClockPersists

private theorem waitDeliveryDebtOfClock (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (daemon : DaemonService r) (wake : WakeProgress r (project r input))
    (n : Nat) (key : EscalationKey) (duty : DutyId)
    (clock : ∀ m ≥ n, DutyOpen (r.state m) key duty →
      DutyClock (r.state m) duty = DutyClock (r.state n) duty) :
    WaitDeliveryDebt r (project r input) n key duty := by
  refine ⟨clock, ?_, ?_⟩
  · intro m _ ask _ waiting answered
    rcases wake m key ask waiting answered with ended | service
    · exact Or.inl ended
    · exact Or.inr fun available => by
        obtain ⟨when, later, exactWake, _⟩ := service available
        exact ⟨when, later, exactWake⟩
  · intro m _ attempt recurring
    exact R9A.recurringDeliveryOpportunitySettles r input boot daemon m key duty attempt recurring

/-- A permitted wait keeps the exact work clock and delegates only the
outside answer. -/
theorem workWaitDeliveryDebt (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (daemon : DaemonService r) (wake : WakeProgress r (project r input))
    (n : Nat) (key : EscalationKey) (id : Nat) (opened : DutyOpen (r.state n) key (.work id)) :
    WaitDeliveryDebt r (project r input) n key (.work id) :=
  waitDeliveryDebtOfClock r input boot daemon wake n key (.work id)
    (fun m later _ => workDutyClockPersists r n m key id opened later)

#print axioms workWaitDeliveryDebt

private theorem earlierAuthorizedReaderWasActive (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) {h m : Nat} (later : h ≤ m)
    {key : EscalationKey} {duty : DutyId} {attempt : SessionId}
    (earlier : (r.state h).nativeDutyReader key duty.native attempt)
    (active : ActiveDeliveryReader (r.state m) key attempt) : ActiveDeliveryReader (r.state h) key attempt := by
  rcases earlier with activeBefore | ⟨target, epoch, _, draining, drainEpoch, stamp, _⟩
  · exact Or.inr activeBefore
  rcases active with absent | ⟨owns, currentStamp⟩
  · rw [(r.configurationIsImmutable m).trans configured] at absent
    cases absent
  obtain ⟨row, found, _, _, _, sameEpoch⟩ := owns
  obtain ⟨before, beforeAt, beforeEpoch⟩ :=
    Outbox.drainingUsesDispatchEpoch r boot limits configured h key.issue (epoch + 1)
      ⟨⟨.a2, target, draining⟩, drainEpoch⟩
  obtain ⟨atM, seen, grows⟩ := R9.issueModeEpochNeverBackwards r limits configured h key.issue before beforeAt m later
  have same := Option.some.inj (seen.symm.trans found)
  subst atM
  have durable := R9.queuedEffectPersists r h key.issue (.start, attempt) ⟨attempt, .start, .a2, epoch⟩ stamp m later
  rcases currentStamp with fresh | ⟨_, missing⟩
  · have epochs := congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj (durable.symm.trans fresh))
    change epoch = ((r.state m).native.drain.ledger (timed (r.state m)) key.issue).epoch at epochs
    have exactEpoch : row.modeEpoch = epoch := sameEpoch.symm.trans epochs.symm
    rw [beforeEpoch, exactEpoch] at grows
    omega
  · cases durable.symm.trans missing

/-- An existing read counts only when its reader was accountable at
the receipt. Otherwise the unread exact duty enables the handler. -/
theorem stableAccountableReaderDelivers (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (fair : DaemonService r)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (attempt : SessionId)
    (stable : ∀ m ≥ n, (timed (r.state m)).current key ∧
      (world (r.state m)).currentArchitect key attempt ∧ ActiveDeliveryReader (r.state m) key attempt) :
    DeliveryOutcome r (project r input) n key duty := by
  apply Classical.byContradiction
  intro denied
  apply denied
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  apply stableUnreadReaderSettles r input boot causal fair n key duty attempt
  intro m after
  obtain ⟨current, reader, active⟩ := stable m after
  refine ⟨current, reader, active, ?_⟩
  have unread : (r.state m).native.duties.reads (duty.native, attempt) = none := by
    cases found : (r.state m).native.duties.reads (duty.native, attempt) with
    | none => rfl
    | some observed =>
      obtain ⟨h, before, openDuty, read, legal⟩ := nativeReceiptHasExactOrigin r input boot m duty attempt observed found
      have oldReader := read.1.2
      obtain ⟨carry, held, same, _⟩ := R9A.attemptIdentityPersists r (h + 1) attempt
        ⟨observed, .architect, .running⟩ oldReader m (Nat.succ_le_of_lt before)
      have readerEq := Option.some.inj (held.symm.trans reader.2)
      subst carry
      change key = observed at same
      subst observed
      by_cases old : h < n
      · have authorized : (r.state h).nativeDutyReader key duty.native attempt :=
          legal (by rw [(r.configurationIsImmutable h).trans configured]; rfl)
        have early := earlierAuthorizedReaderWasActive r boot configured (Nat.le_of_lt before) authorized active
        exact (denied (Or.inl ⟨h, old, attempt, ⟨read, early⟩,
          (stable n (Nat.le_refl _)).2.1, (stable n (Nat.le_refl _)).2.2⟩)).elim
      · have recent : n ≤ h := Nat.le_of_not_gt old
        exact (denied (Or.inr ⟨h, recent, Or.inl ⟨attempt, openDuty, read, (stable h recent).2.2⟩⟩)).elim
  cases duty with
  | work id => exact ⟨unread, trivial⟩
  | refusal id => exact ⟨unread, trivial⟩
  | parent parent =>
    refine ⟨unread, ?_⟩
    have markersAgree := configuredParentMarksMatch r boot configured m parent attempt
    rw [unread] at markersAgree
    cases marker : (timed (r.state m)).deliveries (parent, attempt) with
    | none => rfl
    | some receipt => (try rw [marker] at markersAgree); cases markersAgree

#print axioms stableAccountableReaderDelivers

/-- At an actual departure, any read during the uninterrupted accountable
interval is already a delivery outcome. Otherwise the original duty is
still open at the very next cut, where the same debt has a successor. -/
theorem accountableDepartureKeepsDebt {rules : Rules} {r : Runner rules} {b : Boundary}
    {n m : Nat} {key : EscalationKey} {duty : DutyId} {attempt : SessionId}
    (later : n ≤ m)
    (reader : (world (r.state m)).currentArchitect key attempt)
    (gone : ¬ (world (r.state (m + 1))).currentArchitect key attempt)
    (accountable : ∀ h, n ≤ h → h ≤ m → ActiveDeliveryReader (r.state h) key attempt)
    (clock : DutyClock (r.state (m + 1)) duty = DutyClock (r.state n) duty)
    (replacement : ArchitectOwed (r.state (m + 1)) key ∨
      (∃ fresh, fresh ≠ attempt ∧ (world (r.state (m + 1))).currentArchitect key fresh) ∨
      ∃ ask, RegisteredWait (r.state (m + 1)) key ask ∧ (world (r.state (m + 1))).dispatch.personAnswers ask = none ∧
        (fleet (r.state (m + 1))).hasAdmittedSlot key ∧ WaitDeliveryDebt r b (m + 1) key duty) :
    DeliveryOutcome r b n key duty ∨ DepartedDuty r b n key duty attempt := by
  by_cases outcome : DeliveryOutcome r b n key duty
  · exact Or.inl outcome
  have staysOpen (h : Nat) (after : n ≤ h) : DutyOpen (r.state h) key duty :=
    Classical.byContradiction fun closed => outcome (Or.inr ⟨h, after, Or.inr (Or.inr closed)⟩)
  refine Or.inr ⟨m, later, reader, gone, ?_, staysOpen (m + 1) (by omega), clock, replacement⟩
  intro h after before read
  exact outcome (Or.inr ⟨h, after, Or.inl ⟨attempt, staysOpen h after, read, accountable h after before⟩⟩)

#print axioms accountableDepartureKeepsDebt

/-- The accepted wait, not the latest declaration, accounts for this
departure. The original work clock is recovered from its durable row. -/
theorem workDepartureUnderRegisteredWait (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (daemon : DaemonService r) (wake : WakeProgress r (project r input))
    {n m attempt ask id : Nat} {key : EscalationKey} (later : n ≤ m)
    (opened : DutyOpen (r.state n) key (.work id))
    (reader : (world (r.state m)).currentArchitect key attempt)
    (gone : ¬ (world (r.state (m + 1))).currentArchitect key attempt)
    (accountable : ∀ h, n ≤ h → h ≤ m → ActiveDeliveryReader (r.state h) key attempt)
    (registered : RegisteredWait (r.state (m + 1)) key ask)
    (unanswered : (world (r.state (m + 1))).dispatch.personAnswers ask = none)
    (held : (fleet (r.state (m + 1))).hasAdmittedSlot key) :
    DeliveryOutcome r (project r input) n key (.work id) ∨
      DepartedDuty r (project r input) n key (.work id) attempt := by
  by_cases outcome : DeliveryOutcome r (project r input) n key (.work id)
  · exact Or.inl outcome
  have after := Nat.le_trans later (Nat.le_succ m)
  have ongoing : DutyOpen (r.state (m + 1)) key (.work id) :=
    Classical.byContradiction (fun closed => outcome (Or.inr ⟨m + 1, after, Or.inr (Or.inr closed)⟩))
  exact accountableDepartureKeepsDebt later reader gone accountable (workDutyClockPersists r n (m + 1) key id opened after)
    (Or.inr (Or.inr ⟨ask, registered, unanswered, held, workWaitDeliveryDebt r input boot daemon wake _ key id ongoing⟩))

#print axioms workDepartureUnderRegisteredWait

/-- At the ordinary end of a native reader, a still-open duty is owed
to a retry or held by the actual unanswered registration. -/
theorem ordinaryNativeDepartureKeepsDebt (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (daemon : DaemonService r) (wake : WakeProgress r (project r input))
    {n m attempt : Nat} {key : EscalationKey} {duty : DutyId} (later : n ≤ m)
    (opened : DutyOpen (r.state n) key duty)
    (reader : (world (r.state m)).currentArchitect key attempt)
    (ended : (world (r.state (m + 1))).daemon.attempts attempt = some ⟨key, .architect, .ended⟩)
    (accountable : ∀ h, n ≤ h → h ≤ m → ActiveDeliveryReader (r.state h) key attempt)
    (current : (timed (r.state (m + 1))).current key)
    (held : (fleet (r.state (m + 1))).hasAdmittedSlot key)
    (native : RuleRunner.nativeDeciderOwns (r.state (m + 1)).native.drain (timed (r.state (m + 1))) key) :
    DeliveryOutcome r (project r input) n key duty ∨
      DepartedDuty r (project r input) n key duty attempt := by
  have gone : ¬ (world (r.state (m + 1))).currentArchitect key attempt := by
    intro still
    have impossible := congrArg Attempt.phase (Option.some.inj (ended.symm.trans still.2))
    cases impossible
  have vacant := exactArchitectEndLeavesVacancy r boot m key attempt reader ended
  have clock (j : Nat) (after : n ≤ j) := dutyClockPersists r boot n j key duty opened after
  have after := Nat.le_trans later (Nat.le_succ m)
  apply accountableDepartureKeepsDebt later reader gone accountable (clock (m + 1) after)
  rcases vacantNativeIssueOwesOrWaits r boot (m + 1) key current held native vacant with owes | ⟨ask, waiting, answer⟩
  · exact Or.inl owes
  · refine Or.inr (Or.inr ⟨ask, waiting, answer, held, ?_⟩)
    apply waitDeliveryDebtOfClock r input boot daemon wake (m + 1) key duty
    intro j atLeast _
    exact (clock j (Nat.le_trans after atLeast)).trans (clock (m + 1) after).symm

#print axioms ordinaryNativeDepartureKeepsDebt

#print axioms deliveryOrFirstReaderCut

/-- A stamped architect's stable native interval cannot starve delivery.
If delivery does not occur, a genuine departure or a fence of the exact
native generation interrupts that interval. -/
theorem nativeDeliveryOrActualInterruption (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (fair : DaemonService r)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (attempt : SessionId)
    (current : (timed (r.state n)).current key) (live : (world (r.state n)).currentArchitect key attempt)
    (owned : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (stamped : ((r.state n).native.drain.rows key.issue).effects (.start, attempt) = some
      ⟨attempt, .start, .a2, ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch⟩) :
    DeliveryOutcome r (project r input) n key duty ∨
      (∃ m ≥ n, (world (r.state m)).currentArchitect key attempt ∧
        ¬ (world (r.state (m + 1))).currentArchitect key attempt) ∨
      ∃ m ≥ n, ∃ target,
        IssueFenceAt r key.issue ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch m .a2 target := by
  by_cases already : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl already
  refine Or.inr ?_
  by_cases departed : ∃ m ≥ n, (world (r.state m)).currentArchitect key attempt ∧
      ¬ (world (r.state (m + 1))).currentArchitect key attempt
  · exact Or.inl departed
  refine Or.inr ?_
  apply Classical.byContradiction
  intro neverFenced
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
  have activeIssue := R9A.noReplacementKeepsCurrent r n key current
    (fun m later replaced => already (Or.inr ⟨m, later, Or.inr (Or.inl replaced)⟩))
  have startingOwner := owned
  obtain ⟨initial, stored, _, _, phase, epoch⟩ := startingOwner
  have window : NativeWindowAt (r.state n) key.issue initial.modeEpoch := ⟨⟨initial, stored, rfl⟩, phase, epoch⟩
  have unchanged (m : Nat) (later : n ≤ m) (row : Issue)
      (found : (world (r.state m)).dispatch.issues key.issue = some row) : row.modeEpoch = initial.modeEpoch := by
    apply Classical.byContradiction
    intro changed
    obtain ⟨fence, when, _, target, actual, _⟩ := firstFenceAfterNativeWindow r configured n m key.issue
      initial.modeEpoch later window ⟨row, found, changed⟩
    exact neverFenced ⟨fence, when, target, epoch.symm ▸ actual⟩
  have native (m : Nat) (later : n ≤ m) : RuleRunner.nativeDeciderOwns
      (r.state m).native.drain (timed (r.state m)) key := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction k with
    | zero => exact owned
    | succ k prior =>
      obtain ⟨old, found, _, stepless, wasActive, wasAligned⟩ := prior
      have actual := activeIssue (n + k + 1) (by omega)
      obtain ⟨row, stored, sameKey, _⟩ := actual
      have sameEpoch := (unchanged _ (by omega) row stored).trans (unchanged _ (by omega) old found).symm
      obtain ⟨kept, keptMode⟩ := R9.composedWindow configured (.start, attempt) .a2
        (by intro _ h; cases h) wasActive found stored sameEpoch
      have nativeMode : row.stepless = true := by
        unfold NativeDrain.issueMode at keptMode
        rw [stepless] at keptMode
        split at keptMode
        · assumption
        · cases keptMode
      exact ⟨row, stored, sameKey, nativeMode, kept.1.trans wasActive,
        kept.2.1.trans (wasAligned.trans sameEpoch.symm)⟩
  have stillRunning (m : Nat) (later : n ≤ m) : (world (r.state m)).currentArchitect key attempt := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction k with
    | zero => exact live
    | succ k ih => exact Classical.byContradiction (fun lost => departed ⟨n + k, by omega, ih, lost⟩)
  rw [epoch] at stamped
  apply already
  apply stableAccountableReaderDelivers r input boot causal fair n key duty attempt
  intro m later
  have owns := native m later
  obtain ⟨row, found, _, _, _, same⟩ := native m later
  have latestStamp := R9.queuedEffectPersists r n key.issue (.start, attempt)
    ⟨attempt, .start, .a2, initial.modeEpoch⟩ stamped m later
  refine ⟨activeIssue m later, stillRunning m later, Or.inr ⟨owns, Or.inl ?_⟩⟩
  rw [same, unchanged m later row found]
  exact latestStamp

#print axioms nativeDeliveryOrActualInterruption

/-- A native generation stays authoritative through every cut before
its first fence, provided the issue run itself is not replaced. -/
theorem nativeOwnerThroughFenceFreeInterval (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (start finish : Nat) (key : EscalationKey)
    (ordered : start ≤ finish)
    (owned : RuleRunner.nativeDeciderOwns (r.state start).native.drain (timed (r.state start)) key)
    (current : ∀ j, start ≤ j → j ≤ finish → (timed (r.state j)).current key)
    (noFence : ∀ j, start ≤ j → j < finish → ∀ target,
      ¬ IssueFenceAt r key.issue ((r.state start).native.drain.ledger (timed (r.state start)) key.issue).epoch j .a2 target) :
    RuleRunner.nativeDeciderOwns (r.state finish).native.drain (timed (r.state finish)) key ∧
      ((r.state finish).native.drain.ledger (timed (r.state finish)) key.issue).epoch =
        ((r.state start).native.drain.ledger (timed (r.state start)) key.issue).epoch := by
  have initial := owned
  obtain ⟨first, stored, _, _, phase, epoch⟩ := initial
  have window : NativeWindowAt (r.state start) key.issue first.modeEpoch := ⟨⟨first, stored, rfl⟩, phase, epoch⟩
  have rowEpoch (j : Nat) (lower : start ≤ j) (upper : j ≤ finish) (row : Issue)
      (found : (world (r.state j)).dispatch.issues key.issue = some row) : row.modeEpoch = first.modeEpoch := by
    apply Classical.byContradiction
    intro changed
    obtain ⟨fence, after, before, target, exactFence, _⟩ :=
      firstFenceAfterNativeWindow r configured start j key.issue first.modeEpoch lower window ⟨row, found, changed⟩
    exact noFence fence after (Nat.lt_of_lt_of_le before upper) target (epoch.symm ▸ exactFence)
  have covers (k : Nat) (bound : start + k ≤ finish) :
      RuleRunner.nativeDeciderOwns (r.state (start + k)).native.drain (timed (r.state (start + k))) key := by
    induction k with
    | zero => exact owned
    | succ k ih =>
      obtain ⟨prior, priorAt, _, native, active, aligned⟩ := ih (by omega)
      obtain ⟨row, rowAt, same, _⟩ := current (start + k + 1) (by omega) bound
      have sameEpoch := (rowEpoch _ (by omega) bound row rowAt).trans
        (rowEpoch _ (by omega) (by omega) prior priorAt).symm
      obtain ⟨keeps, mode⟩ := R9.composedWindow configured (.start, 0) .a2
        (by intro _ h; cases h) active priorAt rowAt sameEpoch
      have nativeRow : row.stepless = true := by
        unfold NativeDrain.issueMode at mode
        rw [native] at mode
        split at mode
        · assumption
        · cases mode
      exact ⟨row, rowAt, same, nativeRow, keeps.1.trans active, keeps.2.1.trans (aligned.trans sameEpoch.symm)⟩
  obtain ⟨k, same⟩ := Nat.exists_eq_add_of_le ordered
  have ownerAtFinish : RuleRunner.nativeDeciderOwns (r.state finish).native.drain (timed (r.state finish)) key := by
    rw [same]
    exact covers k (by omega)
  refine ⟨ownerAtFinish, ?_⟩
  obtain ⟨atFinish, lookup, _, _, _, lastEpoch⟩ := ownerAtFinish
  exact lastEpoch.trans ((rowEpoch finish ordered (Nat.le_refl _) atFinish lookup).trans epoch.symm)

#print axioms nativeOwnerThroughFenceFreeInterval

/-- Select the first interruption. A departure is credited only if the
attempt was accountable before it and the same native owner survives it. -/
theorem nativeDeliveryOrFirstInterruption (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    (n : Nat) (key : EscalationKey) (duty : DutyId) (id : SessionId)
    (current : (timed (r.state n)).current key) (running : (world (r.state n)).currentArchitect key id)
    (native : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (stamped : ((r.state n).native.drain.rows key.issue).effects (.start, id) = some
      ⟨id, .start, .a2, ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch⟩) :
    DeliveryOutcome r (project r input) n key duty ∨
      ∃ m ≥ n,
        (∀ j, n ≤ j → j ≤ m → (world (r.state j)).currentArchitect key id ∧
          ActiveDeliveryReader (r.state j) key id) ∧
        ((∃ target, IssueFenceAt r key.issue
          ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch m .a2 target) ∨
          (¬ (world (r.state (m + 1))).currentArchitect key id) ∧
            RuleRunner.nativeDeciderOwns (r.state (m + 1)).native.drain (timed (r.state (m + 1))) key) := by
  let epoch := ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch
  let fences := fun j => ∃ target, IssueFenceAt r key.issue epoch j .a2 target
  let intact := fun j => ¬ fences j ∧ (world (r.state (j + 1))).currentArchitect key id
  rcases nativeDeliveryOrActualInterruption r input boot causal daemon n key duty id current running native stamped with
    delivered | departed | fenced
  · exact Or.inl delivered
  all_goals
    by_cases delivered : DeliveryOutcome r (project r input) n key duty
    · exact Or.inl delivered
    have interrupted : ∃ j ≥ n, ¬ intact j := by
      first
      | obtain ⟨j, later, _, gone⟩ := departed
        exact ⟨j, later, fun remains => gone remains.2⟩
      | obtain ⟨j, later, target, fence⟩ := fenced
        exact ⟨j, later, fun remains => remains.1 ⟨target, fence⟩⟩
    obtain ⟨last, after, missing⟩ := interrupted
    obtain ⟨m, later, stopped, prior⟩ := firstFailure after missing
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, configured⟩ := causal.1
    have stays := R9A.noReplacementKeepsCurrent r n key current
      (fun j later changed => delivered (Or.inr ⟨j, later, Or.inr (Or.inl changed)⟩))
    have ownerTo (j : Nat) (lower : n ≤ j) (no : ∀ h, n ≤ h → h < j → ¬ fences h) :=
      nativeOwnerThroughFenceFreeInterval r configured n j key lower native
        (fun k after _ => stays k after) (fun h lower upper mode f => no h lower upper ⟨mode, f⟩)
    refine Or.inr ⟨m, later, ?_, ?_⟩
    · intro j lower upper
      have active : (world (r.state j)).currentArchitect key id := by
        by_cases same : j = n
        · rwa [same]
        · have exactIndex : j - 1 + 1 = j := by omega
          have was := (prior (j - 1) (by omega) (by omega)).2
          rwa [exactIndex] at was
      obtain ⟨ownerAt, alignment⟩ := ownerTo j lower (fun h lo hi => (prior h lo (by omega)).1)
      have stampAt := R9.queuedEffectPersists r n key.issue (.start, id) ⟨id, .start, .a2, epoch⟩ stamped j lower
      exact ⟨active, Or.inr ⟨ownerAt, Or.inl (by rw [alignment]; exact stampAt)⟩⟩
    · by_cases fence : fences m
      · exact Or.inl fence
      · refine Or.inr ⟨fun live => stopped ⟨fence, live⟩, ?_⟩
        exact (ownerTo (m + 1) (by omega) (fun h lower upper => by
          by_cases same : h = m
          · rwa [same]
          · exact (prior h lower (by omega)).1)).1

#print axioms nativeDeliveryOrFirstInterruption

theorem slotThroughCurrentRun (r : Runner Original) (boot : Boots r)
    (n : Nat) (key : EscalationKey)
    (current : ∀ j ≥ n, (timed (r.state j)).current key)
    (held : (fleet (r.state n)).hasAdmittedSlot key) :
    ∀ m ≥ n, (fleet (r.state m)).hasAdmittedSlot key := by
  intro m after
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
  clear after
  induction k with
  | zero => exact held
  | succ k prior => exact R9A.currentAdmittedSlotPersists r boot (n + k) key (current _ (by omega)) prior

#print axioms slotThroughCurrentRun

/-- Fair service of an active native reader settles the duty unless a
real departure keeps the debt or this very generation is fenced first. -/
theorem nativeReaderDeliveryOrDepartureOrFence (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (daemon : DaemonService r)
    (wake : WakeProgress r (project r input))
    (n : Nat) (key : EscalationKey) (duty : DutyId) (id : SessionId)
    (current : (timed (r.state n)).current key) (running : (world (r.state n)).currentArchitect key id)
    (native : RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key)
    (held : (fleet (r.state n)).hasAdmittedSlot key)
    (opened : DutyOpen (r.state n) key duty)
    (stamped : ((r.state n).native.drain.rows key.issue).effects (.start, id) = some
      ⟨id, .start, .a2, ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch⟩) :
    DeliveryOutcome r (project r input) n key duty ∨
      DepartedDuty r (project r input) n key duty id ∨
      ∃ m ≥ n,
        (∀ j, n ≤ j → j ≤ m → ActiveDeliveryReader (r.state j) key id) ∧
        ∃ target, IssueFenceAt r key.issue
          ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch m .a2 target := by
  by_cases settled : DeliveryOutcome r (project r input) n key duty
  · exact Or.inl settled
  have keepsRun := R9A.noReplacementKeepsCurrent r n key current
    (fun m later exit => settled (Or.inr ⟨m, later, Or.inr (Or.inl exit)⟩))
  rcases nativeDeliveryOrFirstInterruption r input boot causal daemon n key duty id current running native stamped with
    settled | ⟨m, later, accountable, switch | ⟨gone, owns⟩⟩
  · exact Or.inl settled
  · exact Or.inr (Or.inr ⟨m, later, fun j lo hi => (accountable j lo hi).2, switch⟩)
  · have prior := (accountable m later (Nat.le_refl _)).1
    have ended := architectLossEndsExactAttempt r boot m key id prior gone
    have after := Nat.le_trans later (Nat.le_succ m)
    rcases ordinaryNativeDepartureKeepsDebt r input boot daemon wake later opened prior ended
      (fun h lower upper => (accountable h lower upper).2) (keepsRun (m + 1) after)
      (slotThroughCurrentRun r boot n key keepsRun held (m + 1) after) owns with settled | departed
    · exact Or.inl settled
    · exact Or.inr (Or.inl departed)

#print axioms nativeReaderDeliveryOrDepartureOrFence

end Engine.V7.Contracts.Proofs.R9ADelivery

