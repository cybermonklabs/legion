import Legion.Proof.Daemon.HighestRel

/-! Facts about `Daemon.setHighest` that the proof of `stepping.raise` uses. -/

namespace Perennial

namespace github_com.sjawhar.legion.daemon.«internal».core.daemon

theorem setHighest_of_take_match {k s : String} {ep : Int64} :
    ∀ {l : List _root_.Daemon.Highest} {n : Nat} {h : _root_.Daemon.Highest},
    _root_.Daemon.highestOf k s (l.take n) = none → l[n]? = some h →
    (h.kind = k ∧ h.subject = s) →
    _root_.Daemon.setHighest k s ep l = l.set n { h with episode := ep }
  | [], _, _, _, hn, _ => by simp at hn
  | x :: xs, 0, h, _, hn, heq => by
    simp only [List.getElem?_cons_zero, Option.some.injEq] at hn
    subst hn
    simp [_root_.Daemon.setHighest, heq]
  | x :: xs, n + 1, h, hpre, hn, heq => by
    simp only [List.take_succ_cons, _root_.Daemon.highestOf] at hpre
    by_cases hx : x.kind = k ∧ x.subject = s
    · simp [hx] at hpre
    · simp only [hx, ite_false] at hpre
      simp only [_root_.Daemon.setHighest, hx, ite_false, List.set_cons_succ]
      rw [setHighest_of_take_match hpre (by simpa using hn) heq]

theorem setHighest_of_none {k s : String} {ep : Int64} :
    ∀ {l : List _root_.Daemon.Highest}, _root_.Daemon.highestOf k s l = none →
    _root_.Daemon.setHighest k s ep l = l ++ [⟨k, s, ep⟩]
  | [], _ => by simp [_root_.Daemon.setHighest]
  | x :: xs, h => by
    simp only [_root_.Daemon.highestOf] at h
    by_cases hx : x.kind = k ∧ x.subject = s
    · simp [hx] at h
    · simp only [hx, ite_false] at h
      simp only [_root_.Daemon.setHighest, hx, ite_false, List.cons_append, setHighest_of_none h]

end github_com.sjawhar.legion.daemon.«internal».core.daemon

end Perennial
