import Legion.Statements.Daemon.Relations
import Legion.Proof.Daemon.Strings

namespace Perennial
namespace github_com.sjawhar.legion.daemon.«internal».core.daemon

theorem highestOf_append (k s : String) (l₁ l₂ : List _root_.Daemon.Highest) :
    _root_.Daemon.highestOf k s (l₁ ++ l₂) =
      (_root_.Daemon.highestOf k s l₁).or (_root_.Daemon.highestOf k s l₂) := by
  induction l₁ with
  | nil => simp [_root_.Daemon.highestOf]
  | cons h t ih =>
    by_cases hk : h.kind = k ∧ h.subject = s
    · simp [_root_.Daemon.highestOf, hk]
    · simp only [List.cons_append, _root_.Daemon.highestOf, hk, ite_false, ih]

theorem highestOf_take_succ_none {k s : String} {l : List _root_.Daemon.Highest} {n : Nat}
    {h : _root_.Daemon.Highest} (hpre : _root_.Daemon.highestOf k s (l.take n) = none)
    (hn : l[n]? = some h) (hne : ¬ (h.kind = k ∧ h.subject = s)) :
    _root_.Daemon.highestOf k s (l.take (n + 1)) = none := by
  rw [List.take_add_one, hn, Option.toList_some, highestOf_append, hpre]
  simp [_root_.Daemon.highestOf, hne]

theorem highestOf_of_take_match {k s : String} {l : List _root_.Daemon.Highest} {n : Nat}
    {h : _root_.Daemon.Highest} (hpre : _root_.Daemon.highestOf k s (l.take n) = none)
    (hn : l[n]? = some h) (heq : h.kind = k ∧ h.subject = s) :
    _root_.Daemon.highestOf k s l = some h.episode := by
  have hlt : n < l.length := by
    rcases Nat.lt_or_ge n l.length with hlt | hge
    · exact hlt
    · simp [List.getElem?_eq_none hge] at hn
  have hget : l[n] = h := by simpa [List.getElem?_eq_getElem hlt] using hn
  rw [← List.take_append_drop n l, highestOf_append, hpre, List.drop_eq_getElem_cons hlt, hget]
  simp [_root_.Daemon.highestOf, heq]

end github_com.sjawhar.legion.daemon.«internal».core.daemon

end Perennial
