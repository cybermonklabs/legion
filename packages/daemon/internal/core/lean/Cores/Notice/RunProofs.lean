import Cores.Notice.Escalate

/-!
# The run-level clauses: the keeps, and the controller only when due
-/

namespace Notice

theorem runOf_append (l : Limits) (s : State) (es es' : List Event) :
    runOf step l s (es ++ es') = runOf step l (runOf step l s es) es' := by
  induction es generalizing s with
  | nil => rfl
  | cons e es ih => exact ih _

theorem stateAt_succ {l : Limits} {evs : List Event} {k : Nat} {e : Event} (h : evs[k]? = some e) :
    stateAt step l evs (k + 1) = (step l (stateAt step l evs k) e).1 := by
  unfold stateAt
  rw [List.take_add_one, h]
  simp [runOf_append, runOf]

theorem effectsAt_of {l : Limits} {evs : List Event} {k : Nat} {e : Event} (h : evs[k]? = some e) :
    effectsAt step l evs k = (step l (stateAt step l evs k) e).2 := by
  simp [effectsAt, h]

theorem heldAt_succ {l : Limits} {evs : List Event} {k : Nat} {e : Event} {n : Id}
    (h : evs[k]? = some e) :
    heldAt step l evs (k + 1) n = find n (step l (stateAt step l evs k) e).1.notices := by
  simp [heldAt, stateAt_succ h]

theorem stateAt_unique (l : Limits) (evs : List Event) (k : Nat) : Unique (stateAt step l evs k) :=
  runOf_unique l _ _ List.nodup_nil

theorem stateAt_sentLe (l : Limits) (evs : List Event) (k : Nat) : SentLe (stateAt step l evs k) :=
  runOf_sentLe l _ _ (by intro x hx; cases hx)

theorem runOf_now_le (l : Limits) (s : State) (es : List Event) (T : Time) (hs : s.now ≤ T)
    (he : ∀ e ∈ es, e.time ≤ T) : (runOf step l s es).now ≤ T := by
  induction es generalizing s with
  | nil => exact hs
  | cons e es ih =>
    apply ih
    · rw [step_now]; exact Nat.max_le.mpr ⟨hs, he e (List.mem_cons_self ..)⟩
    · exact fun e' h' => he e' (List.mem_cons_of_mem _ h')

/-- In a run whose runner time never goes back, the clock before an event is at most its time. -/
theorem stateAt_now_le {l : Limits} {evs : List Event} {k : Nat} {ek : Event} (hm : Monotone evs)
    (hk : evs[k]? = some ek) : (stateAt step l evs k).now ≤ ek.time := by
  apply runOf_now_le _ _ _ _ (Nat.zero_le _)
  intro e he
  obtain ⟨i, hi⟩ := List.mem_iff_getElem?.mp he
  rw [List.getElem?_take] at hi
  split at hi
  · exact hm i k e ek (Nat.le_of_lt (by assumption)) hi hk
  · cases hi

theorem clock_eq {l : Limits} {evs : List Event} {k : Nat} {ek : Event} (hm : Monotone evs)
    (hk : evs[k]? = some ek) : max (stateAt step l evs k).now ek.time = ek.time :=
  Nat.max_eq_right (stateAt_now_le hm hk)

theorem reachedAt_of {l : Limits} {evs : List Event} {m : Nat} {e : Event} {n : Id} {x : Notice}
    (h : evs[m]? = some e) (hx : heldAt step l evs m n = some x) (hr : ReachedBy e x) :
    ReachedAt step l evs m n := by
  unfold ReachedAt; rw [h, hx]; exact hr

theorem refusedAt_of {l : Limits} {evs : List Event} {m : Nat} {e : Event} {n : Id} {x : Notice}
    (h : evs[m]? = some e) (hx : heldAt step l evs m n = some x) (hr : RefusedBy e x) :
    RefusedAt step l evs m n := by
  unfold RefusedAt; rw [h, hx]
  cases e with
  | result n' a o tm =>
    cases o with
    | refused w => exact hr
    | _ => exact hr.elim
  | _ => exact hr.elim

theorem expiredAt_of {evs : List Event} {m : Nat} {e : Event} {n : Id} {x : Notice}
    (h : evs[m]? = some e) (hxn : x.id = n) (hd : ExpiredBy e x) : ExpiredAt evs m n := by
  unfold ExpiredAt; rw [h]
  cases e with
  | expired n' tm => exact (show n' = x.id from hd).trans hxn
  | _ => exact hd.elim

