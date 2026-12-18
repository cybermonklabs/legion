import Cores.Notice.RunProofs

/-!
# `escalated_at_most_once`: the controller gets each notice once

Per step, each decision on a notice publishes it to the controller at most once, and a decision that
does leaves it at the controller or ends it, where the settle publishes nothing more to the
controller (`step_escalates_le_one`). Over a run, a notice at the controller stays there or ends
(`controller_stays`), and its next publish to the controller comes only at Envoy's answer that the
current one failed (`escalate_at_controller`); a dead letter, a refusal, a tick or a holder event
publishes nothing to the controller.
-/

namespace Notice

/-! ## A notice at the controller -/

/-- Event `e` is Envoy's answer that `x`'s current publish failed. -/
def FailedBy (e : Event) (x : Notice) : Prop :=
  match e with
  | .result n a .failed _ => n = x.id ∧ a = x.attempts
  | _ => False

theorem moveOn_at_controller {l : Limits} {σ : State} {y : Notice} (ht : y.target = .controller)
    (m : Id) : (moveOn l σ y).1 = none ∧ ∀ a kf, Effect.escalate m a kf ∉ (moveOn l σ y).2 := by
  rcases moveOn_cases l σ y with ⟨-, he⟩ | ⟨-, -, he⟩ | ⟨-, hne, -⟩ | ⟨-, hne, -⟩
  · rw [he]; simp
  · rw [he]; simp
  all_goals exact absurd ht hne

theorem settle_at_controller {l : Limits} {σ : State} {y : Notice} (ht : y.target = .controller)
    (m : Id) : (∀ z, (settle l σ y).1 = some z → z.target = .controller) ∧
      ∀ a kf, Effect.escalate m a kf ∉ (settle l σ y).2 := by
  cases hm : mustMove l σ y
  · rw [settle_of_stay hm]
    exact ⟨(fun z hz => by simp at hz; subst hz; exact ht), by simp⟩
  · rw [settle_of_move hm]
    obtain ⟨hn, hesc⟩ := moveOn_at_controller (l := l) (σ := σ) ht m
    exact ⟨(fun z hz => by rw [hn] at hz; cases hz), hesc⟩

/-- The event's change to a notice at the controller leaves it there or ends it, and publishes it to
the controller only at Envoy's answer that its current publish failed. -/
theorem evolve_at_controller {l : Limits} {s : State} {e : Event} {y : Notice}
    (ht : y.target = .controller) (m : Id) :
    (∀ z, (evolve l s e y).1 = some z → z.target = .controller) ∧
      ∀ a kf, Effect.escalate m a kf ∈ (evolve l s e y).2 → FailedBy e y := by
  rcases evolve_cases l s e y with he | ⟨o, tm, rfl, he⟩ | ⟨tm, -, -, he⟩ | ⟨t, tm, -, he⟩
  · rw [he]; exact ⟨(fun z hz => by simp at hz; subst hz; exact ht), by simp⟩
  · rw [he]
    cases o with
    | stored => exact ⟨(fun z hz => by simp [onResult] at hz; subst hz; exact ht), by simp [onResult]⟩
    | held => exact ⟨(fun z hz => by simp [onResult] at hz; subst hz; exact ht), by simp [onResult]⟩
    | refused w =>
      obtain ⟨hn, hesc⟩ := moveOn_at_controller (l := l)
        (σ := clocked s (.result y.id y.attempts (.refused w) tm)) ht m
      exact ⟨(fun z hz => by simp only [onResult] at hz; rw [hn] at hz; cases hz),
        fun a kf ha => absurd ha (hesc a kf)⟩
    | failed =>
      rcases failed_cases l (clocked s (.result y.id y.attempts .failed tm)) y with ⟨-, hf⟩ |
          ⟨-, -, -, hf⟩ | ⟨-, -, -, hf⟩ <;> rw [hf]
      · obtain ⟨hn, hesc⟩ := moveOn_at_controller (l := l)
          (σ := clocked s (.result y.id y.attempts .failed tm)) ht m
        exact ⟨(fun z hz => by rw [hn] at hz; cases hz), fun a kf ha => absurd ha (hesc a kf)⟩
      · exact ⟨(fun z hz => by simp at hz; subst hz; exact ht), fun _ _ _ => ⟨rfl, rfl⟩⟩
      · exact ⟨(fun z hz => by simp at hz; subst hz; exact ht), by simp⟩
  · obtain ⟨hn, hesc⟩ := moveOn_at_controller (l := l) (σ := clocked s e) ht m
    rw [he]
    exact ⟨(fun z hz => by rw [hn] at hz; cases hz), fun a kf ha => absurd ha (hesc a kf)⟩
  · rw [he]; exact ⟨(fun z hz => by simp at hz), by simp⟩

