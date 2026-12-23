import Engine.Proofs.Outbox.DrainPhase
import Engine.Proofs.Outbox.GrantReceipts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private def KeepsGrantDisposition (s t : NativeDrain.State) (issue id epoch : Nat) : Prop :=
  (t.rows issue).dispositions (.admissionGrant epoch, id) = (s.rows issue).dispositions (.admissionGrant epoch, id)

private theorem afterFleetKeepsGrantDisposition (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (event : TimedFleet.Event) (issue id epoch : Nat) :
    KeepsGrantDisposition s.drain (s.captureFleet f event g).drain issue id epoch := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> rfl

private theorem afterGapKeepsGrantDisposition (s : RuleRunner.NativeState) (f g : TimedFleet.State)
    (event : GapControls.Event) (issue id epoch : Nat) :
    KeepsGrantDisposition s.drain (s.captureGap f event g).drain issue id epoch := by
  cases config : s.limits with
  | none => simp only [RuleRunner.NativeState.captureGap, config]; rfl
  | some _ =>
    cases event <;> simp only [RuleRunner.NativeState.captureGap, config]
    all_goals first | rfl | exact afterFleetKeepsGrantDisposition _ _ _ _ _ _ _

private theorem handoverOtherGrantDisposition (s : NativeDrain.State) (f : TimedFleet.State)
    (owner issue id epoch generation : Nat) (target : OpaqueModeDrain.Mode) (other : issue ≠ owner) :
    KeepsGrantDisposition s (s.handoverGrants f owner target generation) issue id epoch := by
  simp [KeepsGrantDisposition, NativeDrain.State.handoverGrants, NativeDrain.State.setRows, other]

private theorem attachedKeepsGrantDisposition (s : RuleRunner.State) (owner issue id epoch : Nat)
    (next : OpaqueModeDrain.State) (event : OpaqueModeDrain.Event) (attached : s.modeIssue = some owner)
    (noExit : ¬ DrainExitLabel s (.mode event) issue) :
    KeepsGrantDisposition s.native.drain (s.native.afterAttachedMode s.fleet owner next event).drain issue id epoch := by
  have mirrors (d : NativeDrain.State) :
      KeepsGrantDisposition d (d.followAttached owner next event) issue id epoch := by
    unfold NativeDrain.State.followAttached
    split <;> rfl
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · have switched : KeepsGrantDisposition s.native.drain
        (s.native.drain.switchAttachedGrants s.fleet owner next event) issue id epoch := by
      cases event <;> try rfl
      case finishSwitch generation target =>
        by_cases other : issue = owner
        · subst owner
          exact (noExit (Or.inr (Or.inr ⟨attached, Or.inl ⟨generation, target, rfl⟩⟩))).elim
        · exact handoverOtherGrantDisposition _ _ _ _ _ _ _ _ other
      case abortSwitch generation =>
        by_cases other : issue = owner
        · subst owner
          exact (noExit (Or.inr (Or.inr ⟨attached, Or.inr ⟨generation, rfl⟩⟩))).elim
        · unfold NativeDrain.State.switchAttachedGrants
          cases next.phase <;> first | rfl | exact handoverOtherGrantDisposition _ _ _ _ _ _ _ _ other
    exact (mirrors _).trans switched
  · rfl

private theorem sameRowKeepsGrantDisposition {s : NativeDrain.State} {row : NativeDrain.Rows}
    {owner issue id epoch : Nat} (same : row.dispositions (.admissionGrant epoch, id) =
      (s.rows owner).dispositions (.admissionGrant epoch, id)) :
    KeepsGrantDisposition s (s.setRows owner row) issue id epoch := by
  by_cases owns : issue = owner
  · subst issue
    simpa [KeepsGrantDisposition, NativeDrain.State.setRows] using same
  · simp [KeepsGrantDisposition, NativeDrain.State.setRows, owns]

private theorem nativeKeepsHeldDisposition {s t : NativeDrain.State} {f g p event owner issue id epoch}
    (move : NativeDrain.Step s f p event t g) (scope : event.cutoverIssue = some owner)
    (held : NativeDrain.HeldPendingGrant f issue id) (unused : (s.rows issue).receipts (.admissionGrant epoch, id) = none)
    (noFinish : ∀ e target, event ≠ .finishSwitch issue e target) (noAbort : ∀ e, event ≠ .abortSwitch issue e) :
    KeepsGrantDisposition s t issue id epoch := by
  by_cases other : issue = owner
  · subst owner
    cases move <;> try rfl
    case authorizeStartCancellation => exact sameRowKeepsGrantDisposition rfl
    case cancelStart => exact sameRowKeepsGrantDisposition (by simp [NativeDrain.Rows.dispose, put])
    case cancel =>
      expose_names
      have owning := Option.some.inj scope
      subst i
      apply sameRowKeepsGrantDisposition
      by_cases same : (OpaqueModeDrain.Kind.admissionGrant epoch, id) = a
      · subst a
        exact (noHeldGrant epoch rfl held).elim
      · simp [NativeDrain.Rows.dispose, put, same]
    case complete =>
      expose_names
      have owning := Option.some.inj scope
      subst i
      apply sameRowKeepsGrantDisposition
      by_cases same : (OpaqueModeDrain.Kind.admissionGrant epoch, id) = a
      · subst a
        rw [unused] at receipt
        cases receipt
      · simp [NativeDrain.Rows.dispose, put, same]
    case transfer =>
      expose_names
      have owning := Option.some.inj scope
      subst i
      apply sameRowKeepsGrantDisposition
      by_cases same : (OpaqueModeDrain.Kind.admissionGrant epoch, id) = a
      · subst a
        exact (noHeldGrant epoch rfl held).elim
      · simp [NativeDrain.Rows.dispose, put, same]
    case finishSwitch =>
      have owning := Option.some.inj scope
      subst issue
      exact (noFinish _ _ rfl).elim
    case abortSwitch =>
      have owning := Option.some.inj scope
      subst issue
      exact (noAbort _ rfl).elim
  · exact congrArg (fun l : NativeDrain.Ledger => l.dispositions (.admissionGrant epoch, id))
      (R9.nativeCutoverFramesOtherIssue move scope other).1

private theorem heldDispositionStep {s t : RuleRunner.State} {p event issue id epoch}
    (move : RuleRunner.Step Original s p event t) (held : NativeDrain.HeldPendingGrant s.fleet issue id)
    (unused : (s.native.drain.rows issue).receipts (.admissionGrant epoch, id) = none)
    (noExit : ¬ DrainExitLabel s event issue) : KeepsGrantDisposition s.native.drain t.native.drain issue id epoch := by
  cases move <;> try rfl <;> try exact afterFleetKeepsGrantDisposition _ _ _ _ _ _ _
  case gap => exact afterGapKeepsGrantDisposition _ _ _ _ _ _ _
  case mode => exact attachedKeepsGrantDisposition _ _ _ _ _ _ _ (by assumption) noExit
  case drain =>
    exact nativeKeepsHeldDisposition (by assumption) (by assumption) held unused
      (fun e tg eq => noExit (Or.inl ⟨e, tg, congrArg RuleRunner.Event.drain eq⟩))
      (fun e eq => noExit (Or.inr (Or.inl ⟨e, congrArg RuleRunner.Event.drain eq⟩)))
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl
  all_goals exact afterFleetKeepsGrantDisposition _ _ _ _ _ _ _

/-- A held grant's exact address cannot be cancelled or transferred, and an
unanswered grant cannot be completed. Only the same-issue compare-and-set
can dispose its current handover address. -/
theorem heldGrantKeepsDisposition (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue id epoch : Nat)
    (held : NativeDrain.HeldPendingGrant (timed (r.state n)) issue id)
    (waiting : (fleet (r.state n)).grantReplies id = none) (noExit : ¬ DrainExitLabel (r.state n) (r.event n) issue) :
    ((r.state (n+1)).native.drain.rows issue).dispositions (.admissionGrant epoch, id) =
      ((r.state n).native.drain.rows issue).dispositions (.admissionGrant epoch, id) := by
  cases sender : r.senderEvent n with
  | some a => rw [((r.senderMoveAt n a).mp sender).2.1]
  | none =>
    have valid := r.valid n
    rw [sender] at valid
    exact heldDispositionStep (by simpa only [Runner.policy, ite_self] using valid.1) held
      (grantReceiptAbsent r boot limits configured n issue id epoch waiting) noExit

#print axioms heldGrantKeepsDisposition

end Engine.V7.Contracts.Proofs.Outbox
