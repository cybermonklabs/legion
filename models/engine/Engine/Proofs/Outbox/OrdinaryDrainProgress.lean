import Engine.Proofs.Outbox.DispositionHistory
import Engine.Proofs.Outbox.HeldGrantDrain
import Engine.Proofs.Outbox.DrainProgress
import Engine.Proofs.Outbox.ReceiptEpoch
import Engine.Proofs.R9.DrainEnable

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem selectedWritesDisposition (r : Runner Original) (n i epoch : Nat) (addr : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (selected : NativeDispositionSelects i epoch addr effect (r.state n) (r.event n)) :
    ∃ d, ((r.state (n+1)).native.drain.rows i).dispositions addr = some d := by
  rcases selected.2.2.2.2 with cancels | completes | ⟨id, transfers⟩
  · have step := (r.nativeStepAt n _ cancels (by intro a bad; cases bad)).drainEffect
    cases step
    exact ⟨.cancelled, by simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]⟩
  · have step := (r.nativeStepAt n _ completes (by intro a bad; cases bad)).drainEffect
    cases step
    exact ⟨.completed, by simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]⟩
  · have step := (r.nativeStepAt n _ transfers (by intro a bad; cases bad)).drainEffect
    cases step
    exact ⟨_, by simp [NativeDrain.State.setRows, NativeDrain.Rows.dispose, put]⟩

private theorem nativeDispositionOffer (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : (r.state 0).native.limits = some limits) (n i epoch : Nat) (addr : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (stamped : effect.epoch < epoch)
    (live : NativeDrain.InDrain (r.state n).native.drain (timed (r.state n)) i)
    (generation : ((r.state n).native.drain.ledger (timed (r.state n)) i).epoch = epoch)
    (opened : NativeDrain.Open (r.state n).native.drain i addr effect)
    (noStart : addr.1 = .start → ∀ ticket, (timed (r.state n)).pending addr.2 ticket → ticket.key.issue ≠ i)
    (noGrant : ∀ gen, addr.1 = .admissionGrant gen → ¬ NativeDrain.HeldPendingGrant (timed (r.state n)) i addr.2)
    (quiet : (r.state n).native.pendingInput = none) (keeps : (r.state n).keepsMode (timed (r.state n))) :
    ∃ e t, NativeDispositionSelects i epoch addr effect (r.state n) e ∧
      RuleRunner.Step (r.policy n) (r.state n) .dispatch e t ∧ RuleRunner.NativeUrgency.permits (r.policy n) (r.state n) e := by
  have policy : r.policy n = Original := by simp [Runner.policy]
  rw [policy]
  cases receipt : ((r.state n).native.drain.rows i).receipts addr with
  | some stamp =>
    have same := receiptReadsQueuedEpoch r boot limits config n i addr effect stamp opened.1 receipt
    obtain ⟨t, move, urgency, selected, _⟩ := R9.drainReceiptDispositionEnabled (r.state n) i epoch stamp
      addr effect live opened receipt (same.symm ▸ stamped) generation quiet keeps
    exact ⟨_, t, selected, move, urgency⟩
  | none =>
    obtain ⟨t, move, urgency, selected, _⟩ := R9.drainCancellationEnabled (r.state n) i epoch addr effect
      live ⟨opened, receipt⟩ noStart noGrant generation quiet keeps
    exact ⟨_, t, selected, move, urgency⟩

/-- A fixed old address with no live start or held grant eventually has a
lasting disposition. These exclusions concern exact live rows; a non-start,
non-grant address discharges them directly by constructor disjointness. -/
theorem ordinaryDrainEventuallyDisposes (r : Runner Original) (boot : Boots r) (dispatch : DispatchService r)
    (limits : Limits) (configured : ∀ n, (r.state n).native.limits = some limits) (begin issue epoch : Nat)
    (old target : Mode) (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (address : NativeDrain.address effect = addr) (notMerge : effect.kind ≠ .mergeAuthorization) (stamped : effect.epoch < epoch)
    (phase : ∀ m ≥ begin, ((r.state m).native.drain.ledger (timed (r.state m)) issue).phase = .draining old target)
    (generation : ∀ m ≥ begin, ((r.state m).native.drain.ledger (timed (r.state m)) issue).epoch = epoch)
    (queued : ∀ m ≥ begin, ((r.state m).native.drain.rows issue).effects addr = some effect)
    (noStart : ∀ m ≥ begin, addr.1 = .start → ∀ ticket, (timed (r.state m)).pending addr.2 ticket → ticket.key.issue ≠ issue)
    (noGrant : ∀ m ≥ begin, ∀ gen, addr.1 = .admissionGrant gen → ¬ NativeDrain.HeldPendingGrant (timed (r.state m)) issue addr.2)
    (keeps : ∀ m ≥ begin, (r.state m).keepsMode (timed (r.state m))) :
    ∃ n ≥ begin, ∀ m ≥ n, ∃ result, ((r.state m).native.drain.rows issue).dispositions addr = some result := by
  by_cases done : ∃ n ≥ begin, ∃ d, ((r.state n).native.drain.rows issue).dispositions addr = some d
  · obtain ⟨n, lower, d, saved⟩ := done
    exact ⟨n, lower, fun m later => ⟨d, nativeDispositionPersists r n issue addr d saved m later⟩⟩
  · have service := dispatch.2.2.2.2.2.2.2.2.2.2.2.1 issue epoch addr effect
    obtain ⟨n, after, _, selected⟩ := service begin (by
      intro k lower
      obtain ⟨m, later, quiet, live⟩ := quietLiveIssueRecurs r boot dispatch limits configured k issue
        (fun m past => keeps m (Nat.le_trans lower past))
      have past := Nat.le_trans lower later
      have empty : ((r.state m).native.drain.rows issue).dispositions addr = none := by
        cases saved : ((r.state m).native.drain.rows issue).dispositions addr with
        | none => rfl
        | some d => exact (done ⟨m, past, d, saved⟩).elim
      exact ⟨m, later, nativeDispositionOffer r boot limits (configured 0) m issue epoch addr effect stamped
        ⟨live, old, target, phase m past⟩ (generation m past) ⟨queued m past, address, empty, notMerge⟩
        (noStart m past) (noGrant m past) quiet (keeps m past)⟩)
    obtain ⟨d, saved⟩ := selectedWritesDisposition r n issue epoch addr effect selected
    exact ⟨n+1, Nat.le_trans after (Nat.le_succ n), fun m later =>
      ⟨d, nativeDispositionPersists r (n+1) issue addr d saved m later⟩⟩

#print axioms ordinaryDrainEventuallyDisposes

end Engine.V7.Contracts.Proofs.Outbox
