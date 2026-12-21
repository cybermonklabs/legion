import Cores.Notice.Frame

/-!
# One notice through one step

With one notice of each id, a step does to held notice `x` what `evolve` says (a result of its
current publish, Envoy's dead letter of one of its copies, or Envoy's receipt that a session took
its kept copy, else nothing), then settles what is left; a raise of a new id does `publish` to the
new notice, then settles it. Every effect that names a notice comes from these, or is a holder
event's start.
-/

namespace Notice

/-- What the event does to held notice `x` itself, before the settle. -/
def evolve (l : Limits) (s : State) (e : Event) (x : Notice) : Option Notice × List Effect :=
  match e with
  | .result n a o _ => if n = x.id ∧ x.attempts = a then onResult l (clocked s e) x o else (some x, [])
  | .expired n t _ => if n = x.id then expire l (clocked s e) x t else (some x, [])
  | .taken n _ _ => if n = x.id then takeCopy l (clocked s e) x else (some x, [])
  | .withdrawUnsent n _ => if n = x.id then (none, []) else (some x, [])
  | _ => (some x, [])

theorem keeps_evolve (l : Limits) (s : State) (e : Event) (x : Notice) : Keeps x (evolve l s e x) := by
  unfold evolve
  split
  · split
    · exact keeps_onResult l _ x _
    · exact ⟨fun y hy => by simp at hy; subst hy; simp, by simp⟩
  · split
    · exact keeps_expire l _ x _
    · exact ⟨fun y hy => by simp at hy; subst hy; simp, by simp⟩
  · split
    · exact ⟨fun y hy => by simp [takeCopy] at hy, by simp [takeCopy]⟩
    · exact ⟨fun y hy => by simp at hy; subst hy; simp, by simp⟩
  · split
    · exact ⟨fun y hy => by simp at hy, by simp⟩
    · exact ⟨fun y hy => by simp at hy; subst hy; simp, by simp⟩
  · exact ⟨fun y hy => by simp at hy; subst hy; simp, by simp⟩

theorem find_append_of_some {n : Id} {xs ys : List Notice} {x : Notice} (h : find n xs = some x) :
    find n (xs ++ ys) = some x := by
  induction xs with
  | nil => simp [find] at h
  | cons z zs ih =>
    simp only [find, List.cons_append] at h ⊢
    split
    · rename_i hz; simpa [hz] using h
    · rename_i hz; simp [hz] at h; exact ih h

theorem find_append_of_none {n : Id} {xs ys : List Notice} (h : find n xs = none) :
    find n (xs ++ ys) = find n ys := by
  induction xs with
  | nil => rfl
  | cons z zs ih =>
    simp only [find, List.cons_append] at h ⊢
    split
    · rename_i hz; simp [hz] at h
    · rename_i hz; simp [hz] at h; exact ih h

theorem setHolder_notices (s : State) (t : Target) (h : Holder) :
    (setHolder s t h).notices = s.notices := by
  cases t <;> rfl

theorem setHolder_now (s : State) (t : Target) (h : Holder) : (setHolder s t h).now = s.now := by
  cases t <;> rfl

/-- The ids of a list after a decision on each notice: nodup, given the list's are. -/
theorem nodup_append_new {xs : List Notice} {o : Option Notice} {n : Id}
    (hu : (xs.map Notice.id).Nodup) (hn : find n xs = none) (ho : ∀ y, o = some y → y.id = n) :
    ((xs ++ o.toList).map Notice.id).Nodup := by
  cases o with
  | none => simpa using hu
  | some y =>
    simp only [Option.toList_some, List.map_append, List.map_cons, List.map_nil]
    rw [List.nodup_append]
    refine ⟨hu, by simp, ?_⟩
    intro a ha b hb
    simp at hb; subst hb
    obtain ⟨z, hz, rfl⟩ := List.mem_map.mp ha
    rw [ho y rfl]
    exact (find_none.mp hn) z hz

