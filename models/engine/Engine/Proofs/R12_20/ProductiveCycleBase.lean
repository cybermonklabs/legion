import Engine.Proofs.R12_20.ProductiveDefs

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet

set_option maxHeartbeats 1500000
set_option maxRecDepth 4096

private theorem cycleBaseReads (m : OpaqueMerge.State) (faulty : Bool) :
    (forkEnd m faulty).native.duties.reads = readsSpec faulty 0 := by
  let first : Table (NativeDuties.Duty × SessionId) EscalationKey :=
    put (fun _ => none) (.work (owed 0), 4) (some holderKey)
  have computed : (forkEnd m faulty).native.duties.reads =
      if faulty then first else put first (.parent duty, 3) (some parentKey) := by
    cases faulty <;> rfl
  rw [computed]
  funext key
  rcases key with ⟨kind, id⟩
  cases faulty <;> cases kind <;> simp [first, readsSpec, put, owed, Nat.le_antisymm_iff, and_comm, and_assoc]

theorem cycleBase (m : OpaqueMerge.State) (faulty : Bool) : NativeShape faulty 0 0 (forkEnd m faulty).native := by
  constructor
  case reads => exact cycleBaseReads m faulty
  case failures =>
    funext id
    have absent : ¬ priorWorker 0 id := fun h => Nat.not_lt_of_ge h.1 h.2
    simp [failuresSpec, absent]
    cases faulty <;> rfl
  case consumed =>
    funext id
    have absent : ¬ priorWorker 0 id := fun h => Nat.not_lt_of_ge h.1 h.2
    simp [consumedSpec, absent]
    cases faulty <;> rfl
  case sources =>
    funext o
    have absent : ¬ (21 ≤ o ∧ o < 21) := by omega
    simp [sourcesSpec, absent]
    cases faulty <;> rfl
  case decisionEffect =>
    intro j
    simp
    cases faulty <;> rfl
  case decisionReceipt =>
    intro j
    simp
    cases faulty <;> rfl
  case startEffect =>
    intro j
    simp
    have hw : worker j = j + 10 := Nat.add_comm 10 j
    rw [hw]
    cases faulty <;> rfl
  case startReceipt =>
    intro j
    simp
    have hw : worker j = j + 10 := Nat.add_comm 10 j
    rw [hw]
    cases faulty <;> rfl
  case grantEffect =>
    intro j
    simp
    have hw : worker j = j + 10 := Nat.add_comm 10 j
    rw [hw]
    cases faulty <;> rfl
  all_goals cases faulty <;> intros <;> rfl

#print axioms cycleBaseReads
#print axioms cycleBase

end Engine.V7.Proofs.R12_20.Productive
