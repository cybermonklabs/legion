import Cores.Notice.UpgradeProofs

/-!
# One notice through one step, for the run-level clauses

`step_track`: a held notice is taken, moved on from its target, or still held at the same target
under the same keep, with its bound not yet ended or the answer to its current publish still to
come. `step_cause`: a move on from its target happens only where the target no longer takes it, at
a refusal, at Envoy's dead letter of a notice at its recipient, or past its bound. `role_escalate`:
a plain notice that leaves its recipient for the controller starts the controller's keep at the
step's time.
-/

namespace Notice

/-- Event `e` is a refusal of `x`'s current publish. -/
def RefusedBy (e : Event) (x : Notice) : Prop :=
  match e with
  | .result n a (.refused _) _ => n = x.id ∧ a = x.attempts
  | _ => False

/-- Event `e` is Envoy's dead letter of the copy of `x` it kept for `x`'s current target. -/
def ExpiredBy (e : Event) (x : Notice) : Prop :=
  match e with
  | .expired n t _ => n = x.id ∧ t = x.target
  | _ => False

/-- What a result event or a dead letter can do to held notice `x`. -/
theorem evolve_class (l : Limits) (s : State) (e : Event) (x : Notice) (hr : ¬ ReachedBy e x) :
    evolve l s e x = (some x, []) ∨
    ((∀ t h tm, e ≠ .holder t h tm) ∧
      ((AnswerOf e x ∧ evolve l s e x = (some (answered x), [])) ∨
       (RefusedBy e x ∧ evolve l s e x = moveOn l (clocked s e) x) ∨
       (ExpiredBy e x ∧ x.awaiting = false ∧ evolve l s e x = moveOn l (clocked s e) x) ∨
       (AnswerOf e x ∧ canSend (clocked s e) x = true ∧
         ¬ x.sent + l.bound x.target ≤ (clocked s e).now ∧
         evolve l s e x = (some (bump x),
           sendTo l (clocked s e) (bump x) ++ startFor (clocked s e) (bump x))) ∨
       (AnswerOf e x ∧ canSend (clocked s e) x = true ∧
         ¬ x.sent + l.bound x.target ≤ (clocked s e).now ∧
         evolve l s e x = (some (answered x), [])) ∨
       (AnswerOf e x ∧ mustMove l (clocked s e) (answered x) = true ∧
         evolve l s e x = moveOn l (clocked s e) x))) := by
  rcases evolve_cases l s e x with he | ⟨o, tm, rfl, he⟩ | ⟨tm, rfl, ha, he⟩ | ⟨t, tm, rfl, -⟩
  · exact Or.inl he
  · have hne := result_not_holder x.id x.attempts o tm
    have hans : AnswerOf (.result x.id x.attempts o tm) x := ⟨rfl, rfl⟩
    cases o with
    | stored => exact Or.inr ⟨hne, Or.inl ⟨hans, by rw [he]; rfl⟩⟩
    | held => exact Or.inr ⟨hne, Or.inl ⟨hans, by rw [he]; rfl⟩⟩
    | refused w => exact Or.inr ⟨hne, Or.inr (Or.inl ⟨⟨rfl, rfl⟩, he⟩)⟩
    | failed =>
      rcases failed_cases l (clocked s (.result x.id x.attempts .failed tm)) x with ⟨hm, hf⟩ |
          ⟨hc, hb, -, hf⟩ | ⟨hc, hb, -, hf⟩
      · exact Or.inr ⟨hne, Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨hans, hm, by rw [he, hf]⟩))))⟩
      · exact Or.inr ⟨hne, Or.inr (Or.inr (Or.inr (Or.inl ⟨hans, hc, hb, by rw [he, hf]⟩)))⟩
      · exact Or.inr ⟨hne,
          Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨hans, hc, hb, by rw [he, hf]⟩))))⟩
  · exact Or.inr ⟨(fun _ _ _ h => by cases h), Or.inr (Or.inr (Or.inl ⟨⟨rfl, rfl⟩, ha, he⟩))⟩
  · exact absurd rfl hr