/-- With one notice of each id, a step on a notice at the controller leaves it there or ends it. -/
theorem controller_stays {l : Limits} {s : State} {e : Event} {n : Id} {y : Notice} (hu : Unique s)
    (hy : find n s.notices = some y) (ht : y.target = .controller) :
    find n (step l s e).1.notices = none ∨
      ∃ y', find n (step l s e).1.notices = some y' ∧ y'.target = .controller := by
  rw [(step_held (l := l) (e := e) hu hy).1]
  cases hz : (evolve l s e y).1 with
  | none => exact Or.inl rfl
  | some z =>
    have hzt := (evolve_at_controller (l := l) (s := s) (e := e) ht n).1 z hz
    simp only [Option.bind_some]
    cases hw : (settle l (mid l s e).1 z).1 with
    | none => exact Or.inl rfl
    | some w => exact Or.inr ⟨w, rfl, (settle_at_controller (l := l) (σ := (mid l s e).1) hzt n).1 w hw⟩

/-- With one notice of each id, a step publishes a notice at the controller to the controller again
only at Envoy's answer that its current publish failed. -/
theorem escalate_at_controller {l : Limits} {s : State} {e : Event} {n : Id} {y : Notice} {a : Nat}
    {kf : Time} (hu : Unique s) (hy : find n s.notices = some y) (ht : y.target = .controller)
    (h : Effect.escalate n a kf ∈ (step l s e).2) : FailedBy e y := by
  obtain ⟨-, hsrc⟩ := named_held (l := l) (e := e) hu hy h rfl (by intro t h; cases h)
  rcases hsrc with h' | ⟨z, hz, h'⟩
  · exact (evolve_at_controller (l := l) (s := s) (e := e) ht n).2 a kf h'
  · have hzt := (evolve_at_controller (l := l) (s := s) (e := e) ht n).1 z hz
    exact absurd h' ((settle_at_controller (l := l) (σ := (mid l s e).1) hzt n).2 a kf)

/-! ## Per step: at most one publish to the controller -/

theorem countP_sweepEffects_none {f : Notice → Option Notice × List Effect} {xs : List Notice}
    {n : Id} (hk : ∀ w, ∀ g ∈ (f w).2, g.id = w.id) (hx : find n xs = none) {p : Effect → Bool}
    (hp : ∀ g, p g = true → g.id = n) : (sweepEffects f xs).countP p = 0 :=
  List.countP_eq_zero.mpr (fun g hg hpg => sweepEffects_named_none hk hx hg (hp g hpg))

