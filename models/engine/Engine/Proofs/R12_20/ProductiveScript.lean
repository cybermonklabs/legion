import Engine.Proofs.R12_20.ProductiveDefs

/-! # R12 row 20, `productiveHolder`: the outside input tape

One script serves both arms, and every non-response entry arrives at its own
sample on both tapes. The Original alone takes two kinds of response input:
the sender's acceptance of the child-duty reply (sample `42`) and the repeated
parent-duty intake at position `4` of every holder cycle. -/

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet
open Engine.V7.Contracts.FairContinuation

/-- Entries of samples `0`–`43`. -/
def scriptPrefix : Nat → Option Input
  | 0 => some (.dispatch (createLabel 0))
  | 1 => some (.eligibility (verdict 0))
  | 6 => some (.ready 3)
  | 8 => some (.dispatch (createLabel 2))
  | 9 => some (.eligibility (verdict 2))
  | 12 => some (.dispatch (createLabel 1))
  | 13 => some (.eligibility (verdict 1))
  | 14 => some (.agent declareLabel)
  | 20 => some (.ready 4)
  | 23 => some (.senderAccepted parentGrantRef)
  | 26 => some (.senderAccepted holderGrantRef)
  | 29 => some (.dutyTaken (.work (owed 0)) 4)
  | 30 => some (.agent (askLabel 5 4))
  | 32 => some (.agent (personWaitLabel 2 5 4))
  | 34 => some (.agent (askLabel 2 3))
  | 36 => some (.agent (personWaitLabel 0 2 3))
  | 40 => some (.dutyTaken (.parent duty) 3)
  | 42 => some (.senderAccepted parentDutyRef)
  | _ => none

/-- Entries of position `p` of holder cycle `c`. -/
def scriptTail (c : Nat) : Nat → Option Input
  | 0 => some (.agent (decideLabel c))
  | 4 => some (.dutyTaken (.parent duty) 3)
  | 9 => some (.dutyTaken (.work (owed (c + 1))) 4)
  | _ => none

def scriptEntries (n : Nat) : Option Input :=
  if n < 44 then scriptPrefix n else scriptTail ((n - 44) / 10) ((n - 44) % 10)

/-- The samples whose entry only the Original takes. -/
def scriptOnly (n : Nat) : Bool :=
  if n < 44 then n == 42 else (n - 44) % 10 == 4

def scriptTakes (faulty : Bool) (n : Nat) : Bool := !(faulty && scriptOnly n)

/-- The outside inputs of the Original (`false`) and of the mutant (`true`). -/
def productiveTape (faulty : Bool) : InputTrace := sampleScript scriptEntries (scriptTakes faulty) {}

/-- Only response inputs are confined to the Original. -/
theorem scriptOnlyResponse {n : Nat} (solo : scriptOnly n = true) (entry : Input)
    (listed : scriptEntries n = some entry) : ResponseInput entry := by
  by_cases early : n < 44
  · rw [scriptOnly, ite_eq_left early] at solo
    rw [scriptEntries, ite_eq_left early] at listed
    have fixed : n = 42 := by simpa using solo
    subst fixed
    cases listed
    trivial
  · rw [scriptOnly, ite_eq_right early] at solo
    rw [scriptEntries, ite_eq_right early] at listed
    have phase : (n - 44) % 10 = 4 := by simpa using solo
    rw [phase] at listed
    cases listed
    trivial

theorem scriptMandatory (faulty : Bool) :
    ∀ n entry, scriptEntries n = some entry → ¬ ResponseInput entry → scriptTakes faulty n = true := by
  intro n entry listed required
  cases solo : scriptOnly n
  · simp [scriptTakes, solo]
  · exact (required (scriptOnlyResponse solo entry listed)).elim

#print axioms scriptPrefix
#print axioms scriptTail
#print axioms scriptEntries
#print axioms scriptOnly
#print axioms scriptTakes
#print axioms productiveTape
#print axioms scriptOnlyResponse
#print axioms scriptMandatory

end Engine.V7.Proofs.R12_20.Productive
