import Cores.Notice.Track

/-!
# What each decision on one notice emits

`Dec σ x p` collects, for a decision `p` on notice `x` against state `σ`, the facts every step proof
reads: an issue or alert write is the upgrade notice's end, a publish to the controller and an outage
write are a plain notice's, a kept notice is the one it was or was just sent, a removed one is
ended where R42 puts it, and a move on from `x`'s target happens only where the target does not take
it or its keep ended.
-/

namespace Notice

/-- The facts of one decision `p` on `x` against `σ`. -/
structure Dec (σ : State) (x : Notice) (p : Option Notice × List Effect) : Prop where
  keeps : Keeps x p
  issue : (Effect.issue x.id ∈ p.2 ∨ Effect.alert x.id ∈ p.2) →
    x.kind = .upgrade ∧ p = (none, [.issue x.id, .alert x.id])
  escalate : ∀ a kf, Effect.escalate x.id a kf ∈ p.2 → x.kind = .plain
  outage : Effect.outage x.id ∈ p.2 → x.kind = .plain
  sent : ∀ y, p.1 = some y → (y.target = x.target ∧ y.attempts = x.attempts ∧ y.sent = x.sent) ∨ Sends y p.2
  ended : p.1 = none → EndEffects x p.2

theorem dec_moveOn (l : Limits) (σ : State) (x : Notice) : Dec σ x (moveOn l σ x) := by
  refine ⟨keeps_moveOn l σ x, ?_, ?_, ?_, ?_, moveOn_none⟩
  · rcases moveOn_cases l σ x with ⟨hk, he⟩ | ⟨hk, -, he⟩ | ⟨hk, -, -, he⟩ |
        ⟨hk, -, -, he⟩ <;> rw [he] <;> intro h
    · exact ⟨hk, rfl⟩
    all_goals first | (simp at h; done) | (split at h <;> simp at h)
  · intro a kf ha
    rcases moveOn_cases l σ x with ⟨hk, he⟩ | ⟨hk, -, he⟩ | ⟨hk, -, -, he⟩ |
        ⟨hk, -, -, he⟩ <;> rw [he] at ha <;> first | exact hk | simp at ha
  · intro ha
    rcases moveOn_cases l σ x with ⟨hk, he⟩ | ⟨hk, -, he⟩ | ⟨hk, -, -, he⟩ |
        ⟨hk, -, -, he⟩ <;> rw [he] at ha <;> first | exact hk | simp at ha
  · intro y hy
    obtain ⟨rfl, -, -, -, he⟩ := moveOn_some hy
    refine Or.inr ?_
    unfold Sends; rw [toController_target, he]
    exact ⟨.escalate x.id (x.attempts + 1) (l.floor l.keep),
      List.mem_append_left _ (List.mem_singleton_self _),
      by simp [Effect.escalatesAttempt, toController]⟩

theorem sendTo_not (l : Limits) (σ : State) (x : Notice) (m : Id) :
    Effect.issue m ∉ sendTo l σ x ∧ Effect.alert m ∉ sendTo l σ x ∧
      Effect.outage m ∉ sendTo l σ x := by
  unfold sendTo; split <;> simp

theorem startFor_not (σ : State) (x : Notice) (m : Id) :
    Effect.issue m ∉ startFor σ x ∧ Effect.alert m ∉ startFor σ x ∧ Effect.outage m ∉ startFor σ x ∧
      ∀ a kf, Effect.escalate m a kf ∉ startFor σ x := by
  unfold startFor; split <;> simp

theorem escalate_sendTo {l : Limits} {σ : State} {x : Notice} {m : Id} {a : Nat} {kf : Time}
    (h : Effect.escalate m a kf ∈ sendTo l σ x) : x.target = .controller := by
  unfold sendTo at h; split at h <;> simp_all

theorem plain_of_canSend_controller {σ : State} {x : Notice} (h : canSend σ x = true)
    (ht : x.target = .controller) : x.kind = .plain := by
  unfold canSend at h
  cases hk : x.kind
  · rfl
  · simp [hk, ht] at h

theorem dec_publish (l : Limits) (σ : State) (x : Notice) : Dec σ x (publish l σ x) := by
  cases h : canSend σ x
  · rw [publish_of_not h]; exact dec_moveOn l σ x
  · have hp := publish_of_canSend (l := l) h
    have hs := sendTo_not l σ (bump x) x.id
    have hf := startFor_not σ (bump x) x.id
    refine ⟨keeps_publish l σ x, ?_, ?_, ?_, ?_, ?_⟩ <;> rw [hp]
    · intro hi
      simp only [List.mem_append] at hi
      rcases hi with (hi | hi) | (hi | hi)
      · exact absurd hi hs.1
      · exact absurd hi hf.1
      · exact absurd hi hs.2.1
      · exact absurd hi hf.2.1
    · intro a kf ha
      simp only [List.mem_append] at ha
      rcases ha with ha | ha
      · exact plain_of_canSend_controller h (escalate_sendTo (x := bump x) ha)
      · exact absurd ha (hf.2.2.2 a kf)
    · intro ha
      simp only [List.mem_append] at ha
      rcases ha with ha | ha
      · exact absurd ha hs.2.2
      · exact absurd ha hf.2.2.1
    · intro y hy
      simp at hy; subst hy
      exact Or.inr (sends_sendTo l σ _ _ (fun g hg => List.mem_append_left _ hg))
    · intro hn; simp at hn

