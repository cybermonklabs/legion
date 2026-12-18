import Cores.Notice.StepFacts

/-!
# The per-step clauses of the notice core's statements
-/

namespace Notice

theorem mayWait_post_iff_canSend_mid (l : Limits) (s : State) (e : Event) (z : Notice) :
    MayWait (step l s e).1 z.target z.kind ↔ canSend (mid l s e).1 z = true :=
  (mayWait_congr rfl rfl _ _).trans (canSend_iff _ _).symm

theorem canSend_clocked_mid {l : Limits} {s : State} {e : Event} (he : ∀ t h tm, e ≠ .holder t h tm)
    (z : Notice) : canSend (clocked s e) z = canSend (mid l s e).1 z :=
  canSend_congr (mid_holders l s e he).1.symm (mid_holders l s e he).2.symm z

theorem holderOf_post_clocked {l : Limits} {s : State} {e : Event} (he : ∀ t h tm, e ≠ .holder t h tm)
    (t : Target) : holderOf (step l s e).1 t = holderOf (clocked s e) t :=
  (holderOf_step l s e t).trans (holderOf_congr (mid_holders l s e he).1 (mid_holders l s e he).2 t)

theorem raise_not_holder (n : Id) (t : Target) (k : Kind) (tm : Time) :
    ∀ t' h tm', Event.raise n t k tm ≠ .holder t' h tm' := by
  intro _ _ _ h; cases h

theorem result_not_holder (n : Id) (a : Nat) (o : Outcome) (tm : Time) :
    ∀ t' h tm', Event.result n a o tm ≠ .holder t' h tm' := by
  intro _ _ _ h; cases h

/-! ## `notice_reaches_someone`, clauses 1 to 5 -/

/-- Clause 1: a notice held after a step is held as before, or was sent this step. -/
theorem clause_sent (l : Limits) (s : State) (e : Event) (n : Id) (y : Notice) (hu : Unique s)
    (hy : find n (step l s e).1.notices = some y) :
    (∃ x, find n s.notices = some x ∧ x.target = y.target ∧ x.attempts = y.attempts) ∨
      Sends y (step l s e).2 := by
  cases hx : find n s.notices with
  | some x =>
    obtain ⟨hf, hev, hset, -⟩ := step_held (l := l) (e := e) hu hx
    rw [hf] at hy
    cases hz : (evolve l s e x).1 with
    | none => rw [hz] at hy; simp at hy
    | some z =>
      rw [hz] at hy
      simp only [Option.bind_some] at hy
      have hr : ¬ ReachedBy e x := fun hr => by rw [evolve_reached hr] at hz; simp at hz
      have hde := dec_evolve l s e x hr
      have hds := dec_settle l (mid l s e).1 z
      have hyk := hds.keeps.1 y hy
      have hzk := hde.keeps.1 z hz
      rcases hds.sent y hy with ⟨ht1, ha1, -⟩ | hs1
      · rcases hde.sent z hz with ⟨ht2, ha2, -⟩ | hs2
        · exact Or.inl ⟨x, rfl, (ht1.trans ht2).symm, (ha1.trans ha2).symm⟩
        · exact Or.inr (sends_mono (sends_congr hs2 hyk.1 ht1 ha1) hev)
      · exact Or.inr (sends_mono hs1 (hset z hz))
  | none =>
    by_cases hr : ∃ t k tm, e = .raise n t k tm
    · obtain ⟨t, k, tm, rfl⟩ := hr
      obtain ⟨hf, hp, hset, -⟩ := step_new (l := l) (t := t) (k := k) (tm := tm) hu hx
      rw [hf] at hy
      cases hz : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
      | none => rw [hz] at hy; simp at hy
      | some z =>
        rw [hz] at hy
        simp only [Option.bind_some] at hy
        have hds := dec_settle l (mid l s (.raise n t k tm)).1 z
        have hyk := hds.keeps.1 y hy
        refine Or.inr ?_
        rcases hds.sent y hy with ⟨ht1, ha1, -⟩ | hs1
        · exact sends_mono (sends_congr (publish_some_sends hz) hyk.1 ht1 ha1) hp
        · exact sends_mono hs1 (hset z hz)
    · have he : ∀ t k tm, e ≠ .raise n t k tm := fun t k tm h => hr ⟨t, k, tm, h⟩
      rw [(step_absent hx he).1] at hy
      cases hy

