import Engine.Proofs.R9BSilent.NudgeRecords

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private abbrev label (id : Nat) : TimedFleet.Event := .base (.engine (.engine (.nudgeArchitect id)))

private def NudgeChange (s t : World) (id : Nat) (event : Prop) : Prop :=
  t.daemon.nudged id ≠ s.daemon.nudged id → event

private theorem nudgeNoChange {s t : World} {id : Nat} {event : Prop}
    (same : t.daemon.nudged = s.daemon.nudged) : NudgeChange s t id event := by
  intro changed
  exact (changed (congrFun same id)).elim

private theorem liftNudgeChange {s t : World} {id : Nat} {e f : Prop}
    (change : NudgeChange s t id e) (route : e → f) : NudgeChange s t id f :=
  fun unequal => route (change unequal)

private theorem worldNudgeChange {s t : World} {p e} (move : Move s p e t) (id : Nat) :
    NudgeChange s t id (e = .nudgeArchitect id) := by
  cases move <;> try exact nudgeNoChange rfl
  case nudgeArchitect written now d a stored pending due fresh running =>
    intro changed
    by_cases equal : id = written
    · exact congrArg Event.nudgeArchitect equal.symm
    · exact (changed (by simp [put, equal])).elim

private theorem workNudgesKeep {s t : WorkState} {p e} (move : WorkStep s p e t)
    (allowed : Fleet.allowWork e) : t.engine.world.daemon.nudged = s.engine.world.daemon.nudged := by
  cases move <;> try solve | rfl | contradiction
  exact everyWriteUsesFactOwner (by assumption) .nudge (by decide : Part.dispatch ≠ .daemon)

private theorem terminalNudgesKeep {s t : TerminalState} {p e} (move : TerminalStep s p e t)
    (allowed : Fleet.allowTerminal e) : t.engine.world.daemon.nudged = s.engine.world.daemon.nudged := by
  cases move <;> try solve | rfl | contradiction
  exact everyWriteUsesFactOwner (TerminalCommit.worldMove (by assumption)) .nudge (by decide : Part.dispatch ≠ .daemon)

private theorem admissionNudgesKeep {s t : Admission.State} {p e} (move : Admission.Step s p e t)
    (allowed : Fleet.allowAdmission e) : t.world.daemon.nudged = s.world.daemon.nudged := by
  cases move <;> try solve | rfl | contradiction
  exact (Admission.admissionPreservesOtherOwners
    (Admission.Step.answer _ _ _ (by assumption) (by assumption) (by assumption))).1
    .nudge (by decide : Part.dispatch ≠ .daemon)

private theorem engineNudgeLabel {event : V7.Action} {id : Nat}
    (label : event.worldEvent = .nudgeArchitect id) : event = .engine (.nudgeArchitect id) := by
  cases event <;> cases label <;> rfl

private theorem fleetNudgeChange {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) (id : Nat) :
    NudgeChange s.engine.world t.engine.world id (e = .engine (.engine (.nudgeArchitect id))) := by
  cases move <;> try exact nudgeNoChange rfl
  case engine =>
    expose_names
    exact liftNudgeChange (worldNudgeChange (V7.projectsWorldStep move) id)
      (fun same => congrArg Fleet.Action.engine (engineNudgeLabel same))
  case work => exact nudgeNoChange (workNudgesKeep (by assumption) (by assumption))
  case terminal => exact nudgeNoChange (terminalNudgesKeep (by assumption) (by assumption))
  case admission => exact nudgeNoChange (admissionNudgesKeep (by assumption) (by assumption))

private theorem timedNudgeChange {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t) (id : Nat) :
    NudgeChange (NativeDuties.world s) (NativeDuties.world t) id (e = label id) := by
  exact liftNudgeChange (fleetNudgeChange (TimedFleet.projectsFleet step) id) (fun seen => by
    cases e <;> first | exact congrArg TimedFleet.Event.base seen | cases seen)

private theorem finalizationNudgeChange {flag} {s t : NativeFinalization.State} {a b p e label}
    (step : NativeFinalization.StepWith flag s a p e t b) (id : Nat) :
    NudgeChange (NativeDuties.world a) (NativeDuties.world b) id label := by
  cases step <;> try exact nudgeNoChange rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact nudgeNoChange rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact nudgeNoChange rfl

private theorem dutyNudgeChange {s t : NativeDuties.State} {a b za zb p e label}
    (step : NativeDuties.Step s a za p e t b zb) (id : Nat) : NudgeChange (NativeDuties.world a) (NativeDuties.world b) id label := by
  cases step <;> try exact nudgeNoChange rfl
  case delivery => expose_names; cases duty <;> exact nudgeNoChange rfl
  case finalized =>
    expose_names
    have unchanged := finalizationNudgeChange (label := label) recorded id
    exact unchanged

