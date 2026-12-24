import Engine.Proofs.R9BDrain.TerminalSettlement
import Engine.Proofs.R9BSilent.TerminalOrdinaryReady
import Engine.Proofs.R9BSilent.DrainFenceOrigin
import Engine.Proofs.R9A.ReceiptProgress

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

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

/-- The native queue is frozen for the bounded interval ending at the first
break, not merely for hypothetical infinite drains. -/
theorem drainQueueStaysFrozenThrough (r : Runner Original) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits) (start last issue : Nat) (old target : Mode)
    (drains : ∀ k, start ≤ k → k < last → IssueDrainPhase (r.state k) issue old target)
    (noExit : ∀ k, start ≤ k → k < last → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) issue)
    (bounded : start ≤ last) :
    ((r.state last).native.drain.rows issue).effects = ((r.state start).native.drain.rows issue).effects := by
  obtain ⟨steps, rfl⟩ := Nat.exists_eq_add_of_le bounded
  have frame (d : Nat) (fits : d ≤ steps) :
      ((r.state (start+d)).native.drain.rows issue).effects = ((r.state start).native.drain.rows issue).effects := by
    induction d with
    | zero => rfl
    | succ d ih =>
      let j := start+d
      have lower : start ≤ j := by dsimp [j]; omega
      have upper : j < start+steps := by dsimp [j]; omega
      have earlier := ih (by omega)
      cases sender : r.senderEvent j with
      | some action =>
        change ((r.state (j+1)).native.drain.rows issue).effects = _
        rw [((r.senderMoveAt j action).mp sender).2.1]
        exact earlier
      | none =>
        have actual := r.valid j
        rw [sender] at actual
        have step : RuleRunner.Step Original (r.state j) (r.owner j) (r.event j) (r.state (j+1)) :=
          by simpa only [Runner.policy, ite_self] using actual.1
        cases captured : (r.event j).capturedFleet with
        | none => exact (Outbox.withoutCaptureFreezesQueue step captured (noExit j lower upper)).trans earlier
        | some label => exact (captureWhileDraining step captured (config j) (drains j lower upper)).trans earlier
  exact frame steps (Nat.le_refl _)

private theorem fenceKeepsEffects (r : Runner Original) (fence issue : Nat) (target : Mode)
    (fenced : IssueFenceEvent r issue fence target) :
    ((r.state (fence+1)).native.drain.rows issue).effects = ((r.state fence).native.drain.rows issue).effects := by
  rcases fenced with tag | ⟨bound, tag⟩
  · have actual := r.nativeStepAt fence _ tag (by intro _ bad; cases bad)
    have move : RuleRunner.Step Original (r.state fence) (r.owner fence) (.drain (.fence issue target)) (r.state (fence+1)) :=
      by simpa only [Runner.policy, ite_self] using actual
    exact Outbox.withoutCaptureFreezesQueue move rfl (by simp [Outbox.DrainExitLabel])
  · have actual := r.nativeStepAt fence _ tag (by intro _ bad; cases bad)
    have move : RuleRunner.Step Original (r.state fence) (r.owner fence) (.mode (.fence target)) (r.state (fence+1)) :=
      by simpa only [Runner.policy, ite_self] using actual
    exact Outbox.withoutCaptureFreezesQueue move rfl (by simp [Outbox.DrainExitLabel])

private theorem terminalDoesNotConclude {s t : RuleRunner.State} {p e key}
    (edge : TerminalStepAt s t p e key) : ¬ Outbox.DrainExitLabel s e key.issue := by
  rintro (⟨_, _, rfl⟩ | ⟨_, rfl⟩ | ⟨_, (⟨_, _, rfl⟩ | ⟨_, rfl⟩)⟩) <;> exact edge.2.2.1 rfl

