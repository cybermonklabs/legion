import Engine.Proofs.R12_20.ProductiveCycleShape
import Engine.Proofs.R12_20.ProductiveCycleDuties

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet
open Engine.V7.Contracts.Proofs.R12a2

set_option maxHeartbeats 2000000

private theorem cycleNextIndex (n : Nat) :
    (n + 1) / 10 = n / 10 + (if n % 10 = 9 then 1 else 0) ∧
      (n + 1) % 10 = if n % 10 = 9 then 0 else n % 10 + 1 := by
  by_cases h : n % 10 = 9 <;> simp [h] <;> omega

theorem tailValid (m : OpaqueMerge.State) (faulty : Bool) (n : Nat) :
    ComposedStep (rulesOf faulty) (tailAt m faulty n) (tailMail faulty) (tailOwner (n % 10))
      (tailEvent faulty (n / 10) (n % 10)) none (tailAt m faulty (n + 1)) (tailMail faulty) := by
  have next := cycleNextIndex n
  have hp : n % 10 < 10 := Nat.mod_lt _ (by decide)
  have shape := nativeShape m faulty (n / 10) (n % 10) hp
  simp only [tailAt, next.1, next.2]
  generalize n / 10 = c at shape ⊢
  generalize n % 10 = p at hp shape ⊢
  apply CloseMail.normalLocalStep _ (cycleNormal shape)
  rcases p with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | p
  · exact cycleAuthorStep shape
  · exact cycleEnqueueStep shape
  · exact cycleAnswerStep shape
  · exact cycleTickStep shape
  · cases faulty
    · exact cycleRepeatStep shape
    · exact cycleOmitStep shape
  · exact cycleWorkerStep shape
  · exact cycleSendStep shape
  · exact cycleRefuseStep shape
  · exact cycleSessionStep shape
  · exact cycleDeliveryStep shape
  · omega

#print axioms cycleNextIndex
#print axioms tailValid

end Engine.V7.Proofs.R12_20.Productive
