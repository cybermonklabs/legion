import Engine.Proofs.R12b.WorkerRequest
import Engine.Proofs.R12b.ReplayPair

namespace Engine.V7.Proofs.R12b

open Engine.V6 Contracts TimedFleet

private def Authorizes (w : World) (key : EscalationKey) (id : SessionId) : Prop :=
  ∃ req work, w.dispatch.work key.issue req = some work ∧ req.runEpoch = key.epoch ∧ work.worker = id

private def AuthorizedRows (w : World) (rows : Table SessionId Attempt) : Prop :=
  ∀ id a, rows id = some a → a.role = .worker → Authorizes w a.key id

private abbrev AuthorizedAttempts (w : World) := AuthorizedRows w w.daemon.attempts

private def WorkersAcross (s t : World) : Prop :=
  AuthorizedRows s t.daemon.attempts ∧ AuthorizedAttempts t

private theorem unchangedWork {s t : World} (prior : AuthorizedRows s t.daemon.attempts)
    (same : t.dispatch.work = s.dispatch.work) : WorkersAcross s t := by
  refine ⟨prior, ?_⟩
  intro id a found role
  obtain ⟨req, work, committed, epoch, assigned⟩ := prior id a found role
  exact ⟨req, work, (congrFun (congrFun same a.key.issue) req).trans committed, epoch, assigned⟩

private theorem withRecord {s t : World} {key id}
    (keep : ∀ issue req work, s.dispatch.work issue req = some work → t.dispatch.work issue req = some work)
    (auth : Authorizes s key id) : Authorizes t key id := by
  obtain ⟨req, work, present, epoch, attempt⟩ := auth
  exact ⟨req, work, keep _ _ _ present, epoch, attempt⟩

private theorem withStableAttempts {s t : World}
    (same : t.daemon.attempts = s.daemon.attempts)
    (keep : ∀ issue req work, s.dispatch.work issue req = some work → t.dispatch.work issue req = some work)
    (auth : AuthorizedAttempts s) : WorkersAcross s t := by
  have pre : AuthorizedRows s t.daemon.attempts := by rw [same]; exact auth
  exact ⟨pre, fun id a found role => withRecord keep (pre id a found role)⟩

private theorem writeAttempt {w : World} {chosen : SessionId} {a : Attempt}
    (prior : AuthorizedAttempts w) (new : a.role = .worker → Authorizes w a.key chosen) :
    AuthorizedRows w (put w.daemon.attempts chosen (some a)) := by
  intro id next found role
  by_cases same : id = chosen
  · subst id
    have eq : a = next := Option.some.inj (by simpa [put] using found)
    subst next
    exact new role
  · exact prior id next (by simpa [put, same] using found) role

private theorem changePhase {w : World} {chosen a}
    (prior : AuthorizedAttempts w) (present : w.daemon.attempts chosen = some a) (phase : AttemptPhase) :
    AuthorizedRows w (put w.daemon.attempts chosen (some { a with phase })) :=
  writeAttempt prior (prior chosen a present)

private theorem originalWorldKeepsWorkers {s t : World} {p e} (step : Move s p e t)
    (notIntent : ∀ issue id, e ≠ .intent issue id) (prior : AuthorizedAttempts s) : WorkersAcross s t := by
  have keep (issue req work) (stored : s.dispatch.work issue req = some work) :=
    originalWorldRetainsWorkerRequest step stored
  cases step <;> first
    | exact unchangedWork prior rfl
    | exact withStableAttempts rfl keep prior
    | exact unchangedWork (changePhase prior (by assumption) _) rfl
    | exact (notIntent _ _ rfl).elim

private theorem originalEngineKeepsWorkers {s t : V7.State} {p e} (edge : V7.Step s p e t)
    (prior : AuthorizedAttempts s.world) : WorkersAcross s.world t.world := by
  cases edge <;> try exact unchangedWork prior rfl
  case engine move current =>
    exact originalWorldKeepsWorkers move (fun _ _ impossible => by rw [impossible] at current; cases current) prior
  case failedAttempt => exact unchangedWork (changePhase prior (by assumption) .ended) rfl
  case retryArchitect => exact unchangedWork (writeAttempt prior (by intro wrong; cases wrong)) rfl
  case workerIntent =>
    exact unchangedWork (writeAttempt prior (fun _ => ⟨_, _, by assumption, by assumption, by assumption⟩)) rfl