/-- Clause 2: a raise whose recipient takes the notice publishes it there, with a start where the
holder is startable. -/
theorem clause_published (l : Limits) (s : State) (n : Id) (t : Target) (k : Kind) (tm : Time)
    (hn : find n s.notices = none) (hw : MayWait (step l s (.raise n t k tm)).1 t k) :
    PublishedTo n t (holderOf (step l s (.raise n t k tm)).1 t) (step l s (.raise n t k tm)).2 := by
  have he := raise_not_holder n t k tm
  have hc : canSend (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k) = true := by
    rw [canSend_clocked_mid he, ← mayWait_post_iff_canSend_mid, fresh_target]; exact hw
  have hp := publish_of_canSend (l := l) hc
  have hmid := (mid_new_mem (l := l) (t := t) (k := k) (tm := tm) hn).2
  have hin : ∀ g ∈ sendTo l (clocked s (.raise n t k tm))
      (bump (fresh (clocked s (.raise n t k tm)) n t k)) ++
      startFor (clocked s (.raise n t k tm)) (bump (fresh (clocked s (.raise n t k tm)) n t k)),
      g ∈ (step l s (.raise n t k tm)).2 := by
    intro g hg
    apply step_effects_of_mid
    rw [hmid, hp]; exact hg
  rw [holderOf_post_clocked he]
  refine ⟨?_, fun hh => ?_⟩
  · cases t with
    | role r =>
      refine ⟨.deliver n r 1 (keepLeft l (clocked s (.raise n (.role r) k tm))
          (bump (fresh (clocked s (.raise n (.role r) k tm)) n (.role r) k))),
        hin _ (List.mem_append_left _ ?_), by simp [Effect.delivers]⟩
      simp [sendTo, bump, fresh, Notice.target]
    | controller =>
      refine ⟨.escalate n 1 (keepLeft l (clocked s (.raise n .controller k tm))
          (bump (fresh (clocked s (.raise n .controller k tm)) n .controller k))),
        hin _ (List.mem_append_left _ ?_), by simp [Effect.escalates]⟩
      simp [sendTo, bump, fresh, Notice.target]
  · apply hin
    apply List.mem_append_right
    have hs : (holderOf (clocked s (.raise n t k tm)) t).startable = true := (Holder.startable_iff _).mpr hh
    simp [startFor, bump, fresh, Notice.target, hs]

/-- Clause 4: a raise whose recipient cannot take the notice moves it on in that step. -/
theorem clause_raise_at_once (l : Limits) (s : State) (n : Id) (t : Target) (k : Kind) (tm : Time)
    (hn : find n s.notices = none) (hw : ¬ MayWait (step l s (.raise n t k tm)).1 t k) :
    MovesOn n t k (step l s (.raise n t k tm)).2 := by
  have he := raise_not_holder n t k tm
  have hc : canSend (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k) = false := by
    rw [canSend_clocked_mid he]
    cases h : canSend (mid l s (.raise n t k tm)).1 (fresh (clocked s (.raise n t k tm)) n t k)
    · rfl
    · have hm := (mayWait_post_iff_canSend_mid l s (.raise n t k tm)
        (fresh (clocked s (.raise n t k tm)) n t k)).mpr h
      rw [fresh_target] at hm
      exact absurd hm hw
  have hp := publish_of_not (l := l) hc
  have hmov := moveOn_movesOn l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)
  rw [fresh_target, ← hp] at hmov
  have hmid := (mid_new_mem (l := l) (t := t) (k := k) (tm := tm) hn).2
  exact hmov.mono (fun g hg => step_effects_of_mid (by rw [hmid]; exact hg))

