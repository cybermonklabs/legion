import Engine.Proofs.R9ARecovery.ActionHistory
import Engine.Proofs.Outbox.DispositionHistory
import Engine.Proofs.R9.NativeStampFrame
import Engine.Proofs.R9ARecovery.DrainOutcome
import Engine.Proofs.R9ARecovery.InheritedClock
import Engine.Proofs.R9ARecovery.InstallRow

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private def KeepsTransfer (s t : NativeDrain.State) : Prop :=
  ∀ issue addr, (t.rows issue).dispositions addr = (s.rows issue).dispositions addr →
    (t.rows issue).transfers addr = (s.rows issue).transfers addr

private theorem handoverKeepsTransfer (s : NativeDrain.State) (f : TimedFleet.State)
    (issue : Nat) (target : OpaqueModeDrain.Mode) (epoch : Nat) :
    KeepsTransfer s (s.handoverGrants f issue target epoch) := by
  intro i addr _
  simp only [NativeDrain.State.handoverGrants, NativeDrain.State.setRows]
  split <;> rename_i same
  · rw [same]
  · rfl

private theorem afterFleetKeepsTransfer (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : TimedFleet.Event) :
    KeepsTransfer s.drain (s.captureFleet f e g).drain := by
  unfold RuleRunner.NativeState.captureFleet
  split <;> exact fun _ _ _ => rfl

private theorem afterGapKeepsTransfer (s : RuleRunner.NativeState) (f g : TimedFleet.State) (e : GapControls.Event) :
    KeepsTransfer s.drain (s.captureGap f e g).drain := by
  cases limits : s.limits <;> cases e <;>
    simp only [RuleRunner.NativeState.captureGap, limits] <;>
    first | exact (fun _ _ _ => rfl) | exact afterFleetKeepsTransfer _ _ _ _

private theorem afterAttachedKeepsTransfer (s : RuleRunner.NativeState) (f : TimedFleet.State)
    (issue : Nat) (mode : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) :
    KeepsTransfer s.drain (s.afterAttachedMode f issue mode e).drain := by
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · unfold NativeDrain.State.followAttached
    have frame : KeepsTransfer s.drain (s.drain.switchAttachedGrants f issue mode e) := by
      cases e <;> try exact fun _ _ _ => rfl
      case finishSwitch => exact handoverKeepsTransfer _ _ _ _ _
      case abortSwitch =>
        unfold NativeDrain.State.switchAttachedGrants
        cases mode.phase <;> first | exact (fun _ _ _ => rfl) | exact handoverKeepsTransfer _ _ _ _ _
    split <;> exact frame
  · exact fun _ _ _ => rfl

private theorem drainKeepsTransfer {s t : NativeDrain.State} {f g p e}
    (move : NativeDrain.Step s f p e t g) : KeepsTransfer s t := by
  cases move <;> try exact fun _ _ _ => rfl
  case authorizeStartCancellation | cancelStart | cancel | complete =>
    intro i addr _
    simp only [NativeDrain.State.setRows]
    split <;> rename_i same
    all_goals first | rfl | (rw [same] <;> rfl)
  case transfer =>
    expose_names
    intro issue addr unchanged
    by_cases sameIssue : issue = i
    · subst issue
      have different : addr ≠ a := by
        intro same
        subst addr
        rw [openRow.1.2.2.1] at unchanged
        simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put] at unchanged
      simp [NativeDrain.State.setRows, put, different]
    · simp [NativeDrain.State.setRows, sameIssue]
  all_goals exact handoverKeepsTransfer _ _ _ _ _

private theorem stepKeepsTransfer {rules s t p e} (move : RuleRunner.Step rules s p e t) :
    KeepsTransfer s.native.drain t.native.drain := by
  cases move <;> first
  | exact (fun _ _ _ => rfl)
  | exact afterFleetKeepsTransfer _ _ _ _
  | exact afterGapKeepsTransfer _ _ _ _
  | exact afterAttachedKeepsTransfer _ _ _ _ _
  | exact drainKeepsTransfer (by assumption)
  | cases ‹RuleRunner.Ingress› <;> exact (fun _ _ _ => rfl)
  | unfold RuleRunner.NativeState.recordReleaseEnd; split <;> exact (fun _ _ _ => rfl)

/-- A successor pointer cannot predate the disposition that allocated it. -/
theorem undisposedHasNoTransferPointer {rules : Rules} (r : Runner rules) (boot : Boots r)
    (n issue : Nat) (address : NativeDrain.Addr)
    (fresh : ((r.state n).native.drain.rows issue).dispositions address = none) :
    ((r.state n).native.drain.rows issue).transfers address = none := by
  induction n with
  | zero =>
    exact congrArg (fun s : RuleRunner.NativeState => (s.drain.rows issue).transfers address) boot.2.2.2.2.2
  | succ n previous =>
    have before : ((r.state n).native.drain.rows issue).dispositions address = none := by
      cases saved : ((r.state n).native.drain.rows issue).dispositions address with
      | none => rfl
      | some result =>
        have retained := Outbox.nativeDispositionPersists r n issue address result saved (n+1) (by omega)
        rw [fresh] at retained
        cases retained
    cases sender : r.senderEvent n with
    | some action =>
      rw [((r.senderMoveAt n action).mp sender).2.1]
      exact previous before
    | none =>
      have edge := r.valid n
      rw [sender] at edge
      exact (stepKeepsTransfer edge.1 issue address (fresh.trans before.symm)).trans (previous before)

