import Cores.Notice.PerNotice

/-!
# The step's facts on one notice that need no uniqueness, and the absent id
-/

namespace Notice

theorem publish_some_sends {l : Limits} {σ : State} {x y : Notice} (h : (publish l σ x).1 = some y) :
    Sends y (publish l σ x).2 := by
  cases hc : canSend σ x
  · rw [publish_of_not hc] at h
    exact (moveOn_some h).elim
  · rw [publish_of_canSend hc] at h ⊢
    simp at h; subst h
    exact sends_sendTo l σ _ _ (fun g hg => List.mem_append_left _ hg)

theorem sends_congr {y z : Notice} {effs : List Effect} (h : Sends z effs) (hid : y.id = z.id)
    (ht : y.target = z.target) (ha : y.attempts = z.attempts) : Sends y effs := by
  unfold Sends at h ⊢; rw [ht, hid, ha]; exact h

theorem sends_mono {y : Notice} {a b : List Effect} (h : Sends y a) (hsub : ∀ g ∈ a, g ∈ b) :
    Sends y b := by
  unfold Sends at h ⊢
  cases ht : y.target <;> rw [ht] at h <;>
  · obtain ⟨f, hf, hd⟩ := h
    exact ⟨f, hsub f hf, hd⟩

theorem fresh_target (s : State) (n : Id) (t : Target) (k : Kind) : (fresh s n t k).target = t := by
  simp [fresh, Notice.target]

theorem mid_now (l : Limits) (s : State) (e : Event) : (mid l s e).1.now = max s.now e.time := by
  rcases mid_cases l s e with ⟨n, t, k, tm, rfl, -, hm⟩ | ⟨n, a, o, tm, x, rfl, -, -, hm⟩ |
      ⟨n, t', tm, x, rfl, -, hm⟩ | ⟨n, x, -, -, hm⟩ | ⟨t, h, tm, rfl, hm⟩ | ⟨-, hm⟩ <;>
      rw [hm]
  · rfl
  · rfl
  · rfl
  · rfl
  · show (setHolder (clocked s _) t h).now = _; rw [setHolder_now]; rfl
  · rfl

theorem step_now (l : Limits) (s : State) (e : Event) : (step l s e).1.now = max s.now e.time :=
  mid_now l s e

/-- A step that is no holder event keeps the holders. -/
theorem mid_holders (l : Limits) (s : State) (e : Event) (he : ∀ t h tm, e ≠ .holder t h tm) :
    (mid l s e).1.holders = s.holders ∧ (mid l s e).1.controller = s.controller := by
  rcases mid_cases l s e with ⟨n, t, k, tm, rfl, -, hm⟩ | ⟨n, a, o, tm, x, rfl, -, -, hm⟩ |
      ⟨n, t', tm, x, rfl, -, hm⟩ | ⟨n, x, -, -, hm⟩ | ⟨t, h, tm, rfl, hm⟩ | ⟨-, hm⟩ <;>
      rw [hm]
  · exact ⟨rfl, rfl⟩
  · exact ⟨rfl, rfl⟩
  · exact ⟨rfl, rfl⟩
  · exact ⟨rfl, rfl⟩
  · exact absurd rfl (he t h tm)
  · exact ⟨rfl, rfl⟩

