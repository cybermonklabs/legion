import Engine.Proofs.R9ADelivery.AttemptVacancy

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private def ReaderFrame (w t : World) : Prop :=
  ∀ key id, w.currentArchitect key id →
    t.currentArchitect key id ∨ t.daemon.attempts id = some ⟨key, .architect, .ended⟩ ∨
      ∃ fresh, fresh ≠ id ∧ t.currentArchitect key fresh

private theorem installReader (w : World) (id : SessionId) (a : Attempt)
    (pending : a.phase = .pending) (found : w.daemon.attempts id = some a) :
    ReaderFrame w {w with daemon := {w.daemon with
      attempts := put w.daemon.attempts id (some {a with phase := .running})
      workerOutbox := w.daemon.emitWorkerTurn id a.role
      architectAuthority := if a.role = .architect then put w.daemon.architectAuthority a.key (some id)
        else w.daemon.architectAuthority}} := by
  intro key reader old
  have different : reader ≠ id := by
    intro same
    subst reader
    have thisPhase := congrArg Attempt.phase (Option.some.inj (found.symm.trans old.2))
    cases pending.symm.trans thisPhase
  by_cases write : a.role = .architect
  · by_cases targeted : key = a.key
    · subst key
      refine Or.inr (Or.inr ⟨id, Ne.symm different, ?_, ?_⟩)
      · simp [put, write]
      · have keyEq : ({a with phase := .running} : Attempt) = ⟨a.key, .architect, .running⟩ := by
          cases a
          simp_all
        simp [put, keyEq]
    · exact Or.inl ⟨by simpa [write, put, targeted] using old.1, by simpa [put, different] using old.2⟩
  · exact Or.inl ⟨by simpa [write] using old.1, by simpa [put, different] using old.2⟩

private theorem coreReaderFrame {w t : World} {p e} (step : Move w p e t) : ReaderFrame w t := by
  intro key id reader
  cases step <;> try exact Or.inl reader
  case intent =>
    expose_names
    have different : id ≠ id_1 := by intro h; subst id; cases fresh.symm.trans reader.2
    exact Or.inl ⟨reader.1, by simpa [put, different] using reader.2⟩
  case intentWorker =>
    expose_names
    have different : id ≠ id_1 := by intro h; subst id; cases fresh.symm.trans reader.2
    exact Or.inl ⟨reader.1, by simpa [put, different] using reader.2⟩
  case receiveRunning =>
    expose_names
    exact installReader _ _ _ pending intent key id reader
  case endAttempt =>
    expose_names
    by_cases same : id = id_1
    · subst id
      have eq := Option.some.inj (reader.2.symm.trans current)
      subst a
      exact Or.inr (Or.inl (by simp [put]))
    · exact Or.inl ⟨reader.1, by simpa [put, same] using reader.2⟩

private theorem fleetReaderFrame {f g : Fleet.State} {p e} (step : Fleet.Step f p e g) :
    ReaderFrame f.engine.world g.engine.world := by
  intro key id reader
  cases step <;> try exact Or.inl reader
  case engine => exact coreReaderFrame (Engine.V7.projectsWorldStep (by assumption)) key id reader
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact Or.inl reader
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact Or.inl reader
      split <;> try exact Or.inl reader
      split <;> exact Or.inl reader
    case worldEvent => exact coreReaderFrame (by assumption) key id reader
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
    | exact Or.inl reader
    | contradiction
    | exact coreReaderFrame (Engine.V7.projectsWorldStep (by assumption)) key id reader
    | exact coreReaderFrame (by assumption) key id reader
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact Or.inl reader
    | contradiction
    | exact coreReaderFrame (Engine.V7.projectsWorldStep (by assumption)) key id reader
    | exact coreReaderFrame (TerminalCommit.worldMove (by assumption)) key id reader

private theorem timedReaderFrame {f g : TimedFleet.State} {p e} (step : TimedFleet.Step f p e g) :
    ReaderFrame (NativeDrain.world f) (NativeDrain.world g) :=
  fleetReaderFrame (TimedFleet.projectsFleet step)

