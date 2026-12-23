import Engine.Proofs.Outbox.GrantActiveReply

namespace Engine.V7.Contracts.Proofs.Outbox

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

def FenceLabel (s : RuleRunner.State) (event : RuleRunner.Event) (issue : IssueId) (target : Mode) : Prop :=
  event = .drain (.fence issue target) ∨ (s.modeIssue = some issue ∧ event = .mode (.fence target))

private theorem nativeFenceWasActive {s t : NativeDrain.State} {f g p issue target}
    (step : NativeDrain.Step s f p (.fence issue target) t g) :
    ∃ old, (s.ledger f issue).phase = .active old := by
  cases step
  exact ⟨_, by assumption⟩

private theorem attachedFenceWasActive {rules s t p issue target limits}
    (step : RuleRunner.Step rules s p (.mode (.fence target)) t)
    (configured : s.native.limits = some limits) (attached : s.modeIssue = some issue) :
    ∃ old, (s.native.drain.ledger s.fleet issue).phase = .active old := by
  cases step
  expose_names
  have exactIssue := Option.some.inj (bound.symm.trans attached)
  subst issue
  rw [RuleRunner.Rules.permitsAttachedMode, configured] at drain
  exact drain.1

theorem fenceRequiresActive (r : Runner Original) (j issue : Nat) (target : Mode)
    (configured : (r.state j).native.limits = some limits) (label : FenceLabel (r.state j) (r.event j) issue target) :
    ∃ old, ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase = .active old := by
  rcases label with native | ⟨attached, taken⟩
  · exact nativeFenceWasActive (r.nativeStepAt j _ native (by intro _ bad; cases bad)).drainEffect
  · exact attachedFenceWasActive (r.nativeStepAt j _ taken (by intro _ bad; cases bad)) configured attached

private theorem nativeFenceEpoch {s t : NativeDrain.State} {f g p issue target}
    (step : NativeDrain.Step s f p (.fence issue target) t g)
    (row : Issue) (seen : (NativeDrain.world f).dispatch.issues issue = some row) :
    (t.ledger g issue).epoch = row.modeEpoch + 1 := by
  cases step
  expose_names
  have same := Option.some.inj (found.symm.trans seen)
  subst row
  simp [NativeDrain.State.ledger, NativeDrain.State.setControl, put]

private theorem attachedFenceEpoch {rules s t p issue target limits}
    (step : RuleRunner.Step rules s p (.mode (.fence target)) t)
    (configured : s.native.limits = some limits) (attached : s.modeIssue = some issue)
    (row : Issue) (found : (world s).dispatch.issues issue = some row) :
    (t.native.drain.ledger t.fleet issue).epoch = row.modeEpoch + 1 := by
  cases step
  expose_names
  have exactIssue := Option.some.inj (bound.symm.trans attached)
  subst issue
  obtain ⟨before, saved, epoch, _⟩ := observes
  have equal := Option.some.inj (saved.symm.trans found)
  subst before
  cases move
  simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, NativeDrain.mirrorsControl,
    NativeDrain.State.setControl, NativeDrain.State.ledger, OpaqueModeDrain.State.fence, configured, put, epoch]

theorem fenceAdvancesExactEpoch (r : Runner Original) (j issue : Nat) (target : Mode)
    (configured : (r.state j).native.limits = some limits)
    (label : FenceLabel (r.state j) (r.event j) issue target)
    (row : Issue) (found : (world (r.state j)).dispatch.issues issue = some row) :
    ((r.state (j+1)).native.drain.ledger (timed (r.state (j+1))) issue).epoch = row.modeEpoch + 1 := by
  rcases label with native | ⟨attached, taken⟩
  · exact nativeFenceEpoch (r.nativeStepAt j _ native (by intro _ bad; cases bad)).drainEffect row found
  · exact attachedFenceEpoch (r.nativeStepAt j _ taken (by intro _ bad; cases bad)) configured attached row found

private theorem nativeFenceKeepsOldMode {s t : NativeDrain.State} {f g p issue old target}
    (step : NativeDrain.Step s f p (.fence issue target) t g)
    (after : (t.ledger g issue).phase = .draining old target) :
    (s.ledger f issue).phase = .active old := by
  cases step
  expose_names
  simp [NativeDrain.State.ledger, NativeDrain.State.freezeWorkers, NativeDrain.State.setControl, put] at after
  cases after
  exact active

private theorem attachedFenceKeepsOldMode {s t : RuleRunner.State} {p issue old target limits}
    (step : RuleRunner.Step Original s p (.mode (.fence target)) t)
    (configured : s.native.limits = some limits) (attached : s.modeIssue = some issue)
    (after : (t.native.drain.ledger t.fleet issue).phase = .draining old target) :
    (s.native.drain.ledger s.fleet issue).phase = .active old := by
  have aligned := step.attachedControlAgreesAtPhaseEdge configured attached rfl
  cases step
  expose_names
  have exactIssue := Option.some.inj (bound.symm.trans attached)
  subst issue
  cases ‹OpaqueModeDrain.Step _ _ _ _ _›
  expose_names
  simp [RuleRunner.NativeState.afterAttachedMode, NativeDrain.State.followAttached, NativeDrain.mirrorsControl,
    NativeDrain.State.setControl, NativeDrain.State.ledger, NativeDrain.State.freezeWorkers,
    OpaqueModeDrain.State.fence, configured, put] at after
  cases after
  exact aligned.1.trans active