/-- The event's change to held notice `x`, as membership, with no uniqueness. -/
theorem mid_held_mem {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice}
    (hx : find n s.notices = some x) :
    (∀ z, (evolve l s e x).1 = some z → z ∈ (mid l s e).1.notices) ∧
    (∀ g ∈ (evolve l s e x).2, g ∈ (mid l s e).2) := by
  have ⟨hxm, hxn⟩ := find_some hx
  cases e with
  | raise m t k tm =>
    refine ⟨fun z hz => ?_, by simp [evolve]⟩
    simp [evolve] at hz; subst hz
    cases hf : find m s.notices with
    | none =>
      have hm : (mid l s (.raise m t k tm)).1.notices = s.notices ++
          (publish l (clocked s (.raise m t k tm)) (fresh (clocked s (.raise m t k tm)) m t k)).1.toList := by
        simp [mid, Rules.apply, find_clocked, hf]; rfl
      rw [hm]; exact List.mem_append_left _ hxm
    | some y =>
      have hm : (mid l s (.raise m t k tm)).1.notices = s.notices := by
        simp [mid, Rules.apply, find_clocked, hf]; rfl
      rw [hm]; exact hxm
  | result m a o tm =>
    cases hf : find m s.notices with
    | none =>
      have hm : mid l s (.result m a o tm) = (clocked s (.result m a o tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      have hmx : ¬ (m = x.id ∧ x.attempts = a) := by
        rintro ⟨rfl, -⟩; rw [hxn] at hf; rw [hf] at hx; cases hx
      have hev : evolve l s (.result m a o tm) x = (some x, []) := by simp [evolve, hmx]
      rw [hm, hev]
      exact ⟨fun z hz => by simp at hz; subst hz; exact hxm, by simp⟩
    | some y =>
      have hym := (find_some hf).2
      by_cases ha : y.attempts = a
      · have hm : mid l s (.result m a o tm) =
            ({ clocked s (.result m a o tm) with
                notices := update m (onResult l (clocked s (.result m a o tm)) y o).1 s.notices },
              (onResult l (clocked s (.result m a o tm)) y o).2) := by
          simp [mid, Rules.apply, find_clocked, hf, ha]; exact ⟨rfl, rfl⟩
        rw [hm]
        by_cases hmn : m = n
        · subst hmn
          have hyx : y = x := Option.some.inj (hf.symm.trans hx)
          subst hyx
          have hev : evolve l s (.result m a o tm) y = onResult l (clocked s (.result m a o tm)) y o := by
            simp [evolve, hym, ha]
          rw [hev]
          exact ⟨fun z hz => mem_update_new hf hz, fun g hg => hg⟩
        · have hmx : ¬ (m = x.id ∧ x.attempts = a) := fun h => hmn (h.1.trans hxn)
          have hev : evolve l s (.result m a o tm) x = (some x, []) := by simp [evolve, hmx]
          rw [hev]
          refine ⟨fun z hz => ?_, by simp⟩
          simp at hz; subst hz
          exact mem_update_of_ne hxm (fun h => hmn (h.symm.trans hxn))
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
        exact ⟨fun z hz => by simp at hz; subst hz; exact hxm, by simp⟩
  | expired m t' tm =>
    cases hf : find m s.notices with
    | none =>
      have hm : mid l s (.expired m t' tm) = (clocked s (.expired m t' tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      have hmx : m ≠ x.id := by
        rintro rfl; rw [hxn] at hf; rw [hf] at hx; cases hx
      have hev : evolve l s (.expired m t' tm) x = (some x, []) := by simp [evolve, hmx]
      rw [hm, hev]
      exact ⟨fun z hz => by simp at hz; subst hz; exact hxm, by simp⟩
    | some y =>
      have hym := (find_some hf).2
      have hm : mid l s (.expired m t' tm) =
          ({ clocked s (.expired m t' tm) with
              notices := update m (expire l (clocked s (.expired m t' tm)) y t').1 s.notices },
            (expire l (clocked s (.expired m t' tm)) y t').2) := by
        simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩
      rw [hm]
      by_cases hmn : m = n
      · subst hmn
        have hyx : y = x := Option.some.inj (hf.symm.trans hx)
        subst hyx
        have hev : evolve l s (.expired m t' tm) y = expire l (clocked s (.expired m t' tm)) y t' := by
          simp [evolve, hym]
        rw [hev]
        exact ⟨fun z hz => mem_update_new hf hz, fun g hg => hg⟩
      · have hmx : m ≠ x.id := fun h => hmn (h.trans hxn)
        have hev : evolve l s (.expired m t' tm) x = (some x, []) := by simp [evolve, hmx]
        rw [hev]
        refine ⟨fun z hz => ?_, by simp⟩
        simp at hz; subst hz
        exact mem_update_of_ne hxm (fun h => hmn (h.symm.trans hxn))
  | taken m t' tm =>
    cases hf : find m s.notices with
    | none =>
      have hm : mid l s (.taken m t' tm) = (clocked s (.taken m t' tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      have hmx : m ≠ x.id := by
        rintro rfl; rw [hxn] at hf; rw [hf] at hx; cases hx
      have hev : evolve l s (.taken m t' tm) x = (some x, []) := by simp [evolve, hmx]
      rw [hm, hev]
      exact ⟨fun z hz => by simp at hz; subst hz; exact hxm, by simp⟩
    | some y =>
      have hym := (find_some hf).2
      have hm : mid l s (.taken m t' tm) =
          ({ clocked s (.taken m t' tm) with notices := update m none s.notices }, []) := by
        simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩
      rw [hm]
      by_cases hmn : m = n
      · subst hmn
        have hyx : y = x := Option.some.inj (hf.symm.trans hx)
        subst hyx
        have hev : evolve l s (.taken m t' tm) y = (none, []) := by simp [evolve, hym, takeCopy]
        rw [hev]
        exact ⟨fun z hz => by simp at hz, by simp⟩
      · have hmx : m ≠ x.id := fun h => hmn (h.trans hxn)
        have hev : evolve l s (.taken m t' tm) x = (some x, []) := by simp [evolve, hmx]
        rw [hev]
        refine ⟨fun z hz => ?_, by simp⟩
        simp at hz; subst hz
        exact mem_update_of_ne hxm (fun h => hmn (h.symm.trans hxn))
  | withdrawUnsent m tm =>
    by_cases hmx : m = x.id
    · simp [evolve, hmx]
    · simp only [evolve, if_neg hmx]
      refine ⟨fun z hz => ?_, by simp⟩
      simp at hz; subst hz
      exact mem_update_of_ne hxm (Ne.symm hmx)
  | holder t h tm =>
    refine ⟨fun z hz => ?_, by simp [evolve]⟩
    simp [evolve] at hz; rw [← hz]
    show x ∈ (setHolder (clocked s _) t h).notices
    rw [setHolder_notices]; exact hxm
  | tick tm =>
    refine ⟨fun z hz => ?_, by simp [evolve]⟩
    simp [evolve] at hz; subst hz; exact hxm

/-- The raise of a new id, as membership, with no uniqueness. -/
theorem mid_new_mem {l : Limits} {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    (hn : find n s.notices = none) :
    (∀ z, (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 = some z →
      z ∈ (mid l s (.raise n t k tm)).1.notices) ∧
    (mid l s (.raise n t k tm)).2 =
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).2 := by
  have hm : mid l s (.raise n t k tm) =
      ({ clocked s (.raise n t k tm) with notices := s.notices ++
        (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1.toList },
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).2) := by
    simp [mid, Rules.apply, find_clocked, hn]; exact ⟨rfl, rfl⟩
  rw [hm]
  exact ⟨fun z hz => List.mem_append_right _ (by simp [hz]), rfl⟩

theorem step_effects_of_mid {l : Limits} {s : State} {e : Event} {g : Effect} (hg : g ∈ (mid l s e).2) :
    g ∈ (step l s e).2 := by
  rw [step_snd]; exact List.mem_append_left _ hg

theorem step_effects_of_settle {l : Limits} {s : State} {e : Event} {z : Notice}
    (hz : z ∈ (mid l s e).1.notices) {g : Effect} (hg : g ∈ (settle l (mid l s e).1 z).2) :
    g ∈ (step l s e).2 := by
  rw [step_snd]; exact List.mem_append_right _ (mem_sweepEffects.mpr ⟨z, hz, hg⟩)

theorem step_notices_of_settle {l : Limits} {s : State} {e : Event} {z y : Notice}
    (hz : z ∈ (mid l s e).1.notices) (hy : (settle l (mid l s e).1 z).1 = some y) :
    y ∈ (step l s e).1.notices :=
  mem_sweepNotices.mpr ⟨z, hz, hy⟩

/-- An id the core does not hold and the event does not raise: no notice of it after the step, and
no effect names it. -/
theorem step_absent {l : Limits} {s : State} {e : Event} {n : Id} (hn : find n s.notices = none)
    (he : ∀ t k tm, e ≠ .raise n t k tm) :
    find n (step l s e).1.notices = none ∧ ∀ g ∈ (step l s e).2, g.id ≠ n := by
  have hmid : find n (mid l s e).1.notices = none ∧ ∀ g ∈ (mid l s e).2, g.id ≠ n := by
    rcases mid_cases l s e with ⟨m, t, k, tm, rfl, hf, hm⟩ | ⟨m, a, o, tm, x, rfl, hf, -, hm⟩ |
        ⟨m, t', tm, x, rfl, hf, hm⟩ | ⟨m, x, -, hf, hm⟩ | ⟨t, h, tm, rfl, hm⟩ | ⟨-, hm⟩ <;>
        rw [hm]
    · have hmn : m ≠ n := by rintro rfl; exact he t k tm rfl
      have hkp := keeps_publish l (clocked s (.raise m t k tm)) (fresh (clocked s (.raise m t k tm)) m t k)
      refine ⟨?_, fun g hg hgn => hmn ((hkp.2 g hg).symm.trans hgn)⟩
      show find n (s.notices ++ _) = none
      rw [find_append_of_none hn]
      cases hp : (publish l (clocked s (.raise m t k tm)) (fresh (clocked s (.raise m t k tm)) m t k)).1 with
      | none => rfl
      | some z =>
        have : z.id = m := (hkp.1 z hp).1
        simp [find, this, hmn]
    · have hxm := find_some hf
      have hmn : m ≠ n := by rintro rfl; rw [hf] at hn; cases hn
      have hky := keeps_onResult l (clocked s (.result m a o tm)) x o
      refine ⟨?_, fun g hg hgn => hmn (hxm.2.symm.trans ((hky.2 g hg).symm.trans hgn))⟩
      show find n (update m _ s.notices) = none
      rw [find_update_ne (Ne.symm hmn) (fun z hz => ((hky.1 z hz).1).trans hxm.2)]
      exact hn
    · have hxm := find_some hf
      have hmn : m ≠ n := by rintro rfl; rw [hf] at hn; cases hn
      have hky := keeps_expire l (clocked s (.expired m t' tm)) x t'
      refine ⟨?_, fun g hg hgn => hmn (hxm.2.symm.trans ((hky.2 g hg).symm.trans hgn))⟩
      show find n (update m _ s.notices) = none
      rw [find_update_ne (Ne.symm hmn) (fun z hz => ((hky.1 z hz).1).trans hxm.2)]
      exact hn
    · have hxm := find_some hf
      have hmn : m ≠ n := by rintro rfl; rw [hf] at hn; cases hn
      refine ⟨?_, by simp⟩
      show find n (update m none s.notices) = none
      rw [find_update_ne (Ne.symm hmn) (fun z hz => by cases hz)]
      exact hn
    · refine ⟨?_, fun g hg hgn => ?_⟩
      · show find n (setHolder (clocked s _) t h).notices = none
        rw [setHolder_notices]; exact hn
      · obtain ⟨-, z, hz, -, -, rfl⟩ := mem_holderStarts (show g ∈ holderStarts s.notices t h from hg)
        exact find_none.mp hn z hz hgn
    · exact ⟨hn, by simp⟩
  refine ⟨find_sweep_none (keeps_settle_id l _) hmid.1, fun g hg hgn => ?_⟩
  rw [step_snd, List.mem_append] at hg
  rcases hg with hg | hg
  · exact hmid.2 g hg hgn
  · exact sweepEffects_named_none (fun w => (keeps_settle _ _ w).2) hmid.1 hg hgn

end Notice
