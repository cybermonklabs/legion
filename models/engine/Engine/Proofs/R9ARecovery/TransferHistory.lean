import Engine.Proofs.R9ARecovery.ActionHistory
import Engine.Proofs.Outbox.DispositionHistory
import Engine.Proofs.R9.NativeStampFrame

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def KeepsTransfer (s t : NativeDrain.State) : Prop :=
  ∀ issue addr result, (s.rows issue).dispositions addr = some result →
    (t.rows issue).transfers addr = (s.rows issue).transfers addr

private theorem handoverKeepsTransfer (s : NativeDrain.State) (f : TimedFleet.State)
    (issue : Nat) (target : OpaqueModeDrain.Mode) (epoch : Nat) :
    KeepsTransfer s (s.handoverGrants f issue target epoch) := by
  intro i addr _ _
  by_cases same : i = issue <;> simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same, put]

private theorem afterFleetKeepsTransfer (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) :
    KeepsTransfer s.drain (s.captureFleet f e g).drain := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> exact fun _ _ _ _ => rfl

private theorem afterGapKeepsTransfer (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : GapControls.Event) :
    KeepsTransfer s.drain (s.captureGap f e g).drain := by
  cases limits : s.limits <;> cases e <;>
    simp only [RuleRunner.NativeState.captureGap, limits] <;>
    first | exact (fun _ _ _ _ => rfl) | exact afterFleetKeepsTransfer _ _ _ _

private theorem afterAttachedKeepsTransfer (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (issue : Nat) (mode : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) :
    KeepsTransfer s.drain (s.afterAttachedMode f issue mode e).drain := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    have frame : KeepsTransfer s.drain (s.drain.switchAttachedGrants f issue mode e) := by
      cases e <;> try exact fun _ _ _ _ => rfl
      case finishSwitch => exact handoverKeepsTransfer _ _ _ _ _
      case abortSwitch =>
        unfold NativeDrain.State.switchAttachedGrants
        cases mode.phase <;> first | exact (fun _ _ _ _ => rfl) | exact handoverKeepsTransfer _ _ _ _ _
    split <;> exact frame
  · exact fun _ _ _ _ => rfl

private theorem drainKeepsTransfer {s t : NativeDrain.State} {f g p e}
    (move : NativeDrain.Step s f p e t g) : KeepsTransfer s t := by
  cases move <;> try exact fun _ _ _ _ => rfl
  case authorizeStartCancellation =>
    intro i addr _ _
    simp [NativeDrain.State.setRows, put]
  case cancelStart =>
    intro i addr _ _
    simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]
  case cancel =>
    intro i addr _ _
    simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]
  case complete =>
    intro i addr _ _
    simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]
  case transfer =>
    expose_names
    intro issue addr result saved
    by_cases sameIssue : issue = i
    · subst issue
      have different : addr ≠ a := by
        intro same
        subst addr
        rw [openRow.1.2.2.1] at saved
        cases saved
      simp [NativeDrain.State.setRows, put, different]
    · simp [NativeDrain.State.setRows, put, sameIssue]
  all_goals exact handoverKeepsTransfer _ _ _ _ _

private theorem stepKeepsTransfer {rules s t p e} (move : RuleRunner.Step rules s p e t) :
    KeepsTransfer s.native.drain t.native.drain := by
  cases move <;> first
  | exact (fun _ _ _ _ => rfl)
  | exact afterFleetKeepsTransfer _ _ _ _
  | exact afterGapKeepsTransfer _ _ _ _
  | exact afterAttachedKeepsTransfer _ _ _ _ _
  | exact drainKeepsTransfer (by assumption)
  | cases ‹RuleRunner.Ingress› <;> exact (fun _ _ _ _ => rfl)
  | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact (fun _ _ _ _ => rfl)

/-- A disposition seals the pointer at the same typed address, including the
absence of a successor when that exact effect was cancelled or completed. -/
theorem disposedTransferPointerPersists {rules : Rules} (r : Runner rules) (n m issue : Nat)
    (addr : NativeDrain.Addr) (result : OpaqueModeDrain.Disposition) (later : n ≤ m)
    (done : ((r.state n).native.drain.rows issue).dispositions addr = some result) :
    ((r.state m).native.drain.rows issue).transfers addr = ((r.state n).native.drain.rows issue).transfers addr := by
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction offset with
  | zero => rfl
  | succ k previous =>
    have stored := Outbox.nativeDispositionPersists r n issue addr result done (n+k) (by omega)
    cases sender : r.senderEvent (n+k) with
    | some action =>
      rw [((r.senderMoveAt (n+k) action).mp sender).2.1]
      exact previous
    | none =>
      have step := r.valid (n+k)
      rw [sender] at step
      exact (stepKeepsTransfer step.1 issue addr result stored).trans previous

/-- Start a new recovery query after the exact recorded disposition if
necessary. Its selected write and, for transfer, its installing CAS remain
historical witnesses rather than a fabricated new handler event. -/
theorem durableDecisionDispositionAtLaterCut (r : Runner Original) (origin write now id : Nat)
    (d : AuthoredDecision) (stamp : OpaqueModeDrain.Effect) (result : OpaqueModeDrain.Disposition)
    (historical : WorkDecisionDrainAt r origin write id d stamp result)
    (installed : NativeRecoverySettledBy r write now d.key stamp result) (later : write+1 ≤ now) :
    WorkDecisionDrainedBy r now id d := by
  have address := historical.2.2.2.1
  have observed := historical.2.2.2.2.2.2.1.2
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, effect, disposition, _⟩ := observed
  change ((r.state (write+1)).native.drain.rows d.key.issue).effects (NativeDrain.address stamp) = some stamp at effect
  change ((r.state (write+1)).native.drain.rows d.key.issue).dispositions (NativeDrain.address stamp) = some result at disposition
  rw [address] at effect disposition
  have authored := authoredDecisionPersists r origin now id (by have := historical.1; omega) d historical.2.1
  exact ⟨origin, write, stamp, result, by omega, historical, installed, authored,
    R9.queuedEffectPersists r (write+1) d.key.issue (.workDecision, id) stamp effect now later,
    Outbox.nativeDispositionPersists r (write+1) d.key.issue (.workDecision, id) result disposition now later,
    disposedTransferPointerPersists r (write+1) now d.key.issue (.workDecision, id) result later disposition⟩

#print axioms disposedTransferPointerPersists
#print axioms durableDecisionDispositionAtLaterCut

end Engine.V7.Contracts.Proofs.R9ARecovery
