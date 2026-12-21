import Cores.Notice.Spec

/-!
# The decision on one notice, and the step's frame

Each case of `moveOn`, `publish` and `settle` spelled out, what a decision keeps of its notice, the
holders each effect needs, and the step as the event's own change (`mid`) followed by the settle.
The statements' proofs (`Cores.Notice.Proofs`) rest on these.
-/

namespace Notice

/-! ## Holders -/

theorem Holder.takes_iff (h : Holder) : h.takes = true ↔ Takes h := by
  cases h with
  | mk st el live => cases st <;> cases el <;> cases live <;> decide

theorem Holder.startable_iff (h : Holder) :
    h.startable = true ↔ h.eligible = true ∧ h.state = .startable := by
  cases h with
  | mk st el live => cases st <;> cases el <;> cases live <;> decide

theorem canSend_iff (s : State) (x : Notice) : canSend s x = true ↔ MayWait s x.target x.kind := by
  cases ht : x.target <;> cases hk : x.kind <;>
    simp [canSend, ht, hk, MayWait, TakesFor, Kind.liveOnly, TakesLive, Holder.takes_iff,
      Bool.and_eq_true, beq_iff_eq]

theorem MayWait.ordinary_of_startable {s : State} {t : Target} {k : Kind}
    (h : MayWait s t k) (hs : (holderOf s t).state = .startable) : k.liveOnly = false := by
  cases t with
  | controller =>
    obtain ⟨rfl, -⟩ := h
    rfl
  | role r =>
    change TakesFor k (holderOf s (.role r)) at h
    cases hk : k.liveOnly
    · rfl
    · simp [TakesFor, hk, TakesLive, hs] at h

theorem holderOf_notices (s : State) (ns : List Notice) (t : Target) :
    holderOf { s with notices := ns } t = holderOf s t := by
  cases t <;> rfl

theorem holderOf_now (s : State) (m : Time) (t : Target) :
    holderOf { s with now := m } t = holderOf s t := by
  cases t <;> rfl

@[simp] theorem Holder.forController_startable (h : Holder) : h.forController.startable = false := by
  cases h with
  | mk st el live => cases st <;> cases el <;> cases live <;> decide

theorem Holder.takes_of_forController {h : Holder} :
    h.forController.takes = true → h.takes = true := by
  cases h with
  | mk st el live => cases st <;> cases el <;> cases live <;> decide

theorem holderOf_setHolder_self (s : State) (t : Target) (h : Holder) :
    holderOf (setHolder s t h) t = h.forTarget t := by
  cases t with
  | controller =>
    cases h with
    | mk st el live => cases st <;> rfl
  | role r => simp [setHolder, holderOf, Holder.forTarget, lookup]

theorem canSend_notices (s : State) (ns : List Notice) (x : Notice) :
    canSend { s with notices := ns } x = canSend s x := by
  simp [canSend, holderOf_notices]

/-! ## The decision of one notice -/

theorem bump_target (x : Notice) : (bump x).target = x.target := rfl

theorem sendTo_id (l : Limits) (s : State) (x : Notice) : ∀ g ∈ sendTo l s x, g.id = x.id := by
  unfold sendTo; split <;> simp [Effect.id]

theorem startFor_id (s : State) (x : Notice) : ∀ g ∈ startFor s x, g.id = x.id := by
  unfold startFor; split <;> simp [Effect.id]

theorem sends_sendTo (l : Limits) (s : State) (x : Notice) (effs : List Effect)
    (h : ∀ g ∈ sendTo l s x, g ∈ effs) : Sends x effs := by
  cases ht : x.target with
  | role r =>
    simp only [Sends, ht]
    refine ⟨.deliver x.id r x.attempts (keepLeft l s x), h _ ?_, ?_⟩
    · rw [sendTo, ht]
      exact List.Mem.head []
    · change (decide (x.id = x.id) && decide (r = r) && decide (x.attempts = x.attempts)) = true
      rw [decide_eq_true (Eq.refl x.id), decide_eq_true (Eq.refl r), decide_eq_true (Eq.refl x.attempts)]
      rfl
  | controller =>
    simp only [Sends, ht]
    refine ⟨.escalate x.id x.attempts (keepLeft l s x), h _ ?_, ?_⟩
    · rw [sendTo, ht]
      exact List.Mem.head []
    · change (decide (x.id = x.id) && decide (x.attempts = x.attempts)) = true
      rw [decide_eq_true (Eq.refl x.id), decide_eq_true (Eq.refl x.attempts)]
      rfl

