import Cores.Notice.RunProofs

/-!
# `kept_within_bound`, `keep_in_grains` and `runner_keep_within`: the keep each publish asks for

A publish, to a role or to the controller, comes only from `sendTo`: the publish at a raise and the
republish after a failed answer; a move publishes nothing. Each asks for `keepLeft`, the time left
from the notice's first publish (`sent + keep - now`) floored to Envoy's grain, and each happens
while that time is left (`GoodKeep`): the raise's publish has `sent = now`, and the republish is
guarded by `hasKeepLeft`, at least one grain left. So the clock plus the keep asked for is at most
the first publish plus Envoy's keep, flooring only shortening it (`kept_within_bound`); and under
limits whose keep is a whole number of grains, each keep asked for is a whole number of grains, at
least one (`keep_in_grains`), which Envoy can take. The runner carries a publish out later than the
step, and recomputes the keep then from the same first publish (`runner_keep_within`).

Over a run, the notice holds its raise's time as its first publish (`keep_le`). So under Envoy's
contract that a copy ends within the lag of the keep one publish asked for, the copy ends by the
raise's time plus the keep plus the lag (`envoy_end`), which the exactly-one proof uses at every
recipient.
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

/-- A move publishes nothing. -/
theorem keepAsked_moveOn {l : Limits} {σ : State} {x : Notice} {f : Effect} {n : Id} {t : Target}
    {kf : Time} (hf : f ∈ (moveOn l σ x).2) (h : f.keepAsked n t = some kf) :
    ∃ y, (moveOn l σ x).1 = some y ∧ y.target = t ∧ y.awaiting = true ∧ GoodKeep l σ.now y kf := by
  simp [moveOn] at hf; rcases hf with rfl | rfl <;> simp [Effect.keepAsked] at h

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

/-- Each publish a step emits, to a role or to the controller, asks for the keep left from the held
notice's first publish, floored to the grain (`GoodKeep`), at the step's clock. -/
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

/-- Clause 1 of `kept_within_bound`: per step, at a role and at the controller. -/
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

/-- `runner_keep_within`: the runner's keep at carry-out (`runnerKeep`) is no more than the core
asked, ends by the notice's first publish plus Envoy's keep at any carry-out time, and is a whole
number of grains, at least one. -/
theorem runnerKeepWithin : RunnerKeepWithin runnerKeep step := by
  intro l s e n t f kf hu hg hk
  obtain ⟨y, hy, -, -⟩ := step_kept_within l s e n t f kf hu hg hk
  refine ⟨y, hy, fun t' k _ hc => ?_⟩
  unfold runnerKeep at hc
  split at hc
  · rename_i hgr
    cases hc
    have hleft : l.floor (min kf (y.sent + l.keep - t')) ≤ y.sent + l.keep - t' :=
      Nat.le_trans (floor_le l _) (Nat.min_le_right _ _)
    refine ⟨Nat.le_trans (floor_le l _) (Nat.min_le_left _ _), ?_, fun _ => ⟨?_, hgr.1⟩⟩
    · have hpos : 0 < y.sent + l.keep - t' := Nat.lt_of_lt_of_le hgr.2 hleft
      have hlt : t' ≤ y.sent + l.keep := Nat.le_of_lt (Nat.lt_of_sub_pos hpos)
      calc t' + l.floor (min kf (y.sent + l.keep - t')) ≤ t' + (y.sent + l.keep - t') :=
            Nat.add_le_add_left hleft _
        _ = y.sent + l.keep := Nat.add_sub_cancel' hlt
    · unfold Limits.floor; simp
  · cases hc

/-! ## The first publish, over a run -/

/-- One decision on `x` leaves it at its recipient under its keep: no notice goes on to a second
target, and no keep restarts. -/
def SameKeep (x y : Notice) : Prop := y.target = x.target ∧ y.sent = x.sent

theorem sameKeep_refl (x : Notice) : SameKeep x x := ⟨rfl, rfl⟩

theorem sameKeep_trans {x y z : Notice} (h1 : SameKeep x y) (h2 : SameKeep y z) : SameKeep x z :=
  ⟨h2.1.trans h1.1, h2.2.trans h1.2⟩

theorem sameKeep_publish {l : Limits} {σ : State} {x y : Notice} (h : (publish l σ x).1 = some y) :
    SameKeep x y := by
  cases hc : canSend σ x
  · rw [publish_of_not hc] at h; exact (moveOn_some h).elim
  · rw [publish_of_canSend hc] at h; simp at h; subst h; exact ⟨rfl, rfl⟩

theorem sameKeep_settle {l : Limits} {σ : State} {z y : Notice} (h : (settle l σ z).1 = some y) :
    SameKeep z y := by
  cases hm : mustMove l σ z
  · rw [settle_of_stay hm] at h; simp at h; subst h; exact sameKeep_refl _
  · rw [settle_of_move hm] at h; exact (moveOn_some h).elim

theorem sameKeep_evolve {l : Limits} {s : State} {e : Event} {x y : Notice}
    (h : (evolve l s e x).1 = some y) : SameKeep x y := by
  rcases evolve_cases l s e x with he | ⟨o, tm, -, he⟩ | ⟨tm, -, -, he⟩ | ⟨t, tm, -, he⟩ <;>
    rw [he] at h
  · simp at h; subst h; exact sameKeep_refl _
  · cases o with
    | stored => simp [onResult] at h; subst h; exact ⟨rfl, rfl⟩
    | held => simp [onResult] at h; subst h; exact ⟨rfl, rfl⟩
    | refused w => exact (moveOn_some (l := l) (s := clocked s e) h).elim
    | failed =>
      rcases failed_cases l (clocked s e) x with ⟨-, hfl⟩ | ⟨-, -, -, hfl⟩ | ⟨-, -, -, hfl⟩ <;>
        rw [hfl] at h
      · exact (moveOn_some h).elim
      · simp at h; subst h; exact ⟨rfl, rfl⟩
      · simp at h; subst h; exact ⟨rfl, rfl⟩
  · exact (moveOn_some h).elim
  · simp at h

