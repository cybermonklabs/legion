import Cores.Sessions.Proofs.Relaunch

/-!
# The line's order

`lineLt` is the lexicographic order on `(rank, relaunch, no step, line place, key)`, so `sortBy`
places an agent before every agent it is `lineLt` to.
-/

namespace Sessions

def lexLt (x y : Int × Int × Int × Int × String) : Prop :=
  x.1 < y.1 ∨ (x.1 = y.1 ∧ (x.2.1 < y.2.1 ∨ (x.2.1 = y.2.1 ∧ (x.2.2.1 < y.2.2.1 ∨ (x.2.2.1 = y.2.2.1 ∧
    (x.2.2.2.1 < y.2.2.2.1 ∨ (x.2.2.2.1 = y.2.2.2.1 ∧ x.2.2.2.2 < y.2.2.2.2)))))))

theorem lexLt_asymm {x y : Int × Int × Int × Int × String} (h : lexLt x y) : ¬ lexLt y x := by
  obtain ⟨x1, x2, x3, x4, x5⟩ := x
  obtain ⟨y1, y2, y3, y4, y5⟩ := y
  unfold lexLt at *
  dsimp only at *
  intro h'
  rcases h with h | ⟨e1, h | ⟨e2, h | ⟨e3, h | ⟨e4, h⟩⟩⟩⟩ <;>
  rcases h' with g | ⟨f1, g | ⟨f2, g | ⟨f3, g | ⟨f4, g⟩⟩⟩⟩ <;>
  first | omega | exact String.lt_asymm h g

theorem lexLt_ntrans {x y z : Int × Int × Int × Int × String} (h1 : ¬ lexLt z y) (h2 : ¬ lexLt y x) :
    ¬ lexLt z x := by
  obtain ⟨x1, x2, x3, x4, x5⟩ := x
  obtain ⟨y1, y2, y3, y4, y5⟩ := y
  obtain ⟨z1, z2, z3, z4, z5⟩ := z
  unfold lexLt at *
  dsimp only at *
  intro h3
  apply h2
  rcases Int.lt_trichotomy y1 z1 with c1 | c1 | c1
  · rcases h3 with h3 | ⟨e, -⟩ <;> left <;> omega
  · subst c1
    rcases Int.lt_trichotomy y2 z2 with c2 | c2 | c2
    · rcases h3 with h3 | ⟨e, h3⟩
      · exact .inl h3
      · right; refine ⟨e, ?_⟩; rcases h3 with h3 | ⟨e', -⟩ <;> left <;> omega
    · subst c2
      rcases Int.lt_trichotomy y3 z3 with c3 | c3 | c3
      · rcases h3 with h3 | ⟨e, h3 | ⟨e', h3⟩⟩
        · exact .inl h3
        · exact .inr ⟨e, .inl h3⟩
        · right; refine ⟨e, .inr ⟨e', ?_⟩⟩; rcases h3 with h3 | ⟨e'', -⟩ <;> left <;> omega
      · subst c3
        rcases Int.lt_trichotomy y4 z4 with c4 | c4 | c4
        · rcases h3 with h3 | ⟨e, h3 | ⟨e', h3 | ⟨e'', h3⟩⟩⟩
          · exact .inl h3
          · exact .inr ⟨e, .inl h3⟩
          · exact .inr ⟨e, .inr ⟨e', .inl h3⟩⟩
          · right; refine ⟨e, .inr ⟨e', .inr ⟨e'', ?_⟩⟩⟩; rcases h3 with h3 | ⟨e''', -⟩ <;> left <;> omega
        · subst c4
          rcases h3 with h3 | ⟨e, h3 | ⟨e', h3 | ⟨e'', h3 | ⟨e''', h3⟩⟩⟩⟩
          · exact .inl h3
          · exact .inr ⟨e, .inl h3⟩
          · exact .inr ⟨e, .inr ⟨e', .inl h3⟩⟩
          · exact .inr ⟨e, .inr ⟨e', .inr ⟨e'', .inl h3⟩⟩⟩
          · refine .inr ⟨e, .inr ⟨e', .inr ⟨e'', .inr ⟨e''', ?_⟩⟩⟩⟩
            by_cases hyz : y5 < z5
            · exact String.lt_trans hyz h3
            · have hle : z5 ≤ y5 := String.not_lt.1 hyz
              by_cases hzy : z5 < y5
              · exact absurd (Or.inr ⟨rfl, .inr ⟨rfl, .inr ⟨rfl, .inr ⟨rfl, hzy⟩⟩⟩⟩) h1
              · have := String.le_antisymm hle (String.not_lt.1 hzy)
                subst this; exact h3
        · exact absurd (Or.inr ⟨rfl, .inr ⟨rfl, .inr ⟨rfl, .inl c4⟩⟩⟩) h1
      · exact absurd (Or.inr ⟨rfl, .inr ⟨rfl, .inl c3⟩⟩) h1
    · exact absurd (Or.inr ⟨rfl, .inl c2⟩) h1
  · exact absurd (Or.inl c1) h1