/-- A notice held at target `T` under keep start `S` stays so until an event takes it or moves it on
from `T`. -/
theorem held_until {l : Limits} {evs : List Event} {p : Nat} {n : Id} {T : Target} {S : Time}
    {K : Kind}
    (hstart : ∃ y, heldAt step l evs (p + 1) n = some y ∧ y.target = T ∧ y.sent = S ∧ y.kind = K) :
    ∀ j, p + 1 ≤ j → j ≤ evs.length →
      (∀ m, p < m → m < j → ¬ ReachedAt step l evs m n ∧ ¬ MovesOn n T K (effectsAt step l evs m)) →
      ∃ y, heldAt step l evs j n = some y ∧ y.target = T ∧ y.sent = S ∧ y.kind = K := by
  intro j hj
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le hj
  clear hj
  induction d with
  | zero => intro _ _; exact hstart
  | succ d ih =>
    intro hjl hno
    obtain ⟨y, hy, hyt, hys, hyk⟩ := ih (by omega) (fun m h1 h2 => hno m h1 (by omega))
    have hjlt : p + 1 + d < evs.length := by omega
    obtain ⟨e, he⟩ : ∃ e, evs[p + 1 + d]? = some e := ⟨_, List.getElem?_eq_getElem hjlt⟩
    have hnoj := hno (p + 1 + d) (by omega) (by omega)
    rcases step_track (l := l) (e := e) (stateAt_unique l evs (p + 1 + d)) hy with hr | hmv |
        ⟨y', hy', hyt', hys', hyk', -⟩
    · exact absurd (reachedAt_of he hy hr) hnoj.1
    · rw [hyt, hyk, ← effectsAt_of he] at hmv; exact absurd hmv hnoj.2
    · refine ⟨y', ?_, hyt'.trans hyt, hys'.trans hys, hyk'.trans hyk⟩
      rw [show p + 1 + (d + 1) = (p + 1 + d) + 1 by omega, heldAt_succ he]
      exact hy'

/-- The act at the first event at or past a held notice's bound. -/
theorem act_at_keep {l : Limits} {evs : List Event} {j : Nat} {ev : Event} {n : Id} {y : Notice}
    (hj : evs[j]? = some ev) (hy : heldAt step l evs j n = some y)
    (hk : y.sent + l.bound y.target ≤ ev.time) :
    ReachedAt step l evs j n ∨ MovesOn n y.target y.kind (effectsAt step l evs j) := by
  rcases step_track (l := l) (e := ev) (stateAt_unique l evs j) hy with hr | hmv |
      ⟨y', -, hyt', hys', -, hfr⟩
  · exact Or.inl (reachedAt_of hj hy hr)
  · exact Or.inr (by rw [effectsAt_of hj]; exact hmv)
  · rw [hys', hyt'] at hfr
    exact absurd (Nat.le_trans hk (Nat.le_max_right _ _)) hfr

/-- `notice_reaches_someone` clause 6: within the bound at its recipient. -/
theorem clause_recipient_keep (l : Limits) (evs : List Event) (i : Nat) (n : Id) (t : Target)
    (k : Kind) (tm : Time) (j : Nat) (ev : Event) (hm : Monotone evs)
    (hi : evs[i]? = some (.raise n t k tm)) (hn : heldAt step l evs i n = none) (hij : i ≤ j)
    (hj : evs[j]? = some ev) (hk : tm + l.bound t ≤ ev.time) :
    ∃ m, i ≤ m ∧ m ≤ j ∧ (ReachedAt step l evs m n ∨ MovesOn n t k (effectsAt step l evs m)) := by
  have hck : max (stateAt step l evs i).now tm = tm := clock_eq hm hi
  rcases step_track_new (l := l) (t := t) (k := k) (tm := tm) (stateAt_unique l evs i) hn with hmv |
      ⟨y, hy, hyt, hys, hyk, hfr⟩
  · exact ⟨i, Nat.le_refl _, hij, Or.inr (by rw [effectsAt_of hi]; exact hmv)⟩
  rw [hck] at hys hfr
  by_cases hact : ∃ m, i < m ∧ m < j ∧ (ReachedAt step l evs m n ∨ MovesOn n t k (effectsAt step l evs m))
  · obtain ⟨m, h1, h2, h3⟩ := hact
    exact ⟨m, Nat.le_of_lt h1, Nat.le_of_lt h2, h3⟩
  have hji : i < j := by
    rcases Nat.lt_or_eq_of_le hij with h | rfl
    · exact h
    · rw [hi] at hj; cases hj; rw [hys, hyt] at hfr; exact absurd hk hfr
  have hjl : j < evs.length := (List.getElem?_eq_some_iff.mp hj).1
  obtain ⟨y', hy', hyt', hys', hyk'⟩ := held_until (l := l) (evs := evs) (p := i) (T := t) (S := tm) (K := k)
    ⟨y, by rw [heldAt_succ hi]; exact hy, hyt, hys, hyk⟩ j hji (Nat.le_of_lt hjl)
    (fun m h1 h2 => by
      refine ⟨fun h => hact ⟨m, h1, h2, Or.inl h⟩, fun h => hact ⟨m, h1, h2, Or.inr h⟩⟩)
  refine ⟨j, hij, Nat.le_refl _, ?_⟩
  have := act_at_keep hj hy' (by rw [hys', hyt']; exact hk)
  rwa [hyt', hyk'] at this