theorem find_update_of_unique {n : Id} {o : Option Notice} {xs : List Notice} {x : Notice}
    (hu : (xs.map Notice.id).Nodup) (hx : find n xs = some x) (ho : ∀ y, o = some y → y.id = n) :
    find n (update n o xs) = o := by
  induction xs with
  | nil => simp [find] at hx
  | cons w ws ih =>
    simp only [List.map_cons, List.nodup_cons] at hu
    simp only [find] at hx
    simp only [update]
    split
    · rename_i hw
      cases o with
      | none =>
        simp only [Option.toList_none, List.nil_append]
        apply find_none.mpr
        intro z hz hzn
        exact hu.1 (List.mem_map.mpr ⟨z, hz, hzn.trans hw.symm⟩)
      | some y => simp [find, ho y rfl]
    · rename_i hw
      simp only [hw, ite_false] at hx
      simp only [find, hw, ite_false]
      exact ih hu.2 hx

theorem find_update_ne {n m : Id} {o : Option Notice} {xs : List Notice} (hnm : n ≠ m)
    (ho : ∀ y, o = some y → y.id = m) : find n (update m o xs) = find n xs := by
  induction xs with
  | nil => rfl
  | cons w ws ih =>
    simp only [update]
    split
    · rename_i hw
      have hwn : ¬ w.id = n := fun h => hnm (h.symm.trans hw)
      cases o with
      | none => simp [find, hwn]
      | some y =>
        have hy : ¬ y.id = n := fun h => hnm (h.symm.trans (ho y rfl))
        simp [find, hwn, hy]
    · by_cases hwn : w.id = n <;> simp [find, hwn, ih]

theorem find_sweep_some {f : Notice → Option Notice × List Effect} {xs : List Notice} {n : Id}
    {x : Notice} (hu : (xs.map Notice.id).Nodup) (hf : ∀ x y, (f x).1 = some y → y.id = x.id)
    (hx : find n xs = some x) : find n (sweepNotices f xs) = (f x).1 := by
  obtain ⟨hnd, horig⟩ := sweep_nodup hu hf
  obtain ⟨hxm, hxn⟩ := find_some hx
  cases hfx : (f x).1 with
  | some y => exact find_of_mem hnd (mem_sweepNotices.mpr ⟨x, hxm, hfx⟩) ((hf x y hfx).trans hxn)
  | none =>
    apply find_none.mpr
    intro z hz hzn
    obtain ⟨w, hw, hwz, hzw⟩ := horig z hz
    have hwx : w = x := Option.some.inj ((find_of_mem hu hw (hzw.symm.trans hzn)).symm.trans hx)
    subst hwx
    rw [hfx] at hwz
    cases hwz

theorem find_sweep_none {f : Notice → Option Notice × List Effect} {xs : List Notice} {n : Id}
    (hf : ∀ x y, (f x).1 = some y → y.id = x.id) (hx : find n xs = none) :
    find n (sweepNotices f xs) = none := by
  apply find_none.mpr
  intro z hz hzn
  obtain ⟨w, hw, hwz⟩ := mem_sweepNotices.mp hz
  exact find_none.mp hx w hw ((hf w z hwz).symm.trans hzn)

theorem sweepEffects_named {f : Notice → Option Notice × List Effect} {xs : List Notice} {n : Id}
    {x : Notice} (hu : (xs.map Notice.id).Nodup) (hk : ∀ w, ∀ g ∈ (f w).2, g.id = w.id)
    (hx : find n xs = some x) {g : Effect} (hg : g ∈ sweepEffects f xs) (hgn : g.id = n) :
    g ∈ (f x).2 := by
  obtain ⟨w, hw, hgw⟩ := mem_sweepEffects.mp hg
  have hwx : w = x :=
    Option.some.inj ((find_of_mem hu hw ((hk w g hgw).symm.trans hgn)).symm.trans hx)
  exact hwx ▸ hgw

theorem sweepEffects_named_none {f : Notice → Option Notice × List Effect} {xs : List Notice}
    {n : Id} (hk : ∀ w, ∀ g ∈ (f w).2, g.id = w.id) (hx : find n xs = none) {g : Effect}
    (hg : g ∈ sweepEffects f xs) : g.id ≠ n := by
  intro hgn
  obtain ⟨w, hw, hgw⟩ := mem_sweepEffects.mp hg
  exact find_none.mp hx w hw ((hk w g hgw).symm.trans hgn)

