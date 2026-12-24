import Engine.Contracts
import Engine.Proofs.Ownership.GrantHandover

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem controlledCannotEnterDrain {s t : NativeDrain.State} {f g : TimedFleet.State}
    {i : Nat} {owner old target : Mode}
    (same : t.control i = s.control i) (active : (s.ledger f i).phase = .active owner)
    (draining : (t.ledger g i).phase = .draining old target) : False := by
  unfold NativeDrain.State.ledger at active draining
  rw [same] at draining
  cases present : s.control i with
  | some c =>
    simp only [present, Option.getD_some] at active draining
    cases active.symm.trans draining
  | none =>
    cases found : (NativeDrain.world g).dispatch.issues i <;> simp [present, found] at draining

private theorem nativeActiveEntersDrain {d d' : NativeDrain.State} {f g : TimedFleet.State} {p e}
    (actual : NativeDrain.Step d f p e d' g) (issue : Nat) (owner old target : Mode)
    (active : (d.ledger f issue).phase = .active owner)
    (draining : (d'.ledger g issue).phase = .draining old target) :
    e = .fence issue target ∧ owner = old ∧ (d'.ledger g issue).epoch = (d.ledger f issue).epoch + 1 := by
  cases actual <;> try exact (controlledCannotEnterDrain rfl active draining).elim
  all_goals
    expose_names
    by_cases exactIssue : issue = i
    · subst issue
      simp [NativeDrain.State.ledger, NativeDrain.State.setControl, NativeDrain.State.handoverGrantsKeepsControl, put] at draining <;>
        first
        | (obtain ⟨sameOld, sameTarget⟩ := draining
           subst old
           subst target
           exact ⟨rfl, (OpaqueModeDrain.Phase.active.inj (active.symm.trans active_1)), by
             simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put, ← epoch]⟩)
        | cases active.symm.trans draining
    · exact (controlledCannotEnterDrain (by simp [NativeDrain.State.setControl,
        NativeDrain.State.handoverGrantsKeepsControl, put, exactIssue] <;> rfl) active draining).elim

private theorem attachedActiveEntersDrain {s t : RuleRunner.State} {p e limits}
    (actual : RuleRunner.Step Original s p (.mode e) t) (configured : s.native.limits = some limits)
    (issue : Nat) (owner old target : Mode)
    (active : (s.native.drain.ledger s.fleet issue).phase = .active owner)
    (draining : (t.native.drain.ledger t.fleet issue).phase = .draining old target) :
    (s.modeIssue = some issue ∧ e = .fence target) ∧ owner = old ∧
      (t.native.drain.ledger t.fleet issue).epoch = (s.native.drain.ledger s.fleet issue).epoch + 1 := by
  by_cases mirror : NativeDrain.mirrorsControl e = true
  · by_cases attachment : s.modeIssue = some issue
    · have agrees := actual.attachedControlAgreesAtPhaseEdge configured attachment mirror
      have beforeMode := agrees.1.symm.trans active
      cases actual
      expose_names
      have same := Option.some.inj (bound.symm.trans attachment)
      subst issue
      have newMode : t.phase = .draining old target := by
        simpa [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached,
          NativeDrain.State.setControl, NativeDrain.State.switchAttachedGrantsKeepsControl,
          NativeDrain.State.ledger, mirror, configured, put] using draining
      cases move <;> try cases mirror <;> try solve | cases newMode | cases beforeMode.symm.trans newMode
      all_goals
        expose_names
        have sameOwner := OpaqueModeDrain.Phase.active.inj (active_1.symm.trans beforeMode)
        have sameDrain := OpaqueModeDrain.Phase.draining.inj newMode
        obtain ⟨rfl, rfl⟩ := sameDrain
        refine ⟨⟨bound, rfl⟩, sameOwner.symm, ?_⟩
        simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached,
          NativeDrain.State.setControl, NativeDrain.State.ledger, NativeDrain.mirrorsControl,
          OpaqueModeDrain.State.fence, configured, put]
        exact agrees.2.1.symm
    · cases actual
      expose_names
      have apart : issue ≠ issue_1 := fun eq => attachment (eq.symm ▸ bound)
      exact (controlledCannotEnterDrain (by
        simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, configured, mirror,
          NativeDrain.State.setControl, NativeDrain.State.switchAttachedGrantsKeepsControl, put, apart]) active draining).elim
  · have excluded : NativeDrain.mirrorsControl e = false := by
      cases h : NativeDrain.mirrorsControl e
      · rfl
      · exact (mirror h).elim
    cases actual
    exact (controlledCannotEnterDrain (by
      simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, configured, excluded,
        NativeDrain.State.switchAttachedGrantsKeepsControl]) active draining).elim

private theorem fleetCaptureKeepsControl (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) :
    (s.captureFleet f e g).drain.control = s.drain.control := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem gapCaptureKeepsControl (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : GapControls.Event) :
    (s.captureGap f e g).drain.control = s.drain.control := by
  cases configured : s.limits <;> cases e <;> simp only [RuleRunner.NativeState.captureGap, configured] <;>
    first | rfl | exact fleetCaptureKeepsControl _ _ _ _

private theorem activeEntersDrainAtEdge {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p e t) (config : s.native.limits = some limits)
    (issue : Nat) (owner old target : Mode)
    (active : (s.native.drain.ledger s.fleet issue).phase = .active owner)
    (draining : (t.native.drain.ledger t.fleet issue).phase = .draining old target) :
    (e = .drain (.fence issue target) ∨ (s.modeIssue = some issue ∧ e = .mode (.fence target))) ∧ owner = old ∧
      (t.native.drain.ledger t.fleet issue).epoch = (s.native.drain.ledger s.fleet issue).epoch + 1 := by
  by_cases route : ∃ event, e = .mode event
  · obtain ⟨event, rfl⟩ := route
    obtain ⟨taken, same, epoch⟩ := attachedActiveEntersDrain step config issue owner old target active draining
    exact ⟨Or.inr ⟨taken.1, congrArg RuleRunner.Event.mode taken.2⟩, same, epoch⟩
  cases step <;> try exact (controlledCannotEnterDrain rfl active draining).elim
  case drain =>
    obtain ⟨taken, same, epoch⟩ := nativeActiveEntersDrain (by assumption) issue owner old target active draining
    exact ⟨Or.inl (congrArg RuleRunner.Event.drain taken), same, epoch⟩
  case mode => exact (route ⟨_, rfl⟩).elim
  case gap =>
    exact (controlledCannotEnterDrain (congrFun (gapCaptureKeepsControl _ _ _ _) issue) active draining).elim
  case ingress =>
    cases ‹RuleRunner.Ingress› <;> exact (controlledCannotEnterDrain rfl active draining).elim
  case releaseEndInput =>
    expose_names
    have same : (s.native.recordReleaseEnd s.fleet.fleet.release episode).drain.control issue =
        s.native.drain.control issue := by
      unfold RuleRunner.NativeState.recordReleaseEnd
      split <;> rfl
    exact (controlledCannotEnterDrain same active draining).elim
  all_goals exact (controlledCannotEnterDrain (congrFun (fleetCaptureKeepsControl _ _ _ _) issue) active draining).elim

theorem activeEntersDrainAt (r : Runner Original) {limits : Limits} (configured : (r.state 0).native.limits = some limits)
    (j issue : Nat) (owner old target : Mode)
    (active : ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase = .active owner)
    (draining : IssueDrainPhase (r.state (j + 1)) issue old target) :
    IssueFenceAt r issue ((r.state j).native.drain.ledger (timed (r.state j)) issue).epoch j old target ∧
      ((r.state (j + 1)).native.drain.ledger (timed (r.state (j + 1))) issue).epoch =
        ((r.state j).native.drain.ledger (timed (r.state j)) issue).epoch + 1 := by
  have valid := r.valid j
  cases sender : r.senderEvent j with
  | some action =>
    rw [((r.senderMoveAt j action).mp sender).2.1] at draining
    unfold IssueDrainPhase at draining
    cases active.symm.trans draining
  | none =>
    rw [sender] at valid
    have actual : RuleRunner.Step Original (r.state j) (r.owner j) (r.event j) (r.state (j + 1)) := by
      simpa only [Runner.policy, ite_self] using valid.1
    obtain ⟨label, rfl, epoch⟩ := activeEntersDrainAtEdge actual ((r.configurationIsImmutable j).trans configured)
      issue owner old target active draining
    exact ⟨⟨active, rfl, label⟩, epoch⟩

#print axioms activeEntersDrainAt

private theorem sameControlKeepsDraining {s t : NativeDrain.State} {f g : TimedFleet.State}
    {i : Nat} {old target : Mode} (same : t.control i = s.control i)
    (phase : (s.ledger f i).phase = .draining old target) :
    (t.ledger g i).phase = .draining old target ∧ (t.ledger g i).epoch = (s.ledger f i).epoch := by
  unfold NativeDrain.State.ledger at phase ⊢
  rw [same]
  cases present : s.control i with
  | none => cases row : (NativeDrain.world f).dispatch.issues i <;> simp [present, row] at phase
  | some c =>
    rw [present, Option.getD_some] at phase
    exact ⟨phase, rfl⟩

private theorem nativeKeepsDraining {s t : NativeDrain.State} {f g : TimedFleet.State} {p event}
    (step : NativeDrain.Step s f p event t g) (issue : Nat) {old target : Mode}
    (phase : (s.ledger f issue).phase = .draining old target)
    (inactive : ((∃ stamp owner, event = .finishSwitch issue stamp owner) ∨ ∃ stamp, event = .abortSwitch issue stamp) →
      ∀ owner, (t.ledger g issue).phase ≠ .active owner) :
    (t.ledger g issue).phase = .draining old target ∧
      (t.ledger g issue).epoch = (s.ledger f issue).epoch := by
  cases step <;> try exact sameControlKeepsDraining rfl phase
  case abortSwitch =>
    expose_names
    by_cases same : issue = i
    · subst issue
      exact (inactive (Or.inr ⟨_, rfl⟩) old_1
        (by simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put])).elim
    · exact sameControlKeepsDraining (by
        simp [NativeDrain.State.setControl, NativeDrain.State.handoverGrantsKeepsControl, put, same]) phase
  all_goals
    expose_names
    by_cases same : issue = i
    · subst issue
      first
      | (have impossible := phase.symm.trans ‹(s.ledger f i).phase = .active _›; cases impossible)
      | exact (inactive (Or.inl ⟨_, _, rfl⟩) target_1
          (by simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put])).elim
      | exact ⟨by simpa [NativeDrain.State.ledger, NativeDrain.State.setControl, put] using phase,
          by simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]⟩
    · exact sameControlKeepsDraining (by
        simp [NativeDrain.State.setControl, NativeDrain.State.handoverGrantsKeepsControl, put, same] <;> rfl) phase