private theorem originalFleetKeepsWorkers {s t : Fleet.State} {p e} (edge : Fleet.Step s p e t)
    (prior : AuthorizedAttempts s.engine.world) : WorkersAcross s.engine.world t.engine.world := by
  have keep (issue req work) (stored : s.engine.world.dispatch.work issue req = some work) :=
    originalFleetRetainsWorkerRequest edge stored
  cases edge <;> try exact unchangedWork prior rfl
  case engine => exact originalEngineKeepsWorkers (by assumption) prior
  case admission =>
    have move := ‹Admission.Step _ _ _ _›
    cases move <;> first
      | exact unchangedWork prior rfl
      | exact withStableAttempts rfl keep prior
      | contradiction
      | exact withStableAttempts
          ((Admission.admissionPreservesOtherOwners
            (.answer _ _ _ (by assumption) (by assumption) (by assumption))).1 .attempt (by decide)) keep prior
  case work =>
    cases ‹WorkStep _ _ _ _› <;> first
      | exact unchangedWork prior rfl
      | contradiction
      | exact withStableAttempts rfl keep prior
      | exact originalWorldKeepsWorkers ‹Move _ _ _ _› (fun _ _ impossible => by cases impossible) prior
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
      | exact unchangedWork prior rfl
      | contradiction
      | exact originalWorldKeepsWorkers (‹TerminalCommit _ _ _›).worldMove
          (fun _ _ impossible => by cases impossible) prior

private theorem originalTimedKeepsWorkers {s t : TimedFleet.State} {p e} (edge : TimedFleet.Step s p e t)
    (prior : AuthorizedAttempts s.fleet.engine.world) : WorkersAcross s.fleet.engine.world t.fleet.engine.world :=
  originalFleetKeepsWorkers (TimedFleet.projectsFleet edge) prior

private theorem originalObservedKeepsWorkers {s t : TimedFleet.State} {e}
    (edge : AdmissionControls.DispatchObservation s e t) (prior : AuthorizedAttempts s.fleet.engine.world) :
    WorkersAcross s.fleet.engine.world t.fleet.engine.world := by
  cases edge <;> exact unchangedWork prior rfl

private theorem originalTrainKeepsWorkers {allow s f p e next t}
    (edge : NativeFinalization.StepWith allow s f p e next t) (prior : AuthorizedAttempts f.fleet.engine.world) :
    WorkersAcross f.fleet.engine.world t.fleet.engine.world := by
  cases edge <;> try exact unchangedWork prior rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact unchangedWork prior rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact unchangedWork prior rfl

