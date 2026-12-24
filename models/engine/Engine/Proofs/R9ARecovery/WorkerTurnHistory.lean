import Engine.Proofs.R9A.EndedFrame

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def TurnFrame (s t : World) : Prop :=
  ∀ id turn, s.daemon.attempts id ≠ none → s.daemon.workerTickets id = some turn → t.daemon.workerTickets id = some turn

private theorem unchangedTurns {s t : World} (same : t.daemon.workerTickets = s.daemon.workerTickets := by rfl) :
    TurnFrame s t := fun id _ _ saved => (congrFun same id).trans saved

private theorem insertTurnPreserves {s : World} {allocated id : Nat} {fresh saved : WorkerTurn}
    (vacant : s.daemon.attempts allocated = none) (used : s.daemon.attempts id ≠ none)
    (retained : s.daemon.workerTickets id = some saved) :
    put s.daemon.workerTickets allocated (some fresh) id = some saved := by
  have different : id ≠ allocated := fun same => used (same.symm ▸ vacant)
  simpa only [put, ite_eq_right different] using retained

private theorem coreKeepsTurns {s t : World} {p e} (move : Move s p e t) : TurnFrame s t := by
  cases move <;> try exact unchangedTurns
  intro id turn used saved
  exact insertTurnPreserves (by assumption) used saved

private theorem engineKeepsTurns {s t : V7.State} {p e} (move : V7.Step s p e t) : TurnFrame s.world t.world := by
  cases move <;> first | exact unchangedTurns | exact coreKeepsTurns (by assumption) | skip
  intro id turn used saved
  exact insertTurnPreserves (by assumption) used saved

private theorem fleetKeepsTurns {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    TurnFrame s.engine.world t.engine.world := by
  cases move <;> try exact unchangedTurns
  case engine => exact engineKeepsTurns (by assumption)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact unchangedTurns
    case answer =>
      simp only [Fleet.State.applyAdmission, Admission.State.answer]
      split <;> try exact unchangedTurns
      split <;> try exact unchangedTurns
      split <;> exact unchangedTurns
    case worldEvent => exact coreKeepsTurns (by assumption)
    case external => contradiction
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | exact unchangedTurns | contradiction |
      exact engineKeepsTurns (by assumption) | exact coreKeepsTurns (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first | exact unchangedTurns | contradiction |
      exact engineKeepsTurns (by assumption) | exact coreKeepsTurns (TerminalCommit.worldMove (by assumption))

private theorem timedKeepsTurns {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    TurnFrame (NativeDrain.world s) (NativeDrain.world t) := fleetKeepsTurns (TimedFleet.projectsFleet move)

private theorem observationKeepsTurns {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) : TurnFrame (NativeDrain.world s) (NativeDrain.world t) := by
  cases move <;> exact unchangedTurns

private theorem readyKeepsTurns {s : TimedFleet.State} {t : World} {id ticket}
    (move : Move (NativeDrain.world s) .daemon (.receiveRunning id) t) :
    TurnFrame (NativeDrain.world s) (NativeDrain.world (NativeTiming.acceptReady s id ticket t)) := by
  cases move
  unfold NativeTiming.acceptReady
  split <;> exact unchangedTurns

private theorem finalKeepsTurns {flag s t f g p e} (move : NativeFinalization.StepWith flag s f p e t g) :
    TurnFrame (NativeDrain.world f) (NativeDrain.world g) := by
  cases move <;> try exact unchangedTurns
  · unfold NativeFinalization.observeOpenFleet
    split <;> exact unchangedTurns
  · unfold NativeFinalization.recordFleet
    split <;> exact unchangedTurns

private theorem dutyKeepsTurns {s t f g z z' p e} (move : NativeDuties.Step s f z p e t g z') :
    TurnFrame (NativeDrain.world f) (NativeDrain.world g) := by
  cases move <;> try exact unchangedTurns
  case delivery => cases ‹NativeDuties.Duty› <;> exact unchangedTurns
  case finalized =>
    have frame := finalKeepsTurns (‹NativeFinalization.Step _ _ _ _ _ _›)
    exact frame

private theorem runnerKeepsTurns {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t) :
    TurnFrame (world s) (world t) := by
  cases move <;> try exact unchangedTurns
  case fleet => exact timedKeepsTurns (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedKeepsTurns (by assumption)
    | exact observationKeepsTurns (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact unchangedTurns | exact timedKeepsTurns (by assumption) | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedKeepsTurns actual
    · exact observationKeepsTurns observed
  case acceptReady => exact readyKeepsTurns (by assumption)
  case recoverReady => exact readyKeepsTurns (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> exact unchangedTurns
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact unchangedTurns
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact timedKeepsTurns (by assumption)
    | exact unchangedTurns
    | (cases ‹Option Nat› <;> exact unchangedTurns)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first | exact unchangedTurns | exact dutyKeepsTurns (by assumption)
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with actual | ⟨_, same⟩
    · exact finalKeepsTurns actual
    · rw [same]; exact unchangedTurns
  case duties => exact dutyKeepsTurns (by assumption)
  case finalization => exact finalKeepsTurns (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsTurns (Audit.originalStep (by assumption))
    · exact unchangedTurns
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

/-- The allocated attempt never loses or substitutes its exact request's
worker turn, even after failure, retirement, or mode installation. -/
theorem allocatedWorkerTurnPersists (r : Runner Original) (n m id : Nat) (later : n ≤ m)
    (turn : WorkerTurn) (attempt : Attempt) (allocated : (world (r.state n)).daemon.attempts id = some attempt)
    (recorded : (world (r.state n)).daemon.workerTickets id = some turn) :
    (world (r.state m)).daemon.workerTickets id = some turn := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact recorded
  | succ k prior =>
    cases sender : r.senderEvent (n+k) with
    | some action =>
      rw [← Nat.add_assoc, ((r.senderMoveAt (n+k) action).mp sender).2.1]
      exact prior
    | none =>
      have step := r.valid (n+k)
      rw [sender] at step
      obtain ⟨_, actual, _⟩ := R9A.attemptIdentityPersists r n id attempt allocated (n+k) (by omega)
      exact runnerKeepsTurns (by simpa [Runner.policy, Nat.add_assoc] using step.1) id turn
        (by rw [actual]; intro impossible; cases impossible) prior

#print axioms allocatedWorkerTurnPersists

end Engine.V7.Contracts.Proofs.R9ARecovery
