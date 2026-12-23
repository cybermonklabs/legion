import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6 TimedFleet

private def CurrencyAt (s t : Engine.V7.State) (key : ParentDutyKey) : Prop :=
  ((t.owed key ≠ s.owed key ∨ t.decisions key ≠ s.decisions key ∨
      t.parentEffects key ≠ s.parentEffects key) → key.current s.world) ∧
  (t.decisions key = some .stopParent → s.decisions key = none →
    t.parentEffects key = some .stopParent ∧ ∃ x, t.world.dispatch.issues key.parent.issue = some x ∧
      ∃ receipt, x.stopped = some receipt ∧ receipt.stopped = key.parent) ∧
  (∀ why, t.cancelledChoices key = some why → s.cancelledChoices key = none →
    ¬ key.current s.world ∧ why.matches key s.world)

private theorem unchanged {s t : Engine.V7.State} {key : ParentDutyKey}
    (owed : t.owed key = s.owed key) (choice : t.decisions key = s.decisions key)
    (effect : t.parentEffects key = s.parentEffects key)
    (cancel : t.cancelledChoices key = s.cancelledChoices key) : CurrencyAt s t key := by
  refine ⟨?_, ?_, ?_⟩
  · rintro (bad | bad | bad)
    · exact (bad owed).elim
    · exact (bad choice).elim
    · exact (bad effect).elim
  · intro recorded fresh
    rw [choice, fresh] at recorded
    cases recorded
  · intro _ recorded fresh
    rw [cancel, fresh] at recorded
    cases recorded

private theorem engineCurrency {s t : Engine.V7.State} {p e} (move : Engine.V7.Step s p e t) :
    ∀ key, CurrencyAt s t key := by
  have valid := parentCommitsUseCurrentPremise move
  cases move <;> try exact fun _ => unchanged rfl rfl rfl rfl
  case commitDuty key duty sent current fresh unanswered | rearmDuty key duty sent refused current fresh =>
    intro selected
    by_cases same : selected = key
    · subst selected
      refine ⟨fun _ => current, ?_, ?_⟩
      · intro recorded fresh
        change s.decisions key = some .stopParent at recorded
        rw [fresh] at recorded
        cases recorded
      · intro _ recorded fresh
        change s.cancelledChoices key = some _ at recorded
        rw [fresh] at recorded
        cases recorded
    · exact unchanged (by simp [put, same]) rfl rfl rfl
  case commitParentChoice key choice parent sent current found custody mode session fresh notCancelled notStop =>
    intro selected
    by_cases same : selected = key
    · subst selected
      refine ⟨fun _ => current, ?_, ?_⟩
      · intro newly _
        exact (notStop (Option.some.inj (by simpa [put] using newly))).elim
      · intro _ recorded fresh
        change s.cancelledChoices key = some _ at recorded
        rw [fresh] at recorded
        cases recorded
    · exact unchanged rfl (by simp [put, same]) rfl rfl
  case commitParentEffect key choice decided current unapplied notCancelled notStop =>
    intro selected
    by_cases same : selected = key
    · subst selected
      refine ⟨fun _ => current, ?_, ?_⟩
      · intro recorded fresh
        change s.decisions key = some .stopParent at recorded
        rw [fresh] at recorded
        cases recorded
      · intro _ recorded fresh
        change s.cancelledChoices key = some _ at recorded
        rw [fresh] at recorded
        cases recorded
    · exact unchanged rfl rfl (by simp [put, same]) rfl
  case cancelParentChoice key reason received stale because notApplied notCancelled =>
    intro selected
    by_cases same : selected = key
    · subst selected
      refine ⟨?_, ?_, ?_⟩
      · simp
      · intro recorded fresh
        change s.decisions key = some .stopParent at recorded
        rw [fresh] at recorded
        cases recorded
      · intro why newly _
        have identified : some reason = some why := by simpa [put] using newly
        have sameReason := Option.some.inj identified
        subst why
        exact ⟨stale, because⟩
    · exact unchanged rfl rfl rfl (by simp [put, same])
  case stopForChild key choice parent sent intended current found epoch custody mode session active fresh unapplied notCancelled =>
    intro selected
    by_cases same : selected = key
    · subst selected
      obtain ⟨_, _, effect, x, actor, row, stopped⟩ := valid
      exact ⟨fun _ => current, fun _ _ => ⟨effect, x, row, _, stopped, rfl⟩, by
        intro _ new absent
        rw [show (s.recordParentStop key choice parent).cancelledChoices key = s.cancelledChoices key from rfl,
          absent] at new
        cases new⟩
    · exact unchanged rfl (by simp [Engine.V7.State.recordParentStop, put, same])
        (by simp [Engine.V7.State.recordParentStop, put, same]) rfl

