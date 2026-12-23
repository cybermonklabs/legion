import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.R9A.EndedFrame
import Engine.Proofs.R9ADelivery.ReceiptHistory
import Engine.Proofs.Outbox.DrainAlignment
import Engine.Proofs.R9.NativeStampFrame
import Engine.Proofs.R9A.DutyClockFrame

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

private theorem firstFailure {holds : Nat → Prop} {start finish : Nat}
    (later : start ≤ finish) (no : ¬ holds finish) :
    ∃ m ≥ start, ¬ holds m ∧ ∀ k, start ≤ k → k < m → holds k := by
  induction finish using Nat.strongRecOn with
  | ind finish prior =>
    by_cases before : ∃ k, start ≤ k ∧ k < finish ∧ ¬ holds k
    · obtain ⟨k, after, earlier, missing⟩ := before
      exact prior k earlier after missing
    · exact ⟨finish, later, no, fun k after earlier =>
        Classical.byContradiction (fun missing => before ⟨k, after, earlier, missing⟩)⟩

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
    have matches := configuredParentMarksMatch r boot configured m parent attempt
    rw [unread] at matches
    cases marker : (timed (r.state m)).deliveries (parent, attempt) with
    | none => rfl
    | some receipt => rw [marker] at matches; cases matches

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
      ∃ ask, CurrentWait (r.state (m + 1)) key ask ∧ (world (r.state (m + 1))).dispatch.personAnswers ask = none ∧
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

#print axioms deliveryOrFirstReaderCut

end Engine.V7.Contracts.Proofs.R9ADelivery
