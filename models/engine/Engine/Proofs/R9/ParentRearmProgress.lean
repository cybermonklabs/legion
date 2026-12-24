import Engine.Proofs.R9.ParentOutbox

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private abbrev rearmLabel (key : ParentDutyKey) : TimedFleet.Event := .base (.engine (.rearmDuty key))

private def Retains (a b : Fleet.State) (key : ParentDutyKey) (duty : ParentDuty) : Prop :=
  a.engine.pending key = some duty ∧ a.engine.refused key = some () ∧ a.engine.owed key = none →
    b.engine.pending key = some duty ∧ b.engine.refused key = some () ∧
    (b.engine.owed key = none ∨ b.engine.owed key = some duty)

private theorem unchanged {s t : Fleet.State} {key duty}
    (pending : t.engine.pending key = s.engine.pending key)
    (refused : t.engine.refused key = s.engine.refused key)
    (owed : t.engine.owed key = s.engine.owed key) : Retains s t key duty :=
  fun h => ⟨pending.trans h.1, refused.trans h.2.1, Or.inl (owed.trans h.2.2)⟩

private theorem coreRetains {s t : V7.State} {p e} (step : V7.Step s p e t)
    (key : ParentDutyKey) (duty : ParentDuty)
    (known : s.pending key = some duty ∧ s.refused key = some () ∧ s.owed key = none) :
    t.pending key = some duty ∧ t.refused key = some () ∧ (t.owed key = none ∨ t.owed key = some duty) := by
  cases step <;> try exact ⟨known.1, known.2.1, Or.inl known.2.2⟩
  case overdueChild k _ _ _ _ _ _ _ _ _ _ new | reportRepeatedFailure k _ _ _ _ _ _ _ _ new =>
    by_cases same : key = k
    · subst k
      have impossible := new.symm.trans known.1
      cases impossible
    · exact ⟨by simpa [put, same] using known.1, known.2.1, Or.inl known.2.2⟩
  case refuseStaleDuty k _ _ _ _ unanswered =>
    by_cases same : key = k
    · subst k
      have impossible := unanswered.symm.trans known.2.1
      cases impossible
    · exact ⟨known.1, (by simpa [put, same] using known.2.1), Or.inl known.2.2⟩
  case commitDuty k _ _ _ _ unanswered =>
    by_cases same : key = k
    · subst k
      have impossible := unanswered.symm.trans known.2.1
      cases impossible
    · exact ⟨known.1, known.2.1, Or.inl (by simpa [put, same] using known.2.2)⟩
  case rearmDuty k original sent _ _ _ =>
    by_cases same : key = k
    · subst k
      have eq := Option.some.inj (sent.symm.trans known.1)
      subst original
      exact ⟨known.1, known.2.1, Or.inr (by simp [put])⟩
    · exact ⟨known.1, known.2.1, Or.inl (by simpa [put, same] using known.2.2)⟩

private theorem fleetRetains {s t : Fleet.State} {p e} (step : Fleet.Step s p e t) (key : ParentDutyKey)
    (duty : ParentDuty) : Retains s t key duty := by
  cases step <;> try exact unchanged rfl rfl rfl
  case engine => exact coreRetains (by assumption) key duty
  case work => cases ‹WorkStep _ _ _ _› <;> first | exact unchanged rfl rfl rfl | contradiction
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first | exact unchanged rfl rfl rfl | contradiction

private theorem timedRetains {s t : TimedFleet.State} {p e} (step : TimedFleet.Step s p e t)
    (key : ParentDutyKey) (duty : ParentDuty) : Retains s.fleet t.fleet key duty :=
  fleetRetains (TimedFleet.projectsFleet step) key duty

private theorem observationRetains {s t : TimedFleet.State} {e}
    (step : AdmissionControls.DispatchObservation s e t) (key : ParentDutyKey) (duty : ParentDuty) :
    Retains s.fleet t.fleet key duty := by
  cases step <;> exact unchanged rfl rfl rfl

private theorem finalizationRetains {allow} {s t : NativeFinalization.State} {a b p e}
    (step : NativeFinalization.StepWith allow s a p e t b) (key : ParentDutyKey) (duty : ParentDuty) :
    Retains a.fleet b.fleet key duty := by
  cases step <;> try exact unchanged rfl rfl rfl
  case observeOpen => unfold NativeFinalization.observeOpenFleet; split <;> exact unchanged rfl rfl rfl
  case record => unfold NativeFinalization.recordFleet; split <;> exact unchanged rfl rfl rfl