theorem countP_sweepEffects_some {f : Notice → Option Notice × List Effect} {xs : List Notice}
    {n : Id} {z : Notice} (hu : (xs.map Notice.id).Nodup) (hk : ∀ w, ∀ g ∈ (f w).2, g.id = w.id)
    (hx : find n xs = some z) {p : Effect → Bool} (hp : ∀ g, p g = true → g.id = n) :
    (sweepEffects f xs).countP p = (f z).2.countP p := by
  induction xs with
  | nil => simp [find] at hx
  | cons w ws ih =>
    simp only [List.map_cons, List.nodup_cons] at hu
    have hcons : sweepEffects f (w :: ws) = (f w).2 ++ sweepEffects f ws := by simp [sweepEffects]
    rw [hcons, List.countP_append]
    simp only [find] at hx
    split at hx
    · rename_i hw
      simp at hx; subst hx
      have hws : find n ws = none := find_none.mpr (fun y hy hyn =>
        hu.1 (List.mem_map.mpr ⟨y, hy, hyn.trans hw.symm⟩))
      rw [countP_sweepEffects_none hk hws hp, Nat.add_zero]
    · rename_i hw
      rw [ih hu.2 hx]
      have : (f w).2.countP p = 0 :=
        List.countP_eq_zero.mpr (fun g hg hpg => hw ((hk w g hg).symm.trans (hp g hpg)))
      rw [this, Nat.zero_add]

/-- The count, in a step, of the effects `p` picks among those that name held notice `x` and are no
start. -/
theorem step_countP_held {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice} (hu : Unique s)
    (hx : find n s.notices = some x) {p : Effect → Bool}
    (hp : ∀ g, p g = true → g.id = n ∧ ∀ t, g ≠ .start n t) :
    (step l s e).2.countP p = (evolve l s e x).2.countP p +
      (evolve l s e x).1.elim 0 (fun z => (settle l (mid l s e).1 z).2.countP p) := by
  obtain ⟨others, hsplit, hoth⟩ := mid_split (l := l) (e := e) hx
  have hmf := (mid_held (l := l) (e := e) hu hx).1
  have hmu := mid_unique l s e hu
  have hke : ∀ w, ∀ g ∈ (settle l (mid l s e).1 w).2, g.id = w.id := fun w => (keeps_settle _ _ w).2
  rw [step_snd, List.countP_append, hsplit, List.countP_append]
  have h0 : others.countP p = 0 := List.countP_eq_zero.mpr (fun g hg hpg => by
    obtain ⟨t, ht⟩ := hoth g hg (hp g hpg).1
    exact (hp g hpg).2 t ht)
  rw [h0, Nat.add_zero]
  congr 1
  cases hz : (evolve l s e x).1 with
  | none => rw [hz] at hmf; exact countP_sweepEffects_none hke hmf (fun g hg => (hp g hg).1)
  | some z => rw [hz] at hmf; exact countP_sweepEffects_some hmu hke hmf (fun g hg => (hp g hg).1)