/-- `notice_reaches_someone` clause 7: within the keep at the controller. -/
theorem clause_controller_keep (l : Limits) (evs : List Event) (k : Nat) (n : Id) (a : Nat)
    (ek : Event) (j : Nat) (ev : Event) (hm : Monotone evs)
    (hesc : Effect.escalate n a ∈ effectsAt step l evs k) (hk : evs[k]? = some ek) (hkj : k ≤ j)
    (hj : evs[j]? = some ev) (hkeep : ek.time + l.keep ≤ ev.time) :
    ∃ m, k ≤ m ∧ m ≤ j ∧ (ReachedAt step l evs m n ∨ Effect.outage n ∈ effectsAt step l evs m) := by
  rw [effectsAt_of hk] at hesc
  have hck : max (stateAt step l evs k).now ek.time = ek.time := clock_eq hm hk
  rcases escalate_after (stateAt_unique l evs k) (stateAt_sentLe l evs k) hesc with ho |
      ⟨y, hy, hyt, hyk, hys⟩
  · exact ⟨k, Nat.le_refl _, hkj, Or.inr (by rw [effectsAt_of hk]; exact ho)⟩
  rw [hck] at hys
  have hfr : ¬ y.sent + l.keep ≤ ek.time := by
    have := step_kept_fresh l (stateAt step l evs k) ek y (find_some hy).1
    rw [step_now, hck, hyt] at this
    exact this
  by_cases hact : ∃ m, k < m ∧ m < j ∧ (ReachedAt step l evs m n ∨ Effect.outage n ∈ effectsAt step l evs m)
  · obtain ⟨m, h1, h2, h3⟩ := hact
    exact ⟨m, Nat.le_of_lt h1, Nat.le_of_lt h2, h3⟩
  have hkj' : k < j := by
    rcases Nat.lt_or_eq_of_le hkj with h | rfl
    · exact h
    · rw [hk] at hj; cases hj; exact absurd (Nat.le_trans (Nat.add_le_add_right hys _) hkeep) hfr
  have hjl : j < evs.length := (List.getElem?_eq_some_iff.mp hj).1
  obtain ⟨y', hy', hyt', hys', hyk'⟩ := held_until (l := l) (evs := evs) (p := k)
    (T := .controller) (S := y.sent) (K := .plain)
    ⟨y, by rw [heldAt_succ hk]; exact hy, hyt, rfl, hyk⟩ j hkj' (Nat.le_of_lt hjl)
    (fun m h1 h2 => by
      refine ⟨fun h => hact ⟨m, h1, h2, Or.inl h⟩, fun h => hact ⟨m, h1, h2, Or.inr ?_⟩⟩
      exact movesOn_controller_iff.mp h)
  refine ⟨j, hkj, Nat.le_refl _, ?_⟩
  have := act_at_keep hj hy' (by
    rw [hys', hyt']
    show y.sent + l.keep ≤ ev.time
    exact Nat.le_trans (Nat.add_le_add_right hys _) hkeep)
  rw [hyt', hyk'] at this
  exact this.imp id movesOn_controller_iff.mp