theorem bump_fields (x : Notice) :
    (bump x).id = x.id ∧ (bump x).target = x.target ∧ (bump x).sent = x.sent ∧ (bump x).kind = x.kind :=
  ⟨rfl, rfl, rfl, rfl⟩

theorem endEffects_movesOn {x : Notice} {effs : List Effect} (t : Target) (h : EndEffects x effs) :
    MovesOn x.id t x.kind effs := by
  rcases h with ⟨hk, h⟩ | ⟨hk, h1, h2⟩
  · rw [hk]; exact Or.inr h
  · rw [hk]; exact ⟨h1, h2⟩

theorem movesOn_controller_iff {n : Id} {effs : List Effect} :
    MovesOn n .controller .plain effs ↔ Effect.outage n ∈ effs := by
  simp [MovesOn]

/-- One step on held notice `x`: taken, moved on from its target, or held at the same target under
the same keep, whose bound has not ended or whose current publish awaits its answer. -/
theorem step_track {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice} (hu : Unique s)
    (hx : find n s.notices = some x) :
    ReachedBy e x ∨ MovesOn n x.target x.kind (step l s e).2 ∨
      ∃ y, find n (step l s e).1.notices = some y ∧ y.target = x.target ∧ y.sent = x.sent ∧
        y.kind = x.kind ∧ (¬ y.sent + l.bound y.target ≤ max s.now e.time ∨ y.awaiting = true) := by
  by_cases hr : ReachedBy e x
  · exact Or.inl hr
  right
  have hxn := (find_some hx).2
  obtain ⟨hf, hev, hset, -⟩ := step_held (l := l) (e := e) hu hx
  have hmn := mid_now l s e
  -- a notice `z` left by the event at `x`'s target under `x`'s keep, then settled
  have settled : ∀ z, (evolve l s e x).1 = some z → z.id = x.id → z.target = x.target →
      z.sent = x.sent → z.kind = x.kind →
      MovesOn n x.target x.kind (step l s e).2 ∨
        ∃ y, find n (step l s e).1.notices = some y ∧ y.target = x.target ∧ y.sent = x.sent ∧
          y.kind = x.kind ∧ (¬ y.sent + l.bound y.target ≤ max s.now e.time ∨ y.awaiting = true) := by
    intro z hz hzi hzt hzs hzk
    cases hm : mustMove l (mid l s e).1 z
    · right
      refine ⟨z, ?_, hzt, hzs, hzk, ?_⟩
      · rw [hf, hz]; simp [settle_of_stay hm]
      · rcases mustMove_false.mp hm with ha | ⟨-, hb⟩
        · exact Or.inr ha
        · rw [← hmn]; exact Or.inl hb
    · left
      have hmov := moveOn_movesOn l (mid l s e).1 z
      rw [← settle_of_move hm, hzi, hzt, hzk, hxn] at hmov
      exact hmov.mono (hset z hz)
  have viaMove : evolve l s e x = moveOn l (clocked s e) x → MovesOn n x.target x.kind (step l s e).2 ∨
      ∃ y, find n (step l s e).1.notices = some y ∧ y.target = x.target ∧ y.sent = x.sent ∧
        y.kind = x.kind ∧ (¬ y.sent + l.bound y.target ≤ max s.now e.time ∨ y.awaiting = true) := by
    intro he
    left
    have hmov := moveOn_movesOn l (clocked s e) x
    rw [← he, hxn] at hmov
    exact hmov.mono hev
  rcases evolve_class l s e x hr with he | ⟨-, ⟨-, he⟩ | ⟨-, he⟩ | ⟨-, -, he⟩ | ⟨-, -, -, he⟩ |
      ⟨-, -, -, he⟩ | ⟨-, -, he⟩⟩
  · exact settled x (by rw [he]) rfl rfl rfl rfl
  · exact settled (answered x) (by rw [he]) rfl rfl rfl rfl
  · exact viaMove he
  · exact viaMove he
  · exact settled (bump x) (by rw [he]) rfl rfl rfl rfl
  · exact settled (answered x) (by rw [he]) rfl rfl rfl rfl
  · exact viaMove he

