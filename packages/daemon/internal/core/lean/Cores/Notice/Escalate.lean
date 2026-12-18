import Cores.Notice.StepTrack

/-!
# A publish to the controller starts the controller's keep, and no keep starts in the future
-/

namespace Notice

/-- A plain notice at the controller stays in the settle or goes into the outage item. -/
theorem settle_controller {l : Limits} {σ : State} {y : Notice} (ht : y.target = .controller)
    (hk : y.kind = .plain) :
    settle l σ y = (some y, []) ∨ settle l σ y = (none, [.outage y.id]) := by
  cases hm : mustMove l σ y
  · exact Or.inl (settle_of_stay hm)
  · exact Or.inr (by rw [settle_of_move hm, moveOn_plain_controller hk ht])

/-! ## Keeps start now or stay -/

theorem sent_moveOn {l : Limits} {σ : State} {x y : Notice} (h : (moveOn l σ x).1 = some y) :
    y.sent = σ.now := by
  obtain ⟨rfl, -⟩ := moveOn_some h; rfl

theorem sent_publish {l : Limits} {σ : State} {x y : Notice} (h : (publish l σ x).1 = some y) :
    y.sent = x.sent ∨ y.sent = σ.now := by
  cases hc : canSend σ x
  · rw [publish_of_not hc] at h; exact Or.inr (sent_moveOn h)
  · rw [publish_of_canSend hc] at h; simp at h; subst h; exact Or.inl rfl

theorem sent_settle {l : Limits} {σ : State} {x y : Notice} (h : (settle l σ x).1 = some y) :
    y.sent = x.sent ∨ y.sent = σ.now := by
  cases hm : mustMove l σ x
  · rw [settle_of_stay hm] at h; simp at h; subst h; exact Or.inl rfl
  · rw [settle_of_move hm] at h; exact Or.inr (sent_moveOn h)

theorem sent_onResult {l : Limits} {σ : State} {x y : Notice} {o : Outcome}
    (h : (onResult l σ x o).1 = some y) : y.sent = x.sent ∨ y.sent = σ.now := by
  cases o with
  | reached => simp [onResult] at h
  | held => simp [onResult] at h; subst h; exact Or.inl rfl
  | refused _ => exact Or.inr (sent_moveOn h)
  | failed => exact sent_publish h

theorem sent_expire {l : Limits} {σ : State} {x y : Notice} (h : (expire l σ x).1 = some y) :
    y.sent = x.sent ∨ y.sent = σ.now := by
  rcases expire_cases l σ x with ⟨-, he⟩ | ⟨-, he⟩ <;> rw [he] at h
  · exact Or.inr (sent_moveOn h)
  · simp at h; subst h; exact Or.inl rfl

/-- No held notice's keep starts after the clock. -/
def SentLe (s : State) : Prop := ∀ x ∈ s.notices, x.sent ≤ s.now

theorem mid_sentLe (l : Limits) (s : State) (e : Event) (h : SentLe s) :
    ∀ z ∈ (mid l s e).1.notices, z.sent ≤ max s.now e.time := by
  have hs : ∀ x ∈ s.notices, x.sent ≤ max s.now e.time :=
    fun x hx => Nat.le_trans (h x hx) (Nat.le_max_left _ _)
  rcases mid_cases l s e with ⟨n, t, k, tm, rfl, -, hm⟩ | ⟨n, a, o, tm, x, rfl, hf, -, hm⟩ |
      ⟨n, tm, x, rfl, hf, hm⟩ | ⟨t, h', tm, rfl, hm⟩ | ⟨-, hm⟩ <;> rw [hm] <;> intro z hz
  · rcases List.mem_append.mp hz with hz | hz
    · exact hs z hz
    · have hz' := Option.mem_toList.mp hz
      rcases sent_publish hz' with h1 | h1 <;> rw [h1] <;> exact Nat.le_refl _
  · rcases mem_update hz with hz | hz
    · exact hs z hz
    · rcases sent_onResult hz with h1 | h1
      · rw [h1]; exact hs x (find_some hf).1
      · rw [h1]; exact Nat.le_refl _
  · rcases mem_update hz with hz | hz
    · exact hs z hz
    · rcases sent_expire hz with h1 | h1
      · rw [h1]; exact hs x (find_some hf).1
      · rw [h1]; exact Nat.le_refl _
  · have hz' : z ∈ (setHolder (clocked s _) t h').notices := hz
    rw [setHolder_notices] at hz'
    exact hs z hz'
  · exact hs z hz

