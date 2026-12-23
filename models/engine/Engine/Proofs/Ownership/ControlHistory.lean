import Engine.Proofs.Ownership.GrantHandover

namespace Engine.V7.Contracts.Ownership

open Engine.V6 TimedFleet

private def PreservesAbsenceBack (s t : NativeDrain.State) : Prop :=
  ∀ i, t.control i = none → s.control i = none

private theorem sameControl {s t : NativeDrain.State} (same : t.control = s.control) : PreservesAbsenceBack s t :=
  fun i missing => (congrFun same i).symm.trans missing

private theorem setControlKeeps {s : NativeDrain.State} {i : IssueId} {control : NativeDrain.Control} :
    PreservesAbsenceBack s (s.setControl i control) := by
  intro j missing
  by_cases same : j = i
  · subst j
    change put s.control i (some control) i = none at missing
    simp [put] at missing
  · simpa [NativeDrain.State.setControl, put, same] using missing

private theorem afterFleetControl (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (event : TimedFleet.Event) : (s.captureFleet f event t).drain.control = s.drain.control := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem afterGapControl (s : RuleRunner.NativeState) (f t : TimedFleet.State)
    (event : GapControls.Event) : (s.captureGap f event t).drain.control = s.drain.control := by
  cases config : s.limits <;> simp only [RuleRunner.NativeState.captureGap, config]
  cases event <;> first | rfl | exact afterFleetControl _ _ _ _

private theorem drainKeepsControl {s t : NativeDrain.State} {f g p e}
    (move : NativeDrain.Step s f p e t g) : PreservesAbsenceBack s t := by
  cases move <;> first
  | exact sameControl rfl
  | exact setControlKeeps

private theorem attachedKeepsControl (s : RuleRunner.NativeState) (f : TimedFleet.State) (i : IssueId)
    (mode : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) :
    PreservesAbsenceBack s.drain (s.afterAttachedMode f i mode e).drain := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    split
    · intro j missing
      have old : (s.drain.switchAttachedGrants f i mode e).control j = none :=
        setControlKeeps j missing
      rw [NativeDrain.State.switchAttachedGrantsKeepsControl] at old
      exact old
    · exact sameControl (NativeDrain.State.switchAttachedGrantsKeepsControl _ _ _ _ _)
  · exact sameControl rfl

private theorem stepKeepsControl {rules : Rules} {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step rules s p e t) : PreservesAbsenceBack s.native.drain t.native.drain := by
  cases move <;> try exact sameControl rfl
  case mode => exact attachedKeepsControl _ _ _ _ _
  case gap => exact sameControl (afterGapControl _ _ _ _)
  case ingress => cases ‹RuleRunner.Ingress› <;> exact sameControl rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact sameControl rfl
  case drain => exact drainKeepsControl (by assumption)
  all_goals exact sameControl (afterFleetControl _ _ _ _)

theorem noControlEarlier (r : Runner Original) (i n : Nat)
    (uncontrolled : (r.state n).native.drain.control i = none) :
    ∀ m ≤ n, (r.state m).native.drain.control i = none := by
  induction n with
  | zero =>
    intro m h
    have same : m = 0 := by omega
    simpa [same] using uncontrolled
  | succ k earlier =>
    intro m h
    by_cases equal : m = k+1
    · simpa [equal] using uncontrolled
    · have prior : (r.state k).native.drain.control i = none := by
        cases sender : r.senderEvent k with
        | some a =>
          have same := ((r.senderMoveAt k a).mp sender).2.1
          rwa [same] at uncontrolled
        | none =>
          have edge := r.valid k
          rw [sender] at edge
          exact stepKeepsControl edge.1 i uncontrolled
      exact earlier prior m (by omega)

private theorem nativeConclusionStoresControl {rules : Rules} {s t : RuleRunner.State} {p event i}
    (move : RuleRunner.Step rules s p (.drain event) t)
    (ends : (∃ epoch target, event = .finishSwitch i epoch target) ∨ (∃ epoch, event = .abortSwitch i epoch)) :
    (t.native.drain.control i).isSome = true := by
  rcases ends with ⟨_, _, rfl⟩ | ⟨_, rfl⟩ <;> cases move <;>
    (cases ‹NativeDrain.Step _ _ _ _ _ _›; simp [NativeDrain.State.setControl, put])

private theorem attachedConclusionStoresControl {rules : Rules} {s t : RuleRunner.State} {p event i limits}
    (move : RuleRunner.Step rules s p (.mode event) t) (config : s.native.limits = some limits)
    (attached : s.modeIssue = some i)
    (ends : (∃ epoch target, event = .finishSwitch epoch target) ∨ (∃ epoch, event = .abortSwitch epoch)) :
    (t.native.drain.control i).isSome = true := by
  cases move
  expose_names
  have equal : issue = i := Option.some.inj (bound.symm.trans attached)
  subst issue
  rcases ends with ⟨_, _, rfl⟩ | ⟨_, rfl⟩ <;>
    simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, NativeDrain.mirrorsControl,
      NativeDrain.State.setControl, put, config]

theorem conclusionStoresControl (r : Runner Original) (n issue generation : Nat)
    (config : (r.state n).native.limits = some limits) (endLabel : Concludes (r.state n) (r.event n) issue generation) :
    ((r.state (n+1)).native.drain.control issue).isSome = true := by
  rcases endLabel with ⟨epoch, target, label, _⟩ | ⟨epoch, label, _⟩ |
    ⟨attached, ⟨epoch, target, label, _⟩ | ⟨epoch, label, _⟩⟩
  · exact nativeConclusionStoresControl (r.nativeStepAt n _ label (by intro a bad; cases bad)) (Or.inl ⟨_, _, rfl⟩)
  · exact nativeConclusionStoresControl (r.nativeStepAt n _ label (by intro a bad; cases bad)) (Or.inr ⟨_, rfl⟩)
  · exact attachedConclusionStoresControl (r.nativeStepAt n _ label (by intro a bad; cases bad))
      config attached (Or.inl ⟨_, _, rfl⟩)
  · exact attachedConclusionStoresControl (r.nativeStepAt n _ label (by intro a bad; cases bad))
      config attached (Or.inr ⟨_, rfl⟩)

theorem noControlNoDraining (s : RuleRunner.State) (i : IssueId)
    (absent : s.native.drain.control i = none) (old target : OpaqueModeDrain.Mode) :
    (s.native.drain.ledger s.fleet i).phase ≠ .draining old target := by
  intro draining
  unfold NativeDrain.State.ledger at draining
  rw [absent] at draining
  cases h : (world s).dispatch.issues i <;>
    simp [NativeDrain.world, h] at draining

#print axioms noControlEarlier
#print axioms conclusionStoresControl
#print axioms noControlNoDraining

end Engine.V7.Contracts.Ownership
