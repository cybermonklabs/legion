import Engine.Proofs.Outbox.DrainFreeze
import Engine.Proofs.Outbox.GrantActiveReply

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet

private def QueueEpochAt (s : RuleRunner.State) (issue : IssueId) : Prop :=
  ∀ addr effect, (s.native.drain.rows issue).effects addr = some effect →
    NativeDrain.address effect = addr ∧ ∃ row, (world s).dispatch.issues issue = some row ∧ effect.epoch ≤ row.modeEpoch

private theorem handoverRead {s : NativeDrain.State} {f : TimedFleet.State} {issue generation : Nat}
    {mode : OpaqueModeDrain.Mode} {addr : NativeDrain.Addr} {effect : OpaqueModeDrain.Effect}
    (seen : ((s.handoverGrants f issue mode generation).rows issue).effects addr = some effect) :
    (s.rows issue).effects addr = some effect ∨
      (NativeDrain.address effect = addr ∧ effect.epoch = generation) := by
  classical
  obtain ⟨kind, id⟩ := addr
  by_cases installs : kind = .admissionGrant generation ∧ s.canHandoverGrant f issue generation id
  · have exactEffect : (⟨id, .admissionGrant generation, mode, generation⟩ : OpaqueModeDrain.Effect) = effect :=
      Option.some.inj (by simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, installs] using seen)
    rcases installs with ⟨rfl, _⟩
    subst effect
    exact Or.inr ⟨rfl, rfl⟩
  · exact Or.inl (by simpa [NativeDrain.State.handoverGrants, NativeDrain.State.setRows, installs] using seen)

private theorem queuedOnCapture (r : Runner Original) (n issue : Nat) (limits : Limits)
    (config : (r.state n).native.limits = some limits) (step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)))
    {label : TimedFleet.Event} (captured : (r.event n).capturedFleet = some label)
    {addr : NativeDrain.Addr} {effect : OpaqueModeDrain.Effect}
    (seen : ((r.state (n+1)).native.drain.rows issue).effects addr = some effect) :
    ((r.state n).native.drain.rows issue).effects addr = some effect ∨
      (NativeDrain.address effect = addr ∧ ∃ row, (world (r.state (n+1))).dispatch.issues issue = some row ∧
        effect.epoch ≤ row.modeEpoch) := by
  obtain ⟨guard, wrote, _⟩ := step.captureEdge (by rw [config]; rfl) captured
  rw [wrote] at seen
  change (NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n)) (timed (r.state (n+1))) label issue addr).orElse
    (fun _ => ((r.state n).native.drain.rows issue).effects addr) = some effect at seen
  cases found : NativeDrain.captureQueue (r.state n).native.drain (timed (r.state n)) (timed (r.state (n+1))) label issue addr with
  | none => rw [found] at seen; exact Or.inl seen
  | some val =>
    rw [found] at seen
    have same : val = effect := Option.some.inj seen
    subst val
    obtain ⟨address, _, row, before, active⟩ := guard.2.1 issue addr effect found
    obtain ⟨next, after, epoch, _⟩ := guard.1 issue row before
    change ((r.state n).native.drain.ledger (timed (r.state n)) issue).activeAt row effect at active
    exact Or.inr ⟨address, next, after, Nat.le_of_eq (active.2.2.2.1.symm.trans epoch.symm)⟩

private theorem oldQueueEpoch (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue : Nat)
    (before : QueueEpochAt (r.state n) issue) {addr effect}
    (saved : ((r.state n).native.drain.rows issue).effects addr = some effect) :
    NativeDrain.address effect = addr ∧ ∃ row, (world (r.state (n+1))).dispatch.issues issue = some row ∧
      effect.epoch ≤ row.modeEpoch := by
  obtain ⟨address, row, found, bound⟩ := before addr effect saved
  obtain ⟨next, stored, later⟩ := R9.issueModeEpochNeverBackwards r limits configured n issue row found (n+1) (Nat.le_succ n)
  exact ⟨address, next, stored, Nat.le_trans bound later⟩

theorem nativeQueueEpochBound (r : Runner Original) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue : Nat) :
    ∀ addr effect, ((r.state n).native.drain.rows issue).effects addr = some effect →
      NativeDrain.address effect = addr ∧ ∃ row, (world (r.state n)).dispatch.issues issue = some row ∧ effect.epoch ≤ row.modeEpoch := by
  change QueueEpochAt (r.state n) issue
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    intro addr effect impossible
    rw [blank] at impossible
    cases impossible
  | succ n ih =>
    have config : (r.state n).native.limits = some limits := (r.configurationIsImmutable n).trans configured
    intro addr effect seen
    by_cases exits : DrainExitLabel (r.state n) (r.event n) issue
    · obtain ⟨generation, tag⟩ := exitHasInstalledEpoch exits
      obtain ⟨mode, cert⟩ := Ownership.certifiedConclusionAt r n issue generation config tag
      rw [cert.rows] at seen
      rcases handoverRead seen with old | ⟨address, epoch⟩
      · exact oldQueueEpoch r limits configured n issue ih old
      · obtain ⟨row, found, stamp, _⟩ := cert.reflection
        exact ⟨address, row, found, Nat.le_of_eq (epoch.trans stamp.symm)⟩
    · cases sender : r.senderEvent n with
      | some action =>
        rw [((r.senderMoveAt n action).mp sender).2.1] at seen
        exact oldQueueEpoch r limits configured n issue ih seen
      | none =>
        have actual := r.valid n
        rw [sender] at actual
        have step : RuleRunner.Step Original (r.state n) (r.owner n) (r.event n) (r.state (n+1)) :=
          by simpa only [Runner.policy, ite_self] using actual.1
        cases captured : (r.event n).capturedFleet with
        | none =>
          rw [withoutCaptureFreezesQueue step captured exits] at seen
          exact oldQueueEpoch r limits configured n issue ih seen
        | some label =>
          rcases queuedOnCapture r n issue limits config step captured seen with old | new
          · exact oldQueueEpoch r limits configured n issue ih old
          · exact new

#print axioms nativeQueueEpochBound

end Engine.V7.Contracts.Proofs.Outbox