theorem step_sentLe (l : Limits) (s : State) (e : Event) (h : SentLe s) : SentLe (step l s e).1 := by
  intro y hy
  have hy' : y ∈ sweepNotices (settle l (mid l s e).1) (mid l s e).1.notices := hy
  obtain ⟨z, hz, hzy⟩ := mem_sweepNotices.mp hy'
  show y.sent ≤ (mid l s e).1.now
  rw [mid_now]
  rcases sent_settle hzy with h1 | h1
  · rw [h1]; exact mid_sentLe l s e h z hz
  · rw [h1, mid_now]; exact Nat.le_refl _

theorem runOf_sentLe (l : Limits) (s : State) (evs : List Event) (h : SentLe s) :
    SentLe (runOf step l s evs) := by
  induction evs generalizing s with
  | nil => exact h
  | cons e es ih => exact ih _ (step_sentLe l s e h)

/-! ## What a publish to the controller leaves -/

/-- A decision that publishes `x` to the controller leaves it there, plain, or ends it into the
outage item. -/
def EscOk (x : Notice) (p : Option Notice × List Effect) : Prop :=
  ∀ a, Effect.escalate x.id a ∈ p.2 →
    (p.1 = none ∧ Effect.outage x.id ∈ p.2) ∨ ∃ y, p.1 = some y ∧ y.target = .controller ∧ y.kind = .plain

theorem escOk_moveOn (l : Limits) (σ : State) (x : Notice) : EscOk x (moveOn l σ x) := by
  intro a ha
  rcases moveOn_cases l σ x with ⟨-, he⟩ | ⟨-, -, he⟩ | ⟨-, -, -, he⟩ | ⟨-, -, -, -, he⟩ |
      ⟨hk, -, -, -, he⟩ <;> rw [he] at ha ⊢
  · simp at ha
  · simp at ha
  · simp at ha
  · exact Or.inl ⟨rfl, by simp⟩
  · exact Or.inr ⟨_, rfl, toController_target _ _, by simpa [toController] using hk⟩

theorem escOk_publish (l : Limits) (σ : State) (x : Notice) : EscOk x (publish l σ x) := by
  cases hc : canSend σ x
  · rw [publish_of_not hc]; exact escOk_moveOn l σ x
  · rw [publish_of_canSend hc]
    intro a ha
    rcases List.mem_append.mp ha with ha | ha
    · have ht := escalate_sendTo (x := bump x) ha
      exact Or.inr ⟨bump x, rfl, ht, plain_of_canSend_controller hc ht⟩
    · exact absurd ha ((startFor_not σ _ _).2.2.2 a)

theorem escOk_settle (l : Limits) (σ : State) (x : Notice) : EscOk x (settle l σ x) := by
  cases hm : mustMove l σ x
  · rw [settle_of_stay hm]; intro a ha; simp at ha
  · rw [settle_of_move hm]; exact escOk_moveOn l σ x

theorem escOk_evolve (l : Limits) (s : State) (e : Event) (x : Notice) : EscOk x (evolve l s e x) := by
  rcases evolve_cases l s e x with he | ⟨o, tm, -, he⟩ | ⟨tm, -, -, he⟩ <;> rw [he]
  · intro a ha; simp at ha
  · cases o with
    | reached => intro a ha; simp [onResult] at ha
    | held => intro a ha; simp [onResult] at ha
    | refused _ => exact escOk_moveOn _ _ x
    | failed => exact escOk_publish _ _ x
  · exact escOk_moveOn _ _ x

