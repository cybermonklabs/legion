import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private def LiveArch (rows : Table SessionId Attempt) (key : EscalationKey) (id : SessionId) : Prop :=
  ∃ phase, rows id = some ⟨key, .architect, phase⟩ ∧ phase ≠ .ended

private def UniqueArch (rows : Table SessionId Attempt) : Prop :=
  ∀ key a b, LiveArch rows key a → LiveArch rows key b → a = b

private theorem preserveUnique {a b : Table SessionId Attempt} (before : UniqueArch a)
    (existing : ∀ key id, LiveArch b key id → LiveArch a key id) : UniqueArch b :=
  fun k x y left right => before k x y (existing k x left) (existing k y right)

private theorem endOrWorkerKeepsUnique {rows : Table SessionId Attempt} {id : SessionId} {after : Attempt}
    (before : UniqueArch rows) (notLive : after.role ≠ .architect ∨ after.phase = .ended) :
    UniqueArch (put rows id (some after)) := by
  apply preserveUnique before
  rintro key query ⟨phase, stored, live⟩
  by_cases same : query = id
  · subst query
    have exactRow : after = ⟨key, .architect, phase⟩ := Option.some.inj (by simpa only [put, ite_true, eq_self] using stored)
    subst after
    rcases notLive with wrong | ended
    · exact (wrong rfl).elim
    · exact (live ended).elim
  · exact ⟨phase, by simpa only [put, ite_eq_right same] using stored, live⟩

private theorem receiveKeepsUnique {rows : Table SessionId Attempt} {id : SessionId} {prior : Attempt}
    (before : UniqueArch rows) (found : rows id = some prior) (pending : prior.phase = .pending) :
    UniqueArch (put rows id (some { prior with phase := .running })) := by
  apply preserveUnique before
  rintro key query ⟨phase, stored, live⟩
  by_cases same : query = id
  · subst query
    have exactRow : { prior with phase := .running } = (⟨key, .architect, phase⟩ : Attempt) :=
      Option.some.inj (by simpa [put] using stored)
    cases prior
    cases exactRow
    change _ = AttemptPhase.pending at pending
    exact ⟨_, found, fun ended => by cases pending.symm.trans ended⟩
  · exact ⟨phase, by simpa only [put, ite_eq_right same] using stored, live⟩

private theorem newArchKeepsUnique {s : World} {key : EscalationKey} {id : SessionId}
    (before : UniqueArch s.daemon.attempts) (absent : ¬ LiveOrReplacing s key) :
    UniqueArch (put s.daemon.attempts id (some ⟨key, .architect, .pending⟩)) := by
  intro query a b left right
  by_cases first : a = id
  · subst a
    obtain ⟨phase, stored, _⟩ := left
    have same : (⟨key, .architect, .pending⟩ : Attempt) = ⟨query, .architect, phase⟩ :=
      Option.some.inj (by simpa [put] using stored)
    have keyEq : key = query := congrArg Attempt.key same
    subst query
    by_cases eq : b = id
    · exact eq.symm
    · obtain ⟨q, found, live⟩ := right
      have old : s.daemon.attempts b = some ⟨key, .architect, q⟩ := by simpa only [put, ite_eq_right eq] using found
      exact (absent ⟨b, _, old, rfl, rfl, by cases q <;> first | exact Or.inl rfl | exact Or.inr rfl | exact (live rfl).elim⟩).elim
  · by_cases second : b = id
    · subst b
      obtain ⟨phase, stored, _⟩ := right
      have same : (⟨key, .architect, .pending⟩ : Attempt) = ⟨query, .architect, phase⟩ :=
        Option.some.inj (by simpa [put] using stored)
      have keyEq : key = query := congrArg Attempt.key same
      subst query
      obtain ⟨q, found, live⟩ := left
      have old : s.daemon.attempts a = some ⟨key, .architect, q⟩ := by simpa only [put, ite_eq_right first] using found
      exact (absent ⟨a, _, old, rfl, rfl, by cases q <;> first | exact Or.inl rfl | exact Or.inr rfl | exact (live rfl).elim⟩).elim
    · obtain ⟨phase, aFound, aLive⟩ := left
      obtain ⟨other, bFound, bLive⟩ := right
      exact before query a b ⟨phase, by simpa only [put, ite_eq_right first] using aFound, aLive⟩
        ⟨other, by simpa only [put, ite_eq_right second] using bFound, bLive⟩