theorem dec_settle (l : Limits) (σ : State) (x : Notice) : Dec σ x (settle l σ x) := by
  cases h : mustMove l σ x
  · rw [settle_of_stay h]
    refine ⟨keeps_settle l σ x |> fun k => by rw [settle_of_stay h] at k; exact k, ?_, ?_, ?_, ?_, ?_⟩
    · intro hi; simp at hi
    · intro a kf ha; simp at ha
    · intro ha; simp at ha
    · intro y hy; simp at hy; subst hy; exact Or.inl ⟨rfl, rfl, rfl⟩
    · intro hn; simp at hn
  · rw [settle_of_move h]; exact dec_moveOn l σ x

theorem dec_onResult (l : Limits) (σ : State) (x : Notice) (o : Outcome) :
    Dec σ x (onResult l σ x o) := by
  cases o with
  | stored =>
    refine ⟨keeps_onResult l σ x .stored, ?_, ?_, ?_, ?_, ?_⟩ <;> simp [onResult]
    exact Or.inl ⟨rfl, rfl, rfl⟩
  | held =>
    refine ⟨keeps_onResult l σ x .held, ?_, ?_, ?_, ?_, ?_⟩ <;> simp [onResult]
    exact Or.inl ⟨rfl, rfl, rfl⟩
  | refused _ => exact dec_moveOn l σ x
  | failed =>
    rcases failed_cases l σ x with ⟨-, he⟩ | ⟨hc, -, -, he⟩ | ⟨-, -, -, he⟩ <;> rw [he]
    · exact dec_moveOn l σ x
    · rw [← publish_of_canSend hc]; exact dec_publish l σ x
    · refine ⟨keeps_onResult l σ x .failed |> fun k => by rw [he] at k; exact k, ?_, ?_, ?_, ?_, ?_⟩
        <;> simp
      exact Or.inl ⟨rfl, rfl, rfl⟩

theorem evolve_cases (l : Limits) (s : State) (e : Event) (x : Notice) :
    evolve l s e x = (some x, []) ∨
    (∃ o tm, e = .result x.id x.attempts o tm ∧ evolve l s e x = onResult l (clocked s e) x o) ∨
    (∃ tm, e = .expired x.id x.target tm ∧ x.awaiting = false ∧
      evolve l s e x = moveOn l (clocked s e) x) ∨
    (∃ t tm, e = .taken x.id t tm ∧ evolve l s e x = (none, [])) := by
  unfold evolve
  split
  · rename_i n a o tm
    split
    · rename_i h
      obtain ⟨rfl, rfl⟩ := h
      exact Or.inr (Or.inl ⟨o, tm, rfl, rfl⟩)
    · exact Or.inl rfl
  · rename_i n t tm
    split
    · rename_i h
      subst h
      rcases expire_cases l (clocked s (.expired x.id t tm)) x t with ⟨ht, ha, he⟩ | he
      · subst ht
        exact Or.inr (Or.inr (Or.inl ⟨tm, rfl, ha, he⟩))
      · exact Or.inl he
    · exact Or.inl rfl
  · rename_i n t tm
    split
    · rename_i h
      subst h
      exact Or.inr (Or.inr (Or.inr ⟨t, tm, rfl, rfl⟩))
    · exact Or.inl rfl
  · exact Or.inl rfl

theorem dec_evolve (l : Limits) (s : State) (e : Event) (x : Notice) (hr : ¬ ReachedBy e x) :
    Dec (clocked s e) x (evolve l s e x) := by
  rcases evolve_cases l s e x with he | ⟨o, tm, rfl, he⟩ | ⟨tm, rfl, -, he⟩ | ⟨t, tm, rfl, -⟩
  · rw [he]
    refine ⟨⟨fun y hy => by simp at hy; subst hy; simp, by simp⟩, ?_, ?_, ?_, ?_, ?_⟩ <;> simp
  · rw [he]
    exact dec_onResult l _ x o
  · rw [he]; exact dec_moveOn l _ x
  · exact absurd rfl hr

theorem evolve_reached {l : Limits} {s : State} {e : Event} {x : Notice} (hr : ReachedBy e x) :
    evolve l s e x = (none, []) := by
  unfold ReachedBy at hr
  split at hr
  · rename_i n t tm
    subst hr
    simp [evolve, takeCopy]
  · exact hr.elim

theorem EndEffects.transfer {x z : Notice} {effs effs' : List Effect} (hid : z.id = x.id)
    (hk : z.kind = x.kind) (h : EndEffects z effs) (hsub : ∀ g ∈ effs, g ∈ effs') : EndEffects x effs' := by
  rcases h with ⟨h1, h2⟩ | ⟨h1, h2, h3⟩
  · exact Or.inl ⟨hk ▸ h1, hid ▸ hsub _ h2⟩
  · exact Or.inr ⟨hk ▸ h1, hid ▸ hsub _ h2, hid ▸ hsub _ h3⟩

theorem MovesOn.mono {n : Id} {t : Target} {k : Kind} {a b : List Effect} (h : MovesOn n t k a)
    (hsub : ∀ g ∈ a, g ∈ b) : MovesOn n t k b := by
  cases k with
  | upgrade => exact ⟨hsub _ h.1, hsub _ h.2⟩
  | plain =>
    rcases h with ⟨ht, f, hf, he⟩ | h
    · exact Or.inl ⟨ht, f, hsub _ hf, he⟩
    · exact Or.inr (hsub _ h)
