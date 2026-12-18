import Cores.Notice.RunProofs

/-!
# `exactly_one_on_expiry`: no session of the recipient takes a notice after a move on Envoy's expiry

Under Envoy's contract a session takes the recipient's copy only before Envoy drops it, and Envoy
drops it no later than its dead letter, than a refusal, and than the raise's time plus the keep plus
the lag. In a run whose runner time never goes back, a take after the first move from the recipient
therefore comes before the drop, so that move came before the drop too: not at the dead letter, not
at a refusal, and before the bound. `controller_only_when_due`'s first clause leaves one cause for
it: after the move the recipient no longer took the notice, R14's at-once move.
-/

namespace Notice

theorem refusedAt_event {l : Limits} {evs : List Event} {m : Nat} {n : Id}
    (h : RefusedAt step l evs m n) : ∃ a w te, evs[m]? = some (.result n a (.refused w) te) := by
  unfold RefusedAt at h
  split at h
  · rename_i n' a w te x he hx
    have hxn := (find_some hx).2
    exact ⟨a, w, te, by rw [he, h.1, hxn]⟩
  · exact h.elim

theorem expiredAt_event {evs : List Event} {m : Nat} {n : Id} (h : ExpiredAt evs m n) :
    ∃ te, evs[m]? = some (.expired n te) := by
  unfold ExpiredAt at h
  split at h
  · rename_i n' te he
    exact ⟨te, by rw [he, h]⟩
  · exact h.elim

/-- `exactly_one_on_expiry`. -/
theorem exactlyOneOnExpiry : ExactlyOneOnExpiry step := by
  intro l evs i n r kd tm d k ek j hm hi hn hkeeps hik hk hmv hfirst hkj htake
  obtain ⟨htakes, hexp, hrefd, hlag⟩ := hkeeps
  obtain ⟨a, tk, r', p, hj, hip, hpj, hdel⟩ := htake
  have htk : tk < d := htakes j (.result n a .reached tk) (by omega) ⟨a, tk, r', p, hj, hip, hpj, hdel⟩ hj
  have hle : ek.time ≤ tk := hm k j ek _ (Nat.le_of_lt hkj) hk hj
  have hlt : ek.time < d := Nat.lt_of_le_of_lt hle htk
  have notExpired : ¬ ExpiredAt evs k n := by
    intro hx
    obtain ⟨te, hte⟩ := expiredAt_event hx
    rw [hk] at hte; cases hte
    have := hexp k te hik hk
    exact absurd hlt (Nat.not_lt.mpr this)
  have beforeBound : ek.time < tm + l.bound (.role r) := by
    show ek.time < tm + (l.keep + l.lag)
    exact Nat.lt_of_lt_of_le hlt (by rw [← Nat.add_assoc]; exact hlag)
  refine ⟨notExpired, beforeBound, ?_⟩
  rcases when_due_recipient l evs i n (.role r) kd tm k ek hm hi hn hik hk hmv hfirst with
      hw | hrf | hx | hb
  · exact hw
  · obtain ⟨a', w, te, hte⟩ := refusedAt_event hrf
    rw [hk] at hte; cases hte
    exact absurd hlt (Nat.not_lt.mpr (hrefd k a' w te hik hk))
  · exact absurd hx notExpired
  · exact absurd hb (Nat.not_le.mpr beforeBound)

end Notice