private theorem finalReaderFrame {s t : NativeFinalization.State} {f g p e flag}
    (step : NativeFinalization.StepWith flag s f p e t g) : ReaderFrame (NativeDrain.world f) (NativeDrain.world g) := by
  intro key id reader
  cases step <;> try exact Or.inl reader
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact Or.inl reader
  case record => unfold NativeFinalization.recordFleet; split <;> exact Or.inl reader

private theorem dutiesReaderFrame {s t : NativeDuties.State} {f g z z' p e}
    (step : NativeDuties.Step s f z p e t g z') : ReaderFrame (NativeDrain.world f) (NativeDrain.world g) := by
  intro key id reader
  cases step <;> try exact Or.inl reader
  case delivery => cases ‹NativeDuties.Duty› <;> exact Or.inl reader
  case finalized =>
    expose_names
    have frame := finalReaderFrame recorded key id reader
    exact frame

private theorem observedReaderFrame {f g : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation f e g) : ReaderFrame (NativeDrain.world f) (NativeDrain.world g) := by
  intro key id reader
  cases step <;> exact Or.inl reader

private theorem retireReaderFrame (f : TimedFleet.State) (id : SessionId) (a : Attempt)
    (found : (NativeDrain.world f).daemon.attempts id = some a) :
    ReaderFrame (NativeDrain.world f) (NativeDrain.world (NativeTiming.retireOlder f id a)) := by
  intro key reader live
  by_cases same : reader = id
  · subst reader
    have eq := Option.some.inj (found.symm.trans live.2)
    subst a
    exact Or.inr (Or.inl (NativeTiming.retireOlderExactly _ _ _).1)
  · exact Or.inl ⟨live.1, ((NativeTiming.retireOlderExactly f id a).2.2.2.2.2.2 reader same).trans live.2⟩

private theorem stepReaderFrame {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t) :
    ReaderFrame (world s) (world t) := by
  intro key id reader
  cases step <;> try exact Or.inl reader
  case fleet => exact timedReaderFrame (Audit.originalStep (by assumption)) key id reader
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedReaderFrame (by assumption) key id reader
    | exact observedReaderFrame (by assumption) key id reader
    | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedReaderFrame actual key id reader
    · exact observedReaderFrame observed key id reader
  case gap => cases ‹GapControls.Step _ _ _ _ _› <;>
    first | exact Or.inl reader | exact timedReaderFrame (by assumption) key id reader | contradiction
  case acceptReady =>
    have ready := coreReaderFrame ‹Move _ .daemon (.receiveRunning _) _› key id reader
    unfold world NativeTiming.acceptReady
    split <;> exact ready
  case recoverReady =>
    have ready := coreReaderFrame ‹Move _ .daemon (.receiveRunning _) _› key id reader
    unfold world NativeTiming.acceptReady
    split <;> exact ready
  case applyStop =>
    expose_names
    have row := NativeTiming.applyStopExactly s.fleet (Original.stopFromView s stop) id
      ⟨key, .architect, .running⟩ reader.2
    split at row
    · exact Or.inr (Or.inl row)
    · exact Or.inl ⟨reader.1, row⟩
  case expireQueue =>
    expose_names
    have different : id ≠ id_1 := by
      intro same
      subst id
      have impossible := congrArg Attempt.phase (Option.some.inj (pending.2.2.symm.trans reader.2))
      cases impossible
    refine Or.inl ⟨reader.1, ?_⟩
    change put (world s).daemon.attempts id_1 (some ⟨ticket.key, ticket.role, .ended⟩) id = _
    simpa [put, different] using reader.2
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> try exact Or.inl reader
    case exhaust =>
      expose_names
      exact coreReaderFrame (Move.endAttempt _ id_1 ⟨key_1, .worker, .running⟩ running
        (by decide : AttemptPhase.running ≠ .ended)) key id reader
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact Or.inl reader
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;>
      try solve | exact Or.inl reader | exact timedReaderFrame (by assumption) key id reader
    case cancelStart =>
      expose_names
      have different : id ≠ id_1 := by
        intro same
        subst id
        have impossible := congrArg Attempt.phase (Option.some.inj (pending.2.2.symm.trans reader.2))
        cases impossible
      refine Or.inl ⟨reader.1, ?_⟩
      change put (world s).daemon.attempts id_1 (some ⟨ticket.key, ticket.role, .ended⟩) id = _
      simpa [put, different] using reader.2
    case cancelWorkerReservation => cases ‹Option Nat› <;> exact Or.inl reader
  case dutyInput => cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;>
    first | exact Or.inl reader | exact dutiesReaderFrame (by assumption) key id reader
  case duties => exact dutiesReaderFrame (by assumption) key id reader
  case finalization => exact finalReaderFrame (by assumption) key id reader
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact finalReaderFrame actual key id reader
    ·
      rw [show world _ = NativeDrain.world s.fleet from congrArg NativeDrain.world same]
      exact Or.inl reader
  case retireOlder => exact retireReaderFrame _ _ _ (by assumption) key id reader
  case replaceSilent =>
    expose_names
    by_cases same : id = attempt
    · subst id
      have keyEq := congrArg Attempt.key (Option.some.inj (architect.2.symm.trans reader.2))
      change owed.key = key at keyEq
      exact Or.inr (Or.inl (by simp [TimedFleet.State.afterFailure, put, keyEq]))
    · exact Or.inl ⟨reader.1, by simpa [TimedFleet.State.afterFailure, put, same] using reader.2⟩
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedReaderFrame (Audit.originalStep (by assumption)) key id reader
    · exact Or.inl reader
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- In the original model a current reader's loss of authority ends that
same attempt. A different successful ready cannot bypass launch vacancy. -/
theorem architectLossEndsExactAttempt (r : Runner Original) (boot : Boots r) (m : Nat) (key : EscalationKey)
    (id : SessionId) (reader : (world (r.state m)).currentArchitect key id)
    (lost : ¬ (world (r.state (m + 1))).currentArchitect key id) :
    (world (r.state (m + 1))).daemon.attempts id = some ⟨key, .architect, .ended⟩ := by
  have valid := r.valid m
  cases sender : r.senderEvent m with
  | some action =>
    have plateau := ((r.senderMoveAt m action).mp sender).2.1
    exact (lost (by rwa [plateau])).elim
  | none =>
    rw [sender] at valid
    rcases stepReaderFrame (by simpa only [Runner.policy, ite_self] using valid.1) key id reader with
      remains | ended | ⟨fresh, different, next⟩
    · exact (lost remains).elim
    · exact ended
    · have same := liveArchitectCannotHideNewReplacement r boot m key id reader fresh _ next.2 rfl rfl (Or.inl rfl)
      exact (different same).elim

#print axioms architectLossEndsExactAttempt

/-- A ready handler cannot accept an architect that was already running
on that same ticket. Loss of its authority permanently ends the row. -/
theorem liveArchitectNeverPending (r : Runner Original) (boot : Boots r)
    (n m : Nat) (key : EscalationKey) (id : SessionId) (later : n ≤ m)
    (initial : (world (r.state n)).currentArchitect key id) :
    (world (r.state m)).daemon.attempts id ≠ some ⟨key, .architect, .pending⟩ := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  have stable (k : Nat) : (world (r.state (n + k))).currentArchitect key id ∨
      (world (r.state (n + k))).daemon.attempts id = some ⟨key, .architect, .ended⟩ := by
    induction k with
    | zero => exact Or.inl initial
    | succ k prior =>
      rcases prior with running | ended
      · by_cases next : (world (r.state (n + k + 1))).currentArchitect key id
        · exact Or.inl next
        · exact Or.inr (architectLossEndsExactAttempt r boot (n + k) key id running next)
      · exact Or.inr (R9A.endedAttemptPersists r (n + k) id _ ended rfl (n + k + 1) (Nat.le_succ _))
  intro pending
  rcases stable k with reader | ended
  · cases reader.2.symm.trans pending
  · cases ended.symm.trans pending

#print axioms liveArchitectNeverPending

end Engine.V7.Contracts.Proofs.R9ADelivery