/-- A publish to the controller leaves the notice held there, plain, under a keep that started at or
before the step's time, or writes it into the outage item in the same step. -/
theorem escalate_after {l : Limits} {s : State} {e : Event} {n : Id} {a : Nat} (hu : Unique s)
    (hle : SentLe s) (h : Effect.escalate n a ∈ (step l s e).2) :
    Effect.outage n ∈ (step l s e).2 ∨
      ∃ y, find n (step l s e).1.notices = some y ∧ y.target = .controller ∧ y.kind = .plain ∧
        y.sent ≤ max s.now e.time := by
  have hs : ∀ t, Effect.escalate n a ≠ .start n t := by intro t h; cases h
  have hpost := step_sentLe l s e hle
  have hpn := step_now l s e
  -- `y` held after the step: its keep started by the step's time
  have held : ∀ y, find n (step l s e).1.notices = some y → y.target = .controller →
      y.kind = .plain → ∃ y', find n (step l s e).1.notices = some y' ∧ y'.target = .controller ∧
        y'.kind = .plain ∧ y'.sent ≤ max s.now e.time := fun y hy ht hk =>
    ⟨y, hy, ht, hk, by rw [← hpn]; exact hpost y (find_some hy).1⟩
  -- the decision `q` on the notice publishes it to the controller; the settle follows
  have core : ∀ (w : Notice) (q : Option Notice × List Effect), w.id = n → Keeps w q → EscOk w q →
      Effect.escalate n a ∈ q.2 → (∀ g ∈ q.2, g ∈ (step l s e).2) →
      find n (step l s e).1.notices = q.1.bind (fun z => (settle l (mid l s e).1 z).1) →
      (∀ z, q.1 = some z → ∀ g ∈ (settle l (mid l s e).1 z).2, g ∈ (step l s e).2) →
      Effect.outage n ∈ (step l s e).2 ∨
        ∃ y, find n (step l s e).1.notices = some y ∧ y.target = .controller ∧ y.kind = .plain ∧
          y.sent ≤ max s.now e.time := by
    intro w q hwn hkq hok hq hsubq hf hsubz
    rw [← hwn] at hq
    rcases hok a hq with ⟨-, ho⟩ | ⟨y, hy, hyt, hyk⟩
    · exact Or.inl (hwn ▸ hsubq _ ho)
    · have hyn : y.id = n := (hkq.1 y hy).1.trans hwn
      rw [hy] at hf
      rcases settle_controller (l := l) (σ := (mid l s e).1) hyt hyk with hst | hst
      · exact Or.inr (held y (by rw [hf]; simp [hst]) hyt hyk)
      · exact Or.inl (hsubz y hy _ (by rw [hst, hyn]; simp))
  -- the settle itself publishes to the controller
  have viaSettle : ∀ z, z.id = n → Effect.escalate n a ∈ (settle l (mid l s e).1 z).2 →
      (∀ g ∈ (settle l (mid l s e).1 z).2, g ∈ (step l s e).2) →
      ((settle l (mid l s e).1 z).1 = none ∨ find n (step l s e).1.notices = (settle l (mid l s e).1 z).1) →
      Effect.outage n ∈ (step l s e).2 ∨
        ∃ y, find n (step l s e).1.notices = some y ∧ y.target = .controller ∧ y.kind = .plain ∧
          y.sent ≤ max s.now e.time := by
    intro z hzn h' hsub hf
    rw [← hzn] at h'
    rcases escOk_settle l (mid l s e).1 z a h' with ⟨-, ho⟩ | ⟨y, hy, hyt, hyk⟩
    · exact Or.inl (hzn ▸ hsub _ ho)
    · rcases hf with hf | hf
      · rw [hy] at hf; cases hf
      · exact Or.inr (held y (by rw [hf, hy]) hyt hyk)
  cases hx : find n s.notices with
  | some x =>
    have hxn := (find_some hx).2
    obtain ⟨hf, hev, hset, -⟩ := step_held (l := l) (e := e) hu hx
    obtain ⟨-, hsrc⟩ := named_held (l := l) (e := e) hu hx h rfl hs
    rcases hsrc with h' | ⟨z, hz, h'⟩
    · exact core x _ hxn (keeps_evolve l s e x) (escOk_evolve l s e x) h' hev hf hset
    · have hzn : z.id = n := ((keeps_evolve l s e x).1 z hz).1.trans hxn
      exact viaSettle z hzn h' (hset z hz) (Or.inr (by rw [hf, hz]; rfl))
  | none =>
    by_cases hr : ∃ t k tm, e = .raise n t k tm
    · obtain ⟨t, k, tm, rfl⟩ := hr
      obtain ⟨hf, hp, hset, -⟩ := step_new (l := l) (t := t) (k := k) (tm := tm) hu hx
      rcases named_new (l := l) hu hx h rfl with h' | ⟨z, hz, h'⟩
      · exact core _ _ rfl (keeps_publish _ _ _) (escOk_publish _ _ _) h' hp hf hset
      · have hzn : z.id = n := ((keeps_publish _ _ _).1 z hz).1
        exact viaSettle z hzn h' (hset z hz) (Or.inr (by rw [hf, hz]; rfl))
    · exact absurd rfl ((step_absent hx (fun t k tm h => hr ⟨t, k, tm, h⟩)).2 _ h)