/-- `controller_only_when_due` clause 1: the first move on from the recipient. -/
theorem when_due_recipient (l : Limits) (evs : List Event) (i : Nat) (n : Id) (t : Target) (k : Kind)
    (tm : Time) (m : Nat) (em : Event) (hm : Monotone evs) (hi : evs[i]? = some (.raise n t k tm))
    (hn : heldAt step l evs i n = none) (him : i ≤ m) (hmm : evs[m]? = some em)
    (hmv : MovesOn n t k (effectsAt step l evs m))
    (hfirst : ∀ m', i ≤ m' → m' < m →
      ¬ MovesOn n t k (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' n) :
    ¬ MayWait (stateAt step l evs (m + 1)) t k ∨ RefusedAt step l evs m n ∨ ExpiredAt evs m n ∨
      tm + l.bound t ≤ em.time := by
  have hck : max (stateAt step l evs i).now tm = tm := clock_eq hm hi
  rcases Nat.lt_or_eq_of_le him with hlt | rfl
  · have hnoi := hfirst i (Nat.le_refl _) hlt
    rcases step_track_new (l := l) (t := t) (k := k) (tm := tm) (stateAt_unique l evs i) hn with hmv0 |
        ⟨y, hy, hyt, hys, hyk, -⟩
    · exact absurd (by rw [effectsAt_of hi]; exact hmv0) hnoi.1
    rw [hck] at hys
    have hml := (List.getElem?_eq_some_iff.mp hmm).1
    obtain ⟨y', hy', hyt', hys', hyk'⟩ := held_until (l := l) (evs := evs) (p := i) (T := t)
      (S := tm) (K := k) ⟨y, by rw [heldAt_succ hi]; exact hy, hyt, hys, hyk⟩ m hlt (Nat.le_of_lt hml)
      (fun m' h1 h2 => (hfirst m' (Nat.le_of_lt h1) h2).symm)
    have hmv' : MovesOn n y'.target y'.kind (step l (stateAt step l evs m) em).2 := by
      rw [hyt', hyk', ← effectsAt_of hmm]; exact hmv
    rcases step_cause (stateAt_unique l evs m) hy' hmv' with hw | hr | ⟨hd, -⟩ | hkk
    · left; rw [stateAt_succ hmm]; rwa [hyt', hyk'] at hw
    · exact Or.inr (Or.inl (refusedAt_of hmm hy' hr))
    · exact Or.inr (Or.inr (Or.inl (expiredAt_of hmm ((find_some hy').2) hd)))
    · right; right; right; rw [clock_eq hm hmm, hys', hyt'] at hkk; exact hkk
  · rw [hi] at hmm; cases hmm
    rcases step_cause_new (l := l) (stateAt_unique l evs i) hn
        (by rw [← effectsAt_of hi]; exact hmv) with hw | hkk
    · left; rw [stateAt_succ hi]; exact hw
    · right; right; right; rw [hck] at hkk; exact hkk

theorem not_takes_of_not_mayWait {σ : State} (h : ¬ MayWait σ .controller .plain) : ¬ Takes σ.controller :=
  fun ht => h ⟨ht, by simp⟩

/-- `controller_only_when_due` clause 2: the first outage write after the first publish to the
controller. -/
theorem when_due_controller (l : Limits) (evs : List Event) (i : Nat) (n : Id) (r : Role) (tm : Time)
    (k a : Nat) (ek : Event) (m : Nat) (em : Event) (hm : Monotone evs)
    (hi : evs[i]? = some (.raise n (.role r) .plain tm)) (hn : heldAt step l evs i n = none)
    (hik : i ≤ k) (hesc : Effect.escalate n a ∈ effectsAt step l evs k) (hk : evs[k]? = some ek)
    (hfirst : ∀ k', i ≤ k' → k' < k → ¬ (∃ f ∈ effectsAt step l evs k', f.escalates n = true) ∧
      Effect.outage n ∉ effectsAt step l evs k' ∧ ¬ ReachedAt step l evs k' n)
    (hkm : k ≤ m) (hmm : evs[m]? = some em) (hout : Effect.outage n ∈ effectsAt step l evs m)
    (hfirst2 : ∀ m', k ≤ m' → m' < m →
      Effect.outage n ∉ effectsAt step l evs m' ∧ ¬ ReachedAt step l evs m' n) :
    ¬ Takes (stateAt step l evs (m + 1)).controller ∨ RefusedAt step l evs m n ∨
      ek.time + l.keep ≤ em.time := by
  have hekm : ek.time ≤ em.time := hm k m ek em hkm hk hmm
  rw [effectsAt_of hk] at hesc
  -- the state after the first publish to the controller
  have hafter : (∃ y, find n (step l (stateAt step l evs k) ek).1.notices = some y ∧
      y.target = .controller ∧ y.kind = .plain ∧ y.sent = ek.time) ∨ l.keep = 0 := by
    rcases Nat.lt_or_eq_of_le hik with hlt | rfl
    · have hnoi := hfirst i (Nat.le_refl _) hlt
      rcases step_track_new (l := l) (t := .role r) (k := .plain) (tm := tm) (stateAt_unique l evs i) hn
          with hmv0 | ⟨y, hy, hyt, hys, hyk, -⟩
      · rw [← effectsAt_of hi] at hmv0
        rcases hmv0 with ⟨-, h⟩ | h
        · exact absurd h hnoi.1
        · exact absurd h hnoi.2.1
      have hkl := (List.getElem?_eq_some_iff.mp hk).1
      obtain ⟨x, hx, hxt, -, -⟩ := held_until (l := l) (evs := evs) (p := i) (T := .role r)
        (S := max (stateAt step l evs i).now tm) (K := .plain)
        ⟨y, by rw [heldAt_succ hi]; exact hy, hyt, hys, hyk⟩ k hlt (Nat.le_of_lt hkl)
        (fun m' h1 h2 => by
          have := hfirst m' (Nat.le_of_lt h1) h2
          refine ⟨this.2.2, fun h => ?_⟩
          rcases h with ⟨-, h⟩ | h
          · exact this.1 h
          · exact this.2.1 h)
      rcases role_escalate (stateAt_unique l evs k) hx (by rw [hxt]; simp) hesc with
          ⟨y, hy, hyt, hyk, hys⟩ | ⟨-, hk0⟩
      · exact Or.inl ⟨y, hy, hyt, hyk, by rw [hys, clock_eq hm hk]⟩
      · exact Or.inr hk0
    · rw [hi] at hk; cases hk
      rcases role_escalate_new (l := l) (stateAt_unique l evs i) hn hesc with
          ⟨y, hy, hyt, hyk, hys⟩ | ⟨-, hk0⟩
      · exact Or.inl ⟨y, hy, hyt, hyk, by rw [hys]; exact clock_eq hm hi⟩
      · exact Or.inr hk0
  rcases hafter with ⟨y, hy, hyt, hyk, hys⟩ | hk0
  rotate_left
  · right; right; rw [hk0]; simpa using hekm
  have hkm' : k < m := by
    rcases Nat.lt_or_eq_of_le hkm with h | rfl
    · exact h
    · rw [effectsAt_of hk] at hout
      have := outage_ends (stateAt_unique l evs k) hout
      rw [this] at hy; cases hy
  have hml := (List.getElem?_eq_some_iff.mp hmm).1
  obtain ⟨y', hy', hyt', hys', hyk'⟩ := held_until (l := l) (evs := evs) (p := k) (T := .controller)
    (S := ek.time) (K := .plain) ⟨y, by rw [heldAt_succ hk]; exact hy, hyt, hys, hyk⟩ m hkm'
    (Nat.le_of_lt hml)
    (fun m' h1 h2 => by
      have := hfirst2 m' (Nat.le_of_lt h1) h2
      exact ⟨this.2, fun h => this.1 (movesOn_controller_iff.mp h)⟩)
  have hmv' : MovesOn n y'.target y'.kind (step l (stateAt step l evs m) em).2 := by
    rw [hyt', hyk', movesOn_controller_iff, ← effectsAt_of hmm]; exact hout
  rcases step_cause (stateAt_unique l evs m) hy' hmv' with hw | hr | ⟨-, hct⟩ | hkk
  · left
    rw [hyt', hyk'] at hw
    rw [stateAt_succ hmm]
    exact not_takes_of_not_mayWait hw
  · exact Or.inr (Or.inl (refusedAt_of hmm hy' hr))
  · exact absurd hyt' hct
  · right; right; rw [clock_eq hm hmm, hys', hyt'] at hkk; exact hkk

end Notice
