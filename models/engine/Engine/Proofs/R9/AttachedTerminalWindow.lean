import Engine.Proofs.R9.NativeTerminalWindow
import Engine.Proofs.R9.GrantHandoverFrames

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

private theorem reflectedAt {f : TimedFleet.State} {i : IssueId}
    {x : Issue} (mode : OpaqueModeDrain.State)
    (known : f.fleet.engine.world.dispatch.issues i = some x) :
    (RuleRunner.reflectMode f i mode).fleet.engine.world.dispatch.issues i =
      some { x with modeEpoch := mode.epoch, stepless := RuleRunner.modeIsA2 mode } := by
  let rows := f.fleet.engine.world.dispatch.issues
  change put rows i ((rows i).map _) i = _
  change rows i = some x at known
  simp only [put, eq_self, ite_true, known, Option.map_some]

private theorem reflectedAway (f : TimedFleet.State) (i j : IssueId) (mode : OpaqueModeDrain.State)
    (other : j ≠ i) : (RuleRunner.reflectMode f i mode).fleet.engine.world.dispatch.issues j =
      f.fleet.engine.world.dispatch.issues j := by
  let rows := f.fleet.engine.world.dispatch.issues
  change put rows i ((rows i).map _) j = rows j
  simp [put, other]

private theorem controlAway (s : RuleRunner.NativeState) (f : TimedFleet.State) (i j : IssueId)
    (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) (other : j ≠ i) :
    (s.afterAttachedMode f i mode event).drain.control j = s.drain.control j := by
  unfold RuleRunner.NativeState.afterAttachedMode NativeDrain.State.followAttached
  split
  · split
    · simp [NativeDrain.State.setControl, put, other, NativeDrain.State.switchAttachedGrantsKeepsControl]
    · rw [NativeDrain.State.switchAttachedGrantsKeepsControl]
  · rfl

private theorem attachedDispositionFrame (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (owner issue : IssueId) (address : NativeDrain.Addr) (mode : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event)
    (notGrant : ∀ generation, address.1 ≠ .admissionGrant generation) :
    ((s.afterAttachedMode f owner mode event).drain.rows issue).dispositions address =
      (s.drain.rows issue).dispositions address := by
  unfold RuleRunner.NativeState.afterAttachedMode NativeDrain.State.followAttached
  split
  · split <;> exact switchAttachedKeepsOtherDisposition _ _ _ _ _ _ _ notGrant
  · rfl

private theorem activePhaseAtSameOpaqueEpoch {v s t p e} {old : OpaqueModeDrain.Mode}
    (move : OpaqueModeDrain.Step v s p e t) (active : s.phase = .active old) (epoch : t.epoch = s.epoch) :
    t.phase = s.phase := by
  cases move <;> try rfl
  case fence =>
    have contradiction : s.epoch + 1 = s.epoch := epoch
    omega
  case finishSwitch =>
    expose_names
    have phase := draining
    rw [active] at phase
    cases phase
  case abortSwitch =>
    have contradiction : s.epoch + 1 = s.epoch := epoch
    omega

private theorem opaqueFieldsWithoutPhaseWrite {v s t p e}
    (move : OpaqueModeDrain.Step v s p e t) (plain : NativeDrain.mirrorsControl e = false) :
    t.phase = s.phase ∧ t.epoch = s.epoch := by
  cases move <;> first | exact ⟨rfl, rfl⟩ | contradiction

/-- A configured attached phase edge either advances the issue's epoch or
preserves its already-active window. The native control is copied only from
the coherent opaque pre-state; a stale draining mirror cannot come back. -/
theorem attachedKeepsTerminalWindow {rules : Rules} {s t : RuleRunner.State} {p e owner i limits}
    (step : RuleRunner.Step rules s p (.mode e) t) (configured : s.native.limits = some limits)
    (attachment : s.modeIssue = some owner) (address : NativeDrain.Addr) (mode : OpaqueModeDrain.Mode)
    (notGrant : ∀ generation, address.1 ≠ .admissionGrant generation)
    (active : (s.native.drain.ledger s.fleet i).phase = .active mode)
    {x y : Issue} (known : (world s).dispatch.issues i = some x) (stored : (world t).dispatch.issues i = some y)
    (sameEpoch : y.modeEpoch = x.modeEpoch) :
    SameTerminalWindow s.native.drain t.native.drain s.fleet t.fleet i address ∧
      NativeDrain.issueMode y = NativeDrain.issueMode x := by
  have prior := fun phase => step.attachedControlAgreesAtPhaseEdge configured attachment phase
  have after := fun phase => step.attachedControlAgreesAfterPhaseEdge configured attachment phase
  cases step
  expose_names
  have sameOwner := Option.some.inj (bound.symm.trans attachment)
  subst owner
  have dispositions := attachedDispositionFrame s.native s.fleet issue i address t e notGrant
  by_cases same : i = issue
  · subst i
    obtain ⟨row, found, previousEpoch, previousMode⟩ := observes
    have keyEq := Option.some.inj (found.symm.trans known)
    subst row
    have written := reflectedAt t known
    have updated := Option.some.inj (stored.symm.trans written)
    subst y
    have epoch : t.epoch = s.mode.epoch := by rw [← previousEpoch]; exact sameEpoch
    cases mirrors : NativeDrain.mirrorsControl e with
    | false =>
      have unchanged := opaqueFieldsWithoutPhaseWrite move mirrors
      have modeSame : RuleRunner.modeIsA2 t = RuleRunner.modeIsA2 s.mode := congrArg
        (fun phase => match phase with | .active .a2 => true | _ => false) unchanged.1
      have agree : NativeDrain.issueMode { x with modeEpoch := t.epoch, stepless := RuleRunner.modeIsA2 t } =
          NativeDrain.issueMode x := by simp [NativeDrain.issueMode, modeSame, previousMode]
      refine ⟨ordinaryWindow address known written sameEpoch agree ?_ dispositions, agree⟩
      simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached,
        NativeDrain.State.switchAttachedGrantsKeepsControl, configured, mirrors]
    | true =>
      have old := prior mirrors
      have new := after mirrors
      have activeOpaque : s.mode.phase = .active mode := old.1.symm.trans active
      have phase := activePhaseAtSameOpaqueEpoch move activeOpaque epoch
      have modeSame : RuleRunner.modeIsA2 t = RuleRunner.modeIsA2 s.mode := congrArg
        (fun phase => match phase with | .active .a2 => true | _ => false) phase
      refine ⟨⟨new.1.trans (phase.trans old.1.symm), new.2.1.trans (epoch.trans old.2.1.symm), dispositions⟩, ?_⟩
      simp [NativeDrain.issueMode, modeSame, previousMode]
  · have written := (reflectedAway s.fleet issue i t same).trans known
    have eq := Option.some.inj (stored.symm.trans written)
    subst y
    exact ⟨ordinaryWindow address known written rfl rfl (controlAway s.native s.fleet issue i t e same) dispositions, rfl⟩

#print axioms attachedKeepsTerminalWindow

end Engine.V7.Contracts.Proofs.R9