private theorem dutiesRetain {s t : NativeDuties.State} {a b zi zt p e}
    (step : NativeDuties.Step s a zi p e t b zt) (key : ParentDutyKey) (duty : ParentDuty) :
    Retains a.fleet b.fleet key duty := by
  cases step <;> try exact unchanged rfl rfl rfl
  case delivery => expose_names; cases duty_1 <;> exact unchanged rfl rfl rfl
  case finalized =>
    expose_names
    exact finalizationRetains recorded key duty

private theorem nativeRetains {s t : RuleRunner.State} {p e} (step : RuleRunner.Step Original s p e t)
    (key : ParentDutyKey) (duty : ParentDuty) : Retains (fleet s) (fleet t) key duty := by
  cases step <;> try exact unchanged rfl rfl rfl
  case fleet => exact timedRetains (Audit.originalStep (by assumption)) key duty
  case admission =>
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact timedRetains (by assumption) key duty
      | exact observationRetains (by assumption) key duty
      | (expose_names; cases mutant)
  case parent =>
    rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, observed⟩
    · exact timedRetains actual key duty
    · exact observationRetains observed key duty
  case gap =>
    expose_names
    cases move <;> first | exact timedRetains (by assumption) key duty | exact unchanged rfl rfl rfl
  case eligibility =>
    expose_names
    rcases applied with ⟨_, rfl⟩ | ⟨_, rfl⟩
    · exact timedRetains (Audit.originalStep publish) key duty
    · exact unchanged rfl rfl rfl
  case workerClock => expose_names; cases move <;> exact unchanged rfl rfl rfl
  case workerDueSource => expose_names; cases move <;> exact unchanged rfl rfl rfl
  case drain =>
    expose_names
    cases move <;> first | exact unchanged rfl rfl rfl | contradiction | skip
    case cancelWorkerReservation =>
      unfold NativeDrain.writeWorkerRedecision
      split <;> exact unchanged rfl rfl rfl
  case dutyInput =>
    expose_names
    cases move <;> first | exact unchanged rfl rfl rfl | exact dutiesRetain (by assumption) key duty
  case trainInput =>
    expose_names
    cases move <;> first | exact unchanged rfl rfl rfl | exact finalizationRetains (by assumption) key duty
  case duties => exact dutiesRetain (by assumption) key duty
  case finalization => exact finalizationRetains (by assumption) key duty
  case creditWrongDelivery =>
    expose_names
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault

private theorem retainedAtStep (r : Runner Original) (n : Nat) (key : ParentDutyKey) (duty : ParentDuty) :
    Retains (fleet (r.state n)) (fleet (r.state (n + 1))) key duty := by
  cases tag : r.senderEvent n with
  | none =>
    have valid := r.valid n
    rw [tag] at valid
    have step := valid.1
    change RuleRunner.Step (r.policy n) _ _ _ _ at step
    have pinned : r.policy n = Original := by simp [Runner.policy]
    rw [pinned] at step
    exact nativeRetains step key duty
  | some action =>
    rw [((r.senderMoveAt n action).mp tag).2.1]
    exact unchanged rfl rfl rfl

private theorem rearmRouting {e : RuleRunner.Event} {key : ParentDutyKey}
    (label : timedEvent e = some (rearmLabel key)) : e = .fleet (rearmLabel key) ∨ e = .gap (.fleet (rearmLabel key)) := by
  cases e <;> try contradiction
  case fleet e => exact Or.inl (congrArg RuleRunner.Event.fleet (Option.some.inj label))
  case gap e =>
    cases e <;> try contradiction
    exact Or.inr (congrArg (fun a => RuleRunner.Event.gap (.fleet a)) (Option.some.inj label))
  case duties e =>
    cases e with
    | delivery duty id => cases duty <;> cases label
    | _ => cases label
  case dutyInput duty attempt => cases duty <;> cases label
  all_goals cases label

private theorem fleetRearmOwes {s t : Fleet.State} {p key duty}
    (move : Fleet.Step s p (.engine (.rearmDuty key)) t)
    (known : s.engine.pending key = some duty) : t.engine.owed key = some duty := by
  cases move
  cases ‹V7.Step _ _ _ _›
  expose_names
  have same := Option.some.inj (sent.symm.trans known)
  subst duty
  simp [put]

private theorem selectedRearmOwes {s t : RuleRunner.State} {p e key duty}
    (move : RuleRunner.Step Original s p e t) (label : timedEvent e = some (rearmLabel key))
    (known : (fleet s).engine.pending key = some duty) : (fleet t).engine.owed key = some duty := by
  have timedStep : TimedFleet.Step s.fleet p (rearmLabel key) t.fleet := by
    rcases rearmRouting label with rfl | rfl
    · cases move with
      | fleet => exact Audit.originalStep (by assumption)
      | admission =>
        cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first | assumption |
          (cases ‹AdmissionControls.DispatchObservation _ _ _›) | (expose_names; cases mutant)
      | parent =>
        rcases ParentCapacityControls.originalMoves ‹ParentCapacityControls.MoveWith _ _ _ _ _› with actual | ⟨_, obs⟩
        · exact actual
        · cases obs
    · cases move
      cases ‹GapControls.Step _ _ _ _ _›
      assumption
  exact fleetRearmOwes (TimedFleet.projectsFleet timedStep) known