/-! ## The first publish to the controller, from the recipient -/

/-- A decision on a notice at its recipient that publishes it to the controller is a move on: it
leaves it at the controller under a keep that starts at the decision's clock, or that keep is 0. -/
def RoleEscOk (l : Limits) (σ : State) (x : Notice) (p : Option Notice × List Effect) : Prop :=
  ∀ a, Effect.escalate x.id a ∈ p.2 →
    (p.1 = none ∧ σ.now + l.keep ≤ σ.now) ∨
      (p.1 = some (toController σ x) ∧ x.kind = .plain ∧ σ.controller.takes = true)

theorem roleEscOk_moveOn (l : Limits) (σ : State) (x : Notice) : RoleEscOk l σ x (moveOn l σ x) := by
  intro a ha
  rcases moveOn_cases l σ x with ⟨-, he⟩ | ⟨-, -, he⟩ | ⟨-, -, -, he⟩ | ⟨-, -, -, hz, he⟩ |
      ⟨hk, -, hc, -, he⟩ <;> rw [he] at ha ⊢
  · simp at ha
  · simp at ha
  · simp at ha
  · exact Or.inl ⟨rfl, hz⟩
  · exact Or.inr ⟨rfl, hk, hc⟩

theorem roleEscOk_publish (l : Limits) (σ : State) (x : Notice) (ht : x.target ≠ .controller) :
    RoleEscOk l σ x (publish l σ x) := by
  cases hc : canSend σ x
  · rw [publish_of_not hc]; exact roleEscOk_moveOn l σ x
  · rw [publish_of_canSend hc]
    intro a ha
    rcases List.mem_append.mp ha with ha | ha
    · exact absurd (escalate_sendTo (x := bump x) ha) ht
    · exact absurd ha ((startFor_not σ _ _).2.2.2 a)

theorem roleEscOk_settle (l : Limits) (σ : State) (x : Notice) : RoleEscOk l σ x (settle l σ x) := by
  cases hm : mustMove l σ x
  · rw [settle_of_stay hm]; intro a ha; simp at ha
  · rw [settle_of_move hm]; exact roleEscOk_moveOn l σ x

theorem keep_zero {a k : Nat} (h : a + k ≤ a) : k = 0 := by omega

/-- The settle, in `mid`, of a notice a decision put at the controller under the decision's clock. -/
theorem settle_after_toController {l : Limits} {s : State} {e : Event} {w : Notice}
    (hne : ∀ t h tm, e ≠ .holder t h tm) (hk : w.kind = .plain)
    (hc : (clocked s e).controller.takes = true) :
    settle l (mid l s e).1 (toController (clocked s e) w) = (some (toController (clocked s e) w), []) ∨
      ((settle l (mid l s e).1 (toController (clocked s e) w)).1 = none ∧ l.keep = 0) := by
  have hcs : canSend (mid l s e).1 (toController (clocked s e) w) = true := by
    rw [← canSend_clocked_mid hne]; exact canSend_toController hk hc
  cases hm : mustMove l (mid l s e).1 (toController (clocked s e) w)
  · exact Or.inl (settle_of_stay hm)
  · refine Or.inr ⟨?_, ?_⟩
    · rw [settle_of_move hm, moveOn_plain_controller (by simpa [toController] using hk)
        (toController_target _ _)]
    · have hn : (mid l s e).1.now = (clocked s e).now := mid_now l s e
      have hsent : (toController (clocked s e) w).sent = (clocked s e).now := rfl
      unfold mustMove at hm
      rw [hcs, hsent, hn, toController_target] at hm
      simp only [Limits.bound, Bool.not_true, Bool.false_or] at hm
      exact keep_zero (of_decide_eq_true hm)

