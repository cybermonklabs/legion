import Engine.Contracts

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

end Engine.V7.Contracts.Proofs.R9ADelivery
