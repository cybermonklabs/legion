import Cores.Notice.StepProofs

/-!
# Which notice an effect is of, and how often

`upgrade_notice_never_to_controller`, clause 1 of `moved_on_once` (an issue write and an alert, each
once, in the step that ends the notice), and `controller_never_carries` (every publish and start of
a notice goes to its own recipient).
-/

namespace Notice

theorem kindOf_held {s : State} {e : Event} {n : Id} {x : Notice} (hx : find n s.notices = some x) :
    kindOf s e n = some x.kind := by
  simp [kindOf, hx]

theorem kindOf_new {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    (hn : find n s.notices = none) : kindOf s (.raise n t k tm) n = some k := by
  simp [kindOf, hn]

/-- The event's own effects on held notice `x`, and the others, which name `x` only to start it. -/
theorem mid_split {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice}
    (hx : find n s.notices = some x) :
    ∃ others, (mid l s e).2 = (evolve l s e x).2 ++ others ∧
      ∀ g ∈ others, g.id = n → ∃ t, g = .start n t := by
  have ⟨hxm, hxn⟩ := find_some hx
  cases e with
  | raise m t k tm =>
    have hev : evolve l s (.raise m t k tm) x = (some x, []) := rfl
    rw [hev]
    cases hf : find m s.notices with
    | none =>
      have hmn : m ≠ n := by rintro rfl; rw [hf] at hx; cases hx
      have hkp := keeps_publish l (clocked s (.raise m t k tm)) (fresh (clocked s (.raise m t k tm)) m t k)
      refine ⟨(mid l s (.raise m t k tm)).2, rfl, fun g hg hgn => ?_⟩
      have hmid := (mid_new_mem (l := l) (t := t) (k := k) (tm := tm) hf).2
      rw [hmid] at hg
      exact absurd ((hkp.2 g hg).symm.trans hgn) hmn
    | some y =>
      have hm : mid l s (.raise m t k tm) = (clocked s (.raise m t k tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      exact ⟨[], by rw [hm]; rfl, by simp⟩
  | result m a o tm =>
    cases hf : find m s.notices with
    | none =>
      have hm : mid l s (.result m a o tm) = (clocked s (.result m a o tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      have hmx : ¬ (m = x.id ∧ x.attempts = a) := by
        rintro ⟨rfl, -⟩; rw [hxn] at hf; rw [hf] at hx; cases hx
      have hev : evolve l s (.result m a o tm) x = (some x, []) := by simp [evolve, hmx]
      exact ⟨[], by rw [hm, hev]; rfl, by simp⟩
    | some y =>
      have hym := (find_some hf).2
      by_cases ha : y.attempts = a
      · have hm : mid l s (.result m a o tm) =
            ({ clocked s (.result m a o tm) with
                notices := update m (onResult l (clocked s (.result m a o tm)) y o).1 s.notices },
              (onResult l (clocked s (.result m a o tm)) y o).2) := by
          simp [mid, Rules.apply, find_clocked, hf, ha]; exact ⟨rfl, rfl⟩
        by_cases hmn : m = n
        · subst hmn
          have hyx : y = x := Option.some.inj (hf.symm.trans hx)
          subst hyx
          have hev : evolve l s (.result m a o tm) y = onResult l (clocked s (.result m a o tm)) y o := by
            simp [evolve, hym, ha]
          exact ⟨[], by rw [hm, hev]; simp, by simp⟩
        · have hmx : ¬ (m = x.id ∧ x.attempts = a) := fun h => hmn (h.1.trans hxn)
          have hev : evolve l s (.result m a o tm) x = (some x, []) := by simp [evolve, hmx]
          have hky := keeps_onResult l (clocked s (.result m a o tm)) y o
          refine ⟨(onResult l (clocked s (.result m a o tm)) y o).2, by rw [hm, hev]; rfl, ?_⟩
          intro g hg hgn
          exact absurd (hym.symm.trans ((hky.2 g hg).symm.trans hgn)) hmn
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
        exact ⟨[], by rw [hm, hev]; rfl, by simp⟩
  | expired m t' tm =>
    cases hf : find m s.notices with
    | none =>
      have hm : mid l s (.expired m t' tm) = (clocked s (.expired m t' tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      have hmx : m ≠ x.id := by
        rintro rfl; rw [hxn] at hf; rw [hf] at hx; cases hx
      have hev : evolve l s (.expired m t' tm) x = (some x, []) := by simp [evolve, hmx]
      exact ⟨[], by rw [hm, hev]; rfl, by simp⟩
    | some y =>
      have hym := (find_some hf).2
      have hm : mid l s (.expired m t' tm) =
          ({ clocked s (.expired m t' tm) with
              notices := update m (expire l (clocked s (.expired m t' tm)) y t').1 s.notices },
            (expire l (clocked s (.expired m t' tm)) y t').2) := by
        simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩
      by_cases hmn : m = n
      · subst hmn
        have hyx : y = x := Option.some.inj (hf.symm.trans hx)
        subst hyx
        have hev : evolve l s (.expired m t' tm) y = expire l (clocked s (.expired m t' tm)) y t' := by
          simp [evolve, hym]
        exact ⟨[], by rw [hm, hev]; simp, by simp⟩
      · have hmx : m ≠ x.id := fun h => hmn (h.trans hxn)
        have hev : evolve l s (.expired m t' tm) x = (some x, []) := by simp [evolve, hmx]
        have hky := keeps_expire l (clocked s (.expired m t' tm)) y t'
        refine ⟨(expire l (clocked s (.expired m t' tm)) y t').2, by rw [hm, hev]; rfl, ?_⟩
        intro g hg hgn
        exact absurd (hym.symm.trans ((hky.2 g hg).symm.trans hgn)) hmn
  | taken m t' tm =>
    cases hf : find m s.notices with
    | none =>
      have hm : mid l s (.taken m t' tm) = (clocked s (.taken m t' tm), []) := by
        simp [mid, Rules.apply, find_clocked, hf]
      have hmx : m ≠ x.id := by
        rintro rfl; rw [hxn] at hf; rw [hf] at hx; cases hx
      have hev : evolve l s (.taken m t' tm) x = (some x, []) := by simp [evolve, hmx]
      exact ⟨[], by rw [hm, hev]; rfl, by simp⟩
    | some y =>
      have hym := (find_some hf).2
      have hm : mid l s (.taken m t' tm) =
          ({ clocked s (.taken m t' tm) with notices := update m none s.notices }, []) := by
        simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩
      by_cases hmn : m = n
      · subst hmn
        have hyx : y = x := Option.some.inj (hf.symm.trans hx)
        subst hyx
        have hev : evolve l s (.taken m t' tm) y = (none, []) := by simp [evolve, hym, takeCopy]
        exact ⟨[], by rw [hm, hev]; rfl, by simp⟩
      · have hmx : m ≠ x.id := fun h => hmn (h.trans hxn)
        have hev : evolve l s (.taken m t' tm) x = (some x, []) := by simp [evolve, hmx]
        exact ⟨[], by rw [hm, hev]; rfl, by simp⟩
  | withdrawUnsent m tm =>
    refine ⟨[], ?_, by simp⟩
    by_cases h : m = x.id <;> simp [mid, Rules.apply, evolve, h]
  | holder t h tm =>
    refine ⟨holderStarts s.notices t h, rfl, fun g hg hgn => ?_⟩
    obtain ⟨-, z, -, -, -, rfl⟩ := mem_holderStarts hg
    exact ⟨t, by simp only [Effect.id] at hgn; rw [hgn]⟩
  | tick tm => exact ⟨[], rfl, by simp⟩

theorem count_sweepEffects_none {f : Notice → Option Notice × List Effect} {xs : List Notice}
    {n : Id} (hk : ∀ w, ∀ g ∈ (f w).2, g.id = w.id) (hx : find n xs = none) {a : Effect}
    (ha : a.id = n) : (sweepEffects f xs).count a = 0 :=
  List.count_eq_zero.mpr (fun h => sweepEffects_named_none hk hx h ha)

theorem count_sweepEffects_some {f : Notice → Option Notice × List Effect} {xs : List Notice}
    {n : Id} {z : Notice} (hu : (xs.map Notice.id).Nodup) (hk : ∀ w, ∀ g ∈ (f w).2, g.id = w.id)
    (hx : find n xs = some z) {a : Effect} (ha : a.id = n) :
    (sweepEffects f xs).count a = (f z).2.count a := by
  induction xs with
  | nil => simp [find] at hx
  | cons w ws ih =>
    simp only [List.map_cons, List.nodup_cons] at hu
    have hcons : sweepEffects f (w :: ws) = (f w).2 ++ sweepEffects f ws := by simp [sweepEffects]
    rw [hcons, List.count_append]
    simp only [find] at hx
    split at hx
    · rename_i hw
      simp at hx; subst hx
      have hws : find n ws = none := find_none.mpr (fun y hy hyn =>
        hu.1 (List.mem_map.mpr ⟨y, hy, hyn.trans hw.symm⟩))
      rw [count_sweepEffects_none hk hws ha, Nat.add_zero]
    · rename_i hw
      rw [ih hu.2 hx]
      have : (f w).2.count a = 0 :=
        List.count_eq_zero.mpr (fun h => hw ((hk w a h).symm.trans ha))
      rw [this]; simp

/-- The count, in a step, of an effect that names held notice `x` and is no start. -/
theorem step_count_held {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice} (hu : Unique s)
    (hx : find n s.notices = some x) {a : Effect} (ha : a.id = n) (hns : ∀ t, a ≠ .start n t) :
    (step l s e).2.count a = (evolve l s e x).2.count a +
      (evolve l s e x).1.elim 0 (fun z => (settle l (mid l s e).1 z).2.count a) := by
  obtain ⟨others, hsplit, hoth⟩ := mid_split (l := l) (e := e) hx
  have hmf := (mid_held (l := l) (e := e) hu hx).1
  have hmu := mid_unique l s e hu
  have hke : ∀ w, ∀ g ∈ (settle l (mid l s e).1 w).2, g.id = w.id := fun w => (keeps_settle _ _ w).2
  rw [step_snd, List.count_append, hsplit, List.count_append]
  have h0 : others.count a = 0 := List.count_eq_zero.mpr (fun h => by
    obtain ⟨t, ht⟩ := hoth a h ha
    exact hns t ht)
  rw [h0, Nat.add_zero]
  congr 1
  cases hz : (evolve l s e x).1 with
  | none => rw [hz] at hmf; exact count_sweepEffects_none hke hmf ha
  | some z => rw [hz] at hmf; exact count_sweepEffects_some hmu hke hmf ha

theorem mid_new_find {l : Limits} {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    (hn : find n s.notices = none) :
    find n (mid l s (.raise n t k tm)).1.notices =
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 := by
  have hm : mid l s (.raise n t k tm) =
      ({ clocked s (.raise n t k tm) with notices := s.notices ++
        (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1.toList },
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).2) := by
    simp [mid, Rules.apply, find_clocked, hn]; exact ⟨rfl, rfl⟩
  have hkp := keeps_publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)
  rw [hm]
  show find n (s.notices ++ _) = _
  rw [find_append_of_none hn]
  cases hp : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
  | none => rfl
  | some z => simp [find, (hkp.1 z hp).1, fresh]

/-- The count, in a raise of a new id, of an effect that names the new notice. -/
theorem step_count_new {l : Limits} {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    (hu : Unique s) (hn : find n s.notices = none) {a : Effect} (ha : a.id = n) :
    (step l s (.raise n t k tm)).2.count a =
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).2.count a +
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1.elim 0
        (fun z => (settle l (mid l s (.raise n t k tm)).1 z).2.count a) := by
  have hmf := mid_new_find (l := l) (t := t) (k := k) (tm := tm) hn
  have hmid := (mid_new_mem (l := l) (t := t) (k := k) (tm := tm) hn).2
  have hmu := mid_unique l s (.raise n t k tm) hu
  have hke : ∀ w, ∀ g ∈ (settle l (mid l s (.raise n t k tm)).1 w).2, g.id = w.id :=
    fun w => (keeps_settle _ _ w).2
  rw [step_snd, List.count_append, hmid]
  congr 1
  cases hz : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
  | none => rw [hz] at hmf; exact count_sweepEffects_none hke hmf ha
  | some z => rw [hz] at hmf; exact count_sweepEffects_some hmu hke hmf ha

/-- An effect of a step that names held notice `x` and is no start comes from the event's change to
`x` or from the settle of what is left of it. -/
theorem named_held {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice} (hu : Unique s)
    (hx : find n s.notices = some x) {g : Effect} (hg : g ∈ (step l s e).2) (hgn : g.id = n)
    (hns : ∀ t, g ≠ .start n t) :
    ¬ SilentEnd e x ∧ (g ∈ (evolve l s e x).2 ∨
      ∃ z, (evolve l s e x).1 = some z ∧ g ∈ (settle l (mid l s e).1 z).2) := by
  have h4 := (step_held (l := l) (e := e) hu hx).2.2.2 g hg hgn
  rcases h4 with h | ⟨t, ht⟩ | h
  · refine ⟨fun hr => ?_, Or.inl h⟩
    rw [evolve_silent_end hr] at h; simp at h
  · exact absurd ht (hns t)
  · obtain ⟨z, hz, hz2⟩ := h
    refine ⟨fun hr => ?_, Or.inr ⟨z, hz, hz2⟩⟩
    rw [evolve_silent_end hr] at hz; simp at hz

theorem named_new {l : Limits} {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    (hu : Unique s) (hn : find n s.notices = none) {g : Effect} (hg : g ∈ (step l s (.raise n t k tm)).2)
    (hgn : g.id = n) :
    g ∈ (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).2 ∨
    ∃ z, (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 = some z ∧
      g ∈ (settle l (mid l s (.raise n t k tm)).1 z).2 :=
  (step_new (l := l) (t := t) (k := k) (tm := tm) hu hn).2.2.2 g hg hgn

/-- An effect that names a notice of a step: its kind's, by the decision that emitted it. -/
theorem named_kind {l : Limits} {s : State} {e : Event} {n : Id} (hu : Unique s) {g : Effect}
    (hg : g ∈ (step l s e).2) (hgn : g.id = n) (hns : ∀ t, g ≠ .start n t)
    (P : Kind → Prop)
    (hdec : ∀ σ x p, Dec σ x p → x.id = n → g ∈ p.2 → P x.kind) :
    ∃ k, kindOf s e n = some k ∧ P k := by
  cases hx : find n s.notices with
  | some x =>
    have hxn := (find_some hx).2
    obtain ⟨hr, h⟩ := named_held (l := l) (e := e) hu hx hg hgn hns
    refine ⟨x.kind, kindOf_held hx, ?_⟩
    rcases h with h | ⟨z, hz, h⟩
    · exact hdec _ x _ (dec_evolve l s e x hr) hxn h
    · have hzk := (dec_evolve l s e x hr).keeps.1 z hz
      rw [← hzk.2.2.1]
      exact hdec _ z _ (dec_settle l (mid l s e).1 z) (hzk.1.trans hxn) h
  | none =>
    by_cases hr : ∃ t k tm, e = .raise n t k tm
    · obtain ⟨t, k, tm, rfl⟩ := hr
      refine ⟨k, kindOf_new hx, ?_⟩
      rcases named_new (l := l) hu hx hg hgn with h | ⟨z, hz, h⟩
      · exact hdec _ _ _ (dec_publish l _ _) rfl h
      · have hzk := (dec_publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).keeps.1 z hz
        have : z.kind = k := hzk.2.2.1
        rw [← this]
        exact hdec _ z _ (dec_settle l (mid l s (.raise n t k tm)).1 z) hzk.1 h
    · exact absurd hgn ((step_absent hx (fun t k tm h => hr ⟨t, k, tm, h⟩)).2 g hg)

/-- An issue write or an alert of notice `n`, from decision `q` on `x` or the settle after it: `x`
ends in the step, and each effect goes once. -/
theorem issue_once_core {σ σ₂ : State} {l : Limits} {x : Notice} {q : Option Notice × List Effect}
    (hd : Dec σ x q) {n : Id} (hxn : x.id = n) {post : Option Notice} {ci ca : Nat}
    (hpost : post = q.1.bind (fun z => (settle l σ₂ z).1))
    (hci : ci = q.2.count (.issue n) + q.1.elim 0 (fun z => (settle l σ₂ z).2.count (.issue n)))
    (hca : ca = q.2.count (.alert n) + q.1.elim 0 (fun z => (settle l σ₂ z).2.count (.alert n)))
    (hsrc : (Effect.issue n ∈ q.2 ∨ Effect.alert n ∈ q.2) ∨
      ∃ z, q.1 = some z ∧ (Effect.issue n ∈ (settle l σ₂ z).2 ∨ Effect.alert n ∈ (settle l σ₂ z).2)) :
    post = none ∧ ci = 1 ∧ ca = 1 := by
  subst hxn hpost hci hca
  by_cases hP : Effect.issue x.id ∈ q.2 ∨ Effect.alert x.id ∈ q.2
  · obtain rfl := hd.issue hP
    simp
  · rcases hsrc with h | ⟨z, hz, h⟩
    · exact absurd h hP
    · have hzk := hd.keeps.1 z hz
      have hds := dec_settle l σ₂ z
      rw [← hzk.1] at h
      have hset := hds.issue h
      have hi0 : q.2.count (.issue x.id) = 0 := List.count_eq_zero.mpr (fun h' => hP (Or.inl h'))
      have ha0 : q.2.count (.alert x.id) = 0 := List.count_eq_zero.mpr (fun h' => hP (Or.inr h'))
      rw [hi0, ha0, hz, ← hzk.1]
      simp [hset]

/-- A decision that keeps an upgrade notice keeps it at the target it was at. -/
theorem onResult_upgrade_target {l : Limits} {σ : State} {x y : Notice} {o : Outcome}
    (h : (onResult l σ x o).1 = some y) : y.target = x.target := by
  cases o with
  | stored => simp [onResult] at h; subst h; rfl
  | held => simp [onResult] at h; subst h; rfl
  | refused _ =>
    have h' : (moveOn l σ x).1 = some y := h
    exact (moveOn_some h').elim
  | failed =>
    rcases failed_cases l σ x with ⟨-, hf⟩ | ⟨-, -, -, hf⟩ | ⟨-, -, -, hf⟩ <;> rw [hf] at h
    · exact (moveOn_some h).elim
    · simp at h; subst h; rfl
    · simp at h; subst h; rfl

theorem expire_upgrade_target {l : Limits} {σ : State} {x y : Notice} {t : Target}
    (h : (expire l σ x t).1 = some y) : y.target = x.target := by
  rcases expire_cases l σ x t with ⟨-, -, he⟩ | he <;> rw [he] at h
  · exact (moveOn_some h).elim
  · simp at h; subst h; rfl

/-- No upgrade notice at the controller before the event's own change, none after it. -/
theorem mid_no_upgrade_controller (l : Limits) (s : State) (e : Event)
    (hpre : ∀ x ∈ s.notices, x.kind.isUpgrade = true → x.target ≠ .controller) :
    ∀ z ∈ (mid l s e).1.notices, z.kind.isUpgrade = true → z.target ≠ .controller := by
  rcases mid_cases l s e with ⟨n, t, k, tm, rfl, -, hm⟩ | ⟨n, a, o, tm, x, rfl, hf, -, hm⟩ |
      ⟨n, t', tm, x, rfl, hf, hm⟩ | ⟨n, x, -, hf, hm⟩ | ⟨t, h, tm, rfl, hm⟩ | ⟨-, hm⟩ <;>
      rw [hm] <;> intro z hz hk
  · rcases List.mem_append.mp hz with hz | hz
    · exact hpre z hz hk
    · have hz' := Option.mem_toList.mp hz
      cases hc : canSend (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)
      · rw [publish_of_not hc] at hz'
        exact (moveOn_some hz').elim
      · rw [publish_of_canSend hc] at hz'
        simp at hz'; subst hz'
        intro ht
        have hk' : (fresh (clocked s (.raise n t k tm)) n t k).kind.isUpgrade = true := hk
        have ht' : (fresh (clocked s (.raise n t k tm)) n t k).target = .controller := ht
        rw [plain_of_canSend_controller hc ht'] at hk'
        simp [Kind.isUpgrade] at hk'
  · rcases mem_update hz with hz | hz
    · exact hpre z hz hk
    · rw [onResult_upgrade_target hz]; exact hpre x (find_some hf).1 (by
        have := ((keeps_onResult l _ x o).1 z hz).2.2.1; rw [← this]; exact hk)
  · rcases mem_update hz with hz | hz
    · exact hpre z hz hk
    · rw [expire_upgrade_target hz]; exact hpre x (find_some hf).1 (by
        have := ((keeps_expire l _ x t').1 z hz).2.2.1; rw [← this]; exact hk)
  · rcases mem_update hz with hz | hz
    · exact hpre z hz hk
    · simp at hz
  · have hz' : z ∈ (setHolder (clocked s _) t h).notices := hz
    rw [setHolder_notices] at hz'
    exact hpre z hz' hk
  · exact hpre z hz hk

/-- `upgrade_notice_never_to_controller`. -/
theorem upgradeNoticeNeverToController : UpgradeNoticeNeverToController step := by
  refine ⟨?_, ?_⟩
  · intro l s e n a kf hu hg
    obtain ⟨k, hk, hp⟩ := named_kind (l := l) (e := e) hu hg rfl (by intro t h; cases h)
      (fun k => k = .plain) (fun σ x p hd hxn hm => (hd.escalate a kf (hxn ▸ hm)).1)
    exact hk.trans (congrArg some hp)
  · intro l s e hpre y hy hk ht
    have hy' : y ∈ sweepNotices (settle l (mid l s e).1) (mid l s e).1.notices := hy
    obtain ⟨z, hz, hzy⟩ := mem_sweepNotices.mp hy'
    cases hm : mustMove l (mid l s e).1 z
    · rw [settle_of_stay hm] at hzy; simp at hzy; subst hzy
      exact mid_no_upgrade_controller l s e hpre z hz hk ht
    · rw [settle_of_move hm] at hzy
      exact (moveOn_some hzy).elim

/-- Clause 1 of `moved_on_once`: an issue write or an alert of notice `n` in a step is of a notice
the step holds or raises, which it ends, with each effect once. -/
theorem moved_once_step (l : Limits) (s : State) (e : Event) (n : Id) (hu : Unique s)
    (hia : Effect.issue n ∈ (step l s e).2 ∨ Effect.alert n ∈ (step l s e).2) :
    kindOf s e n ≠ none ∧ find n (step l s e).1.notices = none ∧
      (step l s e).2.count (.issue n) = 1 ∧ (step l s e).2.count (.alert n) = 1 := by
  have hci : ∀ t, Effect.issue n ≠ .start n t := by intro t h; cases h
  have hca : ∀ t, Effect.alert n ≠ .start n t := by intro t h; cases h
  obtain ⟨g, hg, hgk⟩ : ∃ g ∈ (step l s e).2, g = Effect.issue n ∨ g = Effect.alert n := by
    rcases hia with h | h
    · exact ⟨_, h, Or.inl rfl⟩
    · exact ⟨_, h, Or.inr rfl⟩
  have hgn : g.id = n := by rcases hgk with rfl | rfl <;> rfl
  have hgs : ∀ t, g ≠ .start n t := by rcases hgk with rfl | rfl <;> intro t h <;> cases h
  have pick : ∀ L : List Effect, g ∈ L → Effect.issue n ∈ L ∨ Effect.alert n ∈ L := by
    intro L hL; rcases hgk with rfl | rfl
    · exact Or.inl hL
    · exact Or.inr hL
  cases hx : find n s.notices with
  | some x =>
    have hxn := (find_some hx).2
    obtain ⟨hr, hsrc⟩ := named_held (l := l) (e := e) hu hx hg hgn hgs
    have hf := (step_held (l := l) (e := e) hu hx).1
    obtain ⟨hp, h1, h2⟩ := issue_once_core (dec_evolve l s e x hr) hxn hf
      (step_count_held hu hx rfl hci) (step_count_held hu hx rfl hca)
      (by rcases hsrc with h | ⟨z, hz, h⟩
          · exact Or.inl (pick _ h)
          · exact Or.inr ⟨z, hz, pick _ h⟩)
    exact ⟨by rw [kindOf_held hx]; simp, hp, h1, h2⟩
  | none =>
    by_cases hr : ∃ t k tm, e = .raise n t k tm
    · obtain ⟨t, k, tm, rfl⟩ := hr
      have hf := (step_new (l := l) (t := t) (k := k) (tm := tm) hu hx).1
      have hsrc := named_new (l := l) hu hx hg hgn
      obtain ⟨hp, h1, h2⟩ := issue_once_core (dec_publish l _ _) rfl hf
        (step_count_new hu hx rfl) (step_count_new hu hx rfl)
        (by rcases hsrc with h | ⟨z, hz, h⟩
            · exact Or.inl (pick _ h)
            · exact Or.inr ⟨z, hz, pick _ h⟩)
      exact ⟨by rw [kindOf_new hx]; simp, hp, h1, h2⟩
    · exact absurd hgn ((step_absent hx (fun t k tm h => hr ⟨t, k, tm, h⟩)).2 g hg)

/-! ## `controller_never_carries` -/

theorem recipientOf_held {s : State} {e : Event} {n : Id} {x : Notice}
    (hx : find n s.notices = some x) : recipientOf s e n = some x.to := by
  simp [recipientOf, hx]

theorem recipientOf_new {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    (hn : find n s.notices = none) : recipientOf s (.raise n t k tm) n = some t := by
  simp [recipientOf, hn]

/-- The settle never publishes or starts: it keeps a notice with no effect, or writes it on its
issue with its alert. -/
theorem settle_effects (l : Limits) (σ : State) (z : Notice) :
    ∀ g ∈ (settle l σ z).2, g = .issue z.id ∨ g = .alert z.id := by
  cases hm : mustMove l σ z
  · rw [settle_of_stay hm]; simp
  · rw [settle_of_move hm]; simp [moveOn]

/-- Each effect of the event's own change is of a notice whose recipient is the one the step acts
on: by a decision on it, or a holder event's start of its recipient. -/
theorem mid_effect_recipient {l : Limits} {s : State} {e : Event} {g : Effect} (hu : Unique s)
    (hg : g ∈ (mid l s e).2) :
    ∃ x : Notice, recipientOf s e g.id = some x.to ∧ x.id = g.id ∧
      ((∃ σ p, Dec σ x p ∧ g ∈ p.2) ∨ ∃ t, g = .start x.id t ∧ x.target = t) := by
  rcases mid_cases l s e with ⟨m, t, k, tm, rfl, hf, hm⟩ | ⟨m, a, o, tm, x, rfl, hf, -, hm⟩ |
      ⟨m, t', tm, x, rfl, hf, hm⟩ | ⟨m, x, -, hf, hm⟩ | ⟨t, h, tm, rfl, hm⟩ | ⟨-, hm⟩ <;>
      rw [hm] at hg
  · have hid : g.id = m := (keeps_publish l _ _).2 g hg
    refine ⟨fresh (clocked s (.raise m t k tm)) m t k, ?_, hid.symm, Or.inl ⟨_, _, dec_publish l _ _, hg⟩⟩
    rw [hid, recipientOf_new hf]; rfl
  · have hid : g.id = x.id := (keeps_onResult l _ x o).2 g hg
    have hxm := (find_some hf).2
    refine ⟨x, ?_, hid.symm, Or.inl ⟨_, _, dec_onResult l _ x o, hg⟩⟩
    rw [hid, hxm, recipientOf_held hf]
  · have hid : g.id = x.id := (keeps_expire l _ x t').2 g hg
    have hxm := (find_some hf).2
    refine ⟨x, ?_, hid.symm, Or.inl ⟨clocked s (.expired m t' tm), _, ?_, hg⟩⟩
    · rw [hid, hxm, recipientOf_held hf]
    · rcases expire_cases l (clocked s (.expired m t' tm)) x t' with ⟨-, -, he⟩ | he <;> rw [he]
      · exact dec_moveOn l _ x
      · exact ⟨⟨fun y hy => by simp at hy; subst hy; simp, by simp⟩, by simp, by simp, by simp,
          by simp, fun y hy => by simp at hy; subst hy; exact Or.inl ⟨rfl, rfl, rfl⟩, by simp⟩
  · simp at hg
  · obtain ⟨-, z, hz, hzt, -, rfl⟩ := mem_holderStarts (show g ∈ holderStarts s.notices t h from hg)
    refine ⟨z, ?_, rfl, Or.inr ⟨t, rfl, hzt⟩⟩
    exact recipientOf_held (find_of_mem hu hz rfl)
  · simp at hg

/-- An effect of a step that is no issue write and no alert comes from the event's own change. -/
theorem step_effect_mid {l : Limits} {s : State} {e : Event} {g : Effect} (hg : g ∈ (step l s e).2)
    (hi : ∀ n, g ≠ .issue n) (ha : ∀ n, g ≠ .alert n) : g ∈ (mid l s e).2 := by
  rw [step_snd, List.mem_append] at hg
  rcases hg with hg | hg
  · exact hg
  · obtain ⟨z, -, hz⟩ := mem_sweepEffects.mp hg
    rcases settle_effects l _ z g hz with h | h
    · exact absurd h (hi _)
    · exact absurd h (ha _)

/-- `controller_never_carries`. -/
theorem controllerNeverCarries : ControllerNeverCarries step := by
  refine ⟨?_, ?_, ?_⟩
  · intro l s e n a kf hu hg
    refine ⟨?_, (Holder.takes_iff _).mp (step_effOk l s e _ hg)⟩
    obtain ⟨x, hrx, hxi, hdec⟩ := mid_effect_recipient hu
      (step_effect_mid hg (by intro m h; cases h) (by intro m h; cases h))
    rcases hdec with ⟨σ, p, hd, hp⟩ | ⟨t, ht, -⟩
    · have hxn : x.id = n := hxi
      rw [← hxn] at hp
      have ht := (hd.escalate a kf hp).2
      exact hrx.trans (congrArg some ht)
    · cases ht
  · intro l s e n r a kf hu hg
    obtain ⟨x, hrx, hxi, hdec⟩ := mid_effect_recipient hu
      (step_effect_mid hg (by intro m h; cases h) (by intro m h; cases h))
    rcases hdec with ⟨σ, p, hd, hp⟩ | ⟨t, ht, -⟩
    · have hxn : x.id = n := hxi
      rw [← hxn] at hp
      exact hrx.trans (congrArg some (hd.deliver r a kf hp).1)
    · cases ht
  · intro l s e n t hu hg
    obtain ⟨x, hrx, hxi, hdec⟩ := mid_effect_recipient hu
      (step_effect_mid hg (by intro m h; cases h) (by intro m h; cases h))
    rcases hdec with ⟨σ, p, hd, hp⟩ | ⟨t', ht, hxt⟩
    · have hxn : x.id = n := hxi
      rw [← hxn] at hp
      exact hrx.trans (congrArg some (hd.start t hp).1)
    · cases ht
      exact hrx.trans (congrArg some hxt)

/-- Every role delivery uses the mode of the notice whose publish was requested. -/
theorem step_deliver_mode {l : Limits} {s : State} {e : Event} {n : Id} {r : Role} {a : Nat} {kf : Time}
    (hg : Effect.deliver n r a kf ∈ (step l s e).2) :
    ∃ k, kindOf s e n = some k ∧ TakesFor k (holderOf (step l s e).1 (.role r)) := by
  have hmid := step_effect_mid hg (by intro m h; cases h) (by intro m h; cases h)
  rw [holderOf_step]
  rcases mid_cases l s e with ⟨m, t, k, tm, rfl, hf, hm⟩ | ⟨m, b, o, tm, x, rfl, hf, -, hm⟩ |
      ⟨m, t', tm, x, rfl, hf, hm⟩ | ⟨m, x, -, hf, hm⟩ | ⟨t, h, tm, rfl, hm⟩ | ⟨-, hm⟩ <;>
      rw [hm] at hmid ⊢
  · let σ := clocked s (.raise m t k tm)
    let x := fresh σ m t k
    have hd := dec_publish l σ x
    have hnm : n = m := hd.keeps.2 _ hmid
    subst n
    exact ⟨k, kindOf_new hf, (hd.deliver r a kf hmid).2⟩
  · let σ := clocked s (.result m b o tm)
    have hd := dec_onResult l σ x o
    have hnx : n = x.id := hd.keeps.2 _ hmid
    have hnm := hnx.trans (find_some hf).2
    rw [hnx] at hmid
    exact ⟨x.kind, by rw [hnm]; exact kindOf_held hf, (hd.deliver r a kf hmid).2⟩
  · rcases expire_cases l (clocked s (.expired m t' tm)) x t' with ⟨-, -, he⟩ | he <;>
      rw [he] at hmid <;> simp [moveOn] at hmid
  · simp at hmid
  · obtain ⟨-, z, -, -, -, hz⟩ := mem_holderStarts hmid
    cases hz
  · simp at hmid

/-- Neither publishing a notice nor a holder report asks for a start for a live-only notice. -/
theorem step_start_mode {l : Limits} {s : State} {e : Event} {n : Id} {t : Target}
    (hu : Unique s) (hg : Effect.start n t ∈ (step l s e).2) :
    ∃ k, kindOf s e n = some k ∧ k.liveOnly = false := by
  have hmid := step_effect_mid hg (by intro m h; cases h) (by intro m h; cases h)
  rcases mid_cases l s e with ⟨m, u, k, tm, rfl, hf, hm⟩ | ⟨m, b, o, tm, x, rfl, hf, -, hm⟩ |
      ⟨m, u, tm, x, rfl, hf, hm⟩ | ⟨m, x, -, hf, hm⟩ | ⟨u, h, tm, rfl, hm⟩ | ⟨-, hm⟩ <;>
      rw [hm] at hmid
  · let σ := clocked s (.raise m u k tm)
    let x := fresh σ m u k
    have hd := dec_publish l σ x
    have hnm : n = m := hd.keeps.2 _ hmid
    subst n
    exact ⟨k, kindOf_new hf, (hd.start t hmid).2⟩
  · let σ := clocked s (.result m b o tm)
    have hd := dec_onResult l σ x o
    have hnx : n = x.id := hd.keeps.2 _ hmid
    have hnm := hnx.trans (find_some hf).2
    rw [hnx] at hmid
    exact ⟨x.kind, by rw [hnm]; exact kindOf_held hf, (hd.start t hmid).2⟩
  · rcases expire_cases l (clocked s (.expired m u tm)) x u with ⟨-, -, he⟩ | he <;>
      rw [he] at hmid <;> simp [moveOn] at hmid
  · simp at hmid
  · obtain ⟨-, z, hz, -, hlive, he⟩ := mem_holderStarts hmid
    have hzn : z.id = n := (congrArg Effect.id he).symm
    exact ⟨z.kind, kindOf_held (find_of_mem hu hz hzn), hlive⟩
  · simp at hmid

end Notice