/-- The first publish to the controller of a notice held at its recipient: the notice is held at the
controller under a keep that starts at the step's time, or the keep is 0 and the notice ends. -/
theorem role_escalate {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice} {a : Nat}
    (hu : Unique s) (hx : find n s.notices = some x) (ht : x.target ≠ .controller)
    (h : Effect.escalate n a ∈ (step l s e).2) :
    (∃ y, find n (step l s e).1.notices = some y ∧ y.target = .controller ∧ y.kind = .plain ∧
      y.sent = max s.now e.time) ∨ (find n (step l s e).1.notices = none ∧ l.keep = 0) := by
  have hs : ∀ t, Effect.escalate n a ≠ .start n t := by intro t h; cases h
  have hxn := (find_some hx).2
  obtain ⟨hf, -, -, -⟩ := step_held (l := l) (e := e) hu hx
  obtain ⟨hr, hsrc⟩ := named_held (l := l) (e := e) hu hx h rfl hs
  have hmn := mid_now l s e
  -- the settle, in `mid`, of a notice at `x`'s target
  have atRole : ∀ z, (evolve l s e x).1 = some z → z.target ≠ .controller → z.id = n →
      Effect.escalate n a ∈ (settle l (mid l s e).1 z).2 →
      (∃ y, find n (step l s e).1.notices = some y ∧ y.target = .controller ∧ y.kind = .plain ∧
        y.sent = max s.now e.time) ∨ (find n (step l s e).1.notices = none ∧ l.keep = 0) := by
    intro z hz _ hzn h'
    rw [← hzn] at h'
    rcases roleEscOk_settle l (mid l s e).1 z a h' with ⟨hn, hk⟩ | ⟨hsome, hk, -⟩
    · exact Or.inr ⟨by rw [hf, hz]; exact hn, keep_zero hk⟩
    · exact Or.inl ⟨_, by rw [hf, hz]; exact hsome, toController_target _ _,
        by simpa [toController] using hk, by show (mid l s e).1.now = _; exact hmn⟩
  have viaMove : (∀ t h tm, e ≠ .holder t h tm) → evolve l s e x = moveOn l (clocked s e) x →
      (∃ y, find n (step l s e).1.notices = some y ∧ y.target = .controller ∧ y.kind = .plain ∧
        y.sent = max s.now e.time) ∨ (find n (step l s e).1.notices = none ∧ l.keep = 0) := by
    intro hne he
    rcases hsrc with h' | ⟨z, hz, h'⟩
    · rw [he, ← hxn] at h'
      rcases roleEscOk_moveOn l (clocked s e) x a h' with ⟨hn, hk⟩ | ⟨hsome, hk, hc⟩
      · exact Or.inr ⟨by rw [hf, he, hn]; rfl, keep_zero hk⟩
      · rcases settle_after_toController (l := l) hne hk hc with hst | ⟨hst, hk0⟩
        · exact Or.inl ⟨toController (clocked s e) x, by rw [hf, he, hsome]; simp [hst],
            toController_target _ _, by simpa [toController] using hk, rfl⟩
        · exact Or.inr ⟨by rw [hf, he, hsome]; exact hst, hk0⟩
    · rw [he] at hz
      obtain ⟨rfl, hk, -⟩ := moveOn_some hz
      rcases settle_controller (l := l) (σ := (mid l s e).1) (toController_target _ _)
          (by simpa [toController] using hk) with hst | hst
      · rw [hst] at h'; simp at h'
      · rw [hst] at h'; simp at h'
  rcases evolve_class l s e x hr with he | ⟨hne, ⟨-, he⟩ | ⟨-, -, he⟩ | ⟨-, he⟩ | ⟨-, he⟩⟩
  · rw [he] at hsrc
    rcases hsrc with h' | ⟨z, hz, h'⟩
    · simp at h'
    · exact atRole z (by rw [he]; exact hz) (by simp at hz; rw [← hz]; exact ht)
        (by simp at hz; rw [← hz]; exact hxn) h'
  · exact viaMove hne he
  · exact viaMove hne he
  · rcases hsrc with h' | ⟨z, hz, h'⟩
    · rw [he] at h'
      rcases List.mem_append.mp h' with h'' | h''
      · exact absurd (escalate_sendTo (x := bump x) h'') ht
      · exact absurd h'' ((startFor_not _ _ _).2.2.2 a)
    · rw [he] at hz; simp at hz
      exact atRole z (by rw [he, ← hz]) (by rw [← hz]; exact ht) (by rw [← hz]; exact hxn) h'
  · exact viaMove hne he