/-- One step on the notice a raise of a new id makes: moved on from its recipient, or held there
under a keep that starts at the step's time, whose bound has not ended or whose publish awaits its
answer. -/
theorem step_track_new {l : Limits} {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    (hu : Unique s) (hn : find n s.notices = none) :
    MovesOn n t k (step l s (.raise n t k tm)).2 ∨
      ∃ y, find n (step l s (.raise n t k tm)).1.notices = some y ∧ y.target = t ∧
        y.sent = max s.now tm ∧ y.kind = k ∧
          (¬ y.sent + l.bound y.target ≤ max s.now tm ∨ y.awaiting = true) := by
  obtain ⟨hf, hp, hset, -⟩ := step_new (l := l) (t := t) (k := k) (tm := tm) hu hn
  have hfr : (fresh (clocked s (.raise n t k tm)) n t k).target = t := fresh_target _ _ _ _
  cases hc : canSend (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)
  · left
    have hmov := moveOn_movesOn l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)
    rw [← publish_of_not hc, hfr] at hmov
    exact hmov.mono hp
  · have hpe := publish_of_canSend (l := l) hc
    have hz : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 =
        some (bump (fresh (clocked s (.raise n t k tm)) n t k)) := by
      rw [hpe]
    have hm : mustMove l (mid l s (.raise n t k tm)).1 (bump (fresh (clocked s (.raise n t k tm)) n t k)) =
        false := by simp [mustMove, bump_awaiting]
    right
    refine ⟨bump (fresh (clocked s (.raise n t k tm)) n t k), ?_, hfr, rfl, rfl, Or.inr rfl⟩
    rw [hf, hz]; simp [settle_of_stay hm]

/-- An effect that moves notice `n` on from target `t`. -/
def MoveEff (n : Id) (t : Target) (g : Effect) : Prop :=
  g = .issue n ∨ g = .outage n ∨ (t ≠ .controller ∧ g.escalates n = true)

theorem escalates_eq {n : Id} {g : Effect} (h : g.escalates n = true) :
    ∃ a kf, g = .escalate n a kf := by
  cases g <;> simp [Effect.escalates] at h
  subst h; exact ⟨_, _, rfl⟩

theorem moveEff_of_movesOn {n : Id} {t : Target} {k : Kind} {effs : List Effect}
    (h : MovesOn n t k effs) : ∃ g ∈ effs, MoveEff n t g := by
  cases k with
  | upgrade => exact ⟨_, h.1, Or.inl rfl⟩
  | plain =>
    rcases h with ⟨ht, f, hf, he⟩ | h
    · exact ⟨f, hf, Or.inr (Or.inr ⟨ht, he⟩)⟩
    · exact ⟨_, h, Or.inr (Or.inl rfl)⟩

theorem moveEff_id {n : Id} {t : Target} {g : Effect} (h : MoveEff n t g) :
    g.id = n ∧ ∀ t', g ≠ .start n t' := by
  rcases h with rfl | rfl | ⟨-, h⟩
  · exact ⟨rfl, by intro t' h; cases h⟩
  · exact ⟨rfl, by intro t' h; cases h⟩
  · obtain ⟨a, kf, rfl⟩ := escalates_eq h
    exact ⟨rfl, by intro t' h; cases h⟩

