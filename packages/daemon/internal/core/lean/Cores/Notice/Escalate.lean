import Cores.Notice.StepTrack

/-!
# No keep starts in the future, and a publish to the controller leaves the notice there

A notice's keep starts at its raise and never moves: `sent` is set by the raise and kept by every
decision (no notice goes on to a second target, the owner's answer of 2026-12-19), so no held
notice's keep starts after the clock (`SentLe`). A publish to the controller is of a notice
addressed to the controller that the controller takes; it leaves the notice held there, awaiting
the answer to that publish (`escalate_after`).
-/

namespace Notice

/-! ## Keeps never move -/

theorem sent_publish {l : Limits} {σ : State} {x y : Notice} (h : (publish l σ x).1 = some y) :
    y.sent = x.sent := by
  cases hc : canSend σ x
  · rw [publish_of_not hc] at h; exact (moveOn_some h).elim
  · rw [publish_of_canSend hc] at h; simp at h; subst h; rfl

theorem sent_settle {l : Limits} {σ : State} {x y : Notice} (h : (settle l σ x).1 = some y) :
    y.sent = x.sent := by
  cases hm : mustMove l σ x
  · rw [settle_of_stay hm] at h; simp at h; subst h; rfl
  · rw [settle_of_move hm] at h; exact (moveOn_some h).elim

theorem sent_onResult {l : Limits} {σ : State} {x y : Notice} {o : Outcome}
    (h : (onResult l σ x o).1 = some y) : y.sent = x.sent := by
  cases o with
  | stored => simp [onResult] at h; subst h; rfl
  | held => simp [onResult] at h; subst h; rfl
  | refused _ => exact (moveOn_some (l := l) (s := σ) h).elim
  | failed =>
    rcases failed_cases l σ x with ⟨-, hf⟩ | ⟨-, -, -, hf⟩ | ⟨-, -, -, hf⟩ <;> rw [hf] at h
    · exact (moveOn_some h).elim
    · simp at h; subst h; rfl
    · simp at h; subst h; rfl

theorem sent_expire {l : Limits} {σ : State} {x y : Notice} {t : Target}
    (h : (expire l σ x t).1 = some y) : y.sent = x.sent := by
  rcases expire_cases l σ x t with ⟨-, -, he⟩ | he <;> rw [he] at h
  · exact (moveOn_some h).elim
  · simp at h; subst h; rfl

/-- No held notice's keep starts after the clock. -/
def SentLe (s : State) : Prop := ∀ x ∈ s.notices, x.sent ≤ s.now

theorem mid_sentLe (l : Limits) (s : State) (e : Event) (h : SentLe s) :
    ∀ z ∈ (mid l s e).1.notices, z.sent ≤ max s.now e.time := by
  have hs : ∀ x ∈ s.notices, x.sent ≤ max s.now e.time :=
    fun x hx => Nat.le_trans (h x hx) (Nat.le_max_left _ _)
  rcases mid_cases l s e with ⟨n, t, k, tm, rfl, -, hm⟩ | ⟨n, a, o, tm, x, rfl, hf, -, hm⟩ |
      ⟨n, t', tm, x, rfl, hf, hm⟩ | ⟨n, t', tm, x, rfl, hf, hm⟩ | ⟨t, h', tm, rfl, hm⟩ | ⟨-, hm⟩ <;>
      rw [hm] <;> intro z hz
  · rcases List.mem_append.mp hz with hz | hz
    · exact hs z hz
    · have hz' := Option.mem_toList.mp hz
      rw [sent_publish hz']; exact Nat.le_refl _
  · rcases mem_update hz with hz | hz
    · exact hs z hz
    · rw [sent_onResult hz]; exact hs x (find_some hf).1
  · rcases mem_update hz with hz | hz
    · exact hs z hz
    · rw [sent_expire hz]; exact hs x (find_some hf).1
  · rcases mem_update hz with hz | hz
    · exact hs z hz
    · simp at hz
  · have hz' : z ∈ (setHolder (clocked s _) t h').notices := hz
    rw [setHolder_notices] at hz'
    exact hs z hz'
  · exact hs z hz

theorem step_sentLe (l : Limits) (s : State) (e : Event) (h : SentLe s) : SentLe (step l s e).1 := by
  intro y hy
  have hy' : y ∈ sweepNotices (settle l (mid l s e).1) (mid l s e).1.notices := hy
  obtain ⟨z, hz, hzy⟩ := mem_sweepNotices.mp hy'
  show y.sent ≤ (mid l s e).1.now
  rw [mid_now, sent_settle hzy]
  exact mid_sentLe l s e h z hz

theorem runOf_sentLe (l : Limits) (s : State) (evs : List Event) (h : SentLe s) :
    SentLe (runOf step l s evs) := by
  induction evs generalizing s with
  | nil => exact h
  | cons e es ih => exact ih _ (step_sentLe l s e h)

/-! ## What a publish to the controller leaves -/

/-- A decision that publishes `x` to the controller leaves it there, plain, awaiting the answer to
that publish. -/
def EscOk (x : Notice) (p : Option Notice × List Effect) : Prop :=
  ∀ a kf, Effect.escalate x.id a kf ∈ p.2 →
    ∃ y, p.1 = some y ∧ y.target = .controller ∧ y.kind = .plain ∧ y.awaiting = true

theorem escOk_moveOn (l : Limits) (σ : State) (x : Notice) : EscOk x (moveOn l σ x) := by
  intro a kf ha; simp [moveOn] at ha

theorem escOk_publish (l : Limits) (σ : State) (x : Notice) : EscOk x (publish l σ x) := by
  cases hc : canSend σ x
  · rw [publish_of_not hc]; exact escOk_moveOn l σ x
  · rw [publish_of_canSend hc]
    intro a kf ha
    rcases List.mem_append.mp ha with ha | ha
    · have ht := escalate_sendTo (x := bump x) ha
      exact ⟨bump x, rfl, ht, plain_of_canSend_controller hc ht, rfl⟩
    · exact absurd ha ((startFor_not σ _ _).2.2.1 a kf)

theorem escOk_evolve (l : Limits) (s : State) (e : Event) (x : Notice) : EscOk x (evolve l s e x) := by
  rcases evolve_cases l s e x with he | ⟨o, tm, -, he⟩ | ⟨tm, -, -, he⟩ | ⟨t, tm, -, he⟩ <;> rw [he]
  · intro a kf ha; simp at ha
  · cases o with
    | stored => intro a kf ha; simp [onResult] at ha
    | held => intro a kf ha; simp [onResult] at ha
    | refused _ => exact escOk_moveOn l (clocked s e) x
    | failed =>
      rcases failed_cases l (clocked s e) x with ⟨-, hf⟩ | ⟨hc, -, -, hf⟩ | ⟨-, -, -, hf⟩ <;> rw [hf]
      · exact escOk_moveOn l (clocked s e) x
      · rw [← publish_of_canSend (l := l) hc]; exact escOk_publish l _ x
      · intro a kf ha; simp at ha
  · exact escOk_moveOn l (clocked s e) x
  · intro a kf ha; simp at ha

/-- A publish to the controller leaves the notice held there, plain, under a keep that started at or
before the step's time. -/
theorem escalate_after {l : Limits} {s : State} {e : Event} {n : Id} {a : Nat} {kf : Time}
    (hu : Unique s) (hle : SentLe s) (h : Effect.escalate n a kf ∈ (step l s e).2) :
    ∃ y, find n (step l s e).1.notices = some y ∧ y.target = .controller ∧ y.kind = .plain ∧
      y.sent ≤ max s.now e.time := by
  have hs : ∀ t, Effect.escalate n a kf ≠ .start n t := by intro t h; cases h
  have hpost := step_sentLe l s e hle
  have hpn := step_now l s e
  -- the decision `q` on the notice publishes it to the controller and leaves it awaiting the
  -- answer, so the settle keeps it
  have core : ∀ (w : Notice) (q : Option Notice × List Effect), w.id = n → Keeps w q → EscOk w q →
      Effect.escalate n a kf ∈ q.2 →
      find n (step l s e).1.notices = q.1.bind (fun z => (settle l (mid l s e).1 z).1) →
      ∃ y, find n (step l s e).1.notices = some y ∧ y.target = .controller ∧ y.kind = .plain ∧
        y.sent ≤ max s.now e.time := by
    intro w q hwn hkq hok hq hf
    rw [← hwn] at hq
    obtain ⟨y, hy, hyt, hyk, hya⟩ := hok a kf hq
    have hst : settle l (mid l s e).1 y = (some y, []) :=
      settle_of_stay (by simp [mustMove, hya])
    have hfy : find n (step l s e).1.notices = some y := by rw [hf, hy]; simp [hst]
    exact ⟨y, hfy, hyt, hyk, by rw [← hpn]; exact hpost y (find_some hfy).1⟩
  -- the settle publishes nothing
  have noSettle : ∀ z, Effect.escalate n a kf ∉ (settle l (mid l s e).1 z).2 := by
    intro z hz
    rcases settle_effects l _ z _ hz with h' | h' <;> cases h'
  cases hx : find n s.notices with
  | some x =>
    have hxn := (find_some hx).2
    obtain ⟨hf, -, -, -⟩ := step_held (l := l) (e := e) hu hx
    obtain ⟨-, hsrc⟩ := named_held (l := l) (e := e) hu hx h rfl hs
    rcases hsrc with h' | ⟨z, -, h'⟩
    · exact core x _ hxn (keeps_evolve l s e x) (escOk_evolve l s e x) h' hf
    · exact absurd h' (noSettle z)
  | none =>
    by_cases hr : ∃ t k tm, e = .raise n t k tm
    · obtain ⟨t, k, tm, rfl⟩ := hr
      obtain ⟨hf, -, -, -⟩ := step_new (l := l) (t := t) (k := k) (tm := tm) hu hx
      rcases named_new (l := l) hu hx h rfl with h' | ⟨z, -, h'⟩
      · exact core _ _ rfl (keeps_publish _ _ _) (escOk_publish _ _ _) h' hf
      · exact absurd h' (noSettle z)
    · exact absurd rfl ((step_absent hx (fun t k tm h => hr ⟨t, k, tm, h⟩)).2 _ h)

end Notice