/-- A move writes the notice on its issue with its alert and keeps nothing (the owner's answer of
2026-12-19). -/
theorem moveOn_eq (l : Limits) (s : State) (x : Notice) :
    moveOn l s x = (none, [.issue x.id, .alert x.id]) := rfl

theorem moveOn_id (l : Limits) (s : State) (x : Notice) : ∀ g ∈ (moveOn l s x).2, g.id = x.id := by
  simp [moveOn, Effect.id]

theorem moveOn_movesOn (l : Limits) (s : State) (x : Notice) : MovesOn x.id (moveOn l s x).2 := by
  simp [moveOn, MovesOn]

theorem moveOn_fst (l : Limits) (s : State) (x : Notice) : (moveOn l s x).1 = none := rfl

theorem moveOn_some {l : Limits} {s : State} {x y : Notice} (h : (moveOn l s x).1 = some y) :
    False := by
  simp [moveOn] at h

theorem publish_of_canSend {l : Limits} {s : State} {x : Notice} (h : canSend s x = true) :
    publish l s x = (some (bump x), sendTo l s (bump x) ++ startFor s (bump x)) := by
  simp [publish, h]

theorem publish_of_not {l : Limits} {s : State} {x : Notice} (h : canSend s x = false) :
    publish l s x = moveOn l s x := by
  simp [publish, h]

theorem mustMove_false {l : Limits} {s : State} {x : Notice} :
    mustMove l s x = false ↔
      x.awaiting = true ∨ (canSend s x = true ∧ ¬ x.sent + l.bound x.target ≤ s.now) := by
  cases h : x.awaiting <;> simp [mustMove, h]

theorem mustMove_true {l : Limits} {s : State} {x : Notice} :
    mustMove l s x = true ↔
      x.awaiting = false ∧ (canSend s x = false ∨ x.sent + l.bound x.target ≤ s.now) := by
  cases h : x.awaiting <;> simp [mustMove, h]

theorem bump_awaiting (x : Notice) : (bump x).awaiting = true := rfl

theorem answered_awaiting (x : Notice) : (answered x).awaiting = false := rfl

theorem answered_target (x : Notice) : (answered x).target = x.target := rfl

theorem canSend_answered (s : State) (x : Notice) : canSend s (answered x) = canSend s x := rfl