/-- The first publish to the controller of a plain notice a raise addresses to a role. -/
theorem role_escalate_new {l : Limits} {s : State} {n : Id} {r : Role} {k : Kind} {tm : Time}
    {a : Nat} (hu : Unique s) (hn : find n s.notices = none)
    (h : Effect.escalate n a ∈ (step l s (.raise n (.role r) k tm)).2) :
    (∃ y, find n (step l s (.raise n (.role r) k tm)).1.notices = some y ∧ y.target = .controller ∧
      y.kind = .plain ∧ y.sent = max s.now tm) ∨
      (find n (step l s (.raise n (.role r) k tm)).1.notices = none ∧ l.keep = 0) := by
  have hne := raise_not_holder n (.role r) k tm
  obtain ⟨hf, -, -, -⟩ := step_new (l := l) (t := .role r) (k := k) (tm := tm) hu hn
  have hmn := mid_now l s (.raise n (.role r) k tm)
  have hft : (fresh (clocked s (.raise n (.role r) k tm)) n (.role r) k).target ≠ .controller := by
    rw [fresh_target]; simp
  rcases named_new (l := l) hu hn h rfl with h' | ⟨z, hz, h'⟩
  · rcases roleEscOk_publish l (clocked s (.raise n (.role r) k tm))
        (fresh (clocked s (.raise n (.role r) k tm)) n (.role r) k) hft a h' with ⟨hn', hk⟩ | ⟨hsome, hk, hc⟩
    · exact Or.inr ⟨by rw [hf, hn']; rfl, keep_zero hk⟩
    · rcases settle_after_toController (l := l) hne hk hc with hst | ⟨hst, hk0⟩
      · exact Or.inl ⟨toController (clocked s (.raise n (.role r) k tm))
            (fresh (clocked s (.raise n (.role r) k tm)) n (.role r) k),
          by rw [hf, hsome]; simp [hst], toController_target _ _,
          by simpa [toController] using hk, rfl⟩
      · exact Or.inr ⟨by rw [hf, hsome]; exact hst, hk0⟩
  · cases hc : canSend (clocked s (.raise n (.role r) k tm)) (fresh (clocked s (.raise n (.role r) k tm)) n (.role r) k)
    · rw [publish_of_not hc] at hz
      obtain ⟨rfl, hk, -⟩ := moveOn_some hz
      rcases settle_controller (l := l) (σ := (mid l s (.raise n (.role r) k tm)).1)
          (toController_target _ _) (by simpa [toController] using hk) with hst | hst
      · rw [hst] at h'; simp at h'
      · rw [hst] at h'; simp at h'
    · rw [publish_of_canSend hc] at hz
      simp at hz; subst hz
      have h'' : Effect.escalate (bump (fresh (clocked s (.raise n (.role r) k tm)) n (.role r) k)).id a ∈
          (settle l (mid l s (.raise n (.role r) k tm)).1
            (bump (fresh (clocked s (.raise n (.role r) k tm)) n (.role r) k))).2 := h'
      rcases roleEscOk_settle l _ _ a h'' with ⟨hn', hk⟩ | ⟨hsome, hk, -⟩
      · exact Or.inr ⟨by rw [hf, publish_of_canSend hc]; exact hn', keep_zero hk⟩
      · exact Or.inl ⟨_, by rw [hf, publish_of_canSend hc]; exact hsome, toController_target _ _,
          by simpa [toController] using hk, by show (mid l s _).1.now = _; rw [hmn]; rfl⟩

end Notice
