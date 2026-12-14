import Cores.Sessions.Proofs.Keys
import Cores.Sessions.Proofs.LineOrder

/-!
# `relaunch_only_desired`
-/

namespace Sessions

theorem relaunch_started_wanted (l : Limits) (s : State) (e : Event) (hr : Reach step l s) :
    ∀ x ∈ (step l s e).2, x.kind = EffectStartSession → (step l s e).1.startedWanted x.startSession.agent := by
  obtain ⟨c0, c, heq, hc0, n, hsr, hsq⟩ := step_settle l s e
  have hnd0 : (c0.s.agents.map (·.key)).Nodup := by rw [hc0]; exact nd_c0 l s e (nd_of_reach l hr)
  have hv0 : SV c0 := by
    intro x hx hk
    have : x ∈ sq c0 := List.mem_filter.2 ⟨hx, by simp [isStart, hk]⟩
    rw [hc0, Ctx.sq_apply, Ctx.sq_expire] at this
    simp [sq] at this
  have hv := (SV.settle n hnd0 hv0).2.of_SR hsr hsq
  rw [heq]
  exact hv

end Sessions