private theorem originalDutyKeepsWorkers {s f z p e next t z'}
    (edge : NativeDuties.Step s f z p e next t z') (prior : AuthorizedAttempts f.fleet.engine.world) :
    WorkersAcross f.fleet.engine.world t.fleet.engine.world := by
  cases edge <;> try exact unchangedWork prior rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact unchangedWork prior rfl
  case finalized =>
    have record := ‹NativeFinalization.Step _ _ _ _ _ _›
    have kept := originalTrainKeepsWorkers record prior
    exact kept

private theorem stopKeepsWorkers (s : TimedFleet.State) (stop : StopReceipt)
    (prior : AuthorizedAttempts s.fleet.engine.world) :
    WorkersAcross s.fleet.engine.world (NativeTiming.applyStop s stop).fleet.engine.world := by
  apply unchangedWork _ rfl
  intro id a present role
  cases before : s.fleet.engine.world.daemon.attempts id with
  | none =>
    change ((s.fleet.engine.world.daemon.attempts id).map _) = some a at present
    rw [before] at present
    cases present
  | some old =>
    rw [NativeTiming.applyStopExactly _ _ _ _ before] at present
    by_cases retire : NativeTiming.retires stop old
    · rw [ite_eq_left retire] at present
      subst a
      exact prior id old before role
    · rw [ite_eq_right retire] at present
      subst a
      exact prior id old before role

private theorem originalStepKeepsWorkers {s t : RuleRunner.State} {p e}
    (edge : RuleRunner.Step Original s p e t) (prior : AuthorizedAttempts (world s)) : WorkersAcross (world s) (world t) := by
  cases edge <;> try exact unchangedWork prior rfl
  case fleet => exact originalTimedKeepsWorkers (Audit.originalStep (by assumption)) prior
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact originalTimedKeepsWorkers (by assumption) prior
      | exact originalObservedKeepsWorkers (by assumption) prior
      | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
      | exact unchangedWork prior rfl
      | exact originalTimedKeepsWorkers (by assumption) prior
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with actual | ⟨_, observed⟩
    · exact originalTimedKeepsWorkers actual prior
    · exact originalObservedKeepsWorkers observed prior
  case acceptReady | recoverReady =>
    have received := ‹Move _ _ (.receiveRunning _) _›
    have frame := originalWorldKeepsWorkers received (fun _ _ impossible => by cases impossible) prior
    unfold NativeTiming.acceptReady
    split <;> exact frame
  case applyStop => exact stopKeepsWorkers _ _ prior
  case expireQueue => exact unchangedWork (changePhase prior (‹TimedFleet.State.pending _ _ _›).2.2 .ended) rfl
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first
      | exact unchangedWork prior rfl
      | exact unchangedWork (changePhase prior (by assumption) .ended) rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact unchangedWork prior rfl
  case replaceSilent => exact unchangedWork (changePhase prior (‹World.currentArchitect _ _ _›).2 .ended) rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
      | exact unchangedWork prior rfl
      | exact originalTimedKeepsWorkers (by assumption) prior
      | exact unchangedWork (changePhase prior (‹TimedFleet.State.pending _ _ _›).2.2 .ended) rfl
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
      | exact unchangedWork prior rfl
      | exact originalDutyKeepsWorkers (by assumption) prior
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
      | exact unchangedWork prior rfl
      | exact originalTrainKeepsWorkers ‹NativeFinalization.Step _ _ _ _ _ _› prior
  case duties => exact originalDutyKeepsWorkers (by assumption) prior
  case finalization => exact originalTrainKeepsWorkers (by assumption) prior
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact originalTimedKeepsWorkers (Audit.originalStep (by assumption)) prior
    · exact unchangedWork prior rfl
  case creditWrongDelivery =>
    have fault := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case retireOlder => exact unchangedWork (changePhase prior (by assumption) .ended) rfl

private theorem sampleKeepsWorkers (r : Runner Original) (n : Nat) (prior : AuthorizedAttempts (world (r.state n))) :
    WorkersAcross (world (r.state n)) (world (r.state (n + 1))) := by
  have edge := r.valid n
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at edge
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := edge.1
    rw [original] at move
    exact originalStepKeepsWorkers move prior
  | some _ =>
    rw [sender] at edge
    rw [edge.2.1.1]
    exact unchangedWork prior rfl

private theorem configuredWorkersAuthorized (r : Runner Original) (boot : Boots r) (n : Nat) :
    AuthorizedAttempts (world (r.state n)) := by
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    intro id a found _
    change (r.state 0).fleet.fleet.engine.world.daemon.attempts id = some a at found
    rw [empty] at found
    cases found
  | succ n prior => exact (sampleKeepsWorkers r n prior).2

/-- At the first running turn and at every subsequent sample, a worker's exact
issue, run epoch and session ID have a committed request. The induction starts
at the configured empty boot, not at a seeded running attempt. -/
theorem originalWorkerRequested (r : Runner Original) (boot : Boots r) : WorkerRequested r := by
  intro n key id event
  rcases event with intent | ⟨first, _⟩
  · exact originalWorkerIntentRequested r n key id intent
  · exact (sampleKeepsWorkers r n (configuredWorkersAuthorized r boot n)).1 id ⟨key, .worker, .running⟩ first rfl

theorem originalWorkerRequestedWitness (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧ WorkerRequested r := by
  obtain ⟨original, _, boot, _⟩ := ReplayTrace.stopResumeMatchedRuns merge
  exact ⟨original, boot, originalWorkerRequested original boot⟩

#print axioms originalWorkerRequested
#print axioms originalWorkerRequestedWitness

end Engine.V7.Proofs.R12b