/-- The count, in a raise of a new id, of the effects `p` picks among those that name the new
notice. -/
theorem step_countP_new {l : Limits} {s : State} {n : Id} {t : Target} {k : Kind} {tm : Time}
    (hu : Unique s) (hn : find n s.notices = none) {p : Effect → Bool}
    (hp : ∀ g, p g = true → g.id = n) :
    (step l s (.raise n t k tm)).2.countP p =
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).2.countP p +
      (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1.elim 0
        (fun z => (settle l (mid l s (.raise n t k tm)).1 z).2.countP p) := by
  have hmf := mid_new_find (l := l) (t := t) (k := k) (tm := tm) hn
  have hmid := (mid_new_mem (l := l) (t := t) (k := k) (tm := tm) hn).2
  have hmu := mid_unique l s (.raise n t k tm) hu
  have hke : ∀ w, ∀ g ∈ (settle l (mid l s (.raise n t k tm)).1 w).2, g.id = w.id :=
    fun w => (keeps_settle _ _ w).2
  rw [step_snd, List.countP_append, hmid]
  congr 1
  cases hz : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
  | none => rw [hz] at hmf; exact countP_sweepEffects_none hke hmf hp
  | some z => rw [hz] at hmf; exact countP_sweepEffects_some hmu hke hmf hp

theorem countP_escalates_start (σ : State) (y : Notice) (n : Id) :
    (startFor σ y).countP (Effect.escalates n) = 0 := by
  unfold startFor; split <;> simp [Effect.escalates]

theorem countP_escalates_one (m n : Id) (a : Nat) (kf : Time) :
    [Effect.escalate m a kf].countP (Effect.escalates n) ≤ 1 := by
  simp only [List.countP_cons, List.countP_nil]; split <;> omega

theorem countP_escalates_sendTo (l : Limits) (σ : State) (y : Notice) (n : Id) :
    (sendTo l σ y).countP (Effect.escalates n) ≤ 1 := by
  unfold sendTo; split
  · simp [Effect.escalates]
  · exact countP_escalates_one _ _ _ _

theorem countP_escalates_moveOn (l : Limits) (σ : State) (x : Notice) (n : Id) :
    (moveOn l σ x).2.countP (Effect.escalates n) ≤ 1 := by
  rcases moveOn_cases l σ x with ⟨-, he⟩ | ⟨-, -, he⟩ | ⟨-, -, -, he⟩ |
      ⟨-, -, -, he⟩ <;> rw [he]
  · simp [Effect.escalates]
  · simp [Effect.escalates]
  · simp [Effect.escalates]
  · have h1 := countP_escalates_one x.id n (x.attempts + 1) (l.floor l.keep)
    split <;> simp only [List.countP_append, List.countP_cons, List.countP_nil, Effect.escalates] at h1 ⊢ <;>
      simp at h1 ⊢ <;> omega

theorem countP_escalates_publish (l : Limits) (σ : State) (x : Notice) (n : Id) :
    (publish l σ x).2.countP (Effect.escalates n) ≤ 1 := by
  cases hc : canSend σ x
  · rw [publish_of_not hc]; exact countP_escalates_moveOn l σ x n
  · rw [publish_of_canSend hc, List.countP_append, countP_escalates_start, Nat.add_zero]
    exact countP_escalates_sendTo l σ _ n

theorem countP_escalates_settle (l : Limits) (σ : State) (x : Notice) (n : Id) :
    (settle l σ x).2.countP (Effect.escalates n) ≤ 1 := by
  cases hm : mustMove l σ x
  · rw [settle_of_stay hm]; simp
  · rw [settle_of_move hm]; exact countP_escalates_moveOn l σ x n

theorem countP_escalates_evolve (l : Limits) (s : State) (e : Event) (x : Notice) (n : Id) :
    (evolve l s e x).2.countP (Effect.escalates n) ≤ 1 := by
  rcases evolve_cases l s e x with he | ⟨o, tm, -, he⟩ | ⟨tm, -, -, he⟩ | ⟨t, tm, -, he⟩ <;> rw [he]
  · simp
  · cases o with
    | stored => simp [onResult]
    | held => simp [onResult]
    | refused _ => exact countP_escalates_moveOn l _ x n
    | failed =>
      rcases failed_cases l (clocked s e) x with ⟨-, hf⟩ | ⟨hc, -, -, hf⟩ | ⟨-, -, -, hf⟩ <;> rw [hf]
      · exact countP_escalates_moveOn l _ x n
      · rw [← publish_of_canSend (l := l) hc]; exact countP_escalates_publish l _ x n
      · simp
  · exact countP_escalates_moveOn l _ x n
  · simp

theorem escalates_of_countP {L : List Effect} {n : Id} (h : 0 < L.countP (Effect.escalates n)) :
    ∃ a kf, Effect.escalate n a kf ∈ L := by
  obtain ⟨g, hg, hpg⟩ := List.countP_pos_iff.mp h
  obtain ⟨a, kf, rfl⟩ := escalates_eq hpg
  exact ⟨a, kf, hg⟩

/-- A decision on `w` that publishes it to the controller at most once, and leaves it at the
controller or ends it where it does, followed by the settle, publishes it there at most once. -/
theorem once_core {l : Limits} {σ : State} {w : Notice} {q : Option Notice × List Effect} {n : Id}
    (hwn : w.id = n) (hq : q.2.countP (Effect.escalates n) ≤ 1) (hok : EscOk w q) :
    q.2.countP (Effect.escalates n) +
      q.1.elim 0 (fun z => (settle l σ z).2.countP (Effect.escalates n)) ≤ 1 := by
  cases hz : q.1 with
  | none => simpa using hq
  | some z =>
    simp only [Option.elim]
    rcases Nat.eq_zero_or_pos (q.2.countP (Effect.escalates n)) with h0 | hpos
    · rw [h0, Nat.zero_add]; exact countP_escalates_settle l σ z n
    · obtain ⟨a, kf, ha⟩ := escalates_of_countP hpos
      rw [← hwn] at ha
      rcases hok a kf ha with ⟨hn, -⟩ | ⟨y, hy, hyt, -⟩
      · rw [hz] at hn; cases hn
      · rw [hz] at hy; cases hy
        have h0 : (settle l σ z).2.countP (Effect.escalates n) = 0 :=
          List.countP_eq_zero.mpr (fun g hg hpg => by
            obtain ⟨b, bk, rfl⟩ := escalates_eq hpg
            exact (settle_at_controller (l := l) (σ := σ) hyt n).2 b bk hg)
        rw [h0, Nat.add_zero]; exact hq

/-- Clause 1: with one notice of each id, a step publishes a notice to the controller at most once. -/
theorem step_escalates_le_one (l : Limits) (s : State) (e : Event) (n : Id) (hu : Unique s) :
    (step l s e).2.countP (Effect.escalates n) ≤ 1 := by
  have hp : ∀ g, Effect.escalates n g = true → g.id = n ∧ ∀ t, g ≠ .start n t := by
    intro g hg
    obtain ⟨a, kf, rfl⟩ := escalates_eq hg
    exact ⟨rfl, fun t h => by cases h⟩
  cases hx : find n s.notices with
  | some x =>
    rw [step_countP_held hu hx hp]
    exact once_core (find_some hx).2 (countP_escalates_evolve l s e x n) (escOk_evolve l s e x)
  | none =>
    by_cases hr : ∃ t k tm, e = .raise n t k tm
    · obtain ⟨t, k, tm, rfl⟩ := hr
      rw [step_countP_new hu hx (fun g hg => (hp g hg).1)]
      exact once_core rfl (countP_escalates_publish _ _ _ n) (escOk_publish _ _ _)
    · have habs := step_absent (l := l) hx (fun t k tm h => hr ⟨t, k, tm, h⟩)
      have : (step l s e).2.countP (Effect.escalates n) = 0 :=
        List.countP_eq_zero.mpr (fun g hg hpg => habs.2 g hg (hp g hpg).1)
      omega

/-! ## Over a run: the next publish to the controller is a publish again -/

theorem failedAt_of {l : Limits} {evs : List Event} {m : Nat} {e : Event} {n : Id} {x : Notice}
    (h : evs[m]? = some e) (hx : heldAt step l evs m n = some x) (hf : FailedBy e x) :
    FailedAt step l evs m n := by
  unfold FailedAt; rw [h, hx]
  cases e with
  | result n' a o tm =>
    cases o with
    | failed => exact hf
    | _ => exact hf.elim
  | _ => exact hf.elim

/-- A notice that no producer raises afresh, and that is gone or at the controller after event `k`,
stays gone or at the controller. -/
theorem gone_or_controller {l : Limits} {evs : List Event} {n : Id} {k : Nat}
    (hk : heldAt step l evs (k + 1) n = none ∨
      ∃ y, heldAt step l evs (k + 1) n = some y ∧ y.target = .controller) :
    ∀ j, k + 1 ≤ j → j ≤ evs.length → (∀ i', k < i' → i' < j → ¬ RaisedFresh step l evs i' n) →
      heldAt step l evs j n = none ∨ ∃ y, heldAt step l evs j n = some y ∧ y.target = .controller := by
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
    rcases ih (by omega) (fun i' h1 h2 => hno i' h1 (by omega)) with hn | ⟨y, hy, hyt⟩
    · have hnr : ∀ t kd tm, e ≠ .raise n t kd tm := by
        intro t kd tm hr
        apply hno (k + 1 + d) (by omega) (by omega)
        unfold RaisedFresh; rw [he, hr]; exact ⟨rfl, hn⟩
      exact Or.inl (step_absent hn hnr).1
    · exact controller_stays (stateAt_unique l evs (k + 1 + d)) hy hyt

/-- Clause 2: after a publish of a notice to the controller, its next publish there comes only at
Envoy's answer that the current one failed. -/
theorem escalate_again_failed (l : Limits) (evs : List Event) (i : Nat) (n : Id) (t : Target)
    (kd : Kind) (tm : Time) (k a : Nat) (kf : Time) (k' a' : Nat) (kf' : Time)
    (_hi : evs[i]? = some (.raise n t kd tm))
    (_hn : heldAt step l evs i n = none)
    (hfresh : ∀ i', i < i' → i' ≤ k' → ¬ RaisedFresh step l evs i' n) (hik : i ≤ k) (hkk : k < k')
    (hesc : Effect.escalate n a kf ∈ effectsAt step l evs k)
    (hesc' : Effect.escalate n a' kf' ∈ effectsAt step l evs k') : FailedAt step l evs k' n := by
  have hkl : k < evs.length := by
    rcases Nat.lt_or_ge k evs.length with h | h
    · exact h
    · simp [effectsAt, List.getElem?_eq_none h] at hesc
  obtain ⟨ek, hek⟩ : ∃ e, evs[k]? = some e := ⟨_, List.getElem?_eq_getElem hkl⟩
  have hk'l : k' < evs.length := by
    rcases Nat.lt_or_ge k' evs.length with h | h
    · exact h
    · simp [effectsAt, List.getElem?_eq_none h] at hesc'
  obtain ⟨ek', hek'⟩ : ∃ e, evs[k']? = some e := ⟨_, List.getElem?_eq_getElem hk'l⟩
  rw [effectsAt_of hek] at hesc
  have hafter : heldAt step l evs (k + 1) n = none ∨
      ∃ y, heldAt step l evs (k + 1) n = some y ∧ y.target = .controller := by
    rw [heldAt_succ hek]
    rcases escalate_after (stateAt_unique l evs k) (stateAt_sentLe l evs k) hesc with ho |
        ⟨y, hy, hyt, -, -⟩
    · exact Or.inl (outage_ends (stateAt_unique l evs k) ho)
    · exact Or.inr ⟨y, hy, hyt⟩
  rcases gone_or_controller hafter k' (by omega) (Nat.le_of_lt hk'l)
      (fun i' h1 h2 => hfresh i' (by omega) (by omega)) with hgone | ⟨y, hy, hyt⟩
  · rw [effectsAt_of hek'] at hesc'
    have hnr : ∀ t kd tm, ek' ≠ .raise n t kd tm := by
      intro t kd tm hr
      apply hfresh k' (by omega) (Nat.le_refl _)
      unfold RaisedFresh; rw [hek', hr]; exact ⟨rfl, hgone⟩
    exact absurd rfl ((step_absent hgone hnr).2 _ hesc')
  · rw [effectsAt_of hek'] at hesc'
    exact failedAt_of hek' hy (escalate_at_controller (stateAt_unique l evs k') hy hyt hesc')

/-- `escalated_at_most_once`. -/
theorem escalatedAtMostOnce : EscalatedAtMostOnce step :=
  ⟨fun l s e n hu => step_escalates_le_one l s e n hu,
   fun l evs i n t kd tm k a kf k' a' kf' hi hn hfresh hik hkk hesc hesc' =>
     escalate_again_failed l evs i n t kd tm k a kf k' a' kf' hi hn hfresh hik hkk hesc hesc'⟩

end Notice
