import Engine.Contracts
import Engine.Proofs.FairContinuation.ClockFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem livePhase {a : Attempt} (live : a.phase ≠ .ended) : a.phase = .running ∨ a.phase = .pending := by
  cases phase : a.phase with
  | pending => exact Or.inr rfl
  | running => exact Or.inl rfl
  | ended => exact (live phase).elim

private theorem keepRetryAtFailure {s : V7.State} {key : EscalationKey} {id : SessionId}
    {a : Attempt} {now cap : Nat} (known : s.world.daemon.attempts id = some a) (live : a.phase ≠ .ended)
    (idle : ¬ LiveOrReplacing s.world key) :
    (if a.role = .architect then
      put s.retries a.key (some (((s.retries a.key).getD {}).failed now cap)) else s.retries) key = s.retries key := by
  by_cases role : a.role = .architect
  · by_cases exactKey : key = a.key
    · exact (idle ⟨id, a, known, exactKey.symm, role, livePhase live⟩).elim
    · simp [role, put, exactKey]
  · simp [role]

private theorem engineRetry {s t : V7.State} {p e key} (step : V7.Step s p e t)
    (idle : ¬ LiveOrReplacing s.world key) : t.retries key = s.retries key := by
  cases step <;> try rfl
  case failAttempt => exact keepRetryAtFailure (by assumption) (by assumption) idle

private theorem fleetRetry {s t : Fleet.State} {p e key} (step : Fleet.Step s p e t)
    (idle : ¬ LiveOrReplacing s.engine.world key) : t.engine.retries key = s.engine.retries key := by
  cases step <;> try rfl
  case engine => exact engineRetry (by assumption) idle
  case work => cases ‹WorkStep _ _ _ _› <;> first | rfl | contradiction
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first | rfl | contradiction

private theorem timedRetry {s t : TimedFleet.State} {p e key} (step : TimedFleet.Step s p e t)
    (idle : ¬ LiveOrReplacing s.fleet.engine.world key) : t.fleet.engine.retries key = s.fleet.engine.retries key :=
  fleetRetry (TimedFleet.projectsFleet step) idle

private theorem observedRetry {s t : TimedFleet.State} {e key} (step : AdmissionControls.DispatchObservation s e t) :
    t.fleet.engine.retries key = s.fleet.engine.retries key := by
  cases step <;> rfl

private theorem finalizationRetry {flag s t f next p event key}
    (step : NativeFinalization.StepWith flag s f p event t next) :
    next.fleet.engine.retries key = f.fleet.engine.retries key := by
  cases step <;> try rfl
  · unfold NativeFinalization.observeOpenFleet; split <;> rfl
  · unfold NativeFinalization.recordFleet; split <;> rfl

private theorem nativeRetry {s t : RuleRunner.State} {p e key} (step : RuleRunner.Step Original s p e t)
    (idle : ¬ LiveOrReplacing (world s) key) : (fleet t).engine.retries key = (fleet s).engine.retries key := by
  cases step <;> try rfl
  case fleet => exact timedRetry (Audit.originalStep (by assumption)) idle
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedRetry (by assumption) idle
    | exact observedRetry (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | rfl | exact timedRetry (by assumption) idle | contradiction
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedRetry actual idle
    · exact observedRetry observed
  case acceptReady => unfold NativeTiming.acceptReady; split <;> rfl
  case recoverReady => unfold NativeTiming.acceptReady; split <;> rfl
  case expireQueue =>
    expose_names
    exact keepRetryAtFailure pending.2.2 (fun ended => by cases ended) idle
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> simp only [RuleRunner.Rules.afterWorkerClock] <;> rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; rfl
  case replaceSilent =>
    expose_names
    exact keepRetryAtFailure architect.2 (fun ended => by cases ended) idle
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first | rfl | exact timedRetry (by assumption) idle | contradiction
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> try rfl
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    cases ‹NativeDuties.Duty› <;> rfl
  case trainInput =>
    rcases (‹NativeFinalization.Intake _ _ _ _ _ _›).effectOrUnchanged with accepted | ⟨_, rfl⟩
    · exact finalizationRetry accepted
    · rfl
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try rfl
    case delivery => contradiction
    case finalized =>
      expose_names
      have stable := finalizationRetry (key := key) recorded
      exact stable
  case finalization => exact finalizationRetry (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _) ∨ (_ ∧ _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedRetry (Audit.originalStep (by assumption)) idle
    · rfl
  case creditWrongDelivery => simp [RuleRunner.Rules.creditsWrongDelivery] at *

private theorem retryFrameAt (r : Runner Original) (n : Nat) (key : EscalationKey)
    (idle : ¬ LiveOrReplacing (world (r.state n)) key) :
    (fleet (r.state (n + 1))).engine.retries key = (fleet (r.state n)).engine.retries key := by
  cases tag : r.senderEvent n with
  | some action => rw [((r.senderMoveAt n action).mp tag).2.1]
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    exact nativeRetry (by simpa only [Runner.policy, ite_self] using valid.1) idle

/-- There can be no new retry delay while the issue has neither a live nor
pending architect. Time continues monotonically during the same interval. -/
theorem retryRemainsDueWithoutArchitect (r : Runner Original) (n m : Nat) (key : EscalationKey)
    (later : n ≤ m) (due : ((fleet (r.state n)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state n)).now)
    (idle : ∀ j, n ≤ j → j < m → ¬ LiveOrReplacing (world (r.state j)) key) :
    ((fleet (r.state m)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state m)).now := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => exact due
  | succ d before =>
    have earlier := before (fun j past stop => idle j past (by omega))
    have noLive := idle (n + d) (by omega) (by omega)
    change ((fleet (r.state (n + d + 1))).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state (n + d + 1))).now
    rw [retryFrameAt r (n + d) key noLive]
    exact Nat.le_trans earlier (FairContinuation.composedClockMonotone (r.valid (n + d)))

#print axioms retryRemainsDueWithoutArchitect

end Engine.V7.Contracts.Proofs.R9A