theorem mid_unique (l : Limits) (s : State) (e : Event) (hu : Unique s) : Unique (mid l s e).1 := by
  rcases mid_cases l s e with ⟨n, t, k, tm, rfl, hf, hm⟩ | ⟨n, a, o, tm, x, rfl, hf, -, hm⟩ |
      ⟨n, t', tm, x, rfl, hf, hm⟩ | ⟨n, x, -, hf, hm⟩ | ⟨t, h, tm, rfl, hm⟩ | ⟨-, hm⟩ <;>
      rw [hm]
  · exact nodup_append_new hu hf (fun y hy => (keeps_publish l _ _).1 y hy |>.1)
  · exact (update_nodup hu (fun y hy =>
      ((keeps_onResult l _ x o).1 y hy).1.trans (find_some hf).2)).1
  · exact (update_nodup hu (fun y hy =>
      ((keeps_expire l _ x t').1 y hy).1.trans (find_some hf).2)).1
  · exact (update_nodup hu (fun y hy => by simp at hy)).1
  · show ((setHolder (clocked s _) t h).notices.map Notice.id).Nodup
    rw [setHolder_notices]; exact hu
  · exact hu

theorem keeps_settle_id (l : Limits) (σ : State) :
    ∀ w y, (settle l σ w).1 = some y → y.id = w.id := fun w y h => ((keeps_settle l σ w).1 y h).1

theorem step_unique (l : Limits) (s : State) (e : Event) (hu : Unique s) : Unique (step l s e).1 :=
  (sweep_nodup (mid_unique l s e hu) (keeps_settle_id l _)).1

theorem runOf_unique (l : Limits) (s : State) (evs : List Event) (hu : Unique s) :
    Unique (runOf step l s evs) := by
  induction evs generalizing s with
  | nil => exact hu
  | cons e es ih => exact ih _ (step_unique l s e hu)

/-- `IdsUnique`: one notice of each id in every state of every run. -/
theorem idsUnique : IdsUnique step := fun l evs => runOf_unique l State.init evs List.nodup_nil

/-- The event's own change to held notice `x`. -/
theorem mid_held {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice} (hu : Unique s)
    (hx : find n s.notices = some x) :
    find n (mid l s e).1.notices = (evolve l s e x).1 ∧
    (∀ g ∈ (evolve l s e x).2, g ∈ (mid l s e).2) ∧
    (∀ g ∈ (mid l s e).2, g.id = n → g ∈ (evolve l s e x).2 ∨ ∃ t, g = .start n t) := by
  have hxn := (find_some hx).2
  cases e with
  | raise m t k tm =>
    cases hf : find m s.notices with
    | none =>
      have hmn : m ≠ n := by rintro rfl; rw [hf] at hx; cases hx
      have hm : mid l s (.raise m t k tm) =
          ({ clocked s (.raise m t k tm) with notices := s.notices ++
            (publish l (clocked s (.raise m t k tm)) (fresh (clocked s (.raise m t k tm)) m t k)).1.toList },
          (publish l (clocked s (.raise m t k tm)) (fresh (clocked s (.raise m t k tm)) m t k)).2) := by
        simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩
      rw [hm]
      have hkp := keeps_publish l (clocked s (.raise m t k tm)) (fresh (clocked s (.raise m t k tm)) m t k)
      refine ⟨find_append_of_some hx, by simp [evolve], fun g hg hgn => ?_⟩
      exact absurd ((hkp.2 g hg).symm.trans hgn) hmn
    | some y =>
      have hm : mid l s (.raise m t k tm) = (clocked s (.raise m t k tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      rw [hm]
      exact ⟨hx, by simp [evolve], by simp⟩
  | result m a o tm =>
    cases hf : find m s.notices with
    | none =>
      have hm : mid l s (.result m a o tm) = (clocked s (.result m a o tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      have hmx : ¬ (m = x.id ∧ x.attempts = a) := by
        rintro ⟨rfl, -⟩; rw [hxn] at hf; rw [hf] at hx; cases hx
      have hev : evolve l s (.result m a o tm) x = (some x, []) := by simp [evolve, hmx]
      rw [hm, hev]
      exact ⟨hx, by simp, by simp⟩
    | some y =>
      have hym := (find_some hf).2
      by_cases ha : y.attempts = a
      · have hm : mid l s (.result m a o tm) =
            ({ clocked s (.result m a o tm) with
                notices := update m (onResult l (clocked s (.result m a o tm)) y o).1 s.notices },
              (onResult l (clocked s (.result m a o tm)) y o).2) := by
          simp [mid, Rules.apply, find_clocked, hf, ha]; exact ⟨rfl, rfl⟩
        rw [hm]
        have hky := keeps_onResult l (clocked s (.result m a o tm)) y o
        have hoid : ∀ z, (onResult l (clocked s (.result m a o tm)) y o).1 = some z → z.id = m :=
          fun z hz => (hky.1 z hz).1.trans hym
        by_cases hmn : m = n
        · subst hmn
          have hyx : y = x := Option.some.inj (hf.symm.trans hx)
          subst hyx
          have hev : evolve l s (.result m a o tm) y = onResult l (clocked s (.result m a o tm)) y o := by
            simp [evolve, hym, ha]
          rw [hev]
          exact ⟨find_update_of_unique hu hf hoid, fun g hg => hg, fun g hg _ => Or.inl hg⟩
        · have hmx : ¬ (m = x.id ∧ x.attempts = a) := fun h => hmn (h.1.trans hxn)
          have hev : evolve l s (.result m a o tm) x = (some x, []) := by simp [evolve, hmx]
          rw [hev]
          refine ⟨(find_update_ne (Ne.symm hmn) hoid).trans hx, by simp, fun g hg hgn => ?_⟩
          exact absurd ((hky.2 g hg).symm.trans hgn) (fun h => hmn (hym.symm.trans h))
      · have hm : mid l s (.result m a o tm) = (clocked s (.result m a o tm), []) := by
          simp [mid, Rules.apply, find_clocked, hf, ha]
        have hev : evolve l s (.result m a o tm) x = (some x, []) := by
          simp only [evolve]
          split
          · rename_i h
            obtain ⟨rfl, hxa⟩ := h
            have hyx : y = x := Option.some.inj (hf.symm.trans (hxn ▸ hx))
            exact absurd (hyx ▸ hxa) ha
          · rfl
        rw [hm, hev]
        exact ⟨hx, by simp, by simp⟩
  | expired m t' tm =>
    cases hf : find m s.notices with
    | none =>
      have hm : mid l s (.expired m t' tm) = (clocked s (.expired m t' tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      have hmx : m ≠ x.id := by
        rintro rfl; rw [hxn] at hf; rw [hf] at hx; cases hx
      have hev : evolve l s (.expired m t' tm) x = (some x, []) := by simp [evolve, hmx]
      rw [hm, hev]
      exact ⟨hx, by simp, by simp⟩
    | some y =>
      have hym := (find_some hf).2
      have hm : mid l s (.expired m t' tm) =
          ({ clocked s (.expired m t' tm) with
              notices := update m (expire l (clocked s (.expired m t' tm)) y t').1 s.notices },
            (expire l (clocked s (.expired m t' tm)) y t').2) := by
        simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩
      rw [hm]
      have hky := keeps_expire l (clocked s (.expired m t' tm)) y t'
      have hoid : ∀ z, (expire l (clocked s (.expired m t' tm)) y t').1 = some z → z.id = m :=
        fun z hz => (hky.1 z hz).1.trans hym
      by_cases hmn : m = n
      · subst hmn
        have hyx : y = x := Option.some.inj (hf.symm.trans hx)
        subst hyx
        have hev : evolve l s (.expired m t' tm) y = expire l (clocked s (.expired m t' tm)) y t' := by
          simp [evolve, hym]
        rw [hev]
        exact ⟨find_update_of_unique hu hf hoid, fun g hg => hg, fun g hg _ => Or.inl hg⟩
      · have hmx : m ≠ x.id := fun h => hmn (h.trans hxn)
        have hev : evolve l s (.expired m t' tm) x = (some x, []) := by simp [evolve, hmx]
        rw [hev]
        refine ⟨(find_update_ne (Ne.symm hmn) hoid).trans hx, by simp, fun g hg hgn => ?_⟩
        exact absurd ((hky.2 g hg).symm.trans hgn) (fun h => hmn (hym.symm.trans h))
  | taken m t' tm =>
    cases hf : find m s.notices with
    | none =>
      have hm : mid l s (.taken m t' tm) = (clocked s (.taken m t' tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      have hmx : m ≠ x.id := by
        rintro rfl; rw [hxn] at hf; rw [hf] at hx; cases hx
      have hev : evolve l s (.taken m t' tm) x = (some x, []) := by simp [evolve, hmx]
      rw [hm, hev]
      exact ⟨hx, by simp, by simp⟩
    | some y =>
      have hym := (find_some hf).2
      have hm : mid l s (.taken m t' tm) =
          ({ clocked s (.taken m t' tm) with notices := update m none s.notices }, []) := by
        simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩
      rw [hm]
      have hoid : ∀ z, (none : Option Notice) = some z → z.id = m := fun z hz => by cases hz
      by_cases hmn : m = n
      · subst hmn
        have hyx : y = x := Option.some.inj (hf.symm.trans hx)
        subst hyx
        have hev : evolve l s (.taken m t' tm) y = (none, []) := by simp [evolve, hym, takeCopy]
        rw [hev]
        exact ⟨find_update_of_unique hu hf hoid, by simp, by simp⟩
      · have hmx : m ≠ x.id := fun h => hmn (h.trans hxn)
        have hev : evolve l s (.taken m t' tm) x = (some x, []) := by simp [evolve, hmx]
        rw [hev]
        exact ⟨(find_update_ne (Ne.symm hmn) hoid).trans hx, by simp, by simp⟩
  | withdrawUnsent m tm =>
    change (find n (update m none s.notices) = (evolve l s (.withdrawUnsent m tm) x).1) ∧
      (∀ g ∈ (evolve l s (.withdrawUnsent m tm) x).2, g ∈ ([] : List Effect)) ∧ _
    by_cases hmn : m = n
    · rw [hmn]
      rw [show evolve l s (.withdrawUnsent n tm) x = (none, []) by simp [evolve, hxn]]
      exact ⟨find_update_of_unique (o := none) hu hx (by simp), by simp, by simp [mid, Rules.apply]⟩
    · have hmx : m ≠ x.id := fun h => hmn (h.trans hxn)
      rw [show evolve l s (.withdrawUnsent m tm) x = (some x, []) by simp [evolve, hmx]]
      exact ⟨(find_update_ne (o := none) (Ne.symm hmn) (by simp)).trans hx, by simp,
        by simp [mid, Rules.apply]⟩
  | holder t h tm =>
    refine ⟨?_, by simp [evolve], fun g hg hgn => Or.inr ?_⟩
    · show find n (setHolder (clocked s _) t h).notices = _
      rw [setHolder_notices]; exact hx
    · obtain ⟨-, z, -, -, -, rfl⟩ := mem_holderStarts (show g ∈ holderStarts s.notices t h from hg)
      exact ⟨t, by simp only [Effect.id] at hgn; rw [hgn]⟩
  | tick tm => exact ⟨hx, by simp [evolve], by simp [mid, Rules.apply]⟩

/-- One step on held notice `x`: the event's change, then the settle of what is left. -/
theorem step_held {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice} (hu : Unique s)
    (hx : find n s.notices = some x) :
    find n (step l s e).1.notices = (evolve l s e x).1.bind (fun z => (settle l (mid l s e).1 z).1) ∧
    (∀ g ∈ (evolve l s e x).2, g ∈ (step l s e).2) ∧
    (∀ z, (evolve l s e x).1 = some z → ∀ g ∈ (settle l (mid l s e).1 z).2, g ∈ (step l s e).2) ∧
    (∀ g ∈ (step l s e).2, g.id = n → g ∈ (evolve l s e x).2 ∨ (∃ t, g = .start n t) ∨
       ∃ z, (evolve l s e x).1 = some z ∧ g ∈ (settle l (mid l s e).1 z).2) := by
  obtain ⟨hmf, hme, hmn⟩ := mid_held (l := l) (e := e) hu hx
  have hmu := mid_unique l s e hu
  have hke : ∀ w, ∀ g ∈ (settle l (mid l s e).1 w).2, g.id = w.id := fun w => (keeps_settle _ _ w).2
  refine ⟨?_, ?_, ?_, ?_⟩
  · show find n (sweepNotices _ _) = _
    cases hev : (evolve l s e x).1 with
    | none => rw [hev] at hmf; exact find_sweep_none (keeps_settle_id l _) hmf
    | some z => rw [hev] at hmf; exact find_sweep_some hmu (keeps_settle_id l _) hmf
  · intro g hg; rw [step_snd]; exact List.mem_append_left _ (hme g hg)
  · intro z hz g hg
    rw [step_snd]
    exact List.mem_append_right _ (mem_sweepEffects.mpr ⟨z, (find_some (hmf.trans hz)).1, hg⟩)
  · intro g hg hgn
    rw [step_snd, List.mem_append] at hg
    rcases hg with hg | hg
    · exact (hmn g hg hgn).elim Or.inl (fun h => Or.inr (Or.inl h))
    · cases hev : (evolve l s e x).1 with
      | none => rw [hev] at hmf; exact absurd hgn (sweepEffects_named_none hke hmf hg)
      | some z =>
        rw [hev] at hmf
        exact Or.inr (Or.inr ⟨z, rfl, sweepEffects_named hmu hke hmf hg hgn⟩)

/-- One step on the notice a raise of a new id makes: its publish, then the settle of what is left. -/
theorem step_new {l : Limits} {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    (hu : Unique s) (hn : find n s.notices = none) :
    find n (step l s (.raise n t k tm)).1.notices =
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1.bind
        (fun z => (settle l (mid l s (.raise n t k tm)).1 z).1) ∧
    (∀ g ∈ (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).2,
      g ∈ (step l s (.raise n t k tm)).2) ∧
    (∀ z, (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 = some z →
      ∀ g ∈ (settle l (mid l s (.raise n t k tm)).1 z).2, g ∈ (step l s (.raise n t k tm)).2) ∧
    (∀ g ∈ (step l s (.raise n t k tm)).2, g.id = n →
      g ∈ (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).2 ∨
      ∃ z, (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 = some z ∧
        g ∈ (settle l (mid l s (.raise n t k tm)).1 z).2) := by
  have hm : mid l s (.raise n t k tm) =
      ({ clocked s (.raise n t k tm) with notices := s.notices ++
        (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1.toList },
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).2) := by
    simp [mid, Rules.apply, find_clocked, hn]; exact ⟨rfl, rfl⟩
  have hkp := keeps_publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)
  have hmu := mid_unique l s (.raise n t k tm) hu
  have hke : ∀ w, ∀ g ∈ (settle l (mid l s (.raise n t k tm)).1 w).2, g.id = w.id :=
    fun w => (keeps_settle _ _ w).2
  have hmf : find n (mid l s (.raise n t k tm)).1.notices =
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 := by
    rw [hm]
    show find n (s.notices ++ _) = _
    rw [find_append_of_none hn]
    cases hp : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
    | none => rfl
    | some z => simp [find, (hkp.1 z hp).1, fresh]
  refine ⟨?_, ?_, ?_, ?_⟩
  · show find n (sweepNotices _ _) = _
    cases hp : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
    | none => rw [hp] at hmf; exact find_sweep_none (keeps_settle_id l _) hmf
    | some z => rw [hp] at hmf; exact find_sweep_some hmu (keeps_settle_id l _) hmf
  · intro g hg; rw [step_snd, hm]; exact List.mem_append_left _ hg
  · intro z hz g hg
    rw [step_snd]
    exact List.mem_append_right _ (mem_sweepEffects.mpr ⟨z, (find_some (hmf.trans hz)).1, hg⟩)
  · intro g hg hgn
    rw [step_snd, List.mem_append] at hg
    rcases hg with hg | hg
    · rw [hm] at hg; exact Or.inl hg
    · cases hp : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
      | none => rw [hp] at hmf; exact absurd hgn (sweepEffects_named_none hke hmf hg)
      | some z =>
        rw [hp] at hmf
        exact Or.inr ⟨z, rfl, sweepEffects_named hmu hke hmf hg hgn⟩

end Notice
