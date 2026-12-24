import Engine.Proofs.Ownership.ModePhase
import Engine.Proofs.R9.TerminalLifetime

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

def ActiveStampWindow (s : RuleRunner.State) (issue epoch : Nat) (mode : Mode) : Prop :=
  (s.native.drain.ledger s.fleet issue).phase = .active mode ∧
  (s.native.drain.ledger s.fleet issue).epoch = epoch ∧
  ∃ row, (world s).dispatch.issues issue = some row ∧ row.modeEpoch = epoch ∧ NativeDrain.issueMode row = mode

def StartsExactFence {rules : Rules} (r : Runner rules) (n issue epoch : Nat) (old target : Mode) : Prop :=
  (r.event n = .drain (.fence issue target) ∨
    ((r.state n).modeIssue = some issue ∧ r.event n = .mode (.fence target))) ∧
  ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) issue).phase = .draining old target ∧
  ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) issue).epoch = epoch+1 ∧
  ∃ row, (world (r.state (n+1))).dispatch.issues issue = some row ∧ row.modeEpoch = epoch+1

private theorem opaqueFenceAdvances {v s t p target} (step : OpaqueModeDrain.Step v s p (.fence target) t) :
    ∃ old, s.phase = .active old ∧ t.phase = .draining old target ∧ t.epoch = s.epoch+1 ∧ target ≠ old := by
  cases step
  exact ⟨_, by assumption, rfl, rfl, by assumption⟩

private theorem attachedFenceCoordinates {s t : RuleRunner.State} {p target issue limits} {mode : Mode} {epoch : Nat}
    (step : RuleRunner.Step Original s p (.mode (.fence target)) t) (configured : s.native.limits = some limits)
    (bound : s.modeIssue = some issue)
    (active : (s.native.drain.ledger s.fleet issue).phase = .active mode)
    (stamp : (s.native.drain.ledger s.fleet issue).epoch = epoch) :
    (t.native.drain.ledger t.fleet issue).phase = .draining mode target ∧
    (t.native.drain.ledger t.fleet issue).epoch = epoch+1 := by
  have before := step.attachedControlAgreesAtPhaseEdge configured bound rfl
  have after := step.attachedControlAgreesAfterPhaseEdge configured bound rfl
  have exactFence : ∃ old, s.mode.phase = .active old ∧ t.mode.phase = .draining old target ∧
      t.mode.epoch = s.mode.epoch+1 ∧ target ≠ old := by
    cases step
    exact opaqueFenceAdvances (by assumption)
  obtain ⟨old, was, now, grew, _⟩ := exactFence
  have same : old = mode := OpaqueModeDrain.Phase.active.inj (was.symm.trans (before.1.symm.trans active))
  subst old
  exact ⟨after.1.trans now, after.2.1.trans (grew.trans (congrArg (·+1) (before.2.1.symm.trans stamp)))⟩

private theorem nativeFenceCoordinates {d next : NativeDrain.State} {f g : TimedFleet.State} {p issue target mode epoch}
    (step : NativeDrain.Step d f p (.fence issue target) next g)
    (active : (d.ledger f issue).phase = .active mode) (stamp : (d.ledger f issue).epoch = epoch) :
    (next.ledger g issue).phase = .draining mode target ∧ (next.ledger g issue).epoch = epoch+1 := by
  cases step
  expose_names
  have same : old = mode := OpaqueModeDrain.Phase.active.inj (active_1.symm.trans active)
  subst old
  have generation : x.modeEpoch = epoch := epoch_1.symm.trans stamp
  simp [NativeDrain.State.ledger, NativeDrain.State.setControl, NativeDrain.State.freezeWorkers, put, generation, same]

