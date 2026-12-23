import Engine.Proofs.R9BSilent.TimedReaderEnd
import Engine.Proofs.R9BSilent.ReaderStopOrigin
import Engine.Proofs.R9BSilent.ArchitectSlot
import Engine.Proofs.R9BSilent.ReplayRunEpoch
import Engine.Proofs.R9BSilent.SilentReaderWindow

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

/-- Actual handlers that can end a running architect. Transport does not
turn stopping, retirement, or another duty's replacement into an ordinary end. -/
def ReaderEndEvent (e : RuleRunner.Event) (id : SessionId) : Prop :=
  timedEvent e = some (.base (.engine (.engine (.attemptEnded id)))) ∨
    (∃ other, e = .replaceSilent other id) ∨ e = .retireOlder id ∨
    e = .gap (.endObsolete id) ∨ ∃ receipt, e = .applyStop receipt

private theorem scopedEndWrite {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) (key : EscalationKey) (id : SessionId)
    (running : (world s).daemon.attempts id = some ⟨key, .architect, .running⟩)
    (ended : (world t).daemon.attempts id = some ⟨key, .architect, .ended⟩) : ReaderEndEvent event id := by
  have impossible {next : World} (same : next.daemon.attempts id = (world s).daemon.attempts id)
      (wrote : next.daemon.attempts id = some ⟨key, .architect, .ended⟩) : False := by
    rw [same, running] at wrote
    cases wrote
  have timedEnd {f : TimedFleet.State} {owner label} (step : TimedFleet.Step s.fleet owner label f)
      (wrote : (NativeDrain.world f).daemon.attempts id = some ⟨key, .architect, .ended⟩) :
      label = .base (.engine (.engine (.attemptEnded id))) :=
    timedReaderEndHasOrdinaryLabel step id key running wrote
  have observation {f : TimedFleet.State} {label} (step : AdmissionControls.DispatchObservation s.fleet label f)
      (wrote : (NativeDrain.world f).daemon.attempts id = some ⟨key, .architect, .ended⟩) : False := by
    cases step <;> exact impossible rfl wrote
  have ready {f : World} {reader} (step : Move (world s) .daemon (.receiveRunning reader) f)
      (wrote : f.daemon.attempts id = some ⟨key, .architect, .ended⟩) : False := by
    cases step
    simp only [put] at wrote
    split at wrote
    · have phase := congrArg Attempt.phase (Option.some.inj wrote)
      cases phase
    · exact impossible rfl wrote
  have finalized {ds dt : NativeFinalization.State} {f p label flag}
      (step : NativeFinalization.StepWith flag ds s.fleet p label dt f)
      (wrote : (NativeDrain.world f).daemon.attempts id = some ⟨key, .architect, .ended⟩) : False := by
    cases step <;> try exact impossible rfl wrote
    case observeOpen => unfold NativeFinalization.observeOpenFleet at wrote; split at wrote <;> exact impossible rfl wrote
    case record => unfold NativeFinalization.recordFleet at wrote; split at wrote <;> exact impossible rfl wrote
  have duty {ds dt : NativeDuties.State} {f zs zt p label}
      (step : NativeDuties.Step ds s.fleet zs p label dt f zt)
      (wrote : (NativeDrain.world f).daemon.attempts id = some ⟨key, .architect, .ended⟩) : False := by
    cases step <;> try exact impossible rfl wrote
    case delivery => cases ‹NativeDuties.Duty› <;> exact impossible rfl wrote
    case finalized =>
      expose_names
      have frame := finalized recorded
      exact frame wrote
  unfold ReaderEndEvent
  cases move <;> try exact (impossible rfl ended).elim
  case fleet =>
    expose_names
    exact Or.inl (congrArg some (timedEnd (Audit.originalStep move) ended))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› with
    | native actual => exact Or.inl (congrArg some (timedEnd actual ended))
    | observed actual => exact (observation actual ended).elim
    | _ => expose_names; cases mutant
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact Or.inl (congrArg some (timedEnd actual ended))
    · exact (observation observed ended).elim
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact (impossible rfl ended).elim
    case native =>
      expose_names
      exact Or.inl (congrArg some (timedEnd actual ended))
    case retire =>
      expose_names
      have label := timedEnd actual ended
      have same := V6.Event.attemptEnded.inj (V7.Action.engine.inj (Fleet.Action.engine.inj (TimedFleet.Event.base.inj label)))
      subst id
      exact Or.inr (Or.inr (Or.inr (Or.inl rfl)))
  case acceptReady | recoverReady =>
    expose_names
    have noEnd := ready receives
    unfold world NativeTiming.acceptReady at ended
    split at ended <;> exact (noEnd ended).elim
  case applyStop => exact Or.inr (Or.inr (Or.inr (Or.inr ⟨_, rfl⟩)))
  case expireQueue =>
    expose_names
    by_cases same : id = id_1
    · subst id
      have clash := congrArg Attempt.phase (Option.some.inj (pending.2.2.symm.trans running))
      cases clash
    · change put (world s).daemon.attempts id_1 (some ⟨ticket.key, ticket.role, .ended⟩) id = _ at ended
      exact (impossible rfl (by simpa [put, same] using ended)).elim
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> try exact (impossible rfl ended).elim
    case exhaust =>
      expose_names
      by_cases same : id = id_1
      · subst id
        simp_all
      · change put (world s).daemon.attempts id_1 (some ⟨key_1, .worker, .ended⟩) id = _ at ended
        exact (impossible rfl (by simpa [put, same] using ended)).elim
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _› <;> exact (impossible rfl ended).elim
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try solve | exact (impossible rfl ended).elim | contradiction
    case cancelStart =>
      expose_names
      by_cases same : id = id_1
      · subst id
        have clash := congrArg Attempt.phase (Option.some.inj (pending.2.2.symm.trans running))
        cases clash
      · change put (world s).daemon.attempts id_1 (some ⟨ticket.key, ticket.role, .ended⟩) id = _ at ended
        exact (impossible rfl (by simpa [put, same] using ended)).elim
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact (impossible rfl ended).elim
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
    | exact (impossible rfl ended).elim
    | exact (duty (by assumption) ended).elim
  case duties => exact (duty (by assumption) ended).elim
  case finalization => exact (finalized (by assumption) ended).elim
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact (finalized actual ended).elim
    · rw [same] at ended
      exact (impossible rfl ended).elim
  case retireOlder =>
    expose_names
    by_cases same : id = id_1
    · subst id; exact Or.inr (Or.inr (Or.inl rfl))
    · have frame := (NativeTiming.retireOlderExactly s.fleet id_1 attempt).2.2.2.2.2.2 id same
      exact (impossible frame ended).elim
  case replaceSilent =>
    expose_names
    by_cases same : id = attempt
    · subst id; exact Or.inr (Or.inl ⟨_, rfl⟩)
    · exact (impossible rfl (by simpa [TimedFleet.State.afterFailure, put, same] using ended)).elim
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · have label := timedEnd (Audit.originalStep (by assumption)) ended
      cases ‹RuleRunner.EligibilityVerdict› <;> cases label
    · exact (impossible rfl ended).elim
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- Loss of this reader across the selected transition identifies the handler
on that transition, not merely the existence of an ended attempt row. -/
theorem exactReaderLossNamesActualEvent (r : Runner Original) (boot : Boots r) (m : Nat)
    (key : EscalationKey) (id : SessionId) (now : (world (r.state m)).currentArchitect key id)
    (lost : ¬ (world (r.state (m+1))).currentArchitect key id) : ReaderEndEvent (r.event m) id := by
  have ended := R9ADelivery.architectLossEndsExactAttempt r boot m key id now lost
  have valid := r.valid m
  cases sender : r.senderEvent m with
  | some action => exact (lost (by rwa [((r.senderMoveAt m action).mp sender).2.1])).elim
  | none =>
    rw [sender] at valid
    exact scopedEndWrite (by simpa only [Runner.policy, ite_self] using valid.1) key id now.2 ended

