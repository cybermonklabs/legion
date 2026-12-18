import Cores.Notice.Escalate

/-!
# The run-level clauses: the keeps, and the controller only when due
-/

namespace Notice

theorem runOf_append (l : Limits) (s : State) (es es' : List Event) :
    runOf step l s (es ++ es') = runOf step l (runOf step l s es) es' := by
  induction es generalizing s with
  | nil => rfl
  | cons e es ih => exact ih _

theorem stateAt_succ {l : Limits} {evs : List Event} {k : Nat} {e : Event} (h : evs[k]? = some e) :
    stateAt step l evs (k + 1) = (step l (stateAt step l evs k) e).1 := by
  unfold stateAt
  rw [List.take_add_one, h]
  simp [runOf_append, runOf]

theorem effectsAt_of {l : Limits} {evs : List Event} {k : Nat} {e : Event} (h : evs[k]? = some e) :
    effectsAt step l evs k = (step l (stateAt step l evs k) e).2 := by
  simp [effectsAt, h]

theorem heldAt_succ {l : Limits} {evs : List Event} {k : Nat} {e : Event} {n : Id}
    (h : evs[k]? = some e) :
    heldAt step l evs (k + 1) n = find n (step l (stateAt step l evs k) e).1.notices := by
  simp [heldAt, stateAt_succ h]

theorem stateAt_unique (l : Limits) (evs : List Event) (k : Nat) : Unique (stateAt step l evs k) :=
  runOf_unique l _ _ List.nodup_nil

theorem stateAt_sentLe (l : Limits) (evs : List Event) (k : Nat) : SentLe (stateAt step l evs k) :=
  runOf_sentLe l _ _ (by intro x hx; cases hx)

theorem runOf_now_le (l : Limits) (s : State) (es : List Event) (T : Time) (hs : s.now ≤ T)
    (he : ∀ e ∈ es, e.time ≤ T) : (runOf step l s es).now ≤ T := by
  induction es generalizing s with
  | nil => exact hs
  | cons e es ih =>
    apply ih
    · rw [step_now]; exact Nat.max_le.mpr ⟨hs, he e (List.mem_cons_self ..)⟩
    · exact fun e' h' => he e' (List.mem_cons_of_mem _ h')

/-- In a run whose runner time never goes back, the clock before an event is at most its time. -/
theorem stateAt_now_le {l : Limits} {evs : List Event} {k : Nat} {ek : Event} (hm : Monotone evs)
    (hk : evs[k]? = some ek) : (stateAt step l evs k).now ≤ ek.time := by
  apply runOf_now_le _ _ _ _ (Nat.zero_le _)
  intro e he
  obtain ⟨i, hi⟩ := List.mem_iff_getElem?.mp he
  rw [List.getElem?_take] at hi
  split at hi
  · exact hm i k e ek (Nat.le_of_lt (by assumption)) hi hk
  · cases hi

theorem clock_eq {l : Limits} {evs : List Event} {k : Nat} {ek : Event} (hm : Monotone evs)
    (hk : evs[k]? = some ek) : max (stateAt step l evs k).now ek.time = ek.time :=
  Nat.max_eq_right (stateAt_now_le hm hk)

theorem reachedAt_of {l : Limits} {evs : List Event} {m : Nat} {e : Event} {n : Id} {x : Notice}
    (h : evs[m]? = some e) (hx : heldAt step l evs m n = some x) (hr : ReachedBy e x) :
    ReachedAt step l evs m n := by
  unfold ReachedAt; rw [h, hx]; exact hr

theorem refusedAt_of {l : Limits} {evs : List Event} {m : Nat} {e : Event} {n : Id} {x : Notice}
    (h : evs[m]? = some e) (hx : heldAt step l evs m n = some x) (hr : RefusedBy e x) :
    RefusedAt step l evs m n := by
  unfold RefusedAt; rw [h, hx]
  cases e with
  | result n' a o tm =>
    cases o with
    | refused w => exact hr
    | _ => exact hr.elim
  | _ => exact hr.elim

theorem expiredAt_of {evs : List Event} {m : Nat} {e : Event} {n : Id} {x : Notice}
    (h : evs[m]? = some e) (hxn : x.id = n) (hd : ExpiredBy e x) : ExpiredAt evs m n x.target := by
  unfold ExpiredAt; rw [h]
  cases e with
  | expired n' t' tm => exact ⟨hd.1.trans hxn, hd.2⟩
  | _ => exact hd.elim

/-- A notice held at target `T` under keep start `S` stays so until an event takes it or moves it on
from `T`. -/
theorem held_until {l : Limits} {evs : List Event} {p : Nat} {n : Id} {T : Target} {S : Time}
    {K : Kind}
    (hstart : ∃ y, heldAt step l evs (p + 1) n = some y ∧ y.target = T ∧ y.sent = S ∧ y.kind = K) :
    ∀ j, p + 1 ≤ j → j ≤ evs.length →
      (∀ m, p < m → m < j → ¬ ReachedAt step l evs m n ∧ ¬ MovesOn n T K (effectsAt step l evs m)) →
      ∃ y, heldAt step l evs j n = some y ∧ y.target = T ∧ y.sent = S ∧ y.kind = K := by
  intro j hj
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le hj
  clear hj
  induction d with
  | zero => intro _ _; exact hstart
  | succ d ih =>
    intro hjl hno
    obtain ⟨y, hy, hyt, hys, hyk⟩ := ih (by omega) (fun m h1 h2 => hno m h1 (by omega))
    have hjlt : p + 1 + d < evs.length := by omega
    obtain ⟨e, he⟩ : ∃ e, evs[p + 1 + d]? = some e := ⟨_, List.getElem?_eq_getElem hjlt⟩
    have hnoj := hno (p + 1 + d) (by omega) (by omega)
    rcases step_track (l := l) (e := e) (stateAt_unique l evs (p + 1 + d)) hy with hr | hmv |
        ⟨y', hy', hyt', hys', hyk', -⟩
    · exact absurd (reachedAt_of he hy hr) hnoj.1
    · rw [hyt, hyk, ← effectsAt_of he] at hmv; exact absurd hmv hnoj.2
    · refine ⟨y', ?_, hyt'.trans hyt, hys'.trans hys, hyk'.trans hyk⟩
      rw [show p + 1 + (d + 1) = (p + 1 + d) + 1 by omega, heldAt_succ he]
      exact hy'

/-! ## The answer a held notice awaits -/

/-- A move on that keeps the notice publishes it to the controller now. -/
theorem moveOn_await {l : Limits} {σ : State} {x y : Notice} (h : (moveOn l σ x).1 = some y) :
    Sends y (moveOn l σ x).2 ∧ σ.now ≤ y.sent + l.bound y.target := by
  obtain ⟨rfl, -, -, -, he⟩ := moveOn_some h
  refine ⟨?_, ?_⟩
  · rw [he]; unfold Sends; rw [toController_target]
    exact ⟨_, List.mem_append_left _ (List.mem_singleton_self _),
      by simp [Effect.escalatesAttempt, toController]⟩
  · show σ.now ≤ σ.now + l.bound (toController σ x).target
    exact Nat.le_add_right _ _

/-- What the event leaves of held notice `x` that awaits an answer: published in the event's own
change, under a keep whose bound reaches the step's clock, or `x` itself, untouched, at an event
that is no answer to its current publish. -/
theorem evolve_await {l : Limits} {s : State} {e : Event} {x z : Notice}
    (hz : (evolve l s e x).1 = some z) (ha : z.awaiting = true) :
    (Sends z (evolve l s e x).2 ∧ (clocked s e).now ≤ z.sent + l.bound z.target) ∨
      (z = x ∧ ¬ AnswerOf e x) := by
  rcases evolve_cases l s e x with he | ⟨o, tm, rfl, he⟩ | ⟨tm, rfl, -, he⟩ | ⟨t, tm, rfl, he⟩
  · rw [he] at hz; simp at hz; subst hz
    refine Or.inr ⟨rfl, fun hans => ?_⟩
    cases e with
    | result n a o tm =>
      obtain ⟨rfl, rfl⟩ := hans
      have he' : evolve l s (.result x.id x.attempts o tm) x =
          onResult l (clocked s (.result x.id x.attempts o tm)) x o := by simp [evolve]
      rw [he'] at he
      cases o with
      | stored =>
        have := congrArg (fun p => (p.1.map Notice.awaiting)) he
        simp [onResult, answered, ha] at this
      | held =>
        have := congrArg (fun p => (p.1.map Notice.awaiting)) he
        simp [onResult, answered, ha] at this
      | refused w =>
        have h1 : (moveOn l (clocked s (.result x.id x.attempts (.refused w) tm)) x).1 = some x := by
          have := congrArg Prod.fst he; exact this
        have := congrArg Notice.attempts (moveOn_some h1).1
        simp [toController] at this
      | failed =>
        rcases failed_cases l (clocked s (.result x.id x.attempts .failed tm)) x with ⟨-, hf⟩ |
            ⟨-, -, -, hf⟩ | ⟨-, -, -, hf⟩ <;> rw [hf] at he
        · have h1 := congrArg Prod.fst he
          have := congrArg Notice.attempts (moveOn_some h1).1
          simp [toController] at this
        · have := congrArg (fun p => (p.1.map Notice.attempts)) he
          simp [bump] at this
        · have := congrArg (fun p => (p.1.map Notice.awaiting)) he
          simp [answered, ha] at this
    | _ => exact hans.elim
  · rw [he] at hz ⊢
    cases o with
    | stored => simp [onResult] at hz; subst hz; simp [answered] at ha
    | held => simp [onResult] at hz; subst hz; simp [answered] at ha
    | refused w => exact Or.inl (moveOn_await hz)
    | failed =>
      rcases failed_cases l (clocked s (.result x.id x.attempts .failed tm)) x with ⟨-, hf⟩ |
          ⟨-, hb, -, hf⟩ | ⟨-, -, -, hf⟩ <;> rw [hf] at hz ⊢
      · exact Or.inl (moveOn_await hz)
      · simp at hz; subst hz
        exact Or.inl ⟨sends_sendTo l _ _ _ (fun g hg => List.mem_append_left _ hg),
          Nat.le_of_lt (Nat.lt_of_not_le hb)⟩
      · simp at hz; subst hz; simp [answered] at ha
  · rw [he] at hz ⊢; exact Or.inl (moveOn_await hz)
  · rw [he] at hz; simp at hz

/-- With one notice of each id, a notice that awaits an answer after a step was published in that
step, under a keep whose bound reaches the step's clock, or was held before as it is, at an event
that is no answer to its current publish. -/
theorem awaiting_step {l : Limits} {s : State} {e : Event} {n : Id} {y : Notice} (hu : Unique s)
    (hy : find n (step l s e).1.notices = some y) (ha : y.awaiting = true) :
    (Sends y (step l s e).2 ∧ max s.now e.time ≤ y.sent + l.bound y.target) ∨
      (find n s.notices = some y ∧ ¬ AnswerOf e y) := by
  have hmn := mid_now l s e
  -- the settle of a notice `z` the event left
  have viaSettle : ∀ z, (settle l (mid l s e).1 z).1 = some y →
      (∀ g ∈ (settle l (mid l s e).1 z).2, g ∈ (step l s e).2) →
      (Sends y (step l s e).2 ∧ max s.now e.time ≤ y.sent + l.bound y.target) ∨
        (mustMove l (mid l s e).1 z = false ∧ z = y) := by
    intro z hzy hsub
    cases hm : mustMove l (mid l s e).1 z
    · rw [settle_of_stay hm] at hzy; simp at hzy; exact Or.inr ⟨rfl, hzy⟩
    · rw [settle_of_move hm] at hzy hsub
      obtain ⟨hs, ht⟩ := moveOn_await hzy
      exact Or.inl ⟨sends_mono hs hsub, by rw [← hmn]; exact ht⟩
  cases hx : find n s.notices with
  | some x =>
    obtain ⟨hf, hev, hset, -⟩ := step_held (l := l) (e := e) hu hx
    rw [hf] at hy
    cases hz : (evolve l s e x).1 with
    | none => rw [hz] at hy; simp at hy
    | some z =>
      rw [hz] at hy
      simp only [Option.bind_some] at hy
      rcases viaSettle z hy (hset z hz) with h | ⟨-, rfl⟩
      · exact Or.inl h
      · rcases evolve_await hz ha with ⟨hs, ht⟩ | ⟨rfl, hna⟩
        · exact Or.inl ⟨sends_mono hs hev, ht⟩
        · exact Or.inr ⟨rfl, hna⟩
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
        rcases viaSettle z hy (hset z hz) with h | ⟨-, rfl⟩
        · exact Or.inl h
        · left
          cases hc : canSend (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)
          · rw [publish_of_not hc] at hz hp
            obtain ⟨hs, ht⟩ := moveOn_await hz
            exact ⟨sends_mono hs hp, ht⟩
          · rw [publish_of_canSend hc] at hz hp
            simp at hz; subst hz
            exact ⟨sends_mono (sends_sendTo l _ _ _ (fun g hg => List.mem_append_left _ hg)) hp,
              Nat.le_add_right _ _⟩
    · exact absurd hy (by rw [(step_absent hx (fun t k tm h => hr ⟨t, k, tm, h⟩)).1]; simp)

/-- A notice that awaits an answer after event `m` was published at an event `p` at or before `m`,
at a time at or before its bound's end, and no event after `p` and up to `m` answers that publish. -/
theorem awaiting_history (l : Limits) (evs : List Event) (n : Id) :
    ∀ m, m < evs.length → ∀ y, heldAt step l evs (m + 1) n = some y → y.awaiting = true →
      ∃ p, p ≤ m ∧ Sends y (effectsAt step l evs p) ∧
        (∀ ep, evs[p]? = some ep → ep.time ≤ y.sent + l.bound y.target) ∧
        ∀ q, p < q → q ≤ m → ¬ AnswerAt evs q n y.attempts := by
  intro m
  induction m with
  | zero =>
    intro hml y hy ha
    obtain ⟨e, he⟩ : ∃ e, evs[0]? = some e := ⟨_, List.getElem?_eq_getElem hml⟩
    rw [heldAt_succ he] at hy
    rcases awaiting_step (stateAt_unique l evs 0) hy ha with ⟨hs, ht⟩ | ⟨hold, -⟩
    · refine ⟨0, Nat.le_refl _, by rw [effectsAt_of he]; exact hs, fun ep hep => ?_,
        fun q h1 h2 => absurd h2 (by omega)⟩
      rw [he] at hep; cases hep
      exact Nat.le_trans (Nat.le_max_right _ _) ht
    · simp [stateAt, runOf, State.init, find] at hold
  | succ m ih =>
    intro hml y hy ha
    obtain ⟨e, he⟩ : ∃ e, evs[m + 1]? = some e := ⟨_, List.getElem?_eq_getElem hml⟩
    rw [heldAt_succ he] at hy
    rcases awaiting_step (stateAt_unique l evs (m + 1)) hy ha with ⟨hs, ht⟩ | ⟨hold, hna⟩
    · refine ⟨m + 1, Nat.le_refl _, by rw [effectsAt_of he]; exact hs, fun ep hep => ?_,
        fun q h1 h2 => absurd h2 (by omega)⟩
      rw [he] at hep; cases hep
      exact Nat.le_trans (Nat.le_max_right _ _) ht
    · obtain ⟨p, hpm, hs, ht, hq⟩ := ih (by omega) y hold ha
      refine ⟨p, by omega, hs, ht, fun q h1 h2 => ?_⟩
      rcases Nat.lt_or_eq_of_le h2 with h2 | rfl
      · exact hq q h1 (by omega)
      · intro hqa
        apply hna
        have hyn := (find_some hold).2
        unfold AnswerAt at hqa
        rw [he] at hqa
        cases e with
        | result n' b o tq => exact ⟨hqa.1.trans hyn.symm, hqa.2⟩
        | _ => exact hqa.elim

/-- Under the executor's answer bound, a notice that awaits an answer after event `j` was published
no earlier than `R` before `j`'s time, and its bound's end plus `R` is past `j`. -/
theorem answer_comes {l : Limits} {evs : List Event} {R : Time} {n : Id}
    (hans : AnswersWithin step l evs R) {j : Nat} (hjl : j < evs.length) {ev : Event}
    (hj : evs[j]? = some ev) {y : Notice} (hy : heldAt step l evs (j + 1) n = some y)
    (ha : y.awaiting = true) (ht : y.sent + l.bound y.target + R ≤ ev.time) : False := by
  obtain ⟨p, hpj, hs, hpt, hq⟩ := awaiting_history l evs n j hjl y hy ha
  have hpl : p < evs.length := by omega
  obtain ⟨ep, hep⟩ : ∃ ep, evs[p]? = some ep := ⟨_, List.getElem?_eq_getElem hpl⟩
  have happ : ApartBy evs p j R := by
    unfold ApartBy; rw [hep, hj]
    exact ⟨hpj, Nat.le_trans (Nat.add_le_add_right (hpt ep hep) R) ht⟩
  have hyn : y.id = n := (find_some hy).2
  unfold Sends at hs
  split at hs
  · obtain ⟨f, hf, hd⟩ := hs
    obtain ⟨kf, rfl⟩ := deliversAttempt_eq hd
    obtain ⟨q, hq1, hq2, hq3⟩ := hans p hpl j hjl happ _ hf
    exact hq q hq2 (by omega) (by rw [← hyn]; exact hq3)
  · obtain ⟨f, hf, hd⟩ := hs
    obtain ⟨kf, rfl⟩ := escalatesAttempt_eq hd
    obtain ⟨q, hq1, hq2, hq3⟩ := hans p hpl j hjl happ _ hf
    exact hq q hq2 (by omega) (by rw [← hyn]; exact hq3)

/-- `notice_reaches_someone` clause 6: within the bound at its recipient and the answer bound. -/
theorem clause_recipient_keep (l : Limits) (evs : List Event) (R : Time) (i : Nat) (n : Id)
    (t : Target) (k : Kind) (tm : Time) (j : Nat) (ev : Event) (hm : Monotone evs)
    (hans : AnswersWithin step l evs R) (hi : evs[i]? = some (.raise n t k tm))
    (hn : heldAt step l evs i n = none) (hij : i ≤ j) (hj : evs[j]? = some ev)
    (hk : tm + l.bound t + R ≤ ev.time) :
    ∃ m, i ≤ m ∧ m ≤ j ∧ (ReachedAt step l evs m n ∨ MovesOn n t k (effectsAt step l evs m)) := by
  have hck : max (stateAt step l evs i).now tm = tm := clock_eq hm hi
  rcases step_track_new (l := l) (t := t) (k := k) (tm := tm) (stateAt_unique l evs i) hn with hmv |
      ⟨y, hy, hyt, hys, hyk, -⟩
  · exact ⟨i, Nat.le_refl _, hij, Or.inr (by rw [effectsAt_of hi]; exact hmv)⟩
  rw [hck] at hys
  by_cases hact : ∃ m, i < m ∧ m ≤ j ∧ (ReachedAt step l evs m n ∨ MovesOn n t k (effectsAt step l evs m))
  · obtain ⟨m, h1, h2, h3⟩ := hact
    exact ⟨m, Nat.le_of_lt h1, h2, h3⟩
  exfalso
  have hjl : j < evs.length := (List.getElem?_eq_some_iff.mp hj).1
  obtain ⟨y', hy', hyt', hys', -⟩ := held_until (l := l) (evs := evs) (p := i) (T := t) (S := tm) (K := k)
    ⟨y, by rw [heldAt_succ hi]; exact hy, hyt, hys, hyk⟩ (j + 1) (by omega) (by omega)
    (fun m h1 h2 => ⟨fun h => hact ⟨m, h1, by omega, Or.inl h⟩, fun h => hact ⟨m, h1, by omega, Or.inr h⟩⟩)
  have hfresh := step_kept_fresh l (stateAt step l evs j) ev y'
    (find_some (by rw [← heldAt_succ hj]; exact hy')).1
  rw [step_now, clock_eq hm hj, hys', hyt'] at hfresh
  rcases hfresh with hb | ha
  · exact hb (Nat.le_trans (Nat.le_add_right _ R) hk)
  · exact answer_comes hans hjl hj hy' ha (by rw [hys', hyt']; exact hk)

/-- `notice_reaches_someone` clause 7: within the keep at the controller and the answer bound. -/
theorem clause_controller_keep (l : Limits) (evs : List Event) (R : Time) (k : Nat) (n : Id)
    (a : Nat) (kf : Time) (ek : Event) (j : Nat) (ev : Event) (hm : Monotone evs)
    (hans : AnswersWithin step l evs R)
    (hesc : Effect.escalate n a kf ∈ effectsAt step l evs k) (hk : evs[k]? = some ek) (hkj : k ≤ j)
    (hj : evs[j]? = some ev) (hkeep : ek.time + l.bound .controller + R ≤ ev.time) :
    ∃ m, k ≤ m ∧ m ≤ j ∧ (ReachedAt step l evs m n ∨ Effect.outage n ∈ effectsAt step l evs m) := by
  rw [effectsAt_of hk] at hesc
  have hck : max (stateAt step l evs k).now ek.time = ek.time := clock_eq hm hk
  rcases escalate_after (stateAt_unique l evs k) (stateAt_sentLe l evs k) hesc with ho |
      ⟨y, hy, hyt, hyk, hys⟩
  · exact ⟨k, Nat.le_refl _, hkj, Or.inr (by rw [effectsAt_of hk]; exact ho)⟩
  rw [hck] at hys
  by_cases hact : ∃ m, k < m ∧ m ≤ j ∧ (ReachedAt step l evs m n ∨ Effect.outage n ∈ effectsAt step l evs m)
  · obtain ⟨m, h1, h2, h3⟩ := hact
    exact ⟨m, Nat.le_of_lt h1, h2, h3⟩
  exfalso
  have hjl : j < evs.length := (List.getElem?_eq_some_iff.mp hj).1
  obtain ⟨y', hy', hyt', hys', -⟩ := held_until (l := l) (evs := evs) (p := k)
    (T := .controller) (S := y.sent) (K := .plain)
    ⟨y, by rw [heldAt_succ hk]; exact hy, hyt, rfl, hyk⟩ (j + 1) (by omega) (by omega)
    (fun m h1 h2 => ⟨fun h => hact ⟨m, h1, by omega, Or.inl h⟩,
      fun h => hact ⟨m, h1, by omega, Or.inr (movesOn_controller_iff.mp h)⟩⟩)
  have hb' : y.sent + l.bound .controller + R ≤ ev.time :=
    Nat.le_trans (Nat.add_le_add_right (Nat.add_le_add_right hys _) _) hkeep
  have hfresh := step_kept_fresh l (stateAt step l evs j) ev y'
    (find_some (by rw [← heldAt_succ hj]; exact hy')).1
  rw [step_now, clock_eq hm hj, hys', hyt'] at hfresh
  rcases hfresh with hb | ha
  · exact hb (Nat.le_trans (Nat.le_add_right (y.sent + l.bound .controller) R) hb')
  · exact answer_comes hans hjl hj hy' ha (by rw [hys', hyt']; exact hb')

/-- `controller_only_when_due` clause 1: the first move on from the recipient. -/
theorem when_due_recipient (l : Limits) (evs : List Event) (i : Nat) (n : Id) (t : Target) (k : Kind)
    (tm : Time) (m : Nat) (em : Event) (hm : Monotone evs) (hi : evs[i]? = some (.raise n t k tm))
    (hn : heldAt step l evs i n = none) (him : i ≤ m) (hmm : evs[m]? = some em)
    (hmv : MovesOn n t k (effectsAt step l evs m))
    (hfirst : ∀ m', i ≤ m' → m' < m →
      ¬ MovesOn n t k (effectsAt step l evs m') ∧ ¬ ReachedAt step l evs m' n) :
    ¬ MayWait (stateAt step l evs (m + 1)) t k ∨ RefusedAt step l evs m n ∨ ExpiredAt evs m n t ∨
      tm + l.bound t ≤ em.time := by
  have hck : max (stateAt step l evs i).now tm = tm := clock_eq hm hi
  rcases Nat.lt_or_eq_of_le him with hlt | rfl
  · have hnoi := hfirst i (Nat.le_refl _) hlt
    rcases step_track_new (l := l) (t := t) (k := k) (tm := tm) (stateAt_unique l evs i) hn with hmv0 |
        ⟨y, hy, hyt, hys, hyk, -⟩
    · exact absurd (by rw [effectsAt_of hi]; exact hmv0) hnoi.1
    rw [hck] at hys
    have hml := (List.getElem?_eq_some_iff.mp hmm).1
    obtain ⟨y', hy', hyt', hys', hyk'⟩ := held_until (l := l) (evs := evs) (p := i) (T := t)
      (S := tm) (K := k) ⟨y, by rw [heldAt_succ hi]; exact hy, hyt, hys, hyk⟩ m hlt (Nat.le_of_lt hml)
      (fun m' h1 h2 => (hfirst m' (Nat.le_of_lt h1) h2).symm)
    have hmv' : MovesOn n y'.target y'.kind (step l (stateAt step l evs m) em).2 := by
      rw [hyt', hyk', ← effectsAt_of hmm]; exact hmv
    rcases step_cause (stateAt_unique l evs m) hy' hmv' with hw | hr | hd | hkk
    · left; rw [stateAt_succ hmm]; rwa [hyt', hyk'] at hw
    · exact Or.inr (Or.inl (refusedAt_of hmm hy' hr))
    · exact Or.inr (Or.inr (Or.inl (by rw [← hyt']; exact expiredAt_of hmm ((find_some hy').2) hd)))
    · right; right; right; rw [clock_eq hm hmm, hys', hyt'] at hkk; exact hkk
  · rw [hi] at hmm; cases hmm
    rcases step_cause_new (l := l) (stateAt_unique l evs i) hn
        (by rw [← effectsAt_of hi]; exact hmv) with hw | hkk
    · left; rw [stateAt_succ hi]; exact hw
    · right; right; right; rw [hck] at hkk; exact hkk

theorem not_takes_of_not_mayWait {σ : State} (h : ¬ MayWait σ .controller .plain) : ¬ Takes σ.controller :=
  fun ht => h ⟨ht, by simp⟩

/-- `controller_only_when_due` clause 2: the first outage write after the first publish to the
controller. -/
theorem when_due_controller (l : Limits) (evs : List Event) (i : Nat) (n : Id) (r : Role) (tm : Time)
    (k a : Nat) (kf : Time) (ek : Event) (m : Nat) (em : Event) (hm : Monotone evs)
    (hi : evs[i]? = some (.raise n (.role r) .plain tm)) (hn : heldAt step l evs i n = none)
    (hik : i ≤ k) (hesc : Effect.escalate n a kf ∈ effectsAt step l evs k) (hk : evs[k]? = some ek)
    (hfirst : ∀ k', i ≤ k' → k' < k → ¬ (∃ f ∈ effectsAt step l evs k', f.escalates n = true) ∧
      Effect.outage n ∉ effectsAt step l evs k' ∧ ¬ ReachedAt step l evs k' n)
    (hkm : k ≤ m) (hmm : evs[m]? = some em) (hout : Effect.outage n ∈ effectsAt step l evs m)
    (hfirst2 : ∀ m', k ≤ m' → m' < m →
      Effect.outage n ∉ effectsAt step l evs m' ∧ ¬ ReachedAt step l evs m' n) :
    ¬ Takes (stateAt step l evs (m + 1)).controller ∨ RefusedAt step l evs m n ∨
      ExpiredAt evs m n .controller ∨ ek.time + l.bound .controller ≤ em.time := by
  have hekm : ek.time ≤ em.time := hm k m ek em hkm hk hmm
  rw [effectsAt_of hk] at hesc
  -- the state after the first publish to the controller
  have hafter : ∃ y, find n (step l (stateAt step l evs k) ek).1.notices = some y ∧
      y.target = .controller ∧ y.kind = .plain ∧ y.sent = ek.time := by
    rcases Nat.lt_or_eq_of_le hik with hlt | rfl
    · have hnoi := hfirst i (Nat.le_refl _) hlt
      rcases step_track_new (l := l) (t := .role r) (k := .plain) (tm := tm) (stateAt_unique l evs i) hn
          with hmv0 | ⟨y, hy, hyt, hys, hyk, -⟩
      · rw [← effectsAt_of hi] at hmv0
        rcases hmv0 with ⟨-, h⟩ | h
        · exact absurd h hnoi.1
        · exact absurd h hnoi.2.1
      have hkl := (List.getElem?_eq_some_iff.mp hk).1
      obtain ⟨x, hx, hxt, -, -⟩ := held_until (l := l) (evs := evs) (p := i) (T := .role r)
        (S := max (stateAt step l evs i).now tm) (K := .plain)
        ⟨y, by rw [heldAt_succ hi]; exact hy, hyt, hys, hyk⟩ k hlt (Nat.le_of_lt hkl)
        (fun m' h1 h2 => by
          have := hfirst m' (Nat.le_of_lt h1) h2
          refine ⟨this.2.2, fun h => ?_⟩
          rcases h with ⟨-, h⟩ | h
          · exact this.1 h
          · exact this.2.1 h)
      obtain ⟨y, hy, hyt, hyk, hys⟩ :=
        role_escalate (stateAt_unique l evs k) hx (by rw [hxt]; simp) hesc
      exact ⟨y, hy, hyt, hyk, by rw [hys, clock_eq hm hk]⟩
    · rw [hi] at hk; cases hk
      obtain ⟨y, hy, hyt, hyk, hys⟩ := role_escalate_new (l := l) (stateAt_unique l evs i) hn hesc
      exact ⟨y, hy, hyt, hyk, by rw [hys]; exact clock_eq hm hi⟩
  obtain ⟨y, hy, hyt, hyk, hys⟩ := hafter
  have hkm' : k < m := by
    rcases Nat.lt_or_eq_of_le hkm with h | rfl
    · exact h
    · rw [effectsAt_of hk] at hout
      have := outage_ends (stateAt_unique l evs k) hout
      rw [this] at hy; cases hy
  have hml := (List.getElem?_eq_some_iff.mp hmm).1
  obtain ⟨y', hy', hyt', hys', hyk'⟩ := held_until (l := l) (evs := evs) (p := k) (T := .controller)
    (S := ek.time) (K := .plain) ⟨y, by rw [heldAt_succ hk]; exact hy, hyt, hys, hyk⟩ m hkm'
    (Nat.le_of_lt hml)
    (fun m' h1 h2 => by
      have := hfirst2 m' (Nat.le_of_lt h1) h2
      exact ⟨this.2, fun h => this.1 (movesOn_controller_iff.mp h)⟩)
  have hmv' : MovesOn n y'.target y'.kind (step l (stateAt step l evs m) em).2 := by
    rw [hyt', hyk', movesOn_controller_iff, ← effectsAt_of hmm]; exact hout
  rcases step_cause (stateAt_unique l evs m) hy' hmv' with hw | hr | hd | hkk
  · left
    rw [hyt', hyk'] at hw
    rw [stateAt_succ hmm]
    exact not_takes_of_not_mayWait hw
  · exact Or.inr (Or.inl (refusedAt_of hmm hy' hr))
  · exact Or.inr (Or.inr (Or.inl (by rw [← hyt']; exact expiredAt_of hmm ((find_some hy').2) hd)))
  · right; right; right; rw [clock_eq hm hmm, hys', hyt'] at hkk; exact hkk

end Notice
