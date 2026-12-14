import Cores.Daemon.Delivery
import Cores.Daemon.TableSpec
import Cores.Delivery.C5Proofs

/-!
# The delivery core's instance of the table's C5 premises

The obligation table (`Cores.Daemon.Table`) refuses an Open that names no work limit (`refuse_open`)
and a Moot whose By is no withdrawal (`refuse_moot`); its theorems (`Cores.Daemon.TableProofs`) are
stated over valid Opens and withdrawing Moots. These two lemmas say the delivery core gives it only
those, under every limits of both: so `StepDelivery` routes no Open or Moot of the delivery core that
the table refuses, and a Moot of a held entry ends it. They rest on the core's own C5 theorems
(`Cores.Delivery.C5Proofs`).
-/

namespace Daemon

/-- `delivery_opens_valid`: every Open of the delivery core names a work limit the table reads. -/
theorem delivery_opens_valid (tl : Daemon.Limits) (l : Delivery.Limits) (s : Delivery.State)
    (e : Delivery.Event) :
    ∀ x ∈ (Delivery.step l s e).2, x.kind = Delivery.EffectOpen → Daemon.OpenValid tl x.«open» := by
  intro x hx hk hw
  obtain ⟨-, hb⟩ := ((Delivery.step_new l s e).1 x hx).1 hk
  rcases hb with ⟨-, hb | hb⟩ | ⟨-, hb⟩ <;>
    simp [Daemon.Limits.work, hb, Core.DeliverBound, Core.StartBound, Core.NoticeBound] at hw

/-- `delivery_moots_withdraw`: every Moot of the delivery core names a withdrawal the table reads. -/
theorem delivery_moots_withdraw (l : Delivery.Limits) (s : Delivery.State) (e : Delivery.Event) :
    ∀ x ∈ (Delivery.step l s e).2, x.kind = Delivery.EffectMoot → withdrawing x.moot.by_ = true := by
  intro x hx hk
  have hm := Delivery.mootAt_by_mem (((Delivery.step_new l s e).1 x hx).2.2.1 hk).1
  simp only [Delivery.withdrawals, List.mem_cons, List.mem_nil_iff, or_false] at hm
  rcases hm with h | h | h | h | h | h | h | h <;> rw [h] <;> decide

/-- info: 'Daemon.delivery_opens_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_opens_valid
/-- info: 'Daemon.delivery_moots_withdraw' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms delivery_moots_withdraw

end Daemon
