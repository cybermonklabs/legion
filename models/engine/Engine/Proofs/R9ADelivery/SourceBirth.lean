import Engine.Contracts
import Engine.Proofs.R9ADelivery.ParentClock
import Engine.Proofs.R9ADelivery.RefusalClock
import Engine.Proofs.R9A.DutyClockFrame
import Engine.Proofs.R9.WakeLedgerFrame

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private def KeepsPresence (f g : TimedFleet.State) : Prop :=
  ∀ duty, (NativeDutyDrain.source g duty).isSome = (NativeDutyDrain.source f duty).isSome

private theorem optionClockMap {α : Type} (x : Option α) (encode : α → NativeDutyDrain.Debt) :
    (x.map encode).map (fun d => (d.since, d.deadline)) =
      x.map (fun value => ((encode value).since, (encode value).deadline)) := by
  cases x <;> rfl

/-- The contract's duty clock is the source row's clock, not the
sample's observed time or its current reader stamp. -/
theorem dutyClockReadsSource (s : RuleRunner.State) (duty : DutyId) :
    (NativeDutyDrain.source (timed s) duty.native).map (fun d => (d.since, d.deadline)) = DutyClock s duty := by
  cases duty <;> exact optionClockMap _ _

#print axioms dutyClockReadsSource

private theorem presenceOfFrames {f g : TimedFleet.State}
    (work : (NativeDrain.world g).dispatch.obligations = (NativeDrain.world f).dispatch.obligations)
    (refusal : g.refusalDuties = f.refusalDuties) (parent : g.fleet.engine.owed = f.fleet.engine.owed) :
    KeepsPresence f g := by
  intro duty
  cases duty with
  | work id =>
    change (((NativeDrain.world g).dispatch.obligations id).map _).isSome =
      (((NativeDrain.world f).dispatch.obligations id).map _).isSome
    rw [work]
    cases (NativeDrain.world f).dispatch.obligations id <;> rfl
  | refusal id => simp [NativeDutyDrain.source, refusal]
  | parent id => simp [NativeDutyDrain.source, parent]

private theorem timedPresence {f g : TimedFleet.State} {p e} (step : TimedFleet.Step f p e g)
    (other : p ≠ .dispatch) : KeepsPresence f g :=
  presenceOfFrames (TimedFleet.writesOnlyOwnedFacts step (.core .obligation) other)
    (TimedFleet.writesOnlyOwnedFacts step .refusalDuties other) (TimedFleet.writesOnlyOwnedFacts step .parentOwed other)

private theorem observedPresence {f g : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation f e g) : KeepsPresence f g := by
  cases step <;> exact presenceOfFrames rfl rfl rfl

private theorem finalPresence {s t : NativeFinalization.State} {f g p e flag}
    (step : NativeFinalization.StepWith flag s f p e t g) : KeepsPresence f g := by
  cases step <;> try exact presenceOfFrames rfl rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact presenceOfFrames rfl rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact presenceOfFrames rfl rfl rfl

private theorem dutiesPresence {d d' : NativeDuties.State} {f g z z' p e}
    (step : NativeDuties.Step d f z p e d' g z') (other : p ≠ .dispatch) : KeepsPresence f g := by
  cases step <;> try exact (other rfl).elim
  case delivery => cases ‹NativeDuties.Duty› <;> exact presenceOfFrames rfl rfl rfl