private theorem opaqueKeepsDraining {v s t p e old target}
    (step : OpaqueModeDrain.Step v s p e t) (phase : s.phase = .draining old target)
    (inactive : ((∃ stamp owner, e = .finishSwitch stamp owner) ∨ ∃ stamp, e = .abortSwitch stamp) →
      ∀ owner, t.phase ≠ .active owner) :
    t.phase = .draining old target ∧ t.epoch = s.epoch := by
  cases step <;> try exact ⟨phase, rfl⟩
  case fence => cases phase.symm.trans ‹s.phase = .active _›
  case finishSwitch => exact (inactive (Or.inl ⟨_, _, rfl⟩) _ rfl).elim
  case abortSwitch => exact (inactive (Or.inr ⟨_, rfl⟩) _ rfl).elim

private theorem attachedKeepsDraining {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p (.mode e) t) (configured : s.native.limits = some limits)
    (issue : Nat) {old target : Mode}
    (phase : (s.native.drain.ledger s.fleet issue).phase = .draining old target)
    (inactive : (∃ generation, Ownership.Concludes s (.mode e) issue generation) →
      ∀ owner, (t.native.drain.ledger t.fleet issue).phase ≠ .active owner) :
    (t.native.drain.ledger t.fleet issue).phase = .draining old target ∧
      (t.native.drain.ledger t.fleet issue).epoch = (s.native.drain.ledger s.fleet issue).epoch := by
  by_cases mirror : NativeDrain.mirrorsControl e = true
  · by_cases attach : s.modeIssue = some issue
    · have agrees := step.attachedControlAgreesAtPhaseEdge configured attach mirror
      cases step
      expose_names
      have same := Option.some.inj (bound.symm.trans attach)
      subst issue
      have priorMode := agrees.1.symm.trans phase
      have postPhase : ((∃ stamp owner, e = .finishSwitch stamp owner) ∨ ∃ stamp, e = .abortSwitch stamp) →
          ∀ owner, t.phase ≠ .active owner := by
        intro selected owner after
        have chosen : ∃ generation, Ownership.Concludes s (.mode e) issue_1 generation := by
          rcases selected with ⟨stamp, target, ran⟩ | ⟨stamp, ran⟩
          · exact ⟨stamp, Or.inr (Or.inr ⟨bound, Or.inl ⟨stamp, target, congrArg RuleRunner.Event.mode ran, rfl⟩⟩)⟩
          · exact ⟨stamp + 1, Or.inr (Or.inr ⟨bound, Or.inr ⟨stamp, congrArg RuleRunner.Event.mode ran, rfl⟩⟩)⟩
        apply inactive chosen owner
        simpa [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached,
          NativeDrain.State.setControl, NativeDrain.State.switchAttachedGrantsKeepsControl,
          NativeDrain.State.ledger, mirror, configured, put] using after
      obtain ⟨newPhase, newEpoch⟩ := opaqueKeepsDraining move priorMode postPhase
      constructor
      · simpa [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached,
          NativeDrain.State.setControl, NativeDrain.State.switchAttachedGrantsKeepsControl,
          NativeDrain.State.ledger, mirror, configured, put] using newPhase
      · have observed := newEpoch.trans agrees.2.1.symm
        simpa [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached,
          NativeDrain.State.setControl, NativeDrain.State.switchAttachedGrantsKeepsControl,
          NativeDrain.State.ledger, mirror, configured, put] using observed
    · cases step
      expose_names
      have apart : issue ≠ issue_1 := fun eq => attach (eq.symm ▸ bound)
      exact sameControlKeepsDraining (by
        simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, configured, mirror,
          NativeDrain.State.setControl, NativeDrain.State.switchAttachedGrantsKeepsControl, put, apart]) phase
  · have excluded : NativeDrain.mirrorsControl e = false := by
      cases h : NativeDrain.mirrorsControl e
      · rfl
      · exact (mirror h).elim
    cases step
    exact sameControlKeepsDraining (by
      simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, configured, excluded,
        NativeDrain.State.switchAttachedGrantsKeepsControl]) phase