theorem fenceUsesExactOldMode (r : Runner Original) (n issue : Nat) (old target : Mode)
    (configured : (r.state n).native.limits = some limits)
    (label : FenceLabel (r.state n) (r.event n) issue target)
    (after : ((r.state (n+1)).native.drain.ledger (timed (r.state (n+1))) issue).phase = .draining old target) :
    ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase = .active old := by
  rcases label with native | ⟨bound, attached⟩
  · exact nativeFenceKeepsOldMode (r.nativeStepAt n _ native (by intro _ impossible; cases impossible)).drainEffect after
  · have step := r.nativeStepAt n _ attached (by intro _ impossible; cases impossible)
    exact attachedFenceKeepsOldMode (by simpa only [Runner.policy, ite_self] using step) configured bound after

#print axioms fenceUsesExactOldMode

#print axioms fenceRequiresActive
#print axioms fenceAdvancesExactEpoch

private theorem enteredDrainIsFence (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (j issue : Nat)
    (before : ∃ row, (world (r.state j)).dispatch.issues issue = some row)
    (active : ∃ old, ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase = .active old)
    (draining : ∃ old target, ((r.state (j+1)).native.drain.ledger (timed (r.state (j+1))) issue).phase = .draining old target) :
    ∃ old target, FenceLabel (r.state j) (r.event j) issue target ∧
      ((r.state (j+1)).native.drain.ledger (timed (r.state (j+1))) issue).phase = .draining old target ∧
      ∃ row, (world (r.state (j+1))).dispatch.issues issue = some row ∧
        row.modeEpoch = ((r.state (j+1)).native.drain.ledger (timed (r.state (j+1))) issue).epoch := by
  have config : (r.state j).native.limits = some limits := (r.configurationIsImmutable j).trans configured
  rcases Ownership.runPhaseMove r j issue config with ordinary | ⟨old, target, fence, phase, next⟩ | ⟨generation, concluded⟩
  · obtain ⟨old, opens⟩ := before
    obtain ⟨row, found, _⟩ := R9.issueModeEpochNeverBackwards r limits configured j issue old opens (j+1) (Nat.le_succ _)
    have epoch := (ordinary.1 old row opens found).1.symm
    obtain ⟨mode, wasActive⟩ := active
    have kept := R9.composedWindow configured (.start, 0) mode (by intro _ bad; cases bad) wasActive opens found epoch
    obtain ⟨_, _, nowDraining⟩ := draining
    rw [kept.1.1.trans wasActive] at nowDraining
    cases nowDraining
  · exact ⟨old, target, fence, phase, next⟩
  · obtain ⟨mode, result⟩ := Ownership.certifiedConclusionAt r j issue generation config concluded
    obtain ⟨_, _, nowDraining⟩ := draining
    rw [result.installed.1] at nowDraining
    cases nowDraining

theorem drainingIssueStampStaysAligned (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (start i epoch : Nat) (old target : Mode)
    (phase : ((r.state start).native.drain.ledger (timed (r.state start)) i).phase = .draining old target)
    (stamp : ((r.state start).native.drain.ledger (timed (r.state start)) i).epoch = epoch)
    (seen : ∃ row, (world (r.state start)).dispatch.issues i = some row ∧ row.modeEpoch = epoch)
    (noExit : ∀ j ≥ start, ¬ DrainExitLabel (r.state j) (r.event j) i) :
    ∀ j ≥ start, ∃ row, (world (r.state j)).dispatch.issues i = some row ∧ row.modeEpoch = epoch := by
  intro j later
  obtain ⟨steps, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction steps with
  | zero => exact seen
  | succ k ih =>
    let j := start+k
    have after : start ≤ j := by dsimp [j]; omega
    have cfg : (r.state j).native.limits = some limits := (r.configurationIsImmutable j).trans configured
    obtain ⟨before, known, earlierStamp⟩ := ih
    rcases Ownership.runPhaseMove r j i cfg with unchanged | ⟨_, destination, fence, _, _⟩ | ⟨_, ended⟩
    · obtain ⟨fresh, found, _⟩ := R9.issueModeEpochNeverBackwards r limits configured j i before known (j+1) (Nat.le_succ _)
      exact ⟨fresh, found, (unchanged.1 before fresh known found).1.symm.trans earlierStamp⟩
    · obtain ⟨_, impossible⟩ := fenceRequiresActive r j i destination cfg fence
      have still := keepsDrainingUntilConclusion r limits configured start i epoch old target phase stamp noExit j after
      rw [still.1] at impossible
      cases impossible
    · rcases ended with ⟨n, target, label, _⟩ | ⟨n, label, _⟩ | ⟨attached, ⟨n, target, label, _⟩ | ⟨n, label, _⟩⟩
      · exact (noExit j after (Or.inl ⟨n, target, label⟩)).elim
      · exact (noExit j after (Or.inr (Or.inl ⟨n, label⟩))).elim
      · exact (noExit j after (Or.inr (Or.inr ⟨attached, Or.inl ⟨n, target, label⟩⟩))).elim
      · exact (noExit j after (Or.inr (Or.inr ⟨attached, Or.inr ⟨n, label⟩⟩))).elim

/-- Trace a permanent drain back to the exact fence after its most recent
active cut. Both the Dispatch row and the ledger use the fence's epoch. -/
theorem lastFenceBeforePermanentDrain (r : Runner Original) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (start endAt issue : Nat) (ordered : start ≤ endAt)
    (issueFound : ∀ j, start ≤ j → j ≤ endAt → ∃ row, (world (r.state j)).dispatch.issues issue = some row)
    (startedActive : ∃ mode, ((r.state start).native.drain.ledger (timed (r.state start)) issue).phase = .active mode)
    (endsDraining : ∃ old target, ((r.state endAt).native.drain.ledger (timed (r.state endAt)) issue).phase = .draining old target)
    (noLaterExit : ∀ j ≥ endAt, ¬ DrainExitLabel (r.state j) (r.event j) issue) :
    ∃ fence, start ≤ fence ∧ fence < endAt ∧ ∃ old target epoch,
      FenceLabel (r.state fence) (r.event fence) issue target ∧
      (∀ j ≥ fence+1, ¬ DrainExitLabel (r.state j) (r.event j) issue) ∧
      ∀ j ≥ fence+1, ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase = .draining old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) issue).epoch = epoch ∧
        ∃ row, (world (r.state j)).dispatch.issues issue = some row ∧ row.modeEpoch = epoch := by
  have proper : start < endAt := by
    by_cases same : start = endAt
    · subst start
      obtain ⟨_, wasActive⟩ := startedActive
      obtain ⟨_, _, draining⟩ := endsDraining
      rw [wasActive] at draining
      cases draining
    · omega
  rcases lastBefore (fun j => ∃ mode, ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase = .active mode) start endAt with
    never | ⟨fence, lower, earlier, active, last⟩
  · exact (never start (Nat.le_refl _) proper startedActive).elim
  have notActive (j : Nat) (past : fence < j) (beforeEnd : j ≤ endAt) :
      ¬ ∃ mode, ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase = .active mode := by
    intro activeNow
    by_cases same : j = endAt
    · subst j
      obtain ⟨_, wasActive⟩ := activeNow
      obtain ⟨_, _, phase⟩ := endsDraining
      rw [wasActive] at phase
      cases phase
    · exact last j past (by omega) activeNow
  have draining : ∃ old target, ((r.state (fence+1)).native.drain.ledger (timed (r.state (fence+1))) issue).phase = .draining old target := by
    cases phase : ((r.state (fence+1)).native.drain.ledger (timed (r.state (fence+1))) issue).phase with
    | active mode => exact (notActive (fence+1) (by omega) (by omega) ⟨mode, phase⟩).elim
    | draining old target => exact ⟨old, target, rfl⟩
  obtain ⟨old, target, label, firstPhase, row, current, stamp⟩ := enteredDrainIsFence r limits configured fence issue
    (issueFound fence lower (by omega)) active draining
  let epoch := ((r.state (fence+1)).native.drain.ledger (timed (r.state (fence+1))) issue).epoch
  have noExit (j : Nat) (after : fence+1 ≤ j) : ¬ DrainExitLabel (r.state j) (r.event j) issue := by
    intro exit
    by_cases past : endAt ≤ j
    · exact noLaterExit j past exit
    · obtain ⟨generation, concludes⟩ := exitHasInstalledEpoch exit
      have cfg : (r.state j).native.limits = some limits := (r.configurationIsImmutable j).trans configured
      obtain ⟨mode, installed⟩ := Ownership.certifiedConclusionAt r j issue generation cfg concludes
      exact notActive (j+1) (by omega) (by omega) ⟨mode, installed.installed.1⟩
  refine ⟨fence, lower, earlier, old, target, epoch, label, noExit, ?_⟩
  intro j after
  exact ⟨(keepsDrainingUntilConclusion r limits configured (fence+1) issue epoch old target firstPhase rfl noExit j after).1,
    (keepsDrainingUntilConclusion r limits configured (fence+1) issue epoch old target firstPhase rfl noExit j after).2,
    drainingIssueStampStaysAligned r limits configured (fence+1) issue epoch old target firstPhase rfl
      ⟨row, current, stamp⟩ noExit j after⟩

#print axioms drainingIssueStampStaysAligned
#print axioms lastFenceBeforePermanentDrain

end Engine.V7.Contracts.Proofs.Outbox
