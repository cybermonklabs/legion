import Engine.Proofs.R9ADelivery.DrainOrigin
import Engine.Proofs.R9BSilent.AdmittedConclusion

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- A draining ledger always has a real preceding fence of the same old
owner, target and epoch. No installing compare-and-set separates the fence
from the observed sample. -/
theorem bootedDrainHasExactFenceOrigin (r : Runner Original) (boot : Boots r) (limits : Limits)
    (config : ∀ k, (r.state k).native.limits = some limits) (n issue : Nat) (old target : Mode)
    (draining : IssueDrainPhase (r.state n) issue old target) :
    ∃ fence < n, ∃ epoch, IssueFenceAt r issue epoch fence old target ∧
      (∀ j, fence < j → j ≤ n → IssueDrainPhase (r.state j) issue old target ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) issue).epoch = epoch+1) ∧
      ∀ j, fence < j → j < n → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) issue := by
  induction n generalizing old target with
  | zero =>
    obtain ⟨⟨_, _, _, fleetBlank⟩, _, _, _, _, nativeBlank⟩ := boot
    change ((r.state 0).native.drain.ledger (r.state 0).fleet issue).phase = .draining old target at draining
    rw [nativeBlank, fleetBlank] at draining
    cases draining
  | succ n prior =>
    cases phase : ((r.state n).native.drain.ledger (timed (r.state n)) issue).phase with
    | active owner =>
      obtain ⟨fenced, installed⟩ := R9ADelivery.activeEntersDrainAt r (config 0) n issue owner old target phase draining
      refine ⟨n, Nat.lt_succ_self _, _, fenced, ?_, by intro j after before; omega⟩
      intro j after before
      have eq : j = n+1 := by omega
      subst j
      exact ⟨draining, installed⟩
    | draining first next =>
      have still := R9ADelivery.nonactiveEdgeKeepsDraining r (config 0) n issue phase (by
        intro owner active
        exact OpaqueModeDrain.Phase.noConfusion (active.symm.trans draining))
      have owners := OpaqueModeDrain.Phase.draining.inj (still.1.symm.trans draining)
      obtain ⟨rfl, rfl⟩ := owners
      obtain ⟨fence, earlier, epoch, origin, window, noExit⟩ := prior first next phase
      have nEpoch := (window n earlier (Nat.le_refl _)).2
      refine ⟨fence, Nat.lt_trans earlier (Nat.lt_succ_self _), epoch, origin, ?_, ?_⟩
      · intro j after through
        by_cases earlier : j ≤ n
        · exact window j after earlier
        · have eq : j = n+1 := by omega
          subst j
          exact ⟨draining, still.2.trans nEpoch⟩
      · intro j after through actual
        by_cases previous : j < n
        · exact noExit j after previous actual
        · have eq : j = n := by omega
          subst j
          obtain ⟨_, concluded⟩ := actualDrainExitConcludes r boot n issue (epoch+1) first next limits (config n)
            (drainExitFromDispatch r n issue actual) actual phase nEpoch
          exact OpaqueModeDrain.Phase.noConfusion (concluded.2.2.2.2.2.1.symm.trans draining)

#print axioms bootedDrainHasExactFenceOrigin

end Engine.V7.Contracts.Proofs.R9BSilent
