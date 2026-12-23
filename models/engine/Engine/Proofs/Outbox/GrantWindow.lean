import Engine.Proofs.Outbox.GrantStamp
import Engine.Proofs.Outbox.GrantDispositionFrame
import Engine.Proofs.Ownership.ModePhase

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem noOwnershipConclusion {s : RuleRunner.State} {event : RuleRunner.Event} {issue : IssueId}
    (noExit : ¬ DrainExitLabel s event issue) : ∀ generation, ¬ Ownership.Concludes s event issue generation := by
  intro generation actual
  apply noExit
  rcases actual with ⟨ep, target, tag, _⟩ | ⟨ep, tag, _⟩ | ⟨attached, ⟨ep, target, tag, _⟩ | ⟨ep, tag, _⟩⟩
  · exact Or.inl ⟨ep, target, tag⟩
  · exact Or.inr (Or.inl ⟨ep, tag⟩)
  · exact Or.inr (Or.inr ⟨attached, Or.inl ⟨ep, target, tag⟩⟩)
  · exact Or.inr (Or.inr ⟨attached, Or.inr ⟨ep, tag⟩⟩)

private theorem heldReadsIssue {s : RuleRunner.State} {issue id : Nat}
    (held : NativeDrain.HeldPendingGrant s.fleet issue id) :
    (fleet s).grantReplies id = none ∧ ∃ row, (world s).dispatch.issues issue = some row := by
  obtain ⟨_, _, _, _, _, _, pending, row, found, _⟩ := held
  exact ⟨pending, row, found⟩

private theorem activeAfterNoExitWasActive (r : Runner Original) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (m n issue : Nat) (ordered : m ≤ n)
    (noExit : ∀ j, m ≤ j → j < n → ¬ DrainExitLabel (r.state j) (r.event j) issue)
    (activeLater : ∃ mode, ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active mode) :
    ∃ mode, ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .active mode := by
  cases now : ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase with
  | active mode => exact ⟨mode, rfl⟩
  | draining old target =>
    have stayed := keepsDrainingThrough r limits config m issue _ old target now rfl n ordered noExit
    obtain ⟨_, contradictionPhase⟩ := activeLater
    rw [contradictionPhase] at stayed
    cases stayed.1

private theorem preserveActiveGrantStep (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n issue id epoch : Nat) (mode : Mode)
    (held : NativeDrain.HeldPendingGrant (timed (r.state n)) issue id)
    (noExit : ¬ DrainExitLabel (r.state n) (r.event n) issue)
    (activeNext : ∃ next, ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) issue).phase = .active next)
    (row next : Issue) (found : (world (r.state n)).dispatch.issues issue = some row)
    (stored : (world (r.state (n+1))).dispatch.issues issue = some next)
    (before : WorkWindowAt (r.state n) issue (.admissionGrant epoch, id) row ⟨id, .admissionGrant epoch, mode, epoch⟩) :
    WorkWindowAt (r.state (n+1)) issue (.admissionGrant epoch, id) next ⟨id, .admissionGrant epoch, mode, epoch⟩ := by
  have cfg : (r.state n).native.limits = some limits := (r.configurationIsImmutable n).trans config
  obtain ⟨_, now⟩ := activeNext
  have stamps := Ownership.activeStampStepWithoutConclusion r n issue row next cfg found stored now
    (noOwnershipConclusion noExit)
  obtain ⟨window, sameMode⟩ := R9.composedWindow config (.start, 0) mode
    (by intro _ impossible; cases impossible) before.active found stored stamps.1.symm
  have disposal := heldGrantKeepsDisposition r boot limits config n issue id epoch held (heldReadsIssue held).1 noExit
  exact ⟨R9.queuedEffectPersists r n issue _ _ before.queued (n+1) (Nat.le_succ n),
    window.1.trans before.active, window.2.1.trans before.epoch, stamps.1.symm.trans before.rowEpoch,
    sameMode.trans before.mode, disposal.trans before.undisposed⟩

/-- A still-held grant's installed generation is unchanged through any
active interval with no intervening conclusion. Process crashes alone do
not discard the stamp, and ordinary dispositions cannot consume it. -/
theorem grantWindowThroughActive (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (start n issue id epoch : Nat) (mode : Mode)
    (ordered : start ≤ n) (row : Issue) (first : (world (r.state start)).dispatch.issues issue = some row)
    (installed : WorkWindowAt (r.state start) issue (.admissionGrant epoch, id) row ⟨id, .admissionGrant epoch, mode, epoch⟩)
    (held : ∀ j, start ≤ j → j ≤ n → NativeDrain.HeldPendingGrant (timed (r.state j)) issue id)
    (noExit : ∀ j, start ≤ j → j < n → ¬ DrainExitLabel (r.state j) (r.event j) issue)
    (active : ∃ currentMode, ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active currentMode) :
    ∃ current, (world (r.state n)).dispatch.issues issue = some current ∧
      WorkWindowAt (r.state n) issue (.admissionGrant epoch, id) current ⟨id, .admissionGrant epoch, mode, epoch⟩ := by
  obtain ⟨steps, rfl⟩ := Nat.exists_eq_add_of_le ordered
  clear ordered
  revert held noExit active
  induction steps with
  | zero => intro _ _ _; exact ⟨row, first, installed⟩
  | succ k ih =>
    intro held noExit active
    have activeBefore := activeAfterNoExitWasActive r limits config (start+k) (start+(k+1)) issue
      (by omega) (fun j lo hi => noExit j (by omega) hi) active
    obtain ⟨previous, found, window⟩ := ih (fun j lo hi => held j lo (by omega))
      (fun j lo hi => noExit j lo (by omega)) activeBefore
    have heldNow := held (start+k) (by omega) (by omega)
    obtain ⟨current, seen⟩ := (heldReadsIssue (held (start+(k+1)) (by omega) (by omega))).2
    exact ⟨current, seen, preserveActiveGrantStep r boot limits config (start+k) issue id epoch mode heldNow
      (noExit _ (by omega) (by omega)) active previous current found seen window⟩

#print axioms grantWindowThroughActive

end Engine.V7.Contracts.Proofs.Outbox