def lineKey (s : State) (x : Agent) : Int × Int × Int × Int × String :=
  ((s.rank x).toInt, (flag x.recover).toInt, (flag !(s.hasStep x)).toInt, x.line.toInt, x.key)

theorem lineLt_iff (s : State) (x y : Agent) : s.lineLt x y = true ↔ lexLt (lineKey s x) (lineKey s y) := by
  unfold State.lineLt lexLt lineKey
  simp only [Bool.or_eq_true, Bool.and_eq_true, decide_eq_true_eq, beq_iff_eq, Int64.lt_iff_toInt_lt,
    ← Int64.toInt_inj]

def SortedBy {α : Type} (lt : α → α → Bool) (l : List α) : Prop := l.Pairwise fun y z => lt z y = false

theorem sortedBy_insertBy {α : Type} {lt : α → α → Bool} (hasym : ∀ x y, lt x y = true → lt y x = false)
    (hnt : ∀ x y z, lt z y = false → lt y x = false → lt z x = false) (x : α) :
    ∀ {l : List α}, SortedBy lt l → SortedBy lt (insertBy lt x l)
  | [], _ => List.pairwise_singleton _ _
  | y :: ys, h => by
    unfold SortedBy at *
    rw [List.pairwise_cons] at h
    unfold insertBy
    split
    · rename_i hyx
      rw [List.pairwise_cons]
      refine ⟨fun z hz => ?_, sortedBy_insertBy hasym hnt x h.2⟩
      rcases mem_insertBy.1 hz with rfl | hz
      · exact hasym _ _ hyx
      · exact h.1 z hz
    · rename_i hyx
      have hyx' : lt y x = false := by simpa using hyx
      rw [List.pairwise_cons, List.pairwise_cons]
      refine ⟨fun z hz => ?_, h⟩
      rcases List.mem_cons.1 hz with rfl | hz
      · exact hyx'
      · exact hnt _ _ _ (h.1 z hz) hyx'

theorem sortedBy_sortBy {α : Type} {lt : α → α → Bool} (hasym : ∀ x y, lt x y = true → lt y x = false)
    (hnt : ∀ x y z, lt z y = false → lt y x = false → lt z x = false) :
    ∀ l : List α, SortedBy lt (sortBy lt l)
  | [] => List.Pairwise.nil
  | x :: xs => sortedBy_insertBy hasym hnt x (sortedBy_sortBy hasym hnt xs)

theorem lineLt_asymm (s : State) (x y : Agent) (h : s.lineLt x y = true) : s.lineLt y x = false := by
  have := lexLt_asymm ((lineLt_iff s x y).1 h)
  cases hb : s.lineLt y x
  · rfl
  · exact absurd ((lineLt_iff s y x).1 hb) this

theorem lineLt_ntrans (s : State) (x y z : Agent) (h1 : s.lineLt z y = false) (h2 : s.lineLt y x = false) :
    s.lineLt z x = false := by
  have n1 : ¬ lexLt (lineKey s z) (lineKey s y) := fun h => by rw [(lineLt_iff s z y).2 h] at h1; cases h1
  have n2 : ¬ lexLt (lineKey s y) (lineKey s x) := fun h => by rw [(lineLt_iff s y x).2 h] at h2; cases h2
  cases hb : s.lineLt z x
  · rfl
  · exact absurd ((lineLt_iff s z x).1 hb) (lexLt_ntrans n1 n2)

/-- In the line's sorted list, an agent `lineLt` to another comes before it. -/
theorem sortBy_lineLt_before (s : State) (l : List Agent) {pre post : List Agent} {b : Agent}
    (hl : sortBy s.lineLt l = pre ++ b :: post) {a : Agent} (ha : a ∈ post) : s.lineLt a b = false := by
  have hs := sortedBy_sortBy (lineLt_asymm s) (lineLt_ntrans s) l
  unfold SortedBy at hs
  rw [hl, List.pairwise_append, List.pairwise_cons] at hs
  exact hs.2.1.1 a ha

end Sessions