private theorem worldKeepsUnique {s t : World} {p e} (move : Move s p e t)
    (native : Event.currentV7 e = true) (before : UniqueArch s.daemon.attempts) : UniqueArch t.daemon.attempts := by
  cases move <;> try exact before
  case intent | intentWorker => cases (show false = true from native)
  case receiveRunning => exact receiveKeepsUnique before (by assumption) (by assumption)
  case endAttempt => exact endOrWorkerKeepsUnique before (Or.inr rfl)

private def StartExclusive (s : World) : V7.Action → Prop
  | .retryArchitect key _ => ¬ LiveOrReplacing s key
  | _ => True

private theorem engineKeepsUnique {s t : V7.State} {p e} (move : V7.Step s p e t)
    (exclusive : StartExclusive s.world e) (before : UniqueArch s.world.daemon.attempts) :
    UniqueArch t.world.daemon.attempts := by
  cases move <;> try exact before
  case engine => exact worldKeepsUnique (by assumption) (by assumption) before
  case failAttempt => exact endOrWorkerKeepsUnique before (Or.inr rfl)
  case retryArchitect => exact newArchKeepsUnique before exclusive
  case workerIntent => exact endOrWorkerKeepsUnique before (Or.inl (by change Role.worker ≠ .architect; decide))

private def FleetExclusive (s : Fleet.State) : Fleet.Action → Prop
  | .engine e => StartExclusive s.engine.world e
  | _ => True

private theorem fleetKeepsUnique {s t : Fleet.State} {p e} (move : Fleet.Step s p e t)
    (exclusive : FleetExclusive s e) (before : UniqueArch s.engine.world.daemon.attempts) :
    UniqueArch t.engine.world.daemon.attempts := by
  cases e with
  | engine e =>
    cases move
    exact engineKeepsUnique (by assumption) exclusive before
  | _ =>
    apply preserveUnique before
    rintro key id ⟨phase, row, live⟩
    exact ⟨phase, (fleetFramesAttempt move (by intro impossible; cases impossible)).symm.trans row, live⟩

private theorem regularFleetExclusive (s : Fleet.State) (e : Fleet.Action) (allowed : regular e) :
    FleetExclusive s e := by
  cases e <;> try trivial
  case engine e => cases e <;> first | trivial | contradiction

private theorem timedKeepsUnique {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t)
    (before : UniqueArch s.fleet.engine.world.daemon.attempts) : UniqueArch t.fleet.engine.world.daemon.attempts := by
  have core := TimedFleet.projectsFleet move
  cases move <;> try exact before
  all_goals
    apply fleetKeepsUnique core _ before
    first | exact regularFleetExclusive _ _ (by assumption) | assumption | trivial

private theorem readyKeepsUnique {s : TimedFleet.State} {next : World} {id : Nat} {ticket : StartClock}
    (move : Move s.fleet.engine.world .daemon (.receiveRunning id) next)
    (before : UniqueArch s.fleet.engine.world.daemon.attempts) :
    UniqueArch (NativeDuties.world (NativeTiming.acceptReady s id ticket next)).daemon.attempts := by
  have keeps := worldKeepsUnique move rfl before
  unfold NativeDuties.world NativeTiming.acceptReady
  split <;> exact keeps

private theorem stopKeepsUnique (s : TimedFleet.State) (stop : StopReceipt)
    (before : UniqueArch (NativeDuties.world s).daemon.attempts) :
    UniqueArch (NativeDuties.world (NativeTiming.applyStop s stop)).daemon.attempts := by
  apply preserveUnique before
  rintro key id ⟨phase, found, live⟩
  change ((NativeDuties.world s).daemon.attempts id).map
    (fun a => if NativeTiming.retires stop a then { a with phase := .ended } else a) = _ at found
  cases old : (NativeDuties.world s).daemon.attempts id with
  | none => rw [old] at found; cases found
  | some a =>
    rw [old] at found
    change some (if NativeTiming.retires stop a then { a with phase := .ended } else a) = _ at found
    split at found
    · have ended := congrArg Attempt.phase (Option.some.inj found)
      exact (live ended.symm).elim
    · exact ⟨phase, old.trans found, live⟩