private theorem actualFenceAdvances (r : Runner Original) (n issue epoch : Nat) (old target : Mode) {limits : Limits}
    (configured : (r.state n).native.limits = some limits)
    (before : ActiveStampWindow (r.state n) issue epoch old)
    (fence : r.event n = .drain (.fence issue target) ∨
      ((r.state n).modeIssue = some issue ∧ r.event n = .mode (.fence target))) :
    ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) issue).phase = .draining old target ∧
    ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) issue).epoch = epoch+1 := by
  have policy : r.policy n = Original := by simp [Runner.policy]
  rcases fence with native | ⟨bound, attached⟩
  · have actual := r.nativeStepAt n _ native (by intro _ impossible; cases impossible)
    rw [policy] at actual
    exact nativeFenceCoordinates actual.drainEffect before.1 before.2.1
  · have actual := r.nativeStepAt n _ attached (by intro _ impossible; cases impossible)
    rw [policy] at actual
    exact attachedFenceCoordinates actual configured bound before.1 before.2.1

private theorem nativeFencePriorPhase {d next : NativeDrain.State} {f g : TimedFleet.State} {p issue target}
    (move : NativeDrain.Step d f p (.fence issue target) next g) :
    ∃ old, (d.ledger f issue).phase = .active old ∧ target ≠ old := by
  cases move
  exact ⟨_, by assumption, by assumption⟩

private theorem attachedFencePriorPhase {rules : Rules} {s t : RuleRunner.State} {p target}
    (move : RuleRunner.Step rules s p (.mode (.fence target)) t) :
    ∃ old, s.mode.phase = .active old ∧ target ≠ old := by
  cases move
  obtain ⟨old, prior, _, _, distinct⟩ := opaqueFenceAdvances (by assumption : OpaqueModeDrain.Step _ _ _ _ _)
  exact ⟨old, prior, distinct⟩

/-- A selected fence starts in an active phase and targets the other mode. -/
theorem selectedFenceRequiresDifferentActive (r : Runner Original) (n issue : Nat) (target : Mode) {limits : Limits}
    (configured : (r.state n).native.limits = some limits)
    (label : r.event n = .drain (.fence issue target) ∨
      ((r.state n).modeIssue = some issue ∧ r.event n = .mode (.fence target))) :
    ∃ old, ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active old ∧ target ≠ old := by
  rcases label with native | ⟨bound, attached⟩
  · exact nativeFencePriorPhase (r.nativeStepAt n _ native (by intro _ impossible; cases impossible)).drainEffect
  · have edge := r.nativeStepAt n _ attached (by intro _ impossible; cases impossible)
    have agreement := (edge.attachedControlAgreesAtPhaseEdge configured bound rfl).1
    obtain ⟨old, active, distinct⟩ := attachedFencePriorPhase edge
    exact ⟨old, agreement.trans active, distinct⟩

#print axioms selectedFenceRequiresDifferentActive

theorem selectedFenceRequiresActive (r : Runner Original) (n issue : Nat) (target : Mode) {limits : Limits}
    (configured : (r.state n).native.limits = some limits)
    (label : r.event n = .drain (.fence issue target) ∨
      ((r.state n).modeIssue = some issue ∧ r.event n = .mode (.fence target))) :
    ∃ old, ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active old := by
  obtain ⟨old, active, _⟩ := selectedFenceRequiresDifferentActive r n issue target configured label
  exact ⟨old, active⟩

#print axioms selectedFenceRequiresActive

private theorem nativeExitPriorPhase {d next : NativeDrain.State} {f g : TimedFleet.State} {p event issue}
    (move : NativeDrain.Step d f p event next g)
    (exit : (∃ epoch target, event = .finishSwitch issue epoch target) ∨ (∃ epoch, event = .abortSwitch issue epoch)) :
    ∃ old target, (d.ledger f issue).phase = .draining old target := by
  rcases exit with ⟨epoch, target, rfl⟩ | ⟨epoch, rfl⟩ <;> cases move <;> exact ⟨_, _, by assumption⟩

