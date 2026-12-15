import Cores.Sessions.Proofs.Settle
import Cores.Sessions.Proofs.Apply

/-!
# `no_idle_pod_stop`

A step is its deadlines, which change no issue and emit no `release_pod`; the event's handler, which
keeps `AFin`; the settle loop, which keeps `SInv` from the handler's result; and the facts and the
alarm, which change no issue and emit no `release_pod`.
-/

namespace Sessions

theorem step_spec (l : Limits) (s : State) (e : Event) (hinv : Inv s) :
    ∃ c0 c : Ctx, step l s e = (c.s, c.out) ∧ AFin l s e c0 ∧ SInv l c0 c := by
  let ci : Ctx := { l, s := { s with now := max s.now e.at } }
  have hrf : rf ci.expire = rf ci := Ctx.rf_expire ci
  have hs : ci.expire.s.issues = s.issues := rf_issues hrf
  have hA : AInv l s e ci.expire := {
    lim := rf_l hrf
    inv := by unfold Inv; rw [hs]; exact hinv
    nil := rf_out hrf
    pa := by rw [hs]; exact PA.base e hinv.1 }
  have hF := AFin.apply hs hA
  have hS := SInv.settle (3 * (ci.expire.apply e).s.agents.length + 2 * (ci.expire.apply e).s.issues.length + 2)
    (ci.expire.apply e) ⟨hF.lim, hF.inv, hF.j, Rel2.refl (RS.refl l) _⟩
  exact ⟨_, _, rfl, hF, SInv.of_rf ((Ctx.rf_updateAlarm _).trans (Ctx.rf_tellFacts _)) hS⟩

theorem inv_of_reach (l : Limits) : ∀ {s : State}, Reach step l s → Inv s
  | _, .init => Inv.empty
  | _, .step e h => by
    obtain ⟨c0, c, heq, -, hS⟩ := step_spec l _ e (inv_of_reach l h)
    rw [heq]
    exact hS.inv

theorem no_idle_pod_stop : NoIdlePodStop step := by
  intro l s e hr
  obtain ⟨c0, c, heq, hF, hS⟩ := step_spec l s e (inv_of_reach l hr)
  dsimp only
  rw [heq]
  refine ⟨?_, ?_, ?_⟩
  · intro x hx hk
    obtain ⟨i, hi, h1, -, h3⟩ := hS.j x (List.mem_filter.2 ⟨hx, by simp [isRel, hk]⟩)
    exact ⟨i, hi, h1, h3⟩
  · intro i hi hp
    obtain ⟨i0, hi0, hrs⟩ := hS.rs.mem_right hi
    have := (hF.pa i0 hi0).1 (hrs.2.2.2.1 hp)
    simp only [parkCause] at this ⊢
    rw [hrs.1]
    exact this
  · intro i hi hrp
    obtain ⟨i0, hi0, hrs⟩ := hS.rs.mem_right hi
    obtain ⟨-, p2, p3⟩ := hF.pa i0 hi0
    simp only [replaceCause]
    rw [hrs.1]
    rcases hrs.2.2.2.2.1 hrp with h | h | h
    · exact .inl (p2 h)
    · rcases p3 h with h | h
      · exact .inr (.inl h)
      · exact .inr (.inr (.inl h))
    · right; right; right
      rw [hrs.2.1]
      exact h

end Sessions
