import Engine.DeparturePrefix
import Engine.Proofs.R9.ChoiceHistory

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The configured daemon's actual first turn produces an idle candidate.
The Dispatch handler opens one work obligation with that candidate's
onset, not a timestamp selected by the handler. -/
theorem bootToIdleChoiceOpening (merge : OpaqueMerge.State) :
    ∃ s t, ∃ since, RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) s ∧
      NativeChoice.ready s.fleet ⟨0, 0⟩ ∧ s.native.choice.candidate ⟨0, 0⟩ since ∧
      RuleRunner.Step Original s .dispatch (.openChoice ⟨0, 0⟩ 4) t ∧
      t.native.choice.opened ⟨0, 0⟩ = some 4 ∧
      (world t).dispatch.obligations 4 = some ⟨⟨0, 0⟩, since, since + ({} : Limits).choice 0⟩ := by
  let s := dutyDepartureState merge 8
  let before := dutyDepartureState merge 7
  let key : EscalationKey := ⟨0, 0⟩
  have bootPath (n : Nat) (bound : n ≤ 8) :
      RuleRunner.Path Original (RuleRunner.grantLaunchState merge 0) (dutyDepartureState merge n) := by
    induction n with
    | zero => exact .initial
    | succ n prior => exact .next (prior (by omega)) (dutyDeparturePrefixEdge merge n (by omega)).1
  have idle : NativeChoice.ready s.fleet key := by
    refine ⟨⟨⟨_, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩,
      ?_, ?_, ?_⟩, 3, rfl, rfl⟩
    · intro _ _ accepted; cases accepted
    · intro _ _ pending; cases pending
    · intro duty opened
      cases duty with
      | work id => obtain ⟨row, absent, _⟩ := opened; cases absent
      | refusal id => obtain ⟨row, absent, _⟩ := opened; cases absent
      | parent id => obtain ⟨_, _, ⟨_, absent⟩, _⟩ := opened; cases absent
  obtain ⟨since, candidate⟩ := choiceCaptureRecordsIdleOnset before s key rfl idle (by
    rintro ⟨_, attempt, authority, _⟩
    cases authority)
  let t := { s with
    fleet := NativeChoice.openOwed s.fleet key 4 since (({} : Limits).choice key.issue)
    native := { s.native with choice := s.native.choice.openChoice key 4 } }
  exact ⟨s, t, since, bootPath 8 (by decide), idle, candidate,
    .openChoice s key 4 since {} rfl candidate idle.1 ⟨rfl, rfl⟩ rfl,
    rfl, NativeChoice.openOwedRecordsChoice s.fleet key 4 since (({} : Limits).choice key.issue)⟩

#print axioms bootToIdleChoiceOpening

end Engine.V7.Contracts.Proofs.R9