private theorem attachedExitPriorPhase {rules : Rules} {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step rules s p (.mode event) t)
    (exit : (∃ epoch target, event = .finishSwitch epoch target) ∨ (∃ epoch, event = .abortSwitch epoch)) :
    ∃ old target, s.mode.phase = .draining old target := by
  rcases exit with ⟨epoch, target, rfl⟩ | ⟨epoch, rfl⟩ <;> cases move <;>
    cases ‹OpaqueModeDrain.Step _ _ _ _ _› <;> exact ⟨_, _, by assumption⟩

private theorem exitRequiresDraining (r : Runner Original) (n issue generation : Nat) {limits : Limits}
    (configured : (r.state n).native.limits = some limits)
    (exit : Ownership.Concludes (r.state n) (r.event n) issue generation) :
    ∃ old target, IssueDrainPhase (r.state n) issue old target := by
  rcases exit with ⟨epoch, target, label, _⟩ | ⟨epoch, label, _⟩ | ⟨bound, ⟨epoch, target, label, _⟩ | ⟨epoch, label, _⟩⟩
  · have edge := (r.nativeStepAt n _ label (by intro _ impossible; cases impossible)).drainEffect
    exact nativeExitPriorPhase edge (Or.inl ⟨epoch, target, rfl⟩)
  · have edge := (r.nativeStepAt n _ label (by intro _ impossible; cases impossible)).drainEffect
    exact nativeExitPriorPhase edge (Or.inr ⟨epoch, rfl⟩)
  · have edge := r.nativeStepAt n _ label (by intro _ impossible; cases impossible)
    have phase := (edge.attachedControlAgreesAtPhaseEdge configured bound rfl).1
    obtain ⟨a, b, draining⟩ := attachedExitPriorPhase edge (Or.inl ⟨epoch, target, rfl⟩)
    exact ⟨a, b, phase.trans draining⟩
  · have edge := r.nativeStepAt n _ label (by intro _ impossible; cases impossible)
    have phase := (edge.attachedControlAgreesAtPhaseEdge configured bound rfl).1
    obtain ⟨a, b, draining⟩ := attachedExitPriorPhase edge (Or.inr ⟨epoch, rfl⟩)
    exact ⟨a, b, phase.trans draining⟩

theorem earliestAtMost (P : Nat → Prop) (lower upper : Nat)
    (hit : ∃ j, lower ≤ j ∧ j ≤ upper ∧ P j) :
    ∃ j, lower ≤ j ∧ j ≤ upper ∧ P j ∧ ∀ k, lower ≤ k → k < j → ¬ P k := by
  induction upper with
  | zero =>
    obtain ⟨j, lower, upper, found⟩ := hit
    exact ⟨j, lower, upper, found, fun k _ before _ => by omega⟩
  | succ upper previous =>
    by_cases old : ∃ j, lower ≤ j ∧ j ≤ upper ∧ P j
    · obtain ⟨j, later, earlier, happened, first⟩ := previous old
      exact ⟨j, later, Nat.le_succ_of_le earlier, happened, first⟩
    · obtain ⟨j, later, byNow, happened⟩ := hit
      exact ⟨j, later, byNow, happened, fun k after before found => old ⟨k, after, by omega, found⟩⟩