private theorem finalizationKeepsUnique {flag} {s t : NativeFinalization.State} {f g p e}
    (edge : NativeFinalization.StepWith flag s f p e t g)
    (before : UniqueArch (NativeDuties.world f).daemon.attempts) : UniqueArch (NativeDuties.world g).daemon.attempts := by
  cases edge <;> try exact before
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact before
  case record => unfold NativeFinalization.recordFleet; split <;> exact before

private theorem dutiesKeepUnique {s t : NativeDuties.State} {f g z z' p e}
    (edge : NativeDuties.Step s f z p e t g z')
    (before : UniqueArch (NativeDuties.world f).daemon.attempts) : UniqueArch (NativeDuties.world g).daemon.attempts := by
  cases edge <;> try exact before
  case delivery => expose_names; cases duty <;> exact before
  case finalized =>
    expose_names
    have anchored := finalizationKeepsUnique recorded before
    exact anchored

private theorem nativeKeepsUnique {s t : RuleRunner.State} {p e} (move : RuleRunner.Step Original s p e t)
    (before : UniqueArch (world s).daemon.attempts) : UniqueArch (world t).daemon.attempts := by
  cases move <;> try exact before
  case fleet => exact timedKeepsUnique (Audit.originalStep (by assumption)) before
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first | exact timedKeepsUnique (by assumption) before |
      (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact before) | (expose_names; cases mutant)
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first | exact before | exact timedKeepsUnique (by assumption) before
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with edge | ⟨_, observed⟩
    · exact timedKeepsUnique edge before
    · cases observed <;> exact before
  case acceptReady | recoverReady => exact readyKeepsUnique (by assumption) before
  case expireQueue | replaceSilent => exact endOrWorkerKeepsUnique before (Or.inr rfl)
  case applyStop => exact stopKeepsUnique _ _ before
  case workerClock =>
    expose_names
    cases move <;> first | exact before | exact endOrWorkerKeepsUnique before (Or.inr rfl)
  case workerDueSource => expose_names; cases move <;> exact before
  case drain =>
    expose_names
    cases move <;> try solve | exact before | contradiction | exact endOrWorkerKeepsUnique before (Or.inr rfl)
    case cancelWorkerReservation => expose_names; cases successor <;> exact before
  case dutyInput => expose_names; cases move <;> first | exact before | exact dutiesKeepUnique (by assumption) before
  case trainInput => expose_names; cases move <;> first | exact before | exact finalizationKeepsUnique (by assumption) before
  case duties => exact dutiesKeepUnique (by assumption) before
  case finalization => exact finalizationKeepsUnique (by assumption) before
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedKeepsUnique (Audit.originalStep publish) before
    · exact before
  case retireOlder => exact endOrWorkerKeepsUnique before (Or.inr rfl)
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

/-- A native start excludes another pending or running architect for this
run, and every other step preserves that uniqueness. -/
theorem bootedArchitectAttemptsUnique (r : Runner Original) (boot : Boots r) (n : Nat)
    (key : EscalationKey) (a b : Nat) (x y : AttemptPhase)
    (first : (world (r.state n)).daemon.attempts a = some ⟨key, .architect, x⟩) (live : x ≠ .ended)
    (second : (world (r.state n)).daemon.attempts b = some ⟨key, .architect, y⟩) (otherLive : y ≠ .ended) : a = b := by
  suffices unique : UniqueArch (world (r.state n)).daemon.attempts by
    exact unique key a b ⟨x, first, live⟩ ⟨y, second, otherLive⟩
  clear first second
  induction n with
  | zero =>
    obtain ⟨⟨_, _, _, empty⟩, _⟩ := boot
    change UniqueArch (NativeDuties.world (r.state 0).fleet).daemon.attempts
    rw [empty]
    rintro _ _ _ ⟨_, impossible, _⟩ _
    cases impossible
  | succ n prior =>
    cases sender : r.senderEvent n with
    | some action => rw [((r.senderMoveAt n action).mp sender).2.1]; exact prior
    | none =>
      have valid := r.valid n
      rw [sender] at valid
      have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      exact nativeKeepsUnique actual prior

#print axioms bootedArchitectAttemptsUnique

end Engine.V7.Contracts.Proofs.R9BSilent