private theorem nativeNudgeChange {s t : RuleRunner.State} {p e}
    (step : RuleRunner.Step Original s p e t) (id : Nat) :
    NudgeChange (world s) (world t) id
      (timedEvent e = some (label id) ∨ ∃ attempt, e = .applyCarriedWorkerNudge attempt id) := by
  cases step <;> try exact nudgeNoChange rfl
  case fleet =>
    exact liftNudgeChange (timedNudgeChange (Audit.originalStep (by assumption)) id)
      (fun same => Or.inl (by cases same; rfl))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact liftNudgeChange (timedNudgeChange (by assumption) id) (fun same => Or.inl (by cases same; rfl))
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact nudgeNoChange rfl)
      | (expose_names; cases mutant)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact liftNudgeChange (timedNudgeChange native id) (fun same => Or.inl (by cases same; rfl))
    · cases observed <;> exact nudgeNoChange rfl
  case gap =>
    expose_names
    cases move <;> first | exact nudgeNoChange rfl |
      exact liftNudgeChange (timedNudgeChange (by assumption) id) (fun same => Or.inl (by cases same <;> rfl))
  case acceptReady | recoverReady =>
    expose_names
    cases receives
    apply nudgeNoChange
    change (NativeDuties.world (NativeTiming.acceptReady s.fleet _ _ _)).daemon.nudged = _
    unfold NativeDuties.world NativeTiming.acceptReady
    split <;> rfl
  case workerClock => expose_names; cases move <;> exact nudgeNoChange rfl
  case workerDueSource => expose_names; cases move <;> exact nudgeNoChange rfl
  case applyCarriedWorkerNudge =>
    expose_names
    intro changed
    by_cases same : id = owed
    · subst id
      exact Or.inr ⟨attempt, rfl⟩
    · apply False.elim
      apply changed
      change put (world s).daemon.nudged owed (some stamp) id = _
      simp [put, same]
  case drain =>
    expose_names
    cases move <;> try solve | exact nudgeNoChange rfl | contradiction
    case cancelWorkerReservation => expose_names; cases successor <;> exact nudgeNoChange rfl
  case dutyInput => expose_names; cases move <;> first | exact nudgeNoChange rfl | exact dutyNudgeChange (by assumption) id
  case trainInput => expose_names; cases move <;> first | exact nudgeNoChange rfl | exact finalizationNudgeChange (by assumption) id
  case duties => exact dutyNudgeChange (by assumption) id
  case finalization => exact finalizationNudgeChange (by assumption) id
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact liftNudgeChange (timedNudgeChange (Audit.originalStep publish) id) (fun impossible => by cases impossible)
    · exact nudgeNoChange rfl
  case creditWrongDelivery => expose_names; simp [RuleRunner.Rules.creditsWrongDelivery] at fault

/-- A change to the exact work nudge must come from the actual nudge event. -/
theorem workNudgeChangeHasWriter (r : Runner Original) (n id : Nat)
    (changed : (world (r.state (n+1))).daemon.nudged id ≠ (world (r.state n)).daemon.nudged id) :
    Nudged r n id ∨ ∃ attempt, r.event n = .applyCarriedWorkerNudge attempt id := by
  cases sender : r.senderEvent n with
  | some a => exact (changed (congrArg (fun s => (world s).daemon.nudged id) ((r.senderMoveAt n a).mp sender).2.1)).elim
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    have actual : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
      by simpa only [Runner.policy, ite_self] using valid.1
    exact nativeNudgeChange actual id changed

private theorem appliedNudgeGuard {s t : RuleRunner.State} {p attempt id}
    (move : RuleRunner.Step Original s p (.applyCarriedWorkerNudge attempt id) t) :
    ∃ stamp, s.carriedWorkerNudgeEnabled attempt id stamp ∧ (world t).daemon.nudged id = some stamp := by
  cases move
  expose_names
  refine ⟨stamp, allowed, ?_⟩
  change put (world s).daemon.nudged id (some stamp) id = _
  simp [put]

theorem selectedInheritedNudgeRestoresStamp (r : Runner Original) (n attempt id : Nat)
    (selected : r.event n = .applyCarriedWorkerNudge attempt id) :
    ∃ stamp, (r.state n).carriedWorkerNudgeEnabled attempt id stamp ∧
      (world (r.state (n+1))).daemon.nudged id = some stamp := by
  have actual := r.nativeStepAt n _ selected (by intro _ impossible; cases impossible)
  have pinned : r.policy n = Original := by simp [Runner.policy]
  rw [pinned] at actual
  exact appliedNudgeGuard actual

/-- An original active drain cannot update the nudge of its own frozen
work duty, including one whose fence snapshot had no nudge. -/
theorem frozenWorkNudgeStays (r : Runner Original) (n id : Nat) (owed : OwedRecord) (old target : OpaqueModeDrain.Mode)
    (limits : Limits) (configured : (r.state n).native.limits = some limits)
    (stored : (world (r.state n)).dispatch.obligations id = some owed)
    (draining : ((r.state n).native.drain.ledger (timed (r.state n)) owed.key.issue).phase = .draining old target) :
    (world (r.state (n + 1))).daemon.nudged id = (world (r.state n)).daemon.nudged id := by
  apply Classical.byContradiction
  intro changed
  rcases workNudgeChangeHasWriter r n id changed with ordinary | ⟨attempt, inherited⟩
  · obtain ⟨_, actual, _, found, _, _, reader⟩ := selectedNudgeUsesSample r n id limits configured ordinary
    have same := Option.some.inj (found.symm.trans stored)
    subst actual
    obtain ⟨_, _, _, _, active, _⟩ := reader.2.1
    cases draining.symm.trans active
  · obtain ⟨_, guard, _⟩ := selectedInheritedNudgeRestoresStamp r n attempt id inherited
    obtain ⟨record, _, _, _, found, _, _, _, _, row, _, active, _⟩ := guard
    have same : record.source.clock = owed := Option.some.inj (found.symm.trans stored)
    rw [same] at active
    cases draining.symm.trans active

#print axioms frozenWorkNudgeStays
#print axioms selectedInheritedNudgeRestoresStamp

end Engine.V7.Contracts.Proofs.R9BSilent