/-- Clause 5: a held notice whose target cannot take it after a step is taken in that step, moved on
in it, or still awaits the answer to its current publish. -/
theorem clause_later_at_once (l : Limits) (s : State) (e : Event) (n : Id) (x : Notice)
    (hx : find n s.notices = some x) (hw : ¬ MayWait (step l s e).1 x.target x.kind) :
    ReachedBy e x ∨ MovesOn n x.target x.kind (step l s e).2 ∨
      ∃ y ∈ (step l s e).1.notices, y.id = n ∧ y.awaiting = true := by
  by_cases hr : ReachedBy e x
  · exact Or.inl hr
  refine Or.inr ?_
  have hxn := (find_some hx).2
  rw [← hxn]
  have hcm : canSend (mid l s e).1 x = false := by
    cases h : canSend (mid l s e).1 x
    · rfl
    · exact absurd ((mayWait_post_iff_canSend_mid l s e x).mpr h) hw
  obtain ⟨hzm, hge⟩ := mid_held_mem (l := l) (e := e) hx
  -- a notice the event leaves at `x`'s target: the settle moves it on, or it awaits its answer
  have kept : ∀ z, (evolve l s e x).1 = some z → z.id = x.id → z.target = x.target →
      z.kind = x.kind → MovesOn x.id x.target x.kind (step l s e).2 ∨
        ∃ y ∈ (step l s e).1.notices, y.id = x.id ∧ y.awaiting = true := by
    intro z hz hzi hzt hzk
    have hcz : canSend (mid l s e).1 z = false := by
      have : canSend (mid l s e).1 z = canSend (mid l s e).1 x := by simp [canSend, hzt, hzk]
      rw [this, hcm]
    cases ha : z.awaiting
    · have hmm : mustMove l (mid l s e).1 z = true := by simp [mustMove, hcz, ha]
      left
      have hmov := moveOn_movesOn l (mid l s e).1 z
      rw [← settle_of_move hmm, hzi, hzt, hzk] at hmov
      exact hmov.mono (fun g hg => step_effects_of_settle (hzm z hz) hg)
    · right
      have hmm : mustMove l (mid l s e).1 z = false := by simp [mustMove, ha]
      exact ⟨z, step_notices_of_settle (hzm z hz) (by rw [settle_of_stay hmm]), hzi, ha⟩
  rcases evolve_cases l s e x with hev | ⟨o, tm, rfl, hev⟩ | ⟨tm, rfl, -, hev⟩ | ⟨t, tm, rfl, -⟩
  · exact kept x (by rw [hev]) rfl rfl rfl
  · have he := result_not_holder x.id x.attempts o tm
    have fromEvolve : MovesOn x.id x.target x.kind (evolve l s (.result x.id x.attempts o tm) x).2 →
        MovesOn x.id x.target x.kind (step l s (.result x.id x.attempts o tm)).2 :=
      fun h => h.mono (fun g hg => step_effects_of_mid (hge g hg))
    cases o with
    | stored => exact kept (answered x) (by rw [hev]; rfl) rfl rfl rfl
    | held => exact kept (answered x) (by rw [hev]; rfl) rfl rfl rfl
    | refused w => exact Or.inl (fromEvolve (by rw [hev]; exact moveOn_movesOn l _ x))
    | failed =>
      rcases failed_cases l (clocked s (.result x.id x.attempts .failed tm)) x with ⟨-, hf⟩ |
          ⟨hc, -, -, -⟩ | ⟨hc, -, -, -⟩
      · exact Or.inl (fromEvolve (by rw [hev, hf]; exact moveOn_movesOn l _ x))
      · rw [canSend_clocked_mid he, hcm] at hc; cases hc
      · rw [canSend_clocked_mid he, hcm] at hc; cases hc
  · exact Or.inl ((moveOn_movesOn l _ x).mono
      (fun g hg => step_effects_of_mid (hge g (by rw [hev]; exact hg))))
  · exact absurd rfl hr

/-! ## `no_notice_dropped` -/

theorem ends_of_endEffects {x : Notice} {e : Event} {effs : List Effect} (h : EndEffects x effs) :
    Ends x e effs := by
  rcases h with h | h
  · exact Or.inr (Or.inl h)
  · exact Or.inr (Or.inr h)

