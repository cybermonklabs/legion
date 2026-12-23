import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

def completeAt (s : RuleRunner.State) (i : IssueId) (address : NativeDrain.Addr) : RuleRunner.State :=
  let rows := (s.native.drain.rows i).dispose address .completed
  let d := s.native.drain.setRows i rows
  { s with
    native := { s.native with drain := d }
    gap := s.gap.map fun cursor => { cursor with published := cursor.published + 1 } }

theorem completeAtStep (s : RuleRunner.State) (i : IssueId) (address : NativeDrain.Addr)
    (effect : OpaqueModeDrain.Effect) (stamp : Nat)
    (unattached : s.modeIssue = none) (drain : NativeDrain.InDrain s.native.drain s.fleet i)
    (pending : NativeDrain.Open s.native.drain i address effect)
    (receipt : (s.native.drain.rows i).receipts address = some stamp)
    (prior : stamp < (s.native.drain.ledger s.fleet i).epoch) :
    RuleRunner.Step Original s .dispatch (.drain (.complete i address)) (completeAt s i address) := by
  have edge := NativeDrain.Step.complete _ _ i address effect stamp drain pending receipt prior
  exact .drain s rfl edge (by intro j h; rw [unattached] at h; cases h)
    (Or.inr (Or.inl rfl)) trivial

#print axioms completeAt
#print axioms completeAtStep

end Engine.V7.Contracts.Proofs.R9