/-- The first departure from this authoring window is the actual fence
on this issue. A different issue's mode change, crash, or observation
cannot stand in for the writer that bumped this issue's epoch. -/
theorem activeWindowPersistsOrFirstFence (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue epoch : Nat) (mode : Mode)
    (initial : ActiveStampWindow (r.state n) issue epoch mode) :
    (∀ m ≥ n, ActiveStampWindow (r.state m) issue epoch mode) ∨
    ∃ write ≥ n, ∃ target, StartsExactFence r write issue epoch mode target ∧
      ∀ m, n ≤ m → m ≤ write → ActiveStampWindow (r.state m) issue epoch mode := by
  by_cases miss : ∃ m ≥ n, ¬ ActiveStampWindow (r.state m) issue epoch mode
  · obtain ⟨endBy, later, missed⟩ := miss
    obtain ⟨first, after, _, absent, minimal⟩ := earliestAtMost
      (fun j => ¬ ActiveStampWindow (r.state j) issue epoch mode) n endBy ⟨endBy, later, Nat.le_refl _, missed⟩
    have strict : n < first := by
      by_cases same : n = first
      · exact (absent (same ▸ initial)).elim
      · omega
    let write := first-1
    have arrives : write+1 = first := by omega
    have window (m : Nat) (later : n ≤ m) (earlier : m ≤ write) : ActiveStampWindow (r.state m) issue epoch mode :=
      Classical.byContradiction (minimal m later (by omega))
    have before := window write (by omega) (Nat.le_refl _)
    have cfg := (r.configurationIsImmutable write).trans configured
    rcases Ownership.runPhaseMove r write issue cfg with stable | ⟨old, target, fence, _, row, found, rowEpoch⟩ | ⟨generation, exit⟩
    · obtain ⟨active, nativeEpoch, x, known, xEpoch, xMode⟩ := before
      obtain ⟨y, stored, _⟩ := R9.issueModeEpochNeverBackwards r limits configured write issue x known (write+1) (by omega)
      obtain ⟨same, stepless⟩ := stable.1 x y known stored
      have phase := R9.composedWindow configured (.personAsk, 0) mode (by intro _ impossible; cases impossible)
        active known stored same.symm
      have kept : ActiveStampWindow (r.state (write+1)) issue epoch mode :=
        ⟨phase.1.1.trans active, phase.1.2.1.trans nativeEpoch, y, stored, same.symm.trans xEpoch, phase.2.trans xMode⟩
      exact (absent (arrives ▸ kept)).elim
    · obtain ⟨phase, stamp⟩ := actualFenceAdvances r write issue epoch mode target cfg before fence
      exact Or.inr ⟨write, by omega, target, ⟨fence, phase, stamp, row, found, rowEpoch.trans stamp⟩, window⟩
    · obtain ⟨old, target, draining⟩ := exitRequiresDraining r write issue generation cfg exit
      have active := before.1
      change ((r.state write).native.drain.ledger (timed (r.state write)) issue).phase = .active mode at active
      rw [draining] at active
      cases active
  · exact Or.inl (fun m later => Classical.byContradiction (fun bad => miss ⟨m, later, bad⟩))

#print axioms activeWindowPersistsOrFirstFence
#print axioms earliestAtMost

/-- While the original active stamp is still visible, no ordinary drain
handler can replace the disposition field at that address. -/
theorem activeWindowKeepsDisposition (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (start finish issue epoch : Nat) (mode : Mode)
    (address : NativeDrain.Addr) (ordinary : ∀ gen, address.1 ≠ .admissionGrant gen)
    (later : start ≤ finish) (window : ∀ n, start ≤ n → n ≤ finish → ActiveStampWindow (r.state n) issue epoch mode) :
    ((r.state finish).native.drain.rows issue).dispositions address =
      ((r.state start).native.drain.rows issue).dispositions address := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  revert window
  induction k with
  | zero => intro _; rfl
  | succ k previous =>
    intro window
    let n := start+k
    have before : n ≤ start+(k+1) := by dsimp [n]; omega
    obtain ⟨active, _, x, known, xEpoch, _⟩ := window n (by dsimp [n]; omega) before
    obtain ⟨_, _, y, stored, yEpoch, _⟩ := window (n+1) (by dsimp [n]; omega) (by dsimp [n]; omega)
    have after := (R9.composedWindow configured address mode ordinary active known stored (yEpoch.trans xEpoch.symm)).1.2.2
    exact after.trans (previous fun m later earlier => window m later (by omega))

#print axioms activeWindowKeepsDisposition

end Engine.V7.Contracts.Proofs.R9ARecovery