/-- A publish under `canSend` moves nothing on from its target. -/
theorem moveEff_not_send {l : Limits} {σ : State} {y : Notice} {g : Effect}
    (h : MoveEff y.id y.target g) : g ∉ sendTo l σ y ++ startFor σ y := by
  intro hg
  rcases List.mem_append.mp hg with hg | hg
  · rcases h with rfl | rfl | ⟨ht, he⟩
    · exact (sendTo_not l σ y y.id).1 hg
    · exact (sendTo_not l σ y y.id).2.2 hg
    · obtain ⟨a, kf, rfl⟩ := escalates_eq he
      exact ht (escalate_sendTo hg)
  · rcases h with rfl | rfl | ⟨-, he⟩
    · exact (startFor_not σ y y.id).1 hg
    · exact (startFor_not σ y y.id).2.2.1 hg
    · obtain ⟨a, kf, rfl⟩ := escalates_eq he
      exact (startFor_not σ y y.id).2.2.2 a kf hg

/-- A move on from its target happens only where the target no longer takes the notice, at a
refusal of its current publish, at Envoy's dead letter of the copy for that target, or at or past
its bound. -/
theorem step_cause {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice} (hu : Unique s)
    (hx : find n s.notices = some x) (hm : MovesOn n x.target x.kind (step l s e).2) :
    ¬ MayWait (step l s e).1 x.target x.kind ∨ RefusedBy e x ∨ ExpiredBy e x ∨
      x.sent + l.bound x.target ≤ max s.now e.time := by
  refine (Classical.em (MayWait (step l s e).1 x.target x.kind)).elim (fun hw => ?_) Or.inl
  by_cases hf : RefusedBy e x
  · exact Or.inr (Or.inl hf)
  by_cases hd : ExpiredBy e x
  · exact Or.inr (Or.inr (Or.inl hd))
  by_cases hk : x.sent + l.bound x.target ≤ max s.now e.time
  · exact Or.inr (Or.inr (Or.inr hk))
  exfalso
  have hxn := (find_some hx).2
  have hcm : canSend (mid l s e).1 x = true := (mayWait_post_iff_canSend_mid l s e x).mp hw
  obtain ⟨g, hg, hge⟩ := moveEff_of_movesOn hm
  obtain ⟨hgn, hgs⟩ := moveEff_id hge
  obtain ⟨hr, hsrc⟩ := named_held (l := l) (e := e) hu hx hg hgn hgs
  rw [← hxn] at hge
  have hmn := mid_now l s e
  -- a notice at `x`'s target under `x`'s keep stays in the settle
  have stays : ∀ z, z.target = x.target → z.sent = x.sent → z.kind = x.kind →
      canSend (mid l s e).1 z = true → settle l (mid l s e).1 z = (some z, []) := by
    intro z hzt hzs hzk hcz
    apply settle_of_stay
    apply mustMove_false.mpr
    exact Or.inr ⟨hcz, by rw [hzs, hzt, hmn]; exact hk⟩
  rcases evolve_class l s e x hr with he | ⟨hne, ⟨-, he⟩ | ⟨hrf, -⟩ | ⟨hexp, -, -⟩ |
      ⟨-, -, -, he⟩ | ⟨-, -, -, he⟩ | ⟨-, hmv, -⟩⟩
  · rw [he] at hsrc
    rcases hsrc with h | ⟨z, hz, h⟩
    · simp at h
    · simp at hz; subst hz
      rw [stays x rfl rfl rfl hcm] at h; simp at h
  · rw [he] at hsrc
    rcases hsrc with h | ⟨z, hz, h⟩
    · simp at h
    · simp at hz; subst hz
      rw [stays (answered x) rfl rfl rfl (by rw [canSend_answered]; exact hcm)] at h; simp at h
  · exact hf hrf
  · exact hd hexp
  · rw [he] at hsrc
    rcases hsrc with h | ⟨z, hz, h⟩
    · exact moveEff_not_send (l := l) (y := bump x) hge h
    · simp at hz; subst hz
      rw [stays (bump x) rfl rfl rfl (by rw [canSend_bump]; exact hcm)] at h; simp at h
  · rw [he] at hsrc
    rcases hsrc with h | ⟨z, hz, h⟩
    · simp at h
    · simp at hz; subst hz
      rw [stays (answered x) rfl rfl rfl (by rw [canSend_answered]; exact hcm)] at h; simp at h
  · rcases mustMove_true.mp hmv with ⟨-, hc | hb⟩
    · rw [canSend_answered, canSend_clocked_mid hne, hcm] at hc; cases hc
    · exact hk hb