private theorem composedPresence {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (other : p ≠ .dispatch) : KeepsPresence s.fleet t.fleet := by
  cases step <;> try exact presenceOfFrames rfl rfl rfl <;> try exact (other rfl).elim
  case fleet => exact timedPresence (Audit.originalStep (by assumption)) other
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedPresence (by assumption) other
    | exact observedPresence (by assumption)
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedPresence actual other
    · exact observedPresence observed
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact presenceOfFrames rfl rfl rfl
    | exact timedPresence (by assumption) other
    | contradiction
  case acceptReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact presenceOfFrames rfl rfl rfl
  case recoverReady =>
    cases ‹Move _ .daemon (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    split <;> exact presenceOfFrames rfl rfl rfl
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact presenceOfFrames rfl rfl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact (other rfl).elim
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact presenceOfFrames rfl rfl rfl
    | exact (other rfl).elim
    | exact timedPresence (by assumption) other
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
    | exact presenceOfFrames rfl rfl rfl
    | exact dutiesPresence (by assumption) other
  case duties => exact dutiesPresence (by assumption) other
  case finalization => exact finalPresence (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact finalPresence actual
    · rw [same]; exact presenceOfFrames rfl rfl rfl
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedPresence (Audit.originalStep (by assumption)) other
    · exact presenceOfFrames rfl rfl rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *
  case openChoice => exact (other (rfl : Part.dispatch = .dispatch)).elim

private theorem sourcePresenceAt (r : Runner Original) (n : Nat) (other : r.owner n ≠ .dispatch) :
    KeepsPresence (timed (r.state n)) (timed (r.state (n + 1))) := by
  cases sender : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    exact composedPresence (by simpa only [Runner.policy, ite_self] using valid.1) other
  | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact presenceOfFrames rfl rfl rfl

/-- The original run supplies an actual Dispatch edge at which the exact
source first becomes present. The nudge field is read at that edge, not
assumed to be identical to one stamped later. -/
theorem dutySourceHasFirstDispatchEdge (r : Runner Original) (boot : Boots r) (n : Nat)
    (duty : NativeDuties.Duty) (stored : (NativeDutyDrain.source (timed (r.state n)) duty).isSome) :
    ∃ m < n, r.owner m = .dispatch ∧ NativeDutyDrain.source (timed (r.state m)) duty = none ∧
      ∃ debt, NativeDutyDrain.source (timed (r.state (m + 1))) duty = some debt := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, empty⟩ := boot.1
    change (NativeDutyDrain.source (r.state 0).fleet duty).isSome = true at stored
    rw [empty] at stored
    cases duty <;> cases stored
  | succ n ih =>
    cases before : NativeDutyDrain.source (timed (r.state n)) duty with
    | some debt =>
      obtain ⟨m, earlier, actor, absent, introduced⟩ := ih (by rw [before]; rfl)
      exact ⟨m, Nat.lt_succ_of_lt earlier, actor, absent, introduced⟩
    | none =>
      have actor : r.owner n = .dispatch := by
        apply Classical.byContradiction
        intro other
        have stable := sourcePresenceAt r n other duty
        rw [before] at stable
        have impossible := stored.symm.trans stable
        cases impossible
      cases row : NativeDutyDrain.source (timed (r.state (n + 1))) duty with
      | none => rw [row] at stored; cases stored
      | some debt => exact ⟨n, Nat.lt_succ_self n, actor, before, debt, row⟩

#print axioms dutySourceHasFirstDispatchEdge

/-- Replaying the source identifier reads the original run and clock,
even before the duty is executable. A later nudge is a separate field. -/
theorem dutySourceKeepsKeyAndClock (r : Runner Original) (boot : Boots r) (n m : Nat) (duty : DutyId)
    (debt : NativeDutyDrain.Debt) (stored : NativeDutyDrain.source (timed (r.state n)) duty.native = some debt)
    (later : n ≤ m) :
    ∃ preserved, NativeDutyDrain.source (timed (r.state m)) duty.native = some preserved ∧
      preserved.key = debt.key ∧ preserved.since = debt.since ∧ preserved.deadline = debt.deadline := by
  cases duty with
  | work id =>
    change ((world (r.state n)).dispatch.obligations id).map _ = some debt at stored
    cases before : (world (r.state n)).dispatch.obligations id with
    | none => rw [before] at stored; cases stored
    | some row =>
      rw [before] at stored
      have original := Option.some.inj stored
      subst debt
      have stable (offset : Nat) : (world (r.state (n + offset))).dispatch.obligations id = some row := by
        induction offset with
        | zero => exact before
        | succ offset previous => exact R9A.workDeadlineStable r (n + offset) id row previous
      obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
      refine ⟨⟨row.key, row.since, row.deadline, (world (r.state (n + offset))).daemon.nudged id⟩,
        ?_, rfl, rfl, rfl⟩
      change ((world (r.state (n + offset))).dispatch.obligations id).map _ = _
      rw [stable offset]
      rfl
  | parent id =>
    change ((fleet (r.state n)).engine.owed id).map _ = some debt at stored
    cases before : (fleet (r.state n)).engine.owed id with
    | none => rw [before] at stored; cases stored
    | some row =>
      have stable := parentDutySourcePersists r n m id row before later
      refine ⟨debt, ?_, rfl, rfl, rfl⟩
      change ((fleet (r.state m)).engine.owed id).map _ = some debt
      rw [stable]
      rwa [before] at stored
  | refusal id =>
    change ((timed (r.state n)).refusalDuties id).map _ = some debt at stored
    cases before : (timed (r.state n)).refusalDuties id with
    | none => rw [before] at stored; cases stored
    | some row =>
      have stable := refusalDutySourcePersists r boot n m id row before later
      refine ⟨debt, ?_, rfl, rfl, rfl⟩
      change ((timed (r.state m)).refusalDuties id).map _ = some debt
      rw [stable]
      rwa [before] at stored

#print axioms dutySourceKeepsKeyAndClock

/-- A source absent at its writer could not have existed at an earlier fence. -/
theorem absentDutySourceWasAbsent (r : Runner Original) (boot : Boots r) {first last : Nat} (duty : DutyId)
    (later : first ≤ last) (missing : NativeDutyDrain.source (timed (r.state last)) duty.native = none) :
    NativeDutyDrain.source (timed (r.state first)) duty.native = none := by
  cases saved : NativeDutyDrain.source (timed (r.state first)) duty.native with
  | none => rfl
  | some debt =>
    obtain ⟨_, present, _⟩ := dutySourceKeepsKeyAndClock r boot first last duty debt saved later
    rw [missing] at present
    cases present

#print axioms absentDutySourceWasAbsent

/-- Once the source exists, a later open work duty proves that no
earlier sample on that source had a durable decision. -/
theorem workDutyOpenFromKnownSource (r : Runner Original) (boot : Boots r)
    {n m id : Nat} {key : EscalationKey} {debt : NativeDutyDrain.Debt}
    (later : n ≤ m)
    (source : NativeDutyDrain.source (timed (r.state n)) (.work id) = some debt)
    (openLater : DutyOpen (r.state m) key (.work id)) :
    DutyOpen (r.state n) key (.work id) := by
  obtain ⟨kept, survived, sameKey, _, _⟩ := dutySourceKeepsKeyAndClock r boot n m (.work id) debt source later
  obtain ⟨atEnd, stored, expectedKey, noDecision⟩ := openLater
  change ((world (r.state m)).dispatch.obligations id).map _ = some kept at survived
  rw [stored] at survived
  have keptKey := congrArg NativeDutyDrain.Debt.key (Option.some.inj survived)
  have debtKey : debt.key = key := sameKey.symm.trans (keptKey.symm.trans expectedKey)
  change ((world (r.state n)).dispatch.obligations id).map _ = some debt at source
  cases h : (world (r.state n)).dispatch.obligations id with
  | none => rw [h] at source; cases source
  | some row =>
    rw [h] at source
    have keyEq := (congrArg NativeDutyDrain.Debt.key (Option.some.inj source)).trans debtKey
    refine ⟨row, h, keyEq, ?_⟩
    cases already : (world (r.state n)).dispatch.decided id with
    | none => rfl
    | some decision =>
      have permanent := R9.recordedDecisionPersists r n m id later decision already
      cases permanent.symm.trans noDecision

#print axioms workDutyOpenFromKnownSource

/-- An authored refusal that stays undecided retains the precise open
source at every earlier cut after its birth. -/
theorem refusalDutyOpenFromDebt (r : Runner Original) (boot : Boots r)
    {first last : Nat} {key : EscalationKey} {id : RefusalAddress} {debt : NativeDutyDrain.Debt}
    (later : first ≤ last)
    (source : NativeDutyDrain.source (timed (r.state first)) (.refusal id) = some debt)
    (opened : DutyOpen (r.state last) key (.refusal id)) :
    DutyOpen (r.state first) key (.refusal id) := by
  change ((timed (r.state first)).refusalDuties id).map _ = some debt at source
  cases stored : (timed (r.state first)).refusalDuties id with
  | none =>
    rw [stored] at source
    cases source
  | some duty => exact refusalDutyOpenFromKnownSource r boot later stored opened

#print axioms refusalDutyOpenFromDebt

end Engine.V7.Contracts.Proofs.R9ADelivery