private theorem edgeKeepsDraining {s t : RuleRunner.State} {p e limits}
    (step : RuleRunner.Step Original s p e t) (config : s.native.limits = some limits)
    (issue : Nat) {old target : Mode}
    (phase : (s.native.drain.ledger s.fleet issue).phase = .draining old target)
    (inactive : (∃ generation, Ownership.Concludes s e issue generation) →
      ∀ owner, (t.native.drain.ledger t.fleet issue).phase ≠ .active owner) :
    (t.native.drain.ledger t.fleet issue).phase = .draining old target ∧
      (t.native.drain.ledger t.fleet issue).epoch = (s.native.drain.ledger s.fleet issue).epoch := by
  by_cases route : ∃ event, e = .mode event
  · obtain ⟨event, rfl⟩ := route
    exact attachedKeepsDraining step config issue phase inactive
  cases step <;> try exact sameControlKeepsDraining rfl phase
  case drain =>
    apply nativeKeepsDraining (by assumption) issue phase
    intro selected
    apply inactive
    rcases selected with ⟨stamp, target, ran⟩ | ⟨stamp, ran⟩
    · exact ⟨stamp, Or.inl ⟨stamp, target, congrArg RuleRunner.Event.drain ran, rfl⟩⟩
    · exact ⟨stamp + 1, Or.inr (Or.inl ⟨stamp, congrArg RuleRunner.Event.drain ran, rfl⟩)⟩
  case mode => exact (route ⟨_, rfl⟩).elim
  case gap => exact sameControlKeepsDraining (congrFun (gapCaptureKeepsControl _ _ _ _) issue) phase
  case ingress => cases ‹RuleRunner.Ingress› <;> exact sameControlKeepsDraining rfl phase
  case releaseEndInput =>
    expose_names
    have same : (s.native.recordReleaseEnd s.fleet.fleet.release episode).drain.control issue =
        s.native.drain.control issue := by
      unfold RuleRunner.NativeState.recordReleaseEnd
      split <;> rfl
    exact sameControlKeepsDraining same phase
  all_goals exact sameControlKeepsDraining (congrFun (fleetCaptureKeepsControl _ _ _ _) issue) phase

