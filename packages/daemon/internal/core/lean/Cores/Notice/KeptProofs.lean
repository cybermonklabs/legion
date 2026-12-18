import Cores.Notice.RunProofs

/-!
# `kept_within_bound`: no copy Envoy keeps outlives the notice's bound at its target

A delivery comes only from `sendTo` of a notice at a role: the publish at a raise, or the republish
after a failed answer. A move on from a role publishes to the controller (`moveOn`'s
`toController`), so the settle writes no delivery. Each delivery asks for `keepLeft`, the time left
from the notice's first publish at that role (`sent + keep - now`), and both publishes happen while
that time is left: the raise's publish has `sent = now`, and the republish is guarded by
`hasKeepLeft`. So the clock plus the keep asked for is the first publish plus Envoy's keep.
-/

namespace Notice

/-- The clock plus the keep asked for is the first publish plus Envoy's keep, while that keep has
not run out. -/
theorem keepLeft_add (l : Limits) (σ : State) (y : Notice) (h : σ.now ≤ y.sent + l.keep) :
    σ.now + keepLeft l σ y = y.sent + l.keep := by
  unfold keepLeft
  exact Nat.add_sub_cancel' h

theorem deliver_of_sendTo {l : Limits} {σ : State} {y : Notice} {n : Id} {r : Role} {a : Nat}
    {kf : Time} (h : Effect.deliver n r a kf ∈ sendTo l σ y) :
    y.target = .role r ∧ y.id = n ∧ kf = keepLeft l σ y := by
  unfold sendTo at h
  split at h <;> rename_i q heq <;> simp at h
  obtain ⟨rfl, rfl, -, rfl⟩ := h
  exact ⟨heq, rfl, rfl⟩

theorem deliver_not_startFor {σ : State} {y : Notice} {n : Id} {r : Role} {a : Nat} {kf : Time} :
    Effect.deliver n r a kf ∉ startFor σ y := by
  unfold startFor; split <;> simp

theorem deliver_not_moveOn {l : Limits} {σ : State} {x : Notice} {n : Id} {r : Role} {a : Nat}
    {kf : Time} : Effect.deliver n r a kf ∉ (moveOn l σ x).2 := by
  rcases moveOn_cases l σ x with ⟨-, he⟩ | ⟨-, -, he⟩ | ⟨-, -, -, he⟩ | ⟨-, -, -, he⟩ <;> rw [he]
  · simp
  · simp
  · simp
  · split <;> simp

theorem deliver_not_settle {l : Limits} {σ : State} {z : Notice} {n : Id} {r : Role} {a : Nat}
    {kf : Time} : Effect.deliver n r a kf ∉ (settle l σ z).2 := by
  cases hm : mustMove l σ z
  · rw [settle_of_stay hm]; simp
  · rw [settle_of_move hm]; exact deliver_not_moveOn

/-- A delivery in a publish's effects: the publish keeps the notice, at that role and under its own
keep, and asks for the time left of it. -/
theorem deliver_of_publish {l : Limits} {σ : State} {x : Notice} {n : Id} {r : Role} {a : Nat}
    {kf : Time} (h : Effect.deliver n r a kf ∈ (publish l σ x).2) :
    (publish l σ x).1 = some (bump x) ∧ x.target = .role r ∧ kf = keepLeft l σ (bump x) := by
  cases hc : canSend σ x
  · rw [publish_of_not hc] at h; exact absurd h deliver_not_moveOn
  · rw [publish_of_canSend hc] at h ⊢
    rcases List.mem_append.mp h with h | h
    · obtain ⟨ht, -, hk⟩ := deliver_of_sendTo h
      exact ⟨rfl, ht, hk⟩
    · exact absurd h deliver_not_startFor

