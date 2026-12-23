import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

private def Preserves (s t : World) : Prop :=
  ∀ id a, s.daemon.attempts id = some a →
    ∃ phase, t.daemon.attempts id = some { a with phase }

private theorem unchanged {s t : World} (same : t.daemon.attempts = s.daemon.attempts) : Preserves s t := by
  intro id a found
  exact ⟨a.phase, by rw [same]; exact found⟩

private theorem workerRedecisionKeepsAttempts (f : TimedFleet.State) (source : NativeDrain.CommittedWorker)
    (successor : Option Nat) :
    (NativeDrain.world (NativeDrain.writeWorkerRedecision f source successor)).daemon.attempts =
      (NativeDrain.world f).daemon.attempts := by
  cases successor <;> rfl

private theorem outcome {a : Attempt} {rows : Table SessionId Attempt} {selected : SessionId}
    (stored : rows selected = some a) (phase : AttemptPhase) :
    ∀ id old, rows id = some old →
      ∃ out, put rows selected (some { a with phase }) id = some { old with phase := out } := by
  intro id old found
  by_cases same : id = selected
  · subst id
    have exactOld := Option.some.inj (stored.symm.trans found)
    subst old
    exact ⟨phase, by simp [put]⟩
  · exact ⟨old.phase, by simpa [put, same] using found⟩

private theorem insertion {rows : Table SessionId Attempt} {selected : SessionId}
    (fresh : rows selected = none) (a : Attempt) :
    ∀ id old, rows id = some old → ∃ phase, put rows selected (some a) id = some { old with phase } := by
  intro id old found
  by_cases same : id = selected
  · subst id
    cases fresh.symm.trans found
  · exact ⟨old.phase, by simpa [put, same] using found⟩

private theorem coreIdentity {s t : World} {p e} (step : Move s p e t) : Preserves s t := by
  cases step <;> first
  | exact unchanged rfl
  | exact insertion (by assumption) _
  | exact outcome (by assumption) _

private theorem engineIdentity {s t : Engine.V7.State} {p e} (step : Engine.V7.Step s p e t) :
    Preserves s.world t.world := by
  cases step <;> first
  | exact unchanged rfl
  | exact coreIdentity (by assumption)
  | exact insertion (by assumption) _
  | exact outcome (by assumption) _

private theorem fleetIdentity {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) :
    Preserves s.engine.world t.engine.world := by
  cases step <;> try exact unchanged rfl
  case engine => exact engineIdentity (by assumption)
  case admission =>
    have native := ‹Admission.Step _ _ _ _›
    have allowed := ‹Fleet.allowAdmission _›
    have frame {a z : Admission.State} {o action} (move : Admission.Step a o action z)
        (guard : Fleet.allowAdmission action) : z.world.daemon.attempts = a.world.daemon.attempts := by
      cases move <;> try solve | rfl | contradiction
      exact (Admission.admissionPreservesOtherOwners
        (Admission.Step.answer _ _ _ (by assumption) (by assumption) (by assumption))).1 .attempt (by decide)
    exact unchanged (frame native allowed)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first | exact unchanged rfl | contradiction | exact coreIdentity (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact unchanged rfl
    | contradiction
    | exact coreIdentity ((‹TerminalCommit _ _ _›).worldMove)

private theorem timedIdentity {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) :
    Preserves s.fleet.engine.world t.fleet.engine.world := fleetIdentity (TimedFleet.projectsFleet step)

private theorem observations {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) :
    Preserves s.fleet.engine.world t.fleet.engine.world := by
  cases step <;> exact unchanged rfl

private theorem trainIdentity {allowSelfPass : Bool} {s t f next p e}
    (step : NativeFinalization.StepWith allowSelfPass s f p e t next) :
    Preserves f.fleet.engine.world next.fleet.engine.world := by
  cases step <;> try exact unchanged rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact unchanged rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact unchanged rfl

private theorem dutyIdentity {s t f next z z' p e} (step : NativeDuties.Step s f z p e t next z') :
    Preserves f.fleet.engine.world next.fleet.engine.world := by
  cases step <;> try exact unchanged rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact unchanged rfl
  case finalized =>
    have record := ‹NativeFinalization.Step _ _ _ _ _ _›
    have stable := trainIdentity record
    exact stable

private theorem originalStepIdentity {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) : Preserves (world s) (world t) := by
  cases step <;> try exact unchanged rfl
  case fleet => exact timedIdentity (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedIdentity (by assumption)
    | exact observations (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact unchanged rfl | exact timedIdentity (by assumption)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedIdentity native
    · exact observations observed
  case acceptReady | recoverReady =>
    have received := ‹Move _ _ (.receiveRunning _) _›
    unfold NativeTiming.acceptReady
    have stable := coreIdentity received
    split <;> exact stable
  case applyStop stop buffered =>
    intro id a found
    by_cases older : NativeTiming.retires (Original.stopFromView s stop) a
    · exact ⟨.ended, by rw [NativeTiming.applyStopExactly _ _ _ _ found, ite_eq_left older]⟩
    · exact ⟨a.phase, by rw [NativeTiming.applyStopExactly _ _ _ _ found, ite_eq_right older]⟩
  case expireQueue =>
    exact outcome (‹TimedFleet.State.pending _ _ _›).2.2 .ended
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first | exact unchanged rfl | exact outcome (by assumption) .ended
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact unchanged rfl
  case replaceSilent => exact outcome (‹World.currentArchitect _ _ _›).2 .ended
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try first
      | exact unchanged rfl
      | exact timedIdentity (by assumption)
      | exact outcome (‹TimedFleet.State.pending _ _ _›).2.2 .ended
    case cancelWorkerReservation => exact unchanged (workerRedecisionKeepsAttempts _ _ _)
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
    | exact unchanged rfl
    | exact dutyIdentity (by assumption)
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
    | exact unchanged rfl
    | exact trainIdentity (‹NativeFinalization.Step _ _ _ _ _ _›)
  case duties => exact dutyIdentity (by assumption)
  case finalization => exact trainIdentity (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedIdentity (Audit.originalStep (by assumption))
    · exact unchanged rfl
  case creditWrongDelivery =>
    have fault := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case retireOlder => exact outcome (by assumption) .ended

private theorem sampleIdentity (r : Runner Original) (n : Nat) : Preserves (world (r.state n)) (world (r.state (n + 1))) := by
  have edge := r.valid n
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at edge
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := edge.1
    rw [original] at move
    exact originalStepIdentity move
  | some _ =>
    rw [sender] at edge
    exact unchanged (congrArg (fun s => (world s).daemon.attempts) edge.2.1.1)

/-- No subsequent transition reuses the issued session ID with a different
issue, run epoch, or role. Only its phase may change. -/
theorem originalAttemptIdentity (r : Runner Original) {n m id a} (later : n ≤ m)
    (found : (world (r.state n)).daemon.attempts id = some a) :
    ∃ phase, (world (r.state m)).daemon.attempts id = some { a with phase } := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction offset with
  | zero => exact ⟨a.phase, found⟩
  | succ offset prior =>
    obtain ⟨phase, present⟩ := prior
    obtain ⟨nextPhase, next⟩ := sampleIdentity r (n + offset) id { a with phase } present
    exact ⟨nextPhase, next⟩

#print axioms originalAttemptIdentity

end Engine.V7.Contracts.Proofs.R12a