private theorem runnerEdgeKeepsDraining (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n issue : Nat) {old target : Mode}
    (phase : IssueDrainPhase (r.state n) issue old target)
    (inactive : (∃ generation, Ownership.Concludes (r.state n) (r.event n) issue generation) →
      ∀ owner, ((r.state (n + 1)).native.drain.ledger (timed (r.state (n + 1))) issue).phase ≠ .active owner) :
    IssueDrainPhase (r.state (n + 1)) issue old target ∧
      ((r.state (n + 1)).native.drain.ledger (timed (r.state (n + 1))) issue).epoch =
        ((r.state n).native.drain.ledger (timed (r.state n)) issue).epoch := by
  have valid := r.valid n
  cases sender : r.senderEvent n with
  | some action =>
    rw [((r.senderMoveAt n action).mp sender).2.1]
    exact ⟨phase, rfl⟩
  | none =>
    rw [sender] at valid
    exact edgeKeepsDraining (by simpa only [Runner.policy, ite_self] using valid.1)
      ((r.configurationIsImmutable n).trans configured) issue phase inactive

/-- A non-active poststate cannot install an owner. The existing drain
therefore keeps its exact owner, target and epoch on this edge. -/
theorem nonactiveEdgeKeepsDraining (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n issue : Nat) {old target : Mode}
    (phase : IssueDrainPhase (r.state n) issue old target)
    (inactive : ∀ owner, ((r.state (n + 1)).native.drain.ledger (timed (r.state (n + 1))) issue).phase ≠ .active owner) :
    IssueDrainPhase (r.state (n + 1)) issue old target ∧
      ((r.state (n + 1)).native.drain.ledger (timed (r.state (n + 1))) issue).epoch =
        ((r.state n).native.drain.ledger (timed (r.state n)) issue).epoch :=
  runnerEdgeKeepsDraining r configured n issue phase (fun _ => inactive)

