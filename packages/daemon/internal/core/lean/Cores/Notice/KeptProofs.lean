import Cores.Notice.RunProofs

/-!
# `kept_within_bound` and `keep_in_grains`: the keep each publish asks Envoy for

A publish, to a role or to the controller, comes only from `sendTo`: the publish at a raise, the
republish after a failed answer, and the move on from a role (`moveOn`'s `toController`). Each asks
for `keepLeft`, the time left from the notice's first publish at that target (`sent + keep - now`)
floored to Envoy's grain, and each happens while that time is left (`GoodKeep`): the raise's
publish and the move on have `sent = now`, and the republish is guarded by `hasKeepLeft`, at least
one grain left. So the clock plus the keep asked for is at most the first publish at the target
plus Envoy's keep, flooring only shortening it (`kept_within_bound`); and under limits whose keep
is a whole number of grains, each keep asked for is a whole number of grains, at least one
(`keep_in_grains`), which Envoy can take.

Over a run, the notice holds its first publish's time at each target: at its recipient from the
raise, and at the controller from its first publish there (`role_keep_le`, `ctl_keep_le`). So under
Envoy's contract that a copy ends within the lag of the keep one publish asked for, the copy ends by
the first publish at that target plus the keep plus the lag (`envoy_end_role`, `envoy_end_ctl`),
which the exactly-one proofs use at both stages.
-/

namespace Notice

/-- Flooring to the grain only shortens. -/
theorem floor_le (l : Limits) (t : Time) : l.floor t ≤ t := Nat.div_mul_le_self t l.grain

/-- What each publish asks Envoy for, at a clock `now`: the keep left from `y`'s first publish at its
target, floored to the grain, asked while that keep has not run out, and either at that first
publish or with at least one grain left. -/
def GoodKeep (l : Limits) (now : Time) (y : Notice) (kf : Time) : Prop :=
  kf = l.floor (y.sent + l.keep - now) ∧ now ≤ y.sent + l.keep ∧
    (y.sent = now ∨ now + l.grain ≤ y.sent + l.keep)

/-- The clock plus the keep asked for is at most the first publish plus Envoy's keep. -/
theorem goodKeep_le {l : Limits} {now : Time} {y : Notice} {kf : Time} (h : GoodKeep l now y kf) :
    now + kf ≤ y.sent + l.keep := by
  obtain ⟨rfl, hle, -⟩ := h
  calc now + l.floor (y.sent + l.keep - now) ≤ now + (y.sent + l.keep - now) :=
        Nat.add_le_add_left (floor_le l _) _
    _ = y.sent + l.keep := Nat.add_sub_cancel' hle

/-- Under limits whose keep is a whole number of grains, the keep asked for is a whole number of
grains, at least one. -/
theorem goodKeep_grain {l : Limits} {now : Time} {y : Notice} {kf : Time} (hg : l.Grained)
    (h : GoodKeep l now y kf) : kf % l.grain = 0 ∧ l.grain ≤ kf := by
  obtain ⟨hpos, hgk, hmod⟩ := hg
  obtain ⟨rfl, -, hs | hgl⟩ := h
  · refine ⟨by unfold Limits.floor; simp, ?_⟩
    rw [hs, Nat.add_sub_cancel_left]
    unfold Limits.floor
    rw [Nat.div_mul_cancel (Nat.dvd_of_mod_eq_zero hmod)]
    exact hgk
  · refine ⟨by unfold Limits.floor; simp, ?_⟩
    have hx : l.grain ≤ y.sent + l.keep - now :=
      Nat.le_sub_of_add_le (by rw [Nat.add_comm]; exact hgl)
    have h1 : 1 ≤ (y.sent + l.keep - now) / l.grain := Nat.div_pos hx hpos
    have := Nat.mul_le_mul_right l.grain h1
    rw [Nat.one_mul] at this
    exact this

theorem keepAsked_id {f : Effect} {n : Id} {t : Target} {kf : Time}
    (h : f.keepAsked n t = some kf) : f.id = n ∧ ∀ t', f ≠ .start n t' := by
  cases f with
  | deliver m r a k =>
    simp only [Effect.keepAsked] at h
    split at h
    · rename_i hc; exact ⟨hc.1, fun t' h' => by cases h'⟩
    · cases h
  | escalate m a k =>
    simp only [Effect.keepAsked] at h
    split at h
    · rename_i hc; exact ⟨hc.1, fun t' h' => by cases h'⟩
    · cases h
  | _ => simp [Effect.keepAsked] at h

theorem keepAsked_sendTo {l : Limits} {σ : State} {y : Notice} {f : Effect} {n : Id} {t : Target}
    {kf : Time} (hf : f ∈ sendTo l σ y) (h : f.keepAsked n t = some kf) :
    y.target = t ∧ kf = keepLeft l σ y := by
  unfold sendTo at hf
  split at hf <;> rename_i heq <;> simp at hf <;> subst hf <;> simp only [Effect.keepAsked] at h <;>
    split at h
  · rename_i hc; cases h; exact ⟨heq.trans hc.2.symm, rfl⟩
  · cases h
  · rename_i hc; cases h; exact ⟨heq.trans hc.2.symm, rfl⟩
  · cases h

theorem keepAsked_startFor {σ : State} {y : Notice} {f : Effect} {n : Id} {t : Target} {kf : Time}
    (hf : f ∈ startFor σ y) (h : f.keepAsked n t = some kf) : False := by
  unfold startFor at hf
  split at hf <;> simp at hf
  subst hf; simp [Effect.keepAsked] at h

/-- A publish in a move on's effects: the notice goes to the controller now, asking for the whole
keep, floored to the grain. -/
theorem keepAsked_moveOn {l : Limits} {σ : State} {x : Notice} {f : Effect} {n : Id} {t : Target}
    {kf : Time} (hf : f ∈ (moveOn l σ x).2) (h : f.keepAsked n t = some kf) :
    ∃ y, (moveOn l σ x).1 = some y ∧ y.target = t ∧ y.awaiting = true ∧ GoodKeep l σ.now y kf := by
  rcases moveOn_cases l σ x with ⟨-, he⟩ | ⟨-, -, he⟩ | ⟨-, -, -, he⟩ | ⟨-, -, -, he⟩ <;>
    rw [he] at hf ⊢
  · simp at hf; rcases hf with rfl | rfl <;> simp [Effect.keepAsked] at h
  · simp at hf; subst hf; simp [Effect.keepAsked] at h
  · simp at hf; subst hf; simp [Effect.keepAsked] at h
  · rcases List.mem_append.mp hf with hf | hf
    · simp at hf; subst hf
      simp only [Effect.keepAsked] at h
      split at h
      · rename_i hc; cases h
        refine ⟨_, rfl, by rw [toController_target]; exact hc.2.symm, rfl, ?_, ?_, Or.inl rfl⟩
        · simp [toController]
        · exact Nat.le_add_right _ _
      · cases h
    · split at hf <;> simp at hf
      subst hf; simp [Effect.keepAsked] at h

/-- A publish in a publish's effects, at the notice's first publish at its target or with at least
one grain of keep left: the notice stays at that target under its keep, and asks for what is left,
floored to the grain. -/
theorem keepAsked_publish {l : Limits} {σ : State} {x : Notice} {f : Effect} {n : Id} {t : Target}
    {kf : Time} (hs : x.sent = σ.now ∨ σ.now + l.grain ≤ x.sent + l.keep)
    (hf : f ∈ (publish l σ x).2) (h : f.keepAsked n t = some kf) :
    ∃ y, (publish l σ x).1 = some y ∧ y.target = t ∧ y.awaiting = true ∧ GoodKeep l σ.now y kf := by
  cases hc : canSend σ x
  · rw [publish_of_not hc] at hf ⊢; exact keepAsked_moveOn hf h
  · rw [publish_of_canSend hc] at hf ⊢
    rcases List.mem_append.mp hf with hf | hf
    · obtain ⟨ht, rfl⟩ := keepAsked_sendTo hf h
      have hle : σ.now ≤ x.sent + l.keep := by
        rcases hs with hs | hs
        · rw [hs]; exact Nat.le_add_right _ _
        · exact Nat.le_trans (Nat.le_add_right _ _) hs
      exact ⟨bump x, rfl, ht, rfl, rfl, hle, hs⟩
    · exact (keepAsked_startFor hf h).elim

theorem keepAsked_settle {l : Limits} {σ : State} {z : Notice} {f : Effect} {n : Id} {t : Target}
    {kf : Time} (hf : f ∈ (settle l σ z).2) (h : f.keepAsked n t = some kf) :
    ∃ y, (settle l σ z).1 = some y ∧ y.target = t ∧ y.awaiting = true ∧ GoodKeep l σ.now y kf := by
  cases hm : mustMove l σ z
  · rw [settle_of_stay hm] at hf; simp at hf
  · rw [settle_of_move hm] at hf ⊢; exact keepAsked_moveOn hf h

/-- A publish in the event's own change: a republish after a failed answer, guarded by at least one
grain of keep left, or a move on. -/
theorem keepAsked_evolve {l : Limits} {s : State} {e : Event} {x : Notice} {f : Effect} {n : Id}
    {t : Target} {kf : Time} (hf : f ∈ (evolve l s e x).2) (h : f.keepAsked n t = some kf) :
    ∃ y, (evolve l s e x).1 = some y ∧ y.target = t ∧ y.awaiting = true ∧
      GoodKeep l (clocked s e).now y kf := by
  rcases evolve_cases l s e x with he | ⟨o, tm, -, he⟩ | ⟨tm, -, -, he⟩ | ⟨t', tm, -, he⟩ <;>
    rw [he] at hf ⊢
  · simp at hf
  · cases o with
    | stored => simp [onResult] at hf
    | held => simp [onResult] at hf
    | refused w => exact keepAsked_moveOn hf h
    | failed =>
      rcases failed_cases l (clocked s e) x with ⟨-, hfl⟩ | ⟨-, -, hkl, hfl⟩ | ⟨-, -, -, hfl⟩ <;>
        rw [hfl] at hf ⊢
      · exact keepAsked_moveOn hf h
      · rcases List.mem_append.mp hf with hf | hf
        · obtain ⟨ht, rfl⟩ := keepAsked_sendTo hf h
          have hgl : (clocked s e).now + l.grain ≤ x.sent + l.keep := by
            simpa [hasKeepLeft] using hkl
          exact ⟨bump x, rfl, ht, rfl, rfl, Nat.le_trans (Nat.le_add_right _ _) hgl, Or.inr hgl⟩
        · exact (keepAsked_startFor hf h).elim
      · simp at hf
  · exact keepAsked_moveOn hf h
  · simp at hf

/-- Each publish a step emits, to either target, asks for the keep left from the held notice's
first publish there, floored to the grain (`GoodKeep`), at the step's clock. -/
theorem step_keep_good (l : Limits) (s : State) (e : Event) (n : Id) (t : Target) (f : Effect)
    (kf : Time) (hu : Unique s) (hg : f ∈ (step l s e).2) (hk : f.keepAsked n t = some kf) :
    ∃ y, find n (step l s e).1.notices = some y ∧ y.target = t ∧
      GoodKeep l (max s.now e.time) y kf := by
  obtain ⟨hgn, hgs⟩ := keepAsked_id hk
  have hmn := mid_now l s e
  cases hx : find n s.notices with
  | some x =>
    obtain ⟨-, hsrc⟩ := named_held (l := l) (e := e) hu hx hg hgn hgs
    obtain ⟨hf, -, -, -⟩ := step_held (l := l) (e := e) hu hx
    rcases hsrc with hev | ⟨z, hz, hst⟩
    · obtain ⟨y, hy, ht, ha, hb⟩ := keepAsked_evolve hev hk
      have hstay : settle l (mid l s e).1 y = (some y, []) :=
        settle_of_stay (by simp [mustMove, ha])
      exact ⟨y, by rw [hf, hy]; simp [hstay], ht, hb⟩
    · obtain ⟨y, hy, ht, -, hb⟩ := keepAsked_settle hst hk
      refine ⟨y, by rw [hf, hz]; simpa using hy, ht, ?_⟩
      rw [← hmn]; exact hb
  | none =>
    by_cases hre : ∃ t k tm, e = .raise n t k tm
    · obtain ⟨t', k, tm, rfl⟩ := hre
      obtain ⟨hf, -, -, -⟩ := step_new (l := l) (t := t') (k := k) (tm := tm) hu hx
      rcases named_new (l := l) hu hx hg hgn with hp | ⟨z, hz, hst⟩
      · obtain ⟨y, hy, ht, ha, hb⟩ := keepAsked_publish (Or.inl rfl) hp hk
        have hstay : settle l (mid l s (.raise n t' k tm)).1 y = (some y, []) :=
          settle_of_stay (by simp [mustMove, ha])
        exact ⟨y, by rw [hf, hy]; simp [hstay], ht, hb⟩
      · obtain ⟨y, hy, ht, -, hb⟩ := keepAsked_settle hst hk
        refine ⟨y, by rw [hf, hz]; simpa using hy, ht, ?_⟩
        rw [← hmn]; exact hb
    · have habs := step_absent (l := l) hx (fun t k tm h => hre ⟨t, k, tm, h⟩)
      exact absurd hgn (habs.2 _ hg)

/-- Clause 1 of `kept_within_bound`: per step, at both targets. -/
theorem step_kept_within (l : Limits) (s : State) (e : Event) (n : Id) (t : Target) (f : Effect)
    (kf : Time) (hu : Unique s) (hg : f ∈ (step l s e).2) (hk : f.keepAsked n t = some kf) :
    ∃ y, find n (step l s e).1.notices = some y ∧ y.target = t ∧
      max s.now e.time + kf ≤ y.sent + l.keep := by
  obtain ⟨y, hy, ht, hgood⟩ := step_keep_good l s e n t f kf hu hg hk
  exact ⟨y, hy, ht, goodKeep_le hgood⟩

/-- `kept_within_bound`. -/
theorem keptWithinBound : KeptWithinBound step := by
  refine ⟨fun l s e n t f kf hu hg hk => step_kept_within l s e n t f kf hu hg hk, ?_⟩
  intro l evs k n t f kf ek hm hg hk hek
  rw [effectsAt_of hek] at hg
  obtain ⟨y, hy, ht, hb⟩ := step_kept_within l (stateAt step l evs k) ek n t f kf
    (stateAt_unique l evs k) hg hk
  rw [clock_eq hm hek] at hb
  refine ⟨y, by rw [heldAt_succ hek]; exact hy, ht, ?_, hb⟩
  have hsl := step_sentLe l (stateAt step l evs k) ek (stateAt_sentLe l evs k) y (find_some hy).1
  rw [step_now, clock_eq hm hek] at hsl
  exact hsl

/-- `keep_in_grains`. -/
theorem keepInGrains : KeepInGrains step := by
  refine ⟨fun l s e n t f kf hgr hu hg hk => ?_, fun l evs k n t f kf hgr hg hk => ?_⟩
  · obtain ⟨y, -, -, hgood⟩ := step_keep_good l s e n t f kf hu hg hk
    exact goodKeep_grain hgr hgood
  · cases hek : evs[k]? with
    | none => simp [effectsAt, hek] at hg
    | some ek =>
      rw [effectsAt_of hek] at hg
      obtain ⟨y, -, -, hgood⟩ := step_keep_good l (stateAt step l evs k) ek n t f kf
        (stateAt_unique l evs k) hg hk
      exact goodKeep_grain hgr hgood

/-! ## The first publish at each target, over a run -/

/-- One decision on `x` leaves it at its target under its keep, or moves it on from a role to the
controller. -/
def SameOrCtl (x y : Notice) : Prop :=
  (y.target = x.target ∧ y.sent = x.sent) ∨ (x.target ≠ .controller ∧ y.target = .controller)

theorem soc_refl (x : Notice) : SameOrCtl x x := Or.inl ⟨rfl, rfl⟩

theorem soc_trans {x y z : Notice} (h1 : SameOrCtl x y) (h2 : SameOrCtl y z) : SameOrCtl x z := by
  rcases h1 with ⟨h1t, h1s⟩ | ⟨h1n, h1c⟩ <;> rcases h2 with ⟨h2t, h2s⟩ | ⟨h2n, h2c⟩
  · exact Or.inl ⟨h2t.trans h1t, h2s.trans h1s⟩
  · exact Or.inr ⟨fun h => h2n (h1t.trans h), h2c⟩
  · exact Or.inr ⟨h1n, h2t.trans h1c⟩
  · exact absurd h1c h2n

theorem soc_moveOn {l : Limits} {σ : State} {x y : Notice} (h : (moveOn l σ x).1 = some y) :
    SameOrCtl x y := by
  obtain ⟨rfl, -, ht, -⟩ := moveOn_some h
  exact Or.inr ⟨ht, toController_target _ _⟩

theorem soc_publish {l : Limits} {σ : State} {x y : Notice} (h : (publish l σ x).1 = some y) :
    SameOrCtl x y := by
  cases hc : canSend σ x
  · rw [publish_of_not hc] at h; exact soc_moveOn h
  · rw [publish_of_canSend hc] at h; simp at h; subst h; exact Or.inl ⟨rfl, rfl⟩

theorem soc_settle {l : Limits} {σ : State} {z y : Notice} (h : (settle l σ z).1 = some y) :
    SameOrCtl z y := by
  cases hm : mustMove l σ z
  · rw [settle_of_stay hm] at h; simp at h; subst h; exact soc_refl _
  · rw [settle_of_move hm] at h; exact soc_moveOn h

theorem soc_evolve {l : Limits} {s : State} {e : Event} {x y : Notice}
    (h : (evolve l s e x).1 = some y) : SameOrCtl x y := by
  rcases evolve_cases l s e x with he | ⟨o, tm, -, he⟩ | ⟨tm, -, -, he⟩ | ⟨t, tm, -, he⟩ <;>
    rw [he] at h
  · simp at h; subst h; exact soc_refl _
  · cases o with
    | stored => simp [onResult] at h; subst h; exact Or.inl ⟨rfl, rfl⟩
    | held => simp [onResult] at h; subst h; exact Or.inl ⟨rfl, rfl⟩
    | refused w => exact soc_moveOn h
    | failed =>
      rcases failed_cases l (clocked s e) x with ⟨-, hfl⟩ | ⟨-, -, -, hfl⟩ | ⟨-, -, -, hfl⟩ <;>
        rw [hfl] at h
      · exact soc_moveOn h
      · simp at h; subst h; exact Or.inl ⟨rfl, rfl⟩
      · simp at h; subst h; exact Or.inl ⟨rfl, rfl⟩
  · exact soc_moveOn h
  · simp at h

theorem step_soc {l : Limits} {s : State} {e : Event} {n : Id} {x y : Notice} (hu : Unique s)
    (hx : find n s.notices = some x) (hy : find n (step l s e).1.notices = some y) :
    SameOrCtl x y := by
  obtain ⟨hf, -, -, -⟩ := step_held (l := l) (e := e) hu hx
  rw [hf] at hy
  cases hz : (evolve l s e x).1 with
  | none => rw [hz] at hy; cases hy
  | some z =>
    rw [hz] at hy
    simp only [Option.bind_some] at hy
    exact soc_trans (soc_evolve hz) (soc_settle hy)

theorem step_new_soc {l : Limits} {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    {y : Notice} (hu : Unique s) (hn : find n s.notices = none)
    (hy : find n (step l s (.raise n t k tm)).1.notices = some y) :
    SameOrCtl (fresh (clocked s (.raise n t k tm)) n t k) y := by
  obtain ⟨hf, -, -, -⟩ := step_new (l := l) (t := t) (k := k) (tm := tm) hu hn
  rw [hf] at hy
  cases hz : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
  | none => rw [hz] at hy; cases hy
  | some z =>
    rw [hz] at hy
    simp only [Option.bind_some] at hy
    exact soc_trans (soc_publish hz) (soc_settle hy)

/-- A property of the held notice that each decision keeps holds from event `k + 1` on, until a
producer raises the id afresh. -/
theorem held_inv {l : Limits} {evs : List Event} {n : Id} {k : Nat} (P : Notice → Prop)
    (hP : ∀ x y, P x → SameOrCtl x y → P y)
    (hk : heldAt step l evs (k + 1) n = none ∨ ∃ y, heldAt step l evs (k + 1) n = some y ∧ P y) :
    ∀ j, k + 1 ≤ j → j ≤ evs.length → (∀ i', k < i' → i' < j → ¬ RaisedFresh step l evs i' n) →
      heldAt step l evs j n = none ∨ ∃ y, heldAt step l evs j n = some y ∧ P y := by
  intro j hj
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le hj
  clear hj
  induction d with
  | zero => intro _ _; exact hk
  | succ d ih =>
    intro hjl hno
    have hjlt : k + 1 + d < evs.length := by omega
    obtain ⟨e, he⟩ : ∃ e, evs[k + 1 + d]? = some e := ⟨_, List.getElem?_eq_getElem hjlt⟩
    have hnext : heldAt step l evs (k + 1 + (d + 1)) n =
        find n (step l (stateAt step l evs (k + 1 + d)) e).1.notices := by
      rw [show k + 1 + (d + 1) = (k + 1 + d) + 1 by omega, heldAt_succ he]
    rw [hnext]
    rcases ih (by omega) (fun i' h1 h2 => hno i' h1 (by omega)) with hn | ⟨y, hy, hPy⟩
    · have hnr : ∀ t kd tm, e ≠ .raise n t kd tm := by
        intro t kd tm hr
        apply hno (k + 1 + d) (by omega) (by omega)
        unfold RaisedFresh; rw [he, hr]; exact ⟨rfl, hn⟩
      exact Or.inl (step_absent hn hnr).1
    · cases hw : find n (step l (stateAt step l evs (k + 1 + d)) e).1.notices with
      | none => exact Or.inl rfl
      | some w => exact Or.inr ⟨w, rfl, hP y w hPy (step_soc (stateAt_unique l evs _) hy hw)⟩

/-- At its recipient, the notice a raise creates holds the raise's time as its first publish there:
every keep a publish to the recipient asks for ends by the raise's time plus Envoy's keep, until a
producer raises the id afresh. -/
theorem role_keep_le {l : Limits} {evs : List Event} {i : Nat} {n : Id} {r : Role} {kd : Kind}
    {tm : Time} {p : Nat} {ep : Event} {f : Effect} {kf : Time} (hm : Monotone evs)
    (hi : evs[i]? = some (.raise n (.role r) kd tm)) (hn : heldAt step l evs i n = none)
    (hip : i ≤ p) (hfresh : ∀ i', i < i' → i' ≤ p → ¬ RaisedFresh step l evs i' n)
    (hp : evs[p]? = some ep) (hf : f ∈ effectsAt step l evs p)
    (hk : f.keepAsked n (.role r) = some kf) : ep.time + kf ≤ tm + l.keep := by
  obtain ⟨y, hy, hyt, -, hb⟩ := keptWithinBound.2 l evs p n (.role r) f kf ep hm hf hk hp
  let P : Notice → Prop := fun y => (y.target = .role r ∧ y.sent ≤ tm) ∨ y.target = .controller
  have hP : ∀ x y, P x → SameOrCtl x y → P y := by
    intro x y hx hs
    rcases hs with ⟨ht, hs⟩ | ⟨-, hc⟩
    · rcases hx with ⟨hxt, hxs⟩ | hxc
      · exact Or.inl ⟨ht.trans hxt, by rw [hs]; exact hxs⟩
      · exact Or.inr (ht.trans hxc)
    · exact Or.inr hc
  have hbase : heldAt step l evs (i + 1) n = none ∨
      ∃ y, heldAt step l evs (i + 1) n = some y ∧ P y := by
    rw [heldAt_succ hi]
    cases hz : find n (step l (stateAt step l evs i) (.raise n (.role r) kd tm)).1.notices with
    | none => exact Or.inl rfl
    | some w =>
      refine Or.inr ⟨w, rfl, hP _ w ?_ (step_new_soc (stateAt_unique l evs i) hn hz)⟩
      exact Or.inl ⟨fresh_target _ _ _ _, Nat.le_of_eq (clock_eq hm hi)⟩
  have hpl : p < evs.length := (List.getElem?_eq_some_iff.mp hp).1
  rcases held_inv P hP hbase (p + 1) (by omega) (by omega)
      (fun i' h1 h2 => hfresh i' h1 (by omega)) with hnone | ⟨y', hy', hP'⟩
  · rw [hnone] at hy; cases hy
  · rw [hy] at hy'; cases hy'
    rcases hP' with ⟨-, hs⟩ | hc
    · exact Nat.le_trans hb (Nat.add_le_add_right hs _)
    · rw [hyt] at hc; cases hc

/-- At the controller, the notice holds its first publish there: every keep a later publish to the
controller asks for ends by that first publish's time plus Envoy's keep, until a producer raises the
id afresh. -/
theorem ctl_keep_le {l : Limits} {evs : List Event} {k : Nat} {n : Id} {a : Nat} {kf0 : Time}
    {ek : Event} {p : Nat} {ep : Event} {f : Effect} {kf : Time} (hm : Monotone evs)
    (hesc : Effect.escalate n a kf0 ∈ effectsAt step l evs k) (hek : evs[k]? = some ek)
    (hkp : k ≤ p) (hfresh : ∀ i', k < i' → i' ≤ p → ¬ RaisedFresh step l evs i' n)
    (hp : evs[p]? = some ep) (hf : f ∈ effectsAt step l evs p)
    (hkf : f.keepAsked n .controller = some kf) : ep.time + kf ≤ ek.time + l.keep := by
  obtain ⟨y, hy, hyt, -, hb⟩ := keptWithinBound.2 l evs p n .controller f kf ep hm hf hkf hp
  let P : Notice → Prop := fun y => y.target = .controller ∧ y.sent ≤ ek.time
  have hP : ∀ x y, P x → SameOrCtl x y → P y := by
    intro x y hx hs
    rcases hs with ⟨ht, hs⟩ | ⟨hn, -⟩
    · exact ⟨ht.trans hx.1, by rw [hs]; exact hx.2⟩
    · exact absurd hx.1 hn
  have hbase : heldAt step l evs (k + 1) n = none ∨
      ∃ y, heldAt step l evs (k + 1) n = some y ∧ P y := by
    rw [effectsAt_of hek] at hesc
    rw [heldAt_succ hek]
    rcases escalate_after (stateAt_unique l evs k) (stateAt_sentLe l evs k) hesc with ho |
        ⟨y, hy, hyt, -, hys⟩
    · exact Or.inl (outage_ends (stateAt_unique l evs k) ho)
    · exact Or.inr ⟨y, hy, hyt, by rw [clock_eq hm hek] at hys; exact hys⟩
  have hpl : p < evs.length := (List.getElem?_eq_some_iff.mp hp).1
  rcases held_inv P hP hbase (p + 1) (by omega) (by omega)
      (fun i' h1 h2 => hfresh i' h1 (by omega)) with hnone | ⟨y', hy', hP'⟩
  · rw [hnone] at hy; cases hy
  · rw [hy] at hy'; cases hy'
    exact Nat.le_trans hb (Nat.add_le_add_right hP'.2 _)

/-- Under Envoy's contract for the recipient's copy, the copy ends by the raise's time plus the keep
plus the lag. -/
theorem envoy_end_role {l : Limits} {evs : List Event} {i : Nat} {n : Id} {r : Role} {kd : Kind}
    {tm d : Time} (hm : Monotone evs) (hi : evs[i]? = some (.raise n (.role r) kd tm))
    (hn : heldAt step l evs i n = none) (hkeeps : EnvoyKeeps step l evs i n (.role r) tm d) :
    d ≤ tm + l.keep + l.lag := by
  rcases hkeeps.2.2.2 with h | ⟨p, ep, f, kf, hip, hp, hfr, hf, hkf, hd⟩
  · exact h
  · exact Nat.le_trans hd (Nat.add_le_add_right (role_keep_le hm hi hn hip hfr hp hf hkf) _)

/-- Under Envoy's contract for the controller's copy, the copy ends by the first publish to the
controller plus the keep plus the lag. -/
theorem envoy_end_ctl {l : Limits} {evs : List Event} {k : Nat} {n : Id} {a : Nat} {kf0 : Time}
    {ek : Event} {d : Time} (hm : Monotone evs)
    (hesc : Effect.escalate n a kf0 ∈ effectsAt step l evs k) (hek : evs[k]? = some ek)
    (hkeeps : EnvoyKeeps step l evs k n .controller ek.time d) : d ≤ ek.time + l.keep + l.lag := by
  rcases hkeeps.2.2.2 with h | ⟨p, ep, f, kf, hkp, hp, hfr, hf, hkf, hd⟩
  · exact h
  · exact Nat.le_trans hd (Nat.add_le_add_right (ctl_keep_le hm hesc hek hkp hfr hp hf hkf) _)

end Notice
