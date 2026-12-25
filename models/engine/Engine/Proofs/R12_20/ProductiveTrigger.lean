import Engine.Proofs.R12_20.ProductiveDefs

/-! # Facts the tail supplies to the productive-holder trigger and outcomes -/

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet

theorem tailOccupied (m : OpaqueMerge.State) (faulty : Bool) (c p : Nat) :
    (fleet (tailState m faulty c p)).occupied = [holderSlot, parentSlot] := rfl

theorem tailCapacity (m : OpaqueMerge.State) (faulty : Bool) (c p : Nat) :
    (fleet (tailState m faulty c p)).engine.capacity = 2 := rfl

theorem tailRelease (m : OpaqueMerge.State) (faulty : Bool) (c p : Nat) :
    (fleet (tailState m faulty c p)).release = .ready 0 := rfl

theorem tailNow (m : OpaqueMerge.State) (faulty : Bool) (c p : Nat) :
    c + 1 ≤ (timed (tailState m faulty c p)).now := by
  show c + 1 ≤ nowAt c p
  unfold nowAt
  split <;> omega

/-- Cycle `c` commits H's decision for its own obligation `owed c` on the
edge from position 2 to position 3. -/
theorem tailDecides (m : OpaqueMerge.State) (faulty : Bool) (c : Nat) :
    (world (tailState m faulty c 2)).dispatch.obligations (owed c) = some (owedRecord c) ∧
      (owedRecord c).key = holderKey ∧
      (world (tailState m faulty c 2)).dispatch.decided (owed c) = none ∧
      (world (tailState m faulty c 3)).dispatch.decided (owed c) ≠ none := by
  refine ⟨?_, rfl, ?_, ?_⟩
  · show obligationsAt c 2 (owed c) = some (owedRecord c)
    simp [obligationsAt, obligationsBase, owed]
  · show decidedAt c 2 (owed c) = none
    simp [decidedAt, decidedBase, owed]
  · show decidedAt c 3 (owed c) ≠ none
    simp [decidedAt, put]

/-- On the mutant tail the child duty stays current and is never owed. -/
theorem tailUnpaid (m : OpaqueMerge.State) (c p : Nat) :
    duty.current (world (tailState m true c p)) ∧ (fleet (tailState m true c p)).engine.owed duty = none := by
  refine ⟨⟨rfl, activeIssue, todoIssue, rfl, rfl, rfl, rfl, Or.inl rfl, ?_⟩, rfl⟩
  intro _ member
  change 1 ∈ [2, 0] at member
  simp at member

local macro "sample_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _
    | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

/-- The Original and the mutant coincide through the cut at sample 38. -/
theorem fullAgreeToCut (m : OpaqueMerge.State) :
    (∀ n ≤ 38, fullState m false n = fullState m true n ∧ fullSender false n = fullSender true n) ∧
    ∀ n < 38, fullOwner false n = fullOwner true n ∧ fullEvent false n = fullEvent true n ∧
      fullSenderEvent false n = fullSenderEvent true n := by
  constructor
  · intro n early
    sample_cases n <;> first | exact ⟨rfl, rfl⟩ | omega
  · intro n early
    sample_cases n <;> first | exact ⟨rfl, rfl, rfl⟩ | omega

theorem cutOccupied (m : OpaqueMerge.State) : (fleet (cut m)).occupied = [holderSlot, parentSlot] := rfl

theorem cutCapacity (m : OpaqueMerge.State) : (fleet (cut m)).engine.capacity = 2 := rfl

/-- The holder slot stays occupied from the cut on, in both runs. -/
theorem holderStays (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) (late : 38 ≤ n) :
    holderSlot ∈ (fleet (fullState m faulty n)).occupied := by
  by_cases early : n < 44
  · simp only [fullState, early, ite_true]
    have cases : n = 38 ∨ n = 39 ∨ n = 40 ∨ n = 41 ∨ n = 42 ∨ n = 43 := by omega
    rcases cases with rfl | rfl | rfl | rfl | rfl | rfl <;> cases faulty <;> exact List.mem_cons_self ..
  · simp only [fullState, early, ite_false]
    show holderSlot ∈ (fleet (tailState m faulty ((n - 44) / 10) ((n - 44) % 10))).occupied
    rw [tailOccupied]
    exact List.mem_cons_self ..

private theorem tailIndex (c p : Nat) (hp : p < 10) :
    44 + (10 * c + p) - 44 = 10 * c + p ∧ (10 * c + p) / 10 = c ∧ (10 * c + p) % 10 = p := by
  omega

/-- Dispatch commits a holder decision in every cycle, in both runs. -/
theorem holderDecides (m : OpaqueMerge.State) (faulty : Bool) (k : Nat) :
    ∃ n ≥ k, ∃ id d, (world (fullState m faulty n)).dispatch.obligations id = some d ∧
      d.key = holderSlot.key ∧ (world (fullState m faulty n)).dispatch.decided id = none ∧
      (world (fullState m faulty (n + 1))).dispatch.decided id ≠ none := by
  obtain ⟨recorded, keyed, open', committed⟩ := tailDecides m faulty k
  obtain ⟨shift, div, mod⟩ := tailIndex k 2 (by decide)
  obtain ⟨shift', div', mod'⟩ := tailIndex k 3 (by decide)
  refine ⟨44 + (10 * k + 2), by omega, owed k, owedRecord k, ?_, keyed, ?_, ?_⟩
  · simp only [fullState, show ¬ 44 + (10 * k + 2) < 44 by omega, ite_false, tailAt, shift, div, mod]
    exact recorded
  · simp only [fullState, show ¬ 44 + (10 * k + 2) < 44 by omega, ite_false, tailAt, shift, div, mod]
    exact open'
  · rw [show 44 + (10 * k + 2) + 1 = 44 + (10 * k + 3) by omega]
    simp only [fullState, show ¬ 44 + (10 * k + 3) < 44 by omega, ite_false, tailAt, shift', div', mod']
    exact committed

#print axioms fullAgreeToCut
#print axioms cutOccupied
#print axioms cutCapacity
#print axioms holderStays
#print axioms holderDecides
#print axioms tailOccupied
#print axioms tailCapacity
#print axioms tailRelease
#print axioms tailNow
#print axioms tailDecides
#print axioms tailUnpaid

end Engine.V7.Proofs.R12_20.Productive