/-- Before the first exact conclusion the old drain does not change its
generation. A crash or restart may change only the process flag. -/
theorem drainStaysUntilExactConclusion (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (first last issue epoch : Nat) {old target : Mode}
    (ordered : first ≤ last) (phase : IssueDrainPhase (r.state first) issue old target)
    (initialEpoch : ((r.state first).native.drain.ledger (timed (r.state first)) issue).epoch = epoch)
    (noConclusion : ∀ k, first ≤ k → k < last → ∀ generation,
      ¬ Ownership.Concludes (r.state k) (r.event k) issue generation) :
    IssueDrainPhase (r.state last) issue old target ∧
      ((r.state last).native.drain.ledger (timed (r.state last)) issue).epoch = epoch := by
  have stays (offset : Nat) (upper : first + offset ≤ last) :
      IssueDrainPhase (r.state (first + offset)) issue old target ∧
        ((r.state (first + offset)).native.drain.ledger (timed (r.state (first + offset))) issue).epoch = epoch := by
    induction offset with
    | zero => exact ⟨phase, initialEpoch⟩
    | succ offset ih =>
      have previous := ih (by omega)
      have next := runnerEdgeKeepsDraining r configured (first + offset) issue previous.1
        (fun ⟨generation, found⟩ => (noConclusion (first + offset) (by omega) (by omega) generation found).elim)
      exact ⟨next.1, next.2.trans previous.2⟩
  obtain ⟨offset, same⟩ := Nat.exists_eq_add_of_le ordered
  rw [same]
  exact stays offset (by omega)

#print axioms drainStaysUntilExactConclusion

#print axioms nonactiveEdgeKeepsDraining

private theorem nativeFenceInstallsDrain {d d' : NativeDrain.State} {f g : TimedFleet.State} {p issue target owner}
    (step : NativeDrain.Step d f p (.fence issue target) d' g)
    (prior : (d.ledger f issue).phase = .active owner) :
    (d'.ledger g issue).phase = .draining owner target ∧
      (d'.ledger g issue).epoch = (d.ledger f issue).epoch + 1 := by
  cases step
  expose_names
  have same := OpaqueModeDrain.Phase.active.inj (active.symm.trans prior)
  subst owner
  simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put, ← epoch]

private theorem attachedFenceInstallsDrain {rules : Rules} {s t : RuleRunner.State} {p issue target owner limits}
    (step : RuleRunner.Step rules s p (.mode (.fence target)) t)
    (attached : s.modeIssue = some issue) (configured : s.native.limits = some limits)
    (prior : (s.native.drain.ledger s.fleet issue).phase = .active owner) :
    (t.native.drain.ledger t.fleet issue).phase = .draining owner target ∧
      (t.native.drain.ledger t.fleet issue).epoch = (s.native.drain.ledger s.fleet issue).epoch + 1 := by
  have agree := step.attachedControlAgreesAtPhaseEdge configured attached rfl
  have priorMode := agree.1.symm.trans prior
  cases step
  expose_names
  have boundIssue := Option.some.inj (bound.symm.trans attached)
  subst issue
  cases move
  expose_names
  have same := OpaqueModeDrain.Phase.active.inj (active.symm.trans priorMode)
  subst owner
  rw [agree.2.1]
  simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, NativeDrain.mirrorsControl,
    NativeDrain.State.setControl, NativeDrain.State.ledger, OpaqueModeDrain.State.fence, configured, put]

/-- The selected fence opens that issue's actual drain and advances exactly
one epoch, on either the attached or the native control route. -/
theorem fenceStartsAndAdvances (r : Runner Original) {limits : Limits} {issue epoch fence : Nat}
    {owner target : OpaqueModeDrain.Mode}
    (configured : (r.state fence).native.limits = some limits)
    (actual : IssueFenceAt r issue epoch fence owner target) :
    IssueDrainPhase (r.state (fence + 1)) issue owner target ∧
      ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) issue).epoch = epoch + 1 := by
  have stamped := actual.2.1
  subst epoch
  rcases actual.2.2 with edge | ⟨attach, edge⟩
  · exact nativeFenceInstallsDrain (r.nativeStepAt fence _ edge (by intro _ h; cases h)).drainEffect actual.1
  · exact attachedFenceInstallsDrain (r.nativeStepAt fence _ edge (by intro _ h; cases h)) attach configured actual.1

#print axioms fenceStartsAndAdvances

end Engine.V7.Contracts.Proofs.R9ADelivery
