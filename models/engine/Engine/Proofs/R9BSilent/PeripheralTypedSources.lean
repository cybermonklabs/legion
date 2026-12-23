import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open NativeDutyDrain (Debt Disposition)

private theorem recordMatchesFrozenSource {s : NativeDutyDrain.State} {f : TimedFleet.State}
    {issue epoch duty} {debt : Debt} {record : Disposition}
    (frozen : s.cut f issue .a2 epoch duty = some debt)
    (source : NativeDutyDrain.source f duty = some debt)
    (allowed : NativeDutyDrain.CanRecord s f issue .a2 epoch duty record) : record.debt = debt := by
  cases allowed with
  | handled _ found _ => exact Option.some.inj (found.symm.trans frozen)
  | cancelled _ found _ => exact Option.some.inj (found.symm.trans frozen)
  | carry _ _ _ eligible _ => exact Option.some.inj ((NativeDutyDrain.eligibleSource eligible).1.symm.trans source)

/-- A frozen refusal source with its original clock is either carried or
actually handled; it does not need a live reader during the drain. -/
theorem exactRefusalDispositionAvailable (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch : Nat) (id : RefusalAddress) (debt : Debt)
    (frozen : s.cut f issue .a2 epoch (.refusal id) = some debt)
    (source : NativeDutyDrain.source f (.refusal id) = some debt)
    (belongs : debt.key.issue = issue) (active : f.current debt.key) :
    (∃ record, NativeDutyDrain.CanRecord s f issue .a2 epoch (.refusal id) record) ∧
      ∀ record, NativeDutyDrain.CanRecord s f issue .a2 epoch (.refusal id) record → record.debt = debt := by
  refine ⟨?_, fun _ => recordMatchesFrozenSource frozen source⟩
  cases reply : f.refusalDecisions id with
  | some d =>
    exact ⟨_, .handled debt frozen (show f.refusalDecisions id ≠ none from fun absent => by
      rw [reply] at absent
      cases absent)⟩
  | none =>
    have opened : NativeDuties.Open f debt.key (.refusal id) := by
      change (f.refusalDuties id).map _ = some debt at source
      cases saved : f.refusalDuties id with
      | none => rw [saved] at source; cases source
      | some d =>
        rw [saved] at source
        have exactDebt : (⟨d.key, 0, d.nextBy, none⟩ : Debt) = debt := Option.some.inj source
        exact ⟨d, saved, congrArg Debt.key exactDebt, reply⟩
    exact ⟨_, .carry debt debt frozen (NativeDutyDrain.eligibleOfSource source belongs active opened)
      ⟨rfl, rfl, rfl, fun _ same => same⟩⟩

/-- A captured parent duty stays eligible for a carry until its exact
parent operation is handled or Dispatch cancels the obsolete child choice. -/
theorem exactParentDispositionAvailable (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch : Nat) (id : ParentDutyKey) (debt : Debt)
    (frozen : s.cut f issue .a2 epoch (.parent id) = some debt)
    (source : NativeDutyDrain.source f (.parent id) = some debt)
    (belongs : debt.key.issue = issue) (active : f.current debt.key)
    (state : id.current (NativeDuties.world f) ∨ f.fleet.engine.decisions id ≠ none ∨
      f.fleet.engine.cancelledChoices id ≠ none) :
    (∃ record, NativeDutyDrain.CanRecord s f issue .a2 epoch (.parent id) record) ∧
      ∀ record, NativeDutyDrain.CanRecord s f issue .a2 epoch (.parent id) record → record.debt = debt := by
  refine ⟨?_, fun _ => recordMatchesFrozenSource frozen source⟩
  by_cases handled : f.fleet.engine.decisions id ≠ none
  · exact ⟨_, .handled debt frozen handled⟩
  by_cases cancelled : f.fleet.engine.cancelledChoices id ≠ none
  · exact ⟨_, .cancelled debt frozen (Or.inr cancelled)⟩
  have current := state.resolve_right (fun ended => ended.elim handled cancelled)
  have opened : NativeDuties.Open f debt.key (.parent id) := by
    change (f.fleet.engine.owed id).map _ = some debt at source
    cases saved : f.fleet.engine.owed id with
    | none => rw [saved] at source; cases source
    | some d =>
      rw [saved] at source
      have exactDebt : (⟨id.parent, d.owedSince, d.deadline, none⟩ : Debt) = debt := Option.some.inj source
      exact ⟨congrArg Debt.key exactDebt, current, ⟨d, saved⟩,
        Classical.byContradiction handled, Classical.byContradiction cancelled⟩
  exact ⟨_, .carry debt debt frozen (NativeDutyDrain.eligibleOfSource source belongs active opened)
    ⟨rfl, rfl, rfl, fun _ same => same⟩⟩

#print axioms exactRefusalDispositionAvailable
#print axioms exactParentDispositionAvailable

end Engine.V7.Contracts.Proofs.R9BSilent