/-- Envoy's answer that `x`'s current publish failed: `x` moves on where it must; it is published
again, under the same keep and for the time left of it, where that keep has time left; and it waits
at its target where it has none, since no publish may ask Envoy to keep a copy past the bound
(#10368). -/
theorem failed_cases (l : Limits) (s : State) (x : Notice) :
    (mustMove l s (answered x) = true ∧ onResult l s x .failed = moveOn l s x) ∨
    (canSend s x = true ∧ ¬ x.sent + l.bound x.target ≤ s.now ∧ hasKeepLeft l s x = true ∧
      onResult l s x .failed = (some (bump x), sendTo l s (bump x) ++ startFor s (bump x))) ∨
    (canSend s x = true ∧ ¬ x.sent + l.bound x.target ≤ s.now ∧ hasKeepLeft l s x = false ∧
      onResult l s x .failed = (some (answered x), [])) := by
  cases hm : mustMove l s (answered x)
  · rcases mustMove_false.mp hm with ha | ⟨hc, hb⟩
    · simp [answered] at ha
    · cases hk : hasKeepLeft l s x
      · exact Or.inr (Or.inr ⟨hc, hb, rfl, by simp [onResult, hm, hk]⟩)
      · refine Or.inr (Or.inl ⟨hc, hb, rfl, ?_⟩)
        simp only [onResult, hm, hk, Bool.false_eq_true, ite_false, ite_true]
        exact publish_of_canSend hc
  · exact Or.inl ⟨rfl, by simp [onResult, hm]⟩

theorem settle_of_move {l : Limits} {s : State} {x : Notice} (h : mustMove l s x = true) :
    settle l s x = moveOn l s x := by
  simp [settle, h]

theorem settle_of_stay {l : Limits} {s : State} {x : Notice} (h : mustMove l s x = false) :
    settle l s x = (some x, []) := by
  simp [settle, h]

theorem canSend_bump (s : State) (x : Notice) : canSend s (bump x) = canSend s x := rfl

/-- A decision on `x` keeps only `x`, under its id, recipient, kind and creation, and its effects
name only `x`. -/
def Keeps (x : Notice) (p : Option Notice × List Effect) : Prop :=
  (∀ y, p.1 = some y → y.id = x.id ∧ y.to = x.to ∧ y.kind = x.kind ∧ y.created = x.created) ∧
  ∀ g ∈ p.2, g.id = x.id

theorem keeps_moveOn (l : Limits) (s : State) (x : Notice) : Keeps x (moveOn l s x) :=
  ⟨fun _ hy => (moveOn_some hy).elim, moveOn_id l s x⟩

theorem keeps_publish (l : Limits) (s : State) (x : Notice) : Keeps x (publish l s x) := by
  cases h : canSend s x
  · rw [publish_of_not h]; exact keeps_moveOn l s x
  · rw [publish_of_canSend h]
    refine ⟨fun y hy => ?_, fun g hg => ?_⟩
    · simp at hy; subst hy; simp [bump]
    · simp only [List.mem_append] at hg
      rcases hg with hg | hg
      · exact sendTo_id l s (bump x) g hg
      · exact startFor_id s (bump x) g hg

theorem keeps_settle (l : Limits) (s : State) (x : Notice) : Keeps x (settle l s x) := by
  cases h : mustMove l s x
  · rw [settle_of_stay h]; exact ⟨fun y hy => by simp at hy; subst hy; simp, by simp⟩
  · rw [settle_of_move h]; exact keeps_moveOn l s x

theorem keeps_onResult (l : Limits) (s : State) (x : Notice) (o : Outcome) :
    Keeps x (onResult l s x o) := by
  cases o with
  | stored => exact ⟨fun y hy => by simp [onResult] at hy; subst hy; simp [answered], by simp [onResult]⟩
  | held => exact ⟨fun y hy => by simp [onResult] at hy; subst hy; simp [answered], by simp [onResult]⟩
  | refused _ => exact keeps_moveOn l s x
  | failed =>
    rcases failed_cases l s x with ⟨-, he⟩ | ⟨hc, -, -, he⟩ | ⟨-, -, -, he⟩ <;> rw [he]
    · exact keeps_moveOn l s x
    · have := keeps_publish l s x
      rwa [publish_of_canSend hc] at this
    · exact ⟨fun y hy => by simp at hy; subst hy; simp [answered], by simp⟩

/-- A dead letter of the copy for `x`'s current target moves `x` on where it awaits no answer, and
every other dead letter leaves it as it is. -/
theorem expire_cases (l : Limits) (s : State) (x : Notice) (t : Target) :
    (x.target = t ∧ x.awaiting = false ∧ expire l s x t = moveOn l s x) ∨
      expire l s x t = (some x, []) := by
  by_cases h : x.target = t ∧ x.awaiting = false
  · exact Or.inl ⟨h.1, h.2, by simp [expire, h.1, h.2]⟩
  · exact Or.inr (by simp only [expire, h, ite_false])

theorem keeps_expire (l : Limits) (s : State) (x : Notice) (t : Target) :
    Keeps x (expire l s x t) := by
  rcases expire_cases l s x t with ⟨-, -, he⟩ | he <;> rw [he]
  · exact keeps_moveOn l s x
  · exact ⟨fun y hy => by simp at hy; subst hy; simp, by simp⟩

theorem settle_some_canSend {l : Limits} {s : State} {x y : Notice} (h : (settle l s x).1 = some y) :
    canSend s y = true ∨ y.awaiting = true := by
  cases hm : mustMove l s x
  · rw [settle_of_stay hm] at h; simp at h; subst h
    rcases mustMove_false.mp hm with ha | ⟨hc, -⟩
    · exact Or.inr ha
    · exact Or.inl hc
  · rw [settle_of_move hm] at h
    exact (moveOn_some h).elim

/-! ## The holders an effect needs -/

/-- What an effect needs of the holders it was decided against: a start, a startable eligible
holder; a delivery, a role holder that takes it; a publish to the controller, a controller that
takes it. -/
def EffOk (σ : State) : Effect → Prop
  | .start _ t => (holderOf σ t).startable = true
  | .deliver _ r _ _ => Takes (holderOf σ (.role r)) ∨ TakesLive (holderOf σ (.role r))
  | .escalate _ _ _ => σ.controller.takes = true
  | _ => True

theorem effOk_congr {σ σ' : State} (h1 : σ.holders = σ'.holders) (h2 : σ.controller = σ'.controller)
    (g : Effect) : EffOk σ g ↔ EffOk σ' g := by
  have hh : ∀ t, holderOf σ t = holderOf σ' t := by
    intro t; cases t <;> simp [holderOf, h1, h2]
  cases g <;> simp [EffOk, hh, h2]

theorem effOk_sendTo {l : Limits} {σ : State} {x : Notice} (h : canSend σ x = true) :
    ∀ g ∈ sendTo l σ x, EffOk σ g := by
  have hw := (canSend_iff σ x).mp h
  unfold sendTo
  split
  · rename_i r ht
    intro g hg
    simp only [List.mem_singleton] at hg
    subst g
    rw [ht] at hw
    change TakesFor x.kind (holderOf σ (.role r)) at hw
    unfold TakesFor at hw
    split at hw
    · exact Or.inr hw
    · exact Or.inl hw
  · rename_i ht
    intro g hg
    simp only [List.mem_singleton] at hg
    subst g
    rw [ht] at hw
    exact Holder.takes_of_forController ((Holder.takes_iff _).mpr hw.2)

theorem effOk_startFor (σ : State) (x : Notice) : ∀ g ∈ startFor σ x, EffOk σ g := by
  intro g hg
  unfold startFor at hg
  split at hg
  · rename_i hs
    simp only [Bool.and_eq_true] at hs
    simp only [List.mem_singleton] at hg
    subst g
    exact hs.1
  · simp at hg

theorem effOk_moveOn (l : Limits) (σ : State) (x : Notice) : ∀ g ∈ (moveOn l σ x).2, EffOk σ g := by
  simp [moveOn, EffOk]

theorem effOk_publish (l : Limits) (σ : State) (x : Notice) : ∀ g ∈ (publish l σ x).2, EffOk σ g := by
  cases h : canSend σ x
  · rw [publish_of_not h]; exact effOk_moveOn l σ x
  · rw [publish_of_canSend h]
    intro g hg
    simp only [List.mem_append] at hg
    rcases hg with hg | hg
    · exact effOk_sendTo (by rw [canSend_bump]; exact h) g hg
    · exact effOk_startFor σ _ g hg

theorem effOk_settle (l : Limits) (σ : State) (x : Notice) : ∀ g ∈ (settle l σ x).2, EffOk σ g := by
  cases h : mustMove l σ x
  · rw [settle_of_stay h]; simp
  · rw [settle_of_move h]; exact effOk_moveOn l σ x

theorem effOk_onResult (l : Limits) (σ : State) (x : Notice) (o : Outcome) :
    ∀ g ∈ (onResult l σ x o).2, EffOk σ g := by
  cases o with
  | stored => simp [onResult]
  | held => simp [onResult]
  | refused _ => exact effOk_moveOn l σ x
  | failed =>
    rcases failed_cases l σ x with ⟨-, he⟩ | ⟨hc, -, -, he⟩ | ⟨-, -, -, he⟩ <;> rw [he]
    · exact effOk_moveOn l σ x
    · have := effOk_publish l σ x
      rwa [publish_of_canSend hc] at this
    · simp

theorem effOk_expire (l : Limits) (σ : State) (x : Notice) (t : Target) :
    ∀ g ∈ (expire l σ x t).2, EffOk σ g := by
  rcases expire_cases l σ x t with ⟨-, -, he⟩ | he <;> rw [he]
  · exact effOk_moveOn l σ x
  · simp

/-! ## The step's frame -/

/-- The event's own change, on the clocked state, before the settle. -/
def mid (l : Limits) (s : State) (e : Event) : State × List Effect :=
  Rules.model.apply l (clocked s e) e

theorem step_fst (l : Limits) (s : State) (e : Event) :
    (step l s e).1 = { (mid l s e).1 with
      notices := sweepNotices (settle l (mid l s e).1) (mid l s e).1.notices } := rfl

theorem step_snd (l : Limits) (s : State) (e : Event) :
    (step l s e).2 = (mid l s e).2 ++ sweepEffects (settle l (mid l s e).1) (mid l s e).1.notices := rfl

theorem mem_sweepNotices {f : Notice → Option Notice × List Effect} {xs : List Notice} {y : Notice} :
    y ∈ sweepNotices f xs ↔ ∃ x ∈ xs, (f x).1 = some y := by
  simp [sweepNotices]

theorem mem_sweepEffects {f : Notice → Option Notice × List Effect} {xs : List Notice} {g : Effect} :
    g ∈ sweepEffects f xs ↔ ∃ x ∈ xs, g ∈ (f x).2 := by
  simp [sweepEffects]

theorem find_clocked (n : Id) (s : State) (e : Event) :
    find n (clocked s e).notices = find n s.notices := rfl

theorem update_absent {n : Id} {o : Option Notice} {xs : List Notice} (hf : find n xs = none) :
    update n o xs = xs := by
  induction xs with
  | nil => rfl
  | cons x xs ih =>
    by_cases h : x.id = n
    · simp [find, h] at hf
    · simp only [find, if_neg h] at hf
      simp [update, h, ih hf]

/-- The event's own change, case by case. -/
theorem mid_cases (l : Limits) (s : State) (e : Event) :
    (∃ n t k tm, e = .raise n t k tm ∧ find n s.notices = none ∧
      mid l s e = ({ clocked s e with notices :=
          s.notices ++ (publish l (clocked s e) (fresh (clocked s e) n t k)).1.toList },
        (publish l (clocked s e) (fresh (clocked s e) n t k)).2)) ∨
    (∃ n a o tm x, e = .result n a o tm ∧ find n s.notices = some x ∧ x.attempts = a ∧
      mid l s e = ({ clocked s e with notices := update n (onResult l (clocked s e) x o).1 s.notices },
        (onResult l (clocked s e) x o).2)) ∨
    (∃ n t tm x, e = .expired n t tm ∧ find n s.notices = some x ∧
      mid l s e = ({ clocked s e with notices := update n (expire l (clocked s e) x t).1 s.notices },
        (expire l (clocked s e) x t).2)) ∨
    (∃ n x, e.silentEndID = some n ∧ find n s.notices = some x ∧
      mid l s e = ({ clocked s e with notices := update n none s.notices }, [])) ∨
    (∃ t h tm, e = .holder t h tm ∧
      mid l s e = (setHolder (clocked s e) t h, holderStarts s.notices t h)) ∨
    ((∀ t h tm, e ≠ .holder t h tm) ∧ mid l s e = (clocked s e, [])) := by
  cases e with
  | raise n t k tm =>
    cases hf : find n s.notices with
    | none =>
      exact Or.inl ⟨n, t, k, tm, rfl, hf, by simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩⟩
    | some x =>
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨by simp,
        by simp [mid, Rules.apply, find_clocked, hf]⟩))))
  | result n a o tm =>
    cases hf : find n s.notices with
    | none =>
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨by simp,
        by simp [mid, Rules.apply, find_clocked, hf]⟩))))
    | some x =>
      by_cases ha : x.attempts = a
      · exact Or.inr (Or.inl ⟨n, a, o, tm, x, rfl, hf, ha,
          by simp [mid, Rules.apply, find_clocked, hf, ha]; exact ⟨rfl, rfl⟩⟩)
      · exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨by simp,
          by simp [mid, Rules.apply, find_clocked, hf, ha]⟩))))
  | expired n t tm =>
    cases hf : find n s.notices with
    | none =>
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨by simp,
        by simp [mid, Rules.apply, find_clocked, hf]⟩))))
    | some x =>
      exact Or.inr (Or.inr (Or.inl ⟨n, t, tm, x, rfl, hf,
        by simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩⟩))
  | taken n t tm =>
    cases hf : find n s.notices with
    | none =>
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨by simp,
        by simp [mid, Rules.apply, find_clocked, hf]⟩))))
    | some x =>
      exact Or.inr (Or.inr (Or.inr (Or.inl ⟨n, x, rfl, hf,
        by simp [mid, Rules.apply, find_clocked, hf]; exact ⟨rfl, rfl⟩⟩)))
  | withdrawUnsent n tm =>
    cases hf : find n s.notices with
    | none =>
      exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨by simp,
        by simp only [mid, Rules.apply, clocked, update_absent hf] <;> rfl⟩))))
    | some x => exact Or.inr (Or.inr (Or.inr (Or.inl ⟨n, x, rfl, hf, rfl⟩)))
  | holder t h tm => exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inl ⟨t, h, tm, rfl, rfl⟩))))
  | tick tm => exact Or.inr (Or.inr (Or.inr (Or.inr (Or.inr ⟨by simp, rfl⟩))))

end Notice
