import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet

private theorem rulesKeepFrozenMarker (s : RuleRunner.State) (issue epoch : Nat)
    (phase : OpaqueModeDrain.Phase) (action : Option (Option OpaqueModeDrain.Mode)) :
    (Original.afterDutyDrain s issue phase epoch action).growingCuts = s.native.dutyDrain.growingCuts := by
  unfold RuleRunner.Rules.afterDutyDrain
  split
  · rfl
  · cases phase with
    | active old => cases old <;> cases action with
      | none => rfl
      | some action => cases action <;> rfl
    | draining old target => cases old <;> cases action with
      | none => rfl
      | some action => cases action <;> rfl

private theorem nativeMarkerFrame {s t : RuleRunner.State} {p event}
    (move : RuleRunner.Step Original s p event t) :
    t.native.dutyDrain.growingCuts = s.native.dutyDrain.growingCuts := by
  cases move <;> try rfl
  case mode =>
    expose_names
    cases e <;> first | rfl | exact rulesKeepFrozenMarker _ _ _ _ _
  case drain =>
    expose_names
    cases e <;> try rfl
    case fence | finishSwitch | abortSwitch => exact rulesKeepFrozenMarker _ _ _ _ _
    case transfer =>
      cases move
      cases identified
      simp [RuleRunner.Rules.afterNativeDutyDrain, NativeDutyDrain.State.inherit] <;> split <;> rfl
    case cancelWorkerReservation owner attempt source successor =>
      cases identified
      change (Original.afterNativeDutyDrain s issue _ (.cancelWorkerReservation issue attempt source successor)).growingCuts = _
      cases successor with
      | none => rfl
      | some id =>
        simp only [RuleRunner.Rules.afterNativeDutyDrain]
        split
        · rfl
        · cases noted : source.nudge <;> simp [NativeDutyDrain.State.seedWorkerNudge, NativeDutyDrain.State.inherit, noted]
  case dutyDrain =>
    expose_names
    cases conclusion : disposition.conclusion <;> simp [NativeDutyDrain.State.record, conclusion]
  case gap =>
    unfold RuleRunner.NativeState.captureGap
    split
    · rfl
    · cases ‹GapControls.Event› <;> rfl
  case ingress => cases ‹RuleRunner.Ingress› <;> rfl
  case releaseEndInput => unfold RuleRunner.NativeState.recordReleaseEnd; split <;> rfl

/-- No original step can select the growing-cut policy. -/
theorem bootedTypedCutIsFrozen (r : Runner Original) (boot : Boots r) (n issue epoch : Nat) :
    (r.state n).native.dutyDrain.growingCuts (issue, epoch) = none := by
  induction n with
  | zero =>
    obtain ⟨_, _, _, _, _, blank⟩ := boot
    rw [blank]
  | succ k prior =>
    cases transport : r.senderEvent k with
    | some a => rwa [((r.senderMoveAt k a).mp transport).2.1]
    | none =>
      have valid := r.valid k
      rw [transport] at valid
      have actual : RuleRunner.Step Original (r.state k) (r.owner k) (r.event k) (r.state (k+1)) :=
        by simpa only [Runner.policy, ite_self] using valid.1
      exact (congrFun (nativeMarkerFrame actual) (issue, epoch)).trans prior

#print axioms bootedTypedCutIsFrozen

end Engine.V7.Contracts.Proofs.R9BSilent