#print axioms undisposedHasNoTransferPointer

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
    have still := Outbox.nativeDispositionPersists r n issue addr result done (n+(k+1)) (by omega)
    cases sender : r.senderEvent (n+k) with
    | some action =>
      rw [← Nat.add_assoc, ((r.senderMoveAt (n+k) action).mp sender).2.1]
      exact previous
    | none =>
      have step := r.valid (n+k)
      rw [sender] at step
      exact (stepKeepsTransfer step.1 issue addr (still.trans stored.symm)).trans previous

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

/-- A transfer is settled at the real compare-and-set for the same fence.
The original write, not the CAS, is the source of the pointer and clock. -/
theorem transferSettlesAtExactConclusion (r : Runner Original) (write install : Nat)
    (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) (deadline : Option Nat)
    (old target : OpaqueModeDrain.Mode) (abort : Bool) {limits : Limits}
    (configured : (r.state write).native.limits = some limits)
    (drained : NativeRecoveryDrainAt r write key stamp (.transferred deadline))
    (later : write < install)
    (concluded : CutoverConclusion r install key.issue
      ((r.state write).native.drain.ledger (timed (r.state write)) key.issue).epoch old target abort)
    (before : ∃ row, (world (r.state install)).dispatch.issues key.issue = some row ∧ row.key key.issue = key) :
    NativeRecoveryTransferInstallAt r write install key stamp := by
  let address := NativeDrain.address stamp
  let fence := ((r.state write).native.drain.ledger (timed (r.state write)) key.issue).epoch
  obtain ⟨_, labelId, label, selected⟩ := drained.1
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, disposition, _, _, owed, record, _, _, pointer, _, saved, same, _, _⟩ :=
    drained.2
  have sameId : labelId = owed := Option.some.inj (selected.symm.trans pointer)
  subst labelId
  change ((r.state (write+1)).native.drain.rows key.issue).dispositions address = some (.transferred deadline) at disposition
  have beforePointer := disposedTransferPointerPersists r (write+1) install key.issue address
    (.transferred deadline) (by omega) disposition
  have afterPointer := disposedTransferPointerPersists r (write+1) (install+1) key.issue address
    (.transferred deadline) (by omega) disposition
  have born := actualTransferRecordsInheritedClock write key.issue owed address label configured record saved
  obtain ⟨savedLater, inherited⟩ :=
    inheritedWorkClockPersists r (write+1) (install+1) key.issue (fence-1) owed (by omega) record saved
  rw [same] at born
  have currentConfig : (r.state install).native.limits = some limits := by
    rw [r.configurationIsImmutable, ← r.configurationIsImmutable write]
    exact configured
  have installed := conclusionReflectsExactRun r install fence key old target abort currentConfig concluded before
  exact ⟨owed, record, old, target, abort, later, concluded, pointer, beforePointer.trans pointer,
    afterPointer.trans pointer, saved, savedLater, inherited.trans born, installed⟩

#print axioms transferSettlesAtExactConclusion

/-- The selected exact native effect handler really writes its typed
disposition. No stale pointer predates a first transfer. -/
theorem nativeDispositionSelectionWrites {rules : Rules} (r : Runner rules) (boot : Boots r)
    (n fence : Nat) (key : EscalationKey) (stamp : OpaqueModeDrain.Effect) (row : Issue)
    (selected : NativeDispositionSelects key.issue fence (NativeDrain.address stamp) stamp
      (r.state n) (r.event n))
    (known : (world (r.state n)).dispatch.issues key.issue = some row)
    (scope : row.key key.issue = key) (epoch : row.modeEpoch = fence) (old : stamp.epoch < fence) :
    ∃ result, NativeRecoveryDrainAt r n key stamp result := by
  obtain ⟨_, liveFence, effect, fresh, label⟩ := selected
  have sameEpoch := epoch.trans liveFence.symm
  have older := liveFence.symm ▸ old
  rcases label with cancel | complete | ⟨id, transfer⟩
  · exact ⟨.cancelled, cancellationWritesExactDrainRecord r n key stamp row cancel known scope
      sameEpoch effect older⟩
  · exact ⟨.completed, completionWritesExactDrainRecord r n key stamp row complete known scope
      sameEpoch effect older⟩
  · exact ⟨_, transferWritesExactDrainRecord r n id key stamp row transfer known scope sameEpoch effect older
      (undisposedHasNoTransferPointer r boot n key.issue (NativeDrain.address stamp) fresh)⟩

#print axioms nativeDispositionSelectionWrites

#print axioms disposedTransferPointerPersists
#print axioms durableDecisionDispositionAtLaterCut

end Engine.V7.Contracts.Proofs.R9ARecovery