/-- Clause 1 of `kept_within_bound`: per step. -/
theorem step_kept_within (l : Limits) (s : State) (e : Event) (n : Id) (r : Role) (a : Nat)
    (kf : Time) (hu : Unique s) (hg : Effect.deliver n r a kf ∈ (step l s e).2) :
    ∃ y, find n (step l s e).1.notices = some y ∧ y.target = .role r ∧
      max s.now e.time + kf ≤ y.sent + l.keep := by
  have hgn : (Effect.deliver n r a kf).id = n := rfl
  have hgs : ∀ t, Effect.deliver n r a kf ≠ .start n t := by intro t h; cases h
  cases hx : find n s.notices with
  | some x =>
    obtain ⟨hr, hsrc⟩ := named_held (l := l) (e := e) hu hx hg hgn hgs
    obtain ⟨hf, -, -, -⟩ := step_held (l := l) (e := e) hu hx
    rcases hsrc with hev | ⟨z, hz, hst⟩
    · rcases evolve_cases l s e x with he | ⟨o, tm, rfl, he⟩ | ⟨tm, rfl, -, he⟩ |
          ⟨t, tm, rfl, he⟩ <;> rw [he] at hev hf
      · simp at hev
      · cases o with
        | stored => simp [onResult] at hev
        | held => simp [onResult] at hev
        | refused w => exact absurd hev deliver_not_moveOn
        | failed =>
          rcases failed_cases l (clocked s (.result x.id x.attempts .failed tm)) x with ⟨-, hfl⟩ |
              ⟨-, -, hkl, hfl⟩ | ⟨-, -, -, hfl⟩ <;> rw [hfl] at hev hf
          · exact absurd hev deliver_not_moveOn
          · rcases List.mem_append.mp hev with hev | hev
            · obtain ⟨ht, -, rfl⟩ := deliver_of_sendTo hev
              have hstay : settle l (mid l s (.result x.id x.attempts .failed tm)).1 (bump x) =
                  (some (bump x), []) := settle_of_stay (by simp [mustMove, bump_awaiting])
              refine ⟨bump x, by rw [hf]; simp [hstay], ht, ?_⟩
              have hlt : (clocked s (.result x.id x.attempts .failed tm)).now < x.sent + l.keep := by
                simpa [hasKeepLeft] using hkl
              exact Nat.le_of_eq (keepLeft_add l (clocked s (.result x.id x.attempts .failed tm))
                (bump x) (Nat.le_of_lt hlt))
            · exact absurd hev deliver_not_startFor
          · simp at hev
      · exact absurd hev deliver_not_moveOn
      · simp at hev
    · exact absurd hst deliver_not_settle
  | none =>
    by_cases hre : ∃ t k tm, e = .raise n t k tm
    · obtain ⟨t, k, tm, rfl⟩ := hre
      obtain ⟨hf, -, -, -⟩ := step_new (l := l) (t := t) (k := k) (tm := tm) hu hx
      rcases named_new (l := l) hu hx hg hgn with hp | ⟨z, hz, hst⟩
      · obtain ⟨hsome, ht, rfl⟩ := deliver_of_publish hp
        have hstay : settle l (mid l s (.raise n t k tm)).1
            (bump (fresh (clocked s (.raise n t k tm)) n t k)) =
              (some (bump (fresh (clocked s (.raise n t k tm)) n t k)), []) :=
          settle_of_stay (by simp [mustMove, bump_awaiting])
        refine ⟨bump (fresh (clocked s (.raise n t k tm)) n t k), by rw [hf, hsome]; simp [hstay],
          by rw [← ht]; rfl, ?_⟩
        exact Nat.le_of_eq (keepLeft_add l (clocked s (.raise n t k tm))
          (bump (fresh (clocked s (.raise n t k tm)) n t k)) (Nat.le_add_right _ _))
      · exact absurd hst deliver_not_settle
    · have habs := step_absent (l := l) hx (fun t k tm h => hre ⟨t, k, tm, h⟩)
      exact absurd rfl (habs.2 _ hg)

/-- `kept_within_bound`. -/
theorem keptWithinBound : KeptWithinBound step := by
  refine ⟨fun l s e n r a kf hu hg => step_kept_within l s e n r a kf hu hg, ?_⟩
  intro l evs k n r a kf ek hm hg hk
  rw [effectsAt_of hk] at hg
  obtain ⟨y, hy, ht, hb⟩ := step_kept_within l (stateAt step l evs k) ek n r a kf
    (stateAt_unique l evs k) hg
  rw [clock_eq hm hk] at hb
  refine ⟨y, by rw [heldAt_succ hk]; exact hy, ht, ?_, hb⟩
  have hsl := step_sentLe l (stateAt step l evs k) ek (stateAt_sentLe l evs k) y (find_some hy).1
  rw [step_now, clock_eq hm hk] at hsl
  exact hsl

end Notice