theorem step_sameKeep {l : Limits} {s : State} {e : Event} {n : Id} {x y : Notice} (hu : Unique s)
    (hx : find n s.notices = some x) (hy : find n (step l s e).1.notices = some y) :
    SameKeep x y := by
  obtain ⟨hf, -, -, -⟩ := step_held (l := l) (e := e) hu hx
  rw [hf] at hy
  cases hz : (evolve l s e x).1 with
  | none => rw [hz] at hy; cases hy
  | some z =>
    rw [hz] at hy
    simp only [Option.bind_some] at hy
    exact sameKeep_trans (sameKeep_evolve hz) (sameKeep_settle hy)

theorem step_new_sameKeep {l : Limits} {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    {y : Notice} (hu : Unique s) (hn : find n s.notices = none)
    (hy : find n (step l s (.raise n t k tm)).1.notices = some y) :
    SameKeep (fresh (clocked s (.raise n t k tm)) n t k) y := by
  obtain ⟨hf, -, -, -⟩ := step_new (l := l) (t := t) (k := k) (tm := tm) hu hn
  rw [hf] at hy
  cases hz : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
  | none => rw [hz] at hy; cases hy
  | some z =>
    rw [hz] at hy
    simp only [Option.bind_some] at hy
    exact sameKeep_trans (sameKeep_publish hz) (sameKeep_settle hy)

/-- A property of the held notice that each decision keeps holds from event `k + 1` on, until a
producer raises the id afresh. -/
theorem held_inv {l : Limits} {evs : List Event} {n : Id} {k : Nat} (P : Notice → Prop)
    (hP : ∀ x y, P x → SameKeep x y → P y)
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
      | some w => exact Or.inr ⟨w, rfl, hP y w hPy (step_sameKeep (stateAt_unique l evs _) hy hw)⟩

/-- The notice a raise creates holds the raise's time as its first publish: every keep a publish of
it asks for ends by the raise's time plus Envoy's keep, until a producer raises the id afresh. -/
theorem keep_le {l : Limits} {evs : List Event} {i : Nat} {n : Id} {t : Target} {kd : Kind}
    {tm : Time} {p : Nat} {ep : Event} {f : Effect} {kf : Time} (hm : Monotone evs)
    (hi : evs[i]? = some (.raise n t kd tm)) (hn : heldAt step l evs i n = none)
    (hip : i ≤ p) (hfresh : ∀ i', i < i' → i' ≤ p → ¬ RaisedFresh step l evs i' n)
    (hp : evs[p]? = some ep) (hf : f ∈ effectsAt step l evs p)
    (hk : f.keepAsked n t = some kf) : ep.time + kf ≤ tm + l.keep := by
  obtain ⟨y, hy, hyt, -, hb⟩ := keptWithinBound.2 l evs p n t f kf ep hm hf hk hp
  let P : Notice → Prop := fun y => y.target = t ∧ y.sent ≤ tm
  have hP : ∀ x y, P x → SameKeep x y → P y := fun x y hx hs =>
    ⟨hs.1.trans hx.1, by rw [hs.2]; exact hx.2⟩
  have hbase : heldAt step l evs (i + 1) n = none ∨
      ∃ y, heldAt step l evs (i + 1) n = some y ∧ P y := by
    rw [heldAt_succ hi]
    cases hz : find n (step l (stateAt step l evs i) (.raise n t kd tm)).1.notices with
    | none => exact Or.inl rfl
    | some w =>
      refine Or.inr ⟨w, rfl, hP _ w ?_ (step_new_sameKeep (stateAt_unique l evs i) hn hz)⟩
      exact ⟨fresh_target _ _ _ _, Nat.le_of_eq (clock_eq hm hi)⟩
  have hpl : p < evs.length := (List.getElem?_eq_some_iff.mp hp).1
  rcases held_inv P hP hbase (p + 1) (by omega) (by omega)
      (fun i' h1 h2 => hfresh i' h1 (by omega)) with hnone | ⟨y', hy', hP'⟩
  · rw [hnone] at hy; cases hy
  · rw [hy] at hy'; cases hy'
    exact Nat.le_trans hb (Nat.add_le_add_right hP'.2 _)

/-- Under Envoy's contract for the recipient's copy, the copy ends by the raise's time plus the keep
plus the lag. -/
theorem envoy_end {l : Limits} {evs : List Event} {i : Nat} {n : Id} {t : Target} {kd : Kind}
    {tm d : Time} (hm : Monotone evs) (hi : evs[i]? = some (.raise n t kd tm))
    (hn : heldAt step l evs i n = none) (hkeeps : EnvoyKeeps step l evs i n t tm d) :
    d ≤ tm + l.keep + l.lag := by
  rcases hkeeps.2.2.2 with h | ⟨p, ep, f, kf, hip, hp, hfr, hf, hkf, hd⟩
  · exact h
  · exact Nat.le_trans hd (Nat.add_le_add_right (keep_le hm hi hn hip hfr hp hf hkf) _)

end Notice