private theorem fleetCurrency {s t : Fleet.State} {p e} (move : Fleet.Step s p e t) :
    ∀ key, CurrencyAt s.engine t.engine key := by
  cases move <;> try exact fun _ => unchanged rfl rfl rfl rfl
  case engine => exact engineCurrency (by assumption)
  case work => cases ‹WorkStep _ _ _ _› <;> first | exact fun _ => unchanged rfl rfl rfl rfl | contradiction
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first | exact fun _ => unchanged rfl rfl rfl rfl | contradiction

private theorem timedCurrency {s t : TimedFleet.State} {p e} (move : TimedFleet.Step s p e t) :
    ∀ key, CurrencyAt s.fleet.engine t.fleet.engine key := fleetCurrency (TimedFleet.projectsFleet move)

private theorem trainCurrency {allowSelfPass : Bool} {s t f next p e}
    (move : NativeFinalization.StepWith allowSelfPass s f p e t next) :
    ∀ key, CurrencyAt f.fleet.engine next.fleet.engine key := by
  cases move <;> try exact fun _ => unchanged rfl rfl rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact fun _ => unchanged rfl rfl rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact fun _ => unchanged rfl rfl rfl rfl

private theorem dutiesCurrency {s t f next z z' p e} (move : NativeDuties.Step s f z p e t next z') :
    ∀ key, CurrencyAt f.fleet.engine next.fleet.engine key := by
  cases move <;> try exact fun _ => unchanged rfl rfl rfl rfl
  case delivery => cases ‹NativeDuties.Duty› <;> exact fun _ => unchanged rfl rfl rfl rfl
  case finalized =>
    have record := ‹NativeFinalization.Step _ _ _ _ _ _›
    have stable := trainCurrency record
    exact stable

private theorem observationCurrency {s t : TimedFleet.State} {e}
    (move : AdmissionControls.DispatchObservation s e t) :
    ∀ key, CurrencyAt s.fleet.engine t.fleet.engine key := by
  cases move <;> exact fun _ => unchanged rfl rfl rfl rfl

private theorem workerRedecisionCurrency (f : TimedFleet.State) (source : NativeDrain.CommittedWorker)
    (successor : Option Nat) :
    ∀ key, CurrencyAt f.fleet.engine (NativeDrain.writeWorkerRedecision f source successor).fleet.engine key := by
  cases successor <;> exact fun _ => unchanged rfl rfl rfl rfl

private theorem originalParentStep {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) : ∀ key, CurrencyAt (fleet s).engine (fleet t).engine key := by
  cases move <;> try exact fun _ => unchanged rfl rfl rfl rfl
  case fleet => exact timedCurrency (Audit.originalStep (by assumption))
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact timedCurrency (by assumption)
    | exact observationCurrency (by assumption)
    | contradiction
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> first
    | exact fun _ => unchanged rfl rfl rfl rfl
    | exact timedCurrency (by assumption)
  case parent =>
    rcases ParentCapacityControls.originalMoves (by assumption) with native | ⟨_, observed⟩
    · exact timedCurrency native
    · exact observationCurrency observed
  case workerClock => cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> exact fun _ => unchanged rfl rfl rfl rfl
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact fun _ => unchanged rfl rfl rfl rfl
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> first
    | exact fun _ => unchanged rfl rfl rfl rfl
    | exact timedCurrency (by assumption)
    | exact workerRedecisionCurrency _ _ _
  case dutyInput =>
    cases ‹NativeDuties.DutyIntake _ _ _ _ _ _ _ _ _ _› <;> first
    | exact fun _ => unchanged rfl rfl rfl rfl
    | exact dutiesCurrency (by assumption)
  case trainInput =>
    cases ‹NativeFinalization.Intake _ _ _ _ _ _› <;> first
    | exact fun _ => unchanged rfl rfl rfl rfl
    | exact trainCurrency (‹NativeFinalization.Step _ _ _ _ _ _›)
  case duties => exact dutiesCurrency (by assumption)
  case finalization => exact trainCurrency (by assumption)
  case eligibility =>
    rcases ‹(_ ∧ _ = _) ∨ (_ ∧ _ = _)› with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedCurrency (Audit.originalStep (by assumption))
    · exact fun _ => unchanged rfl rfl rfl rfl
  case creditWrongDelivery =>
    have fault := ‹Original.creditsWrongDelivery _ _ _›
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

theorem originalParentCurrency (r : Runner Original) : ParentCurrency r := by
  intro n
  have edge := r.valid n
  cases sender : r.senderEvent n with
  | none =>
    rw [sender] at edge
    have original : r.policy n = Original := by simp [Runner.policy]
    have move : RuleRunner.Step (r.policy n) (r.state n) (r.owner n) (r.event n) (r.state (n + 1)) := edge.1
    rw [original] at move
    exact originalParentStep move
  | some _ =>
    rw [sender] at edge
    rw [edge.2.1.1]
    exact fun _ => unchanged rfl rfl rfl rfl

#print axioms originalParentCurrency

end Engine.V7.Contracts.Proofs.R12a