/-- At a raise of a new id, a move on from the recipient happens only where the recipient does not
take the notice, or where its bound is 0. -/
theorem step_cause_new {l : Limits} {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    (hu : Unique s) (hn : find n s.notices = none) (hm : MovesOn n t k (step l s (.raise n t k tm)).2) :
    ¬ MayWait (step l s (.raise n t k tm)).1 t k ∨ max s.now tm + l.bound t ≤ max s.now tm := by
  refine (Classical.em (MayWait (step l s (.raise n t k tm)).1 t k)).elim (fun hw => ?_) Or.inl
  by_cases hk : max s.now tm + l.bound t ≤ max s.now tm
  · exact Or.inr hk
  exfalso
  have he := raise_not_holder n t k tm
  have hfr := fresh_target (clocked s (.raise n t k tm)) n t k
  have hcm : canSend (mid l s (.raise n t k tm)).1 (fresh (clocked s (.raise n t k tm)) n t k) = true := by
    rw [← mayWait_post_iff_canSend_mid, hfr]; exact hw
  have hc : canSend (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k) = true := by
    rw [canSend_clocked_mid he]; exact hcm
  obtain ⟨g, hg, hge⟩ := moveEff_of_movesOn hm
  obtain ⟨hgn, -⟩ := moveEff_id hge
  have hge' : MoveEff (bump (fresh (clocked s (.raise n t k tm)) n t k)).id
      (bump (fresh (clocked s (.raise n t k tm)) n t k)).target g := by
    show MoveEff n (fresh (clocked s (.raise n t k tm)) n t k).target g
    rw [hfr]; exact hge
  have hpe := publish_of_canSend (l := l) hc
  rcases named_new (l := l) hu hn hg hgn with h | ⟨z, hz, h⟩
  · rw [hpe] at h; exact moveEff_not_send hge' h
  · rw [hpe] at hz; simp at hz; subst hz
    have hst : settle l (mid l s (.raise n t k tm)).1 (bump (fresh (clocked s (.raise n t k tm)) n t k)) =
        (some (bump (fresh (clocked s (.raise n t k tm)) n t k)), []) :=
      settle_of_stay (by simp [mustMove, bump_awaiting])
    rw [hst] at h; simp at h

theorem outage_none_moveOn {l : Limits} {σ : State} {x : Notice} {m : Id}
    (h : Effect.outage m ∈ (moveOn l σ x).2) : (moveOn l σ x).1 = none := by
  rcases moveOn_cases l σ x with ⟨-, he⟩ | ⟨-, -, he⟩ | ⟨-, -, -, he⟩ |
      ⟨-, -, -, he⟩ <;> rw [he] at h ⊢
  all_goals first | rfl | (split at h <;> simp at h)

theorem outage_none_publish {l : Limits} {σ : State} {x : Notice} {m : Id}
    (h : Effect.outage m ∈ (publish l σ x).2) : (publish l σ x).1 = none := by
  cases hc : canSend σ x
  · rw [publish_of_not hc] at h ⊢; exact outage_none_moveOn h
  · rw [publish_of_canSend hc] at h
    exact absurd h (fun h' => by
      rcases List.mem_append.mp h' with h' | h'
      · exact (sendTo_not l σ _ m).2.2 h'
      · exact (startFor_not σ _ m).2.2.1 h')

theorem outage_none_settle {l : Limits} {σ : State} {x : Notice} {m : Id}
    (h : Effect.outage m ∈ (settle l σ x).2) : (settle l σ x).1 = none := by
  cases hm : mustMove l σ x
  · rw [settle_of_stay hm] at h; simp at h
  · rw [settle_of_move hm] at h ⊢; exact outage_none_moveOn h

theorem outage_none_evolve {l : Limits} {s : State} {e : Event} {x : Notice} {m : Id}
    (h : Effect.outage m ∈ (evolve l s e x).2) : (evolve l s e x).1 = none := by
  rcases evolve_cases l s e x with he | ⟨o, tm, -, he⟩ | ⟨tm, -, -, he⟩ | ⟨t, tm, -, he⟩ <;>
    rw [he] at h ⊢
  · simp at h
  · cases o with
    | stored => simp [onResult] at h
    | held => simp [onResult] at h
    | refused _ => exact outage_none_moveOn (l := l) h
    | failed =>
      rcases failed_cases l (clocked s e) x with ⟨-, hf⟩ | ⟨hc, -, -, hf⟩ | ⟨-, -, -, hf⟩ <;>
        rw [hf] at h ⊢
      · exact outage_none_moveOn h
      · rw [← publish_of_canSend (l := l) hc] at h ⊢; exact outage_none_publish h
      · simp at h
  · exact outage_none_moveOn h

/-- An outage write ends the notice in its step. -/
theorem outage_ends {l : Limits} {s : State} {e : Event} {n : Id} (hu : Unique s)
    (h : Effect.outage n ∈ (step l s e).2) : find n (step l s e).1.notices = none := by
  have hs : ∀ t, Effect.outage n ≠ .start n t := by intro t h; cases h
  cases hx : find n s.notices with
  | some x =>
    have hf := (step_held (l := l) (e := e) hu hx).1
    obtain ⟨-, hsrc⟩ := named_held (l := l) (e := e) hu hx h rfl hs
    rw [hf]
    rcases hsrc with h' | ⟨z, hz, h'⟩
    · rw [outage_none_evolve h']; rfl
    · rw [hz]; exact outage_none_settle h'
  | none =>
    by_cases hr : ∃ t k tm, e = .raise n t k tm
    · obtain ⟨t, k, tm, rfl⟩ := hr
      have hf := (step_new (l := l) (t := t) (k := k) (tm := tm) hu hx).1
      rw [hf]
      rcases named_new (l := l) hu hx h rfl with h' | ⟨z, hz, h'⟩
      · rw [outage_none_publish h']; rfl
      · rw [hz]; exact outage_none_settle h'
    · exact absurd rfl ((step_absent hx (fun t k tm h => hr ⟨t, k, tm, h⟩)).2 _ h)

/-- Every notice a step leaves held has a bound that has not ended, or awaits the answer to its
current publish. -/
theorem step_kept_fresh (l : Limits) (s : State) (e : Event) :
    ∀ y ∈ (step l s e).1.notices,
      ¬ y.sent + l.bound y.target ≤ (step l s e).1.now ∨ y.awaiting = true := by
  intro y hy
  have hy' : y ∈ sweepNotices (settle l (mid l s e).1) (mid l s e).1.notices := hy
  obtain ⟨z, -, hz⟩ := mem_sweepNotices.mp hy'
  show ¬ y.sent + l.bound y.target ≤ (mid l s e).1.now ∨ y.awaiting = true
  cases hm : mustMove l (mid l s e).1 z
  · rw [settle_of_stay hm] at hz; simp at hz; subst hz
    rcases mustMove_false.mp hm with ha | ⟨-, hb⟩
    · exact Or.inr ha
    · exact Or.inl hb
  · rw [settle_of_move hm] at hz
    obtain ⟨rfl, -⟩ := moveOn_some hz
    exact Or.inr (toController_awaiting _ _)

end Notice
