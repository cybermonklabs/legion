import Engine.Proofs.R9ADelivery.FirstFence
import Engine.Proofs.Outbox.GrantActiveReply
import Engine.Proofs.Ownership.ControlHistory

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
        NativeDrain.State.handoverGrantsKeepsControl, put, exactIssue]) active draining).elim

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
      rename_i next issue_1 move bound observes drain duties finalPhase
      have same := Option.some.inj (bound.symm.trans attachment)
      subst issue
      have newMode : next.phase = .draining old target := by
        simpa [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached,
          NativeDrain.State.setControl, NativeDrain.State.switchAttachedGrantsKeepsControl,
          NativeDrain.State.ledger, mirror, configured, put] using finalPhase
      cases move <;> try cases mirror <;> try solve | cases newMode | cases beforeMode.symm.trans newMode
      case fence =>
        expose_names
        have sameOwner := OpaqueModeDrain.Phase.active.inj (active_1.symm.trans beforeMode)
        have sameDrain := OpaqueModeDrain.Phase.draining.inj newMode
        obtain ⟨rfl, rfl⟩ := sameDrain
        refine ⟨⟨bound, rfl⟩, sameOwner.symm, ?_⟩
        simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached,
          NativeDrain.State.setControl, NativeDrain.State.ledger, NativeDrain.mirrorsControl,
          OpaqueModeDrain.State.fence, configured, put, agrees.2.1]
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
    Outbox.FenceLabel s e issue target ∧ owner = old ∧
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

private theorem activeEntersDrainAt (r : Runner Original) {limits : Limits} (configured : (r.state 0).native.limits = some limits)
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

private theorem noEarlierExitWhenDraining (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n issue fence : Nat)
    (inactive : ∀ j, fence < j → j ≤ n → ¬ ∃ owner, ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase = .active owner)
    (j : Nat) (lower : fence < j) (upper : j < n) : ¬ Outbox.DrainExitLabel (r.state j) (r.event j) issue := by
  intro exits
  have exactConclusion : ∃ generation, Ownership.Concludes (r.state j) (r.event j) issue generation := by
    rcases exits with ⟨e, t, ran⟩ | ⟨e, ran⟩ | ⟨s, ⟨e, t, ran⟩ | ⟨e, ran⟩⟩
    · exact ⟨e, Or.inl ⟨e, t, ran, rfl⟩⟩
    · exact ⟨e + 1, Or.inr (Or.inl ⟨e, ran, rfl⟩)⟩
    · exact ⟨e, Or.inr (Or.inr ⟨s, Or.inl ⟨e, t, ran, rfl⟩⟩)⟩
    · exact ⟨e + 1, Or.inr (Or.inr ⟨s, Or.inr ⟨e, ran, rfl⟩⟩)⟩
  obtain ⟨generation, label⟩ := exactConclusion
  obtain ⟨owner, actual⟩ := Ownership.certifiedConclusionAt r j issue generation
    ((r.configurationIsImmutable j).trans configured) label
  exact inactive (j + 1) (by omega) (by omega) ⟨owner, actual.installed.1⟩

/-- Every draining cut of a configured booted issue has a real preceding
owner-to-target fence. Its exact generation persists continuously since
that fence; this does not assume that the drain remains forever. -/
theorem initialDrainingCutHasExactFence (r : Runner Original) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n issue : Nat) (old target : Mode)
    (draining : IssueDrainPhase (r.state n) issue old target) :
    ∃ fence epoch, fence < n ∧ IssueFenceAt r issue epoch fence old target ∧
      ∀ j, fence < j → j ≤ n → IssueDrainPhase (r.state j) issue old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) issue).epoch = epoch + 1 := by
  let active := fun j => ∃ owner, ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase = .active owner
  have atBoot : active 0 := by
    obtain ⟨_, _, _, fleetEq⟩ := boot.1
    refine ⟨.a2, ?_⟩
    change ((r.state 0).native.drain.ledger (r.state 0).fleet issue).phase = .active .a2
    rw [boot.2.2.2.2.2, fleetEq]
    rfl
  have proper : 0 < n := by
    by_cases same : n = 0
    · subst n
      obtain ⟨_, a⟩ := atBoot
      cases a.symm.trans draining
    · omega
  rcases Outbox.lastBefore active 0 n with never | ⟨fence, _, earlier, ⟨owner, before⟩, last⟩
  · exact (never 0 (Nat.le_refl _) proper atBoot).elim
  have inactive (j : Nat) (lo : fence < j) (hi : j ≤ n) : ¬ active j := by
    intro actual
    by_cases final : j = n
    · subst j
      obtain ⟨_, phase⟩ := actual
      cases phase.symm.trans draining
    · exact last j lo (by omega) actual
  obtain ⟨priorOld, priorTarget, afterFence⟩ : ∃ o t, IssueDrainPhase (r.state (fence + 1)) issue o t := by
    cases phase : ((r.state (fence + 1)).native.drain.ledger (timed (r.state (fence + 1))) issue).phase with
    | active mode => exact (inactive (fence + 1) (by omega) (by omega) ⟨mode, phase⟩).elim
    | draining o t => exact ⟨o, t, phase⟩
  obtain ⟨exactFence, afterEpoch⟩ := activeEntersDrainAt r configured fence issue owner priorOld priorTarget before afterFence
  have samePhase (j : Nat) (lo : fence < j) (hi : j ≤ n) :=
    Outbox.keepsDrainingThrough r limits configured (fence + 1) issue _ priorOld priorTarget afterFence afterEpoch j lo
      (fun h lower upper => noEarlierExitWhenDraining r configured n issue fence inactive h lower (Nat.lt_of_lt_of_le upper hi))
  have owners := OpaqueModeDrain.Phase.draining.inj ((samePhase n earlier (Nat.le_refl _)).1.symm.trans draining)
  obtain ⟨rfl, rfl⟩ := owners
  exact ⟨fence, _, earlier, exactFence, samePhase⟩

#print axioms initialDrainingCutHasExactFence

end Engine.V7.Contracts.Proofs.R9ADelivery