theorem dropped_held (l : Limits) (s : State) (e : Event) (n : Id) (x : Notice)
    (hx : find n s.notices = some x) (hgone : find n (step l s e).1.notices = none) :
    Ends x e (step l s e).2 := by
  by_cases hr : ReachedBy e x
  · exact Or.inl hr
  have hxn := (find_some hx).2
  have hde := dec_evolve l s e x hr
  obtain ⟨hzm, hge⟩ := mid_held_mem (l := l) (e := e) hx
  cases hz : (evolve l s e x).1 with
  | none =>
    exact ends_of_endEffects ((hde.ended hz).transfer rfl rfl (fun g hg => step_effects_of_mid (hge g hg)))
  | some z =>
    have hzk := hde.keeps.1 z hz
    have hds := dec_settle l (mid l s e).1 z
    cases hy : (settle l (mid l s e).1 z).1 with
    | some y =>
      have hym := step_notices_of_settle (hzm z hz) hy
      have hyk := hds.keeps.1 y hy
      exact absurd (hyk.1.trans (hzk.1.trans hxn)) (find_none.mp hgone y hym)
    | none =>
      exact ends_of_endEffects ((hds.ended hy).transfer hzk.1 hzk.2.2.1
        (fun g hg => step_effects_of_settle (hzm z hz) hg))

theorem dropped_new (l : Limits) (s : State) (n : Id) (t : Target) (k : Kind) (tm : Time)
    (hn : find n s.notices = none) :
    find n (step l s (.raise n t k tm)).1.notices ≠ none ∨
      (k = .plain ∧ Effect.outage n ∈ (step l s (.raise n t k tm)).2) ∨
      (k = .upgrade ∧ Effect.issue n ∈ (step l s (.raise n t k tm)).2 ∧
        Effect.alert n ∈ (step l s (.raise n t k tm)).2) := by
  obtain ⟨hzm, hmid⟩ := mid_new_mem (l := l) (t := t) (k := k) (tm := tm) hn
  have hdp := dec_publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)
  have ofEnd : ∀ z : Notice, z.id = n → z.kind = k → ∀ effs : List Effect,
      (∀ g ∈ effs, g ∈ (step l s (.raise n t k tm)).2) → EndEffects z effs →
      (k = .plain ∧ Effect.outage n ∈ (step l s (.raise n t k tm)).2) ∨
      (k = .upgrade ∧ Effect.issue n ∈ (step l s (.raise n t k tm)).2 ∧
        Effect.alert n ∈ (step l s (.raise n t k tm)).2) := by
    intro z hzn hzk effs hsub h
    rcases h with ⟨h1, h2⟩ | ⟨h1, h2, h3⟩
    · exact Or.inl ⟨hzk ▸ h1, hzn ▸ hsub _ h2⟩
    · exact Or.inr ⟨hzk ▸ h1, hzn ▸ hsub _ h2, hzn ▸ hsub _ h3⟩
  cases hp : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
  | none =>
    exact Or.inr (ofEnd _ rfl rfl _ (fun g hg => step_effects_of_mid (by rw [hmid]; exact hg)) (hdp.ended hp))
  | some z =>
    have hzk := hdp.keeps.1 z hp
    have hds := dec_settle l (mid l s (.raise n t k tm)).1 z
    cases hy : (settle l (mid l s (.raise n t k tm)).1 z).1 with
    | some y =>
      refine Or.inl (fun hgone => ?_)
      have hym := step_notices_of_settle (hzm z hp) hy
      exact find_none.mp hgone y hym ((hds.keeps.1 y hy).1.trans hzk.1)
    | none =>
      exact Or.inr (ofEnd z hzk.1 hzk.2.2.1 _ (fun g hg => step_effects_of_settle (hzm z hp) hg)
        (hds.ended hy))

/-- `no_notice_dropped`. -/
theorem noNoticeDropped : NoNoticeDropped step :=
  ⟨fun l s e n x hx hgone => dropped_held l s e n x hx hgone,
   fun l s n t k tm hn => dropped_new l s n t k tm hn⟩

end Notice