private theorem terminalDoesNotWrite {s t : RuleRunner.State} {p e key}
    (edge : TerminalStepAt s t p e key) (epoch : Nat) (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (writer : NativeDispositionSelects key.issue epoch addr effect s e ∨
      (addr = (.start, effect.id) ∧ e = .drain (.cancelStart key.issue effect.id))) : False := by
  rcases writer with ⟨_, _, _, _, picked⟩ | ⟨_, rfl⟩
  · rcases picked with rfl | rfl | ⟨_, rfl⟩ <;> exact edge.2.2.1 rfl
  · exact edge.2.2.1 rfl

/-- Every address open at the real terminal edge is settled by its own later
writer in that exact draining generation. -/
theorem terminalDrainWritesAfterLoss (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits)
    (m epoch : Nat) (key : EscalationKey) (old target : Mode)
    (admitted : (fleet (r.state m)).hasAdmittedSlot key)
    (phase : IssueDrainPhase (r.state m) key.issue old target)
    (generation : ((r.state m).native.drain.ledger (timed (r.state m)) key.issue).epoch = epoch)
    (terminal : TerminalStepAt (r.state m) (r.state (m+1)) (r.owner m) (r.event m) key)
    (addr : NativeDrain.Addr) (effect : OpaqueModeDrain.Effect)
    (queued : ((r.state m).native.drain.rows key.issue).effects addr = some effect)
    (empty : ((r.state m).native.drain.rows key.issue).dispositions addr = none) :
    ∃ k > m, ∃ disposition,
      let ledger := (r.state k).native.drain.ledger (timed (r.state k)) key.issue
      ledger.epoch = epoch ∧ ledger.effects addr = some effect ∧ ledger.dispositions addr = none ∧
      (NativeDispositionSelects key.issue epoch addr effect (r.state k) (r.event k) ∨
        (addr = (.start, effect.id) ∧ r.event k = .drain (.cancelStart key.issue effect.id))) ∧
      ((r.state (k+1)).native.drain.rows key.issue).dispositions addr = some disposition ∧
      (disposition = .completed → ∃ stamp, ((r.state m).native.drain.rows key.issue).receipts addr = some stamp) := by
  obtain ⟨fence, before, retiring, fenced, window, prior⟩ :=
    R9BSilent.bootedDrainHasExactFenceOrigin r boot limits config m key.issue old target phase
  have begin := window (fence+1) (Nat.lt_succ_self _) (by omega)
  have exactEpoch := (window m before (Nat.le_refl _)).2.symm.trans generation
  obtain ⟨firstRow, firstSeen, _⟩ := Outbox.drainingUsesDispatchEpoch r boot limits (config 0)
    (fence+1) key.issue (retiring+1) ⟨⟨old, target, begin.1⟩, begin.2⟩
  have mode (k : Nat) (after : fence+1 ≤ k) : (r.state k).keepsMode (timed (r.state k)) := by
    obtain ⟨row, found, _⟩ := Outbox.issueRunEpochAdvances r (fence+1) key.issue firstRow firstSeen k after
    exact R9A.existingIssueKeepsMode r boot k key.issue row found
  have noExit := terminalDoesNotConclude terminal
  have early : ∀ k, fence+1 ≤ k → k ≤ m → ¬ Outbox.DrainExitLabel (r.state k) (r.event k) key.issue := by
    intro k after before label
    by_cases same : k = m
    · subst k
      exact noExit label
    · exact prior k (by omega) (by omega) label
  have initially := drainQueueStaysFrozenThrough r limits config (fence+1) m key.issue old target
    (fun k lower upper => (window k (by omega) (by omega)).1)
    (fun k lower upper => early k lower (by omega)) (by omega)
  have beginQueue : ((r.state (fence+1)).native.drain.rows key.issue).effects addr = some effect := by
    rw [← initially]
    exact queued
  have fenceQueue : ((r.state fence).native.drain.rows key.issue).effects addr = some effect := by
    rw [← fenceKeepsEffects r fence key.issue target fenced.2.2]
    exact beginQueue
  obtain ⟨_, row, stored, bound⟩ := Outbox.nativeQueueEpochBound r boot limits (config 0) fence key.issue addr effect fenceQueue
  have rowEpoch := Outbox.fenceAdvancesExactEpoch r fence key.issue target (config fence) fenced.2.2 row stored
  have stale : effect.epoch < epoch := by omega
  have remainsOpen : ((r.state (m+1)).native.drain.rows key.issue).dispositions addr = none := by
    cases after : ((r.state (m+1)).native.drain.rows key.issue).dispositions addr with
    | none => rfl
    | some outcome =>
      exact (terminalDoesNotWrite terminal epoch addr effect
        (R9BSilent.firstOrdinaryDispositionNamesWriter r m key.issue epoch addr effect outcome
          ⟨old, target, phase⟩ generation queued noExit empty after)).elim
  exact R9BSilent.terminalOrdinaryDispositionIsSelected r input boot causal service limits config fence m epoch key
    old target addr effect fenced.2.2 (by omega) begin.1 (begin.2.trans exactEpoch) early admitted
    beginQueue queued remainsOpen stale mode

#print axioms drainQueueStaysFrozenThrough
#print axioms terminalDrainWritesAfterLoss

end Engine.V7.Contracts.Proofs.R9BDrain
