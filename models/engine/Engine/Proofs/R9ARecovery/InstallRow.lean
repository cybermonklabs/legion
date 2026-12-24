import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

private theorem nativeReflectionKeepsKey (f : TimedFleet.State) (key : EscalationKey) (row : Issue)
    (scope : row.key key.issue = key) (mode : Mode) (epoch : Nat) :
    ∃ installed, (NativeDrain.world (NativeDrain.reflect f key.issue row mode epoch)).dispatch.issues key.issue =
        some installed ∧ installed.key key.issue = key ∧ installed.modeEpoch = epoch ∧
      NativeDrain.issueMode installed = mode := by
  let installed := { row with stepless := decide (mode = Mode.a2), modeEpoch := epoch }
  refine ⟨installed, ?_, scope, rfl, ?_⟩
  · change put (NativeDrain.world f).dispatch.issues key.issue (some installed) key.issue = _
    simp [put]
  · cases mode <;> rfl

private theorem attachedReflectionKeepsKey (f : TimedFleet.State) (key : EscalationKey) (row : Issue)
    (known : (NativeDrain.world f).dispatch.issues key.issue = some row) (scope : row.key key.issue = key)
    (m : OpaqueModeDrain.State) (mode : Mode) (epoch : Nat)
    (active : m.phase = .active mode) (generation : m.epoch = epoch) :
    ∃ installed, (NativeDrain.world (RuleRunner.reflectMode f key.issue m)).dispatch.issues key.issue =
        some installed ∧ installed.key key.issue = key ∧ installed.modeEpoch = epoch ∧
      NativeDrain.issueMode installed = mode := by
  let installed := { row with stepless := RuleRunner.modeIsA2 m, modeEpoch := m.epoch }
  refine ⟨installed, ?_, scope, generation, ?_⟩
  · change put (NativeDrain.world f).dispatch.issues key.issue
      (((NativeDrain.world f).dispatch.issues key.issue).map _) key.issue = some installed
    rw [known]
    simp [put, installed]
  · change (if RuleRunner.modeIsA2 m then Mode.a2 else .a1) = mode
    unfold RuleRunner.modeIsA2
    rw [active]
    cases mode <;> rfl

private theorem nativeCompareAndSetKeepsKey {s t : RuleRunner.State} {p : Part}
    (key : EscalationKey) (row : Issue) (old target : Mode) (epoch : Nat) (abort : Bool)
    (known : (world s).dispatch.issues key.issue = some row) (scope : row.key key.issue = key)
    (phase : IssueDrainPhase s key.issue old target)
    (move : RuleRunner.Step Original s p
      (.drain (if abort then .abortSwitch key.issue epoch else .finishSwitch key.issue epoch target)) t) :
    ∃ installed, (world t).dispatch.issues key.issue = some installed ∧ installed.key key.issue = key ∧
      installed.modeEpoch = (if abort then epoch + 1 else epoch) ∧
      NativeDrain.issueMode installed = (if abort then old else target) := by
  cases abort with
  | false =>
    change RuleRunner.Step Original s p (.drain (.finishSwitch key.issue epoch target)) t at move
    cases move
    cases ‹NativeDrain.Step _ _ _ (.finishSwitch _ _ _) _ _›
    expose_names
    have same := Option.some.inj (known.symm.trans found)
    subst row
    exact nativeReflectionKeepsKey _ key _ scope target epoch
  | true =>
    change RuleRunner.Step Original s p (.drain (.abortSwitch key.issue epoch)) t at move
    cases move
    cases ‹NativeDrain.Step _ _ _ (.abortSwitch _ _) _ _›
    expose_names
    have same := Option.some.inj (known.symm.trans found)
    subst row
    change (_ : OpaqueModeDrain.Phase) = .draining old target at phase
    have sameMode := OpaqueModeDrain.Phase.draining.inj (phase.symm.trans draining)
    rw [sameMode.1]
    exact nativeReflectionKeepsKey _ key _ scope _ (epoch+1)

private theorem attachedCompareAndSetKeepsKey {s t : RuleRunner.State} {p : Part}
    (key : EscalationKey) (row : Issue) (old target : Mode) (epoch : Nat) (abort : Bool)
    (known : (world s).dispatch.issues key.issue = some row) (scope : row.key key.issue = key)
    (phase : s.mode.phase = .draining old target) (bound : s.modeIssue = some key.issue)
    (move : RuleRunner.Step Original s p
      (.mode (if abort then .abortSwitch epoch else .finishSwitch epoch target)) t) :
    ∃ installed, (world t).dispatch.issues key.issue = some installed ∧ installed.key key.issue = key ∧
      installed.modeEpoch = (if abort then epoch + 1 else epoch) ∧
      NativeDrain.issueMode installed = (if abort then old else target) := by
  cases abort with
  | false =>
    change RuleRunner.Step Original s p (.mode (.finishSwitch epoch target)) t at move
    cases move
    expose_names
    have same := Option.some.inj (bound.symm.trans bound_1)
    subst issue
    cases ‹OpaqueModeDrain.Step _ _ _ (.finishSwitch _ _) _›
    expose_names
    exact attachedReflectionKeepsKey _ key row known scope _ target epoch rfl current.symm
  | true =>
    change RuleRunner.Step Original s p (.mode (.abortSwitch epoch)) t at move
    cases move
    expose_names
    have same := Option.some.inj (bound.symm.trans bound_1)
    subst issue
    cases ‹OpaqueModeDrain.Step _ _ _ (.abortSwitch _) _›
    expose_names
    have sameMode := OpaqueModeDrain.Phase.draining.inj (phase.symm.trans draining)
    rw [sameMode.1]
    exact attachedReflectionKeepsKey _ key row known scope _ _ (epoch+1) rfl (congrArg (· + 1) current.symm)

/-- At the selected native or attached compare-and-set, the exact incumbent
run keeps its key and gains the mode and epoch the selected edge installs. -/
theorem conclusionReflectsExactRun (r : Runner Original) (m epoch : Nat) (key : EscalationKey)
    (old target : Mode) (abort : Bool) {limits : Limits} (cfg : (r.state m).native.limits = some limits)
    (concluded : CutoverConclusion r m key.issue epoch old target abort)
    (before : ∃ row, (world (r.state m)).dispatch.issues key.issue = some row ∧ row.key key.issue = key) :
    ∃ installed, (world (r.state (m+1))).dispatch.issues key.issue = some installed ∧
      installed.key key.issue = key ∧ installed.modeEpoch = (if abort then epoch + 1 else epoch) ∧
      NativeDrain.issueMode installed = (if abort then old else target) := by
  obtain ⟨row, known, scope⟩ := before
  obtain ⟨_, route, phase, _⟩ := concluded
  have policy : r.policy m = Original := by simp [Runner.policy]
  rcases route with native | ⟨bound, attached⟩
  · have move := r.nativeStepAt m _ native (by intro action impossible; cases impossible)
    rw [policy] at move
    exact nativeCompareAndSetKeepsKey key row old target epoch abort known scope phase move
  · have move := r.nativeStepAt m _ attached (by intro action impossible; cases impossible)
    rw [policy] at move
    have mirrors : NativeDrain.mirrorsControl (if abort then .abortSwitch epoch else .finishSwitch epoch target) = true := by
      cases abort <;> rfl
    have agrees := move.attachedControlAgreesAtPhaseEdge cfg bound mirrors
    exact attachedCompareAndSetKeepsKey key row old target epoch abort known scope (agrees.1.symm.trans phase) bound move

#print axioms conclusionReflectsExactRun

end Engine.V7.Contracts.Proofs.R9ARecovery
