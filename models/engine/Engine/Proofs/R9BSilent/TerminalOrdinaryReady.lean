import Engine.Proofs.R9BSilent.TerminalOrdinaryProgress
import Engine.Proofs.R9BSilent.SentOrdinaryReady
import Engine.Proofs.R9ARecovery.ExecutionGrantOrigin

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- The terminal ordinary-address service requires no live-start or receipt
callback. Authored execution grants and sent starts settle by their own ticket. -/
theorem terminalOrdinaryDispositionIsSelected (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r)
    (limits : Limits) (config : ∀ k, (r.state k).native.limits = some limits)
    (fence terminal epoch : Nat) (key : EscalationKey) (old target : Mode)
    (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (fenced : Outbox.FenceLabel (r.state fence) (r.event fence) key.issue target)
    (beforeTerminal : fence+1 ≤ terminal)
    (beginPhase : IssueDrainPhase (r.state (fence+1)) key.issue old target)
    (beginEpoch : ((r.state (fence+1)).native.drain.ledger (timed (r.state (fence+1))) key.issue).epoch = epoch)
    (early : ∀ k, fence+1 ≤ k → k ≤ terminal → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) key.issue)
    (admitted : (fleet (r.state terminal)).hasAdmittedSlot key)
    (startQueued : ((r.state (fence+1)).native.drain.rows key.issue).effects addr = some effect)
    (queued : ((r.state terminal).native.drain.rows key.issue).effects addr = some effect)
    (empty : ((r.state (terminal+1)).native.drain.rows key.issue).dispositions addr = none)
    (stale : effect.epoch < epoch)
    (mode : ∀ m ≥ fence+1, (r.state m).keepsMode (timed (r.state m))) :
    ∃ k > terminal, ∃ outcome,
      let ledger := (r.state k).native.drain.ledger (timed (r.state k)) key.issue
      ledger.epoch = epoch ∧ ledger.effects addr = some effect ∧ ledger.dispositions addr = none ∧
      (NativeDispositionSelects key.issue epoch addr effect (r.state k) (r.event k) ∨
        (addr = (.start, effect.id) ∧ r.event k = .drain (.cancelStart key.issue effect.id))) ∧
      ((r.state (k+1)).native.drain.rows key.issue).dispositions addr = some outcome ∧
      (outcome = .completed → ∃ stamp, ((r.state terminal).native.drain.rows key.issue).receipts addr = some stamp) := by
  apply terminalDrainGetsOrdinaryWriter r boot service limits config fence terminal epoch key old target addr effect
    fenced beforeTerminal beginPhase beginEpoch early admitted startQueued queued empty stale mode
  · intro kind noExit
    have label : addr = (.start, addr.2) := Prod.ext kind rfl
    have stays := Outbox.keepsDrainingUntilConclusion r limits (config 0) (fence+1) key.issue epoch old target
      beginPhase beginEpoch noExit
    have ready := sentOrdinaryRowEventuallyCompletable r input boot causal service limits config (fence+1) key.issue addr.2
      old target effect (label ▸ startQueued) (fun m later => (stays m later).1)
    exact label.symm ▸ ready
  · intro kind _
    have label : addr = (.executionGrant, addr.2) := Prod.ext kind rfl
    have present : ((r.state terminal).native.drain.rows key.issue).effects (.executionGrant, addr.2) ≠ none := by
      have stored := label ▸ queued
      rw [stored]
      intro bad
      cases bad
    obtain ⟨k, later, noPending⟩ := R9ARecovery.executionGrantEventuallyClearsPending r input boot causal service limits
      (config 0) terminal key.issue addr.2 present
    exact ⟨k, by omega, fun m after => label.symm ▸ noPending m after⟩

#print axioms terminalOrdinaryDispositionIsSelected

end Engine.V7.Contracts.Proofs.R9BSilent