#print axioms exactReaderLossNamesActualEvent

private theorem stampedReaderCannotRetireOlder (r : Runner Original) (m : Nat)
    (key : EscalationKey) (id : SessionId) (current : (timed (r.state m)).current key)
    (running : NativeSilentArchitect (r.state m) key id) :
    r.event m ≠ .retireOlder id := by
  intro selected
  have move := r.nativeStepAt m _ selected (by intro _ impossible; cases impossible)
  obtain ⟨_, a, row, found, seen, older, _, _⟩ := move.retireOlderEffect
  have actual := Option.some.inj (found.symm.trans running.1.2)
  subst a
  rcases older with oldRun | oldMode
  · obtain ⟨before, known, sameKey, _⟩ := current
    have sameRow := Option.some.inj (known.symm.trans seen)
    subst row
    have epoch := congrArg EscalationKey.epoch sameKey
    exact (Nat.ne_of_lt oldRun) epoch
  · obtain ⟨_, _, _, _, _, _, _, _, stamp, earlier⟩ := oldMode
    have same := Option.some.inj (stamp.symm.trans running.2.2)
    exact (Nat.ne_of_lt earlier) (congrArg OpaqueModeDrain.Effect.epoch same)

/-- The first broken native reader window identifies the actual first
handler: a fence, run replacement, ordinary end, or exact duty replacement. -/
theorem firstSilentReaderInterruption (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (limits : Limits) (configured : ∀ k, (r.state k).native.limits = some limits)
    (n id : Nat) (key : EscalationKey) (reader : NativeSilentArchitect (r.state n) key id) :
    (∀ m ≥ n, (timed (r.state m)).current key ∧ NativeSilentArchitect (r.state m) key id) ∨
    ∃ m ≥ n,
      (∀ j, n ≤ j → j ≤ m → (timed (r.state j)).current key ∧ NativeSilentArchitect (r.state j) key id) ∧
      ((∃ target, IssueFenceAt r key.issue ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).epoch m .a2 target) ∨
        IssueReplaced r (m+1) key ∨ Seen r m (.base (.engine (.engine (.attemptEnded id)))) ∨
        ∃ duty, r.event m = .replaceSilent duty id) := by
  have current := nativeSilentReaderHasCurrentRun r boot n id key reader
  rcases exactSilentReaderWindow r boot (configured 0) n key id current reader with stable | ⟨m, later, window, edge⟩
  · exact Or.inl stable
  refine Or.inr ⟨m, later, window, ?_⟩
  rcases edge with fence | obsolete | ended
  · exact Or.inl fence
  · exact Or.inr (Or.inl obsolete)
  obtain ⟨present, running⟩ := window m later (Nat.le_refl _)
  have lost : ¬ (world (r.state (m+1))).currentArchitect key id := by
    intro same
    cases ended.symm.trans same.2
  rcases exactReaderLossNamesActualEvent r boot m key id running.1 lost with ordinary | replaced | retired | obsolete | ⟨receipt, stop⟩
  · exact Or.inr (Or.inr (Or.inl ordinary))
  · exact Or.inr (Or.inr (Or.inr replaced))
  · exact (stampedReaderCannotRetireOlder r m key id present running retired).elim
  · exact (currentReaderCannotBeReplayRetired r boot m key id present running.1 obsolete).elim
  · exact (lost (currentReaderCannotEndByCausalStop r input boot causal m key id receipt present running.1 stop)).elim

#print axioms firstSilentReaderInterruption

end Engine.V7.Contracts.Proofs.R9BSilent
