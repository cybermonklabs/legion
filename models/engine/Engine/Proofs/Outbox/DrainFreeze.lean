import Engine.Proofs.Outbox.DrainPhase
import Engine.Proofs.Outbox.WorkReceipts

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private theorem captureWhileDraining {s t : RuleRunner.State} {p event label issue old target limits}
    (step : RuleRunner.Step Original s p event t) (captured : event.capturedFleet = some label)
    (configured : s.native.limits = some limits)
    (draining : (s.native.drain.ledger s.fleet issue).phase = .draining old target) :
    (t.native.drain.rows issue).effects = (s.native.drain.rows issue).effects := by
  obtain ⟨guards, wrote, _⟩ := step.captureEdge (by rw [configured]; rfl) captured
  rw [wrote]
  funext address
  cases found : NativeDrain.captureQueue s.native.drain s.fleet t.fleet label issue address with
  | none => simp [NativeDrain.State.afterFleet, found]
  | some effect =>
    obtain ⟨_, _, row, _, eligible⟩ := guards.2.1 issue address effect found
    change (s.native.drain.ledger s.fleet issue).activeAt row effect at eligible
    have clash := draining.symm.trans eligible.2.1
    cases clash

private theorem attachedFreeze (s : RuleRunner.State) (owner issue : Nat)
    (next : OpaqueModeDrain.State) (e : OpaqueModeDrain.Event) (bound : s.modeIssue = some owner)
    (noExit : ¬ DrainExitLabel s (.mode e) issue) :
    ((s.native.afterAttachedMode s.fleet owner next e).drain.rows issue).effects = (s.native.drain.rows issue).effects := by
  have frame (d : NativeDrain.State) : ((d.followAttached owner next e).rows issue).effects = (d.rows issue).effects := by
    unfold NativeDrain.State.followAttached
    split <;> rfl
  unfold RuleRunner.NativeState.afterAttachedMode
  split
  · rw [frame]
    cases e <;> try rfl
    case finishSwitch generation target =>
      by_cases same : issue = owner
      · subst owner
        exact (noExit (Or.inr (Or.inr ⟨bound, Or.inl ⟨_, _, rfl⟩⟩))).elim
      · simp [NativeDrain.State.switchAttachedGrants, NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same]
    case abortSwitch generation =>
      by_cases same : issue = owner
      · subst owner
        exact (noExit (Or.inr (Or.inr ⟨bound, Or.inr ⟨_, rfl⟩⟩))).elim
      · unfold NativeDrain.State.switchAttachedGrants
        cases next.phase <;> simp [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, same]
  · rfl

private theorem nativeFreeze {s t : NativeDrain.State} {f g p event owner issue}
    (step : NativeDrain.Step s f p event t g) (scope : event.cutoverIssue = some owner)
    (noFinish : ∀ ep mode, event ≠ .finishSwitch issue ep mode) (noAbort : ∀ ep, event ≠ .abortSwitch issue ep) :
    (t.rows issue).effects = (s.rows issue).effects := by
  by_cases same : issue = owner
  · subst owner
    cases step <;> try rfl
    case fleet => cases scope
    case finishSwitch =>
      cases scope
      exact (noFinish _ _ rfl).elim
    case abortSwitch =>
      cases scope
      exact (noAbort _ rfl).elim
    all_goals simp only [NativeDrain.State.setRows, NativeDrain.Rows.dispose]; split <;> first | rfl | (subst issue; rfl)
  · exact congrArg (fun l : NativeDrain.Ledger => l.effects) (R9.nativeCutoverFramesOtherIssue step scope same).1

theorem withoutCaptureFreezesQueue {s t : RuleRunner.State} {p event issue}
    (step : RuleRunner.Step Original s p event t) (uncaptured : event.capturedFleet = none)
    (noExit : ¬ DrainExitLabel s event issue) :
    (t.native.drain.rows issue).effects = (s.native.drain.rows issue).effects := by
  cases step <;> try rfl
  case fleet | admission | parent | acceptReady | recoverReady | eligibility =>
    cases (show some _ = (none : Option TimedFleet.Event) from uncaptured)
  case mode => exact attachedFreeze _ _ _ _ _ (by assumption) noExit
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _›
    case native => cases (show some _ = (none : Option TimedFleet.Event) from uncaptured)
    all_goals
      expose_names
      cases configured : s.native.limits with
      | none => simp [RuleRunner.NativeState.captureGap, configured]
      | some _ => simp [RuleRunner.NativeState.captureGap, RuleRunner.NativeState.afterFleet, configured]
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl
  case drain =>
    exact nativeFreeze (by assumption) (by assumption)
      (fun ep mode tag => noExit (Or.inl ⟨ep, mode, congrArg RuleRunner.Event.drain tag⟩))
      (fun ep tag => noExit (Or.inr (Or.inl ⟨ep, congrArg RuleRunner.Event.drain tag⟩)))

theorem drainQueueStaysFrozen (r : Runner Original) (limits : Limits)
    (configured : ∀ n, (r.state n).native.limits = some limits) (start issue : Nat)
    (draining : ∀ n ≥ start, ∃ old target, ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .draining old target)
    (noExit : ∀ n ≥ start, ¬ DrainExitLabel (r.state n) (r.event n) issue) :
    ∀ n ≥ start, ((r.state n).native.drain.rows issue).effects = ((r.state start).native.drain.rows issue).effects := by
  intro n later
  obtain ⟨steps, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction steps with
  | zero => rfl
  | succ k ih =>
    let j := start+k
    have after : start ≤ j := by dsimp [j]; omega
    cases sender : r.senderEvent j with
    | some a =>
      change ((r.state (j+1)).native.drain.rows issue).effects = _
      rw [((r.senderMoveAt j a).mp sender).2.1]
      exact ih
    | none =>
      have actual := r.valid j
      rw [sender] at actual
      have step : RuleRunner.Step Original (r.state j) (r.owner j) (r.event j) (r.state (j+1)) :=
        by simpa only [Runner.policy, ite_self] using actual.1
      cases captured : (r.event j).capturedFleet with
      | none => exact (withoutCaptureFreezesQueue step captured (noExit j after)).trans ih
      | some label =>
        obtain ⟨_, _, phase⟩ := draining j after
        exact (captureWhileDraining step captured (configured j) phase).trans ih

#print axioms withoutCaptureFreezesQueue
#print axioms drainQueueStaysFrozen

end Engine.V7.Contracts.Proofs.Outbox