/-- Once a previously refused parent envelope is current again, either the
same parent/child premise becomes stale or Dispatch opens the exact retained
duty. This uses only recurring enabled service for the new real handler. -/
theorem refusedParentEnvelopeProgress (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (dispatch : DispatchService r) (n : Nat) (key : ParentDutyKey) (duty : ParentDuty)
    (sent : (fleet (r.state n)).engine.pending key = some duty)
    (refused : (fleet (r.state n)).engine.refused key = some ())
    (unowed : (fleet (r.state n)).engine.owed key = none) :
    ∃ m ≥ n, (fleet (r.state (m + 1))).engine.owed key = some duty ∨ ¬ key.current (world (r.state m)) := by
  apply Classical.byContradiction
  intro never
  have startMode := bootedParentMode r boot key duty n sent
  have config : (r.state 0).native.limits = some input.limits := by
    obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, initial⟩ := causal.1
    exact initial
  have stored (k : Nat) : (fleet (r.state (n + k))).engine.pending key = some duty ∧
      (fleet (r.state (n + k))).engine.refused key = some () ∧ (fleet (r.state (n + k))).engine.owed key = none := by
    induction k with
    | zero => exact ⟨sent, refused, unowed⟩
    | succ k ih =>
      obtain ⟨pending, refusal, result⟩ := retainedAtStep r (n + k) key duty ih
      exact ⟨pending, refusal, result.resolve_right (fun wrote => never ⟨n + k, by omega, Or.inl wrote⟩)⟩
  have known (m : Nat) (after : n ≤ m) : (fleet (r.state m)).engine.pending key = some duty ∧
      (fleet (r.state m)).engine.refused key = some () ∧ (fleet (r.state m)).engine.owed key = none := by
    obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le after
    exact stored k
  obtain ⟨m, after, owner, chosen⟩ := dispatch.1 (rearmLabel key) trivial n (by
    intro k later
    obtain ⟨m, past, quiet⟩ := nextQuietSample r input.limits k
      (fun i => (r.configurationIsImmutable i).trans config)
    have laterM := Nat.le_trans later past
    have exactRows := known m laterM
    have current : key.current (world (r.state m)) := by
      apply Classical.byContradiction
      exact fun stale => never ⟨m, laterM, Or.inr stale⟩
    obtain ⟨e, t, label, move, priority, _⟩ := exactParentRearmEnabled (r.state m) key duty
      exactRows.1 exactRows.2.2 exactRows.2.1 current quiet (modeFramePersists r n startMode m laterM)
    have pinned : r.policy m = Original := by simp [Runner.policy]
    exact ⟨m, past, e, t, label, pinned.symm ▸ move, pinned.symm ▸ priority⟩)
  change timedEvent (r.event m) = some (rearmLabel key) at chosen
  have move := r.nativeStepAt m (r.event m) rfl (by
    intro a contradiction
    rw [contradiction] at chosen
    cases chosen)
  have pinned : r.policy m = Original := by simp [Runner.policy]
  rw [pinned, owner] at move
  exact never ⟨m, after, Or.inl (selectedRearmOwes move chosen (known m after).1)⟩

/-- Both stored parent envelopes use actual Dispatch service: either the
first answer or the separate same-clock rearm after a stale refusal. -/
theorem submittedParentEnvelopeProgress (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (dispatch : DispatchService r) (n : Nat) (key : ParentDutyKey)
    (duty : ParentDuty) (sent : (fleet (r.state n)).engine.pending key = some duty)
    (unowed : (fleet (r.state n)).engine.owed key = none) :
    ∃ m ≥ n, (fleet (r.state (m + 1))).engine.owed key = some duty ∨ ¬ key.current (world (r.state m)) := by
  cases history : (fleet (r.state n)).engine.refused key with
  | none =>
    obtain ⟨m, later, answered⟩ := parentOutboxProgress r input boot causal dispatch n key duty sent unowed history
    exact ⟨m, later, answered.imp (fun wrote => wrote) (fun stale => stale.2)⟩
  | some result =>
    cases result
    exact refusedParentEnvelopeProgress r input boot causal dispatch n key duty sent history unowed

#print axioms submittedParentEnvelopeProgress

#print axioms refusedParentEnvelopeProgress

end Engine.V7.Contracts.Proofs.R9
