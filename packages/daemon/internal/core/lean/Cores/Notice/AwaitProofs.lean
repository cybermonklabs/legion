import Cores.Notice.StepTrack

/-!
# `no_move_while_awaiting`: a notice whose current publish has no answer stays put

Every publish (`bump`, `toController`) leaves its notice awaiting the answer, and only Envoy's answer
to that publish (`answered`) clears it. A notice that awaits no answer after a step was left by the
step with no effect of its own, so a step that publishes a notice leaves it awaiting
(`sends_awaiting`). A notice that awaits an answer is left as it is by every event but that answer:
the event's own change leaves it, a dead letter included, and the settle moves no notice that awaits
an answer (`awaiting_stays`).
-/

namespace Notice

theorem publish_some_awaiting {l : Limits} {σ : State} {x z : Notice}
    (h : (publish l σ x).1 = some z) : z.awaiting = true := by
  cases hc : canSend σ x
  · rw [publish_of_not hc] at h
    obtain ⟨rfl, -⟩ := moveOn_some h
    rfl
  · rw [publish_of_canSend hc] at h
    simp at h; subst h; rfl

/-- A decision of the event that leaves a notice awaiting no answer emits nothing. -/
theorem evolve_not_awaiting {l : Limits} {s : State} {e : Event} {x z : Notice}
    (hz : (evolve l s e x).1 = some z) (ha : z.awaiting = false) : (evolve l s e x).2 = [] := by
  rcases evolve_cases l s e x with he | ⟨o, tm, -, he⟩ | ⟨tm, -, -, he⟩ | ⟨t, tm, -, he⟩
  · rw [he]
  · rw [he] at hz ⊢
    cases o with
    | stored => rfl
    | held => rfl
    | refused w =>
      obtain ⟨rfl, -⟩ := moveOn_some (l := l) hz
      simp [toController] at ha
    | failed =>
      rcases failed_cases l (clocked s e) x with ⟨-, hf⟩ | ⟨-, -, -, hf⟩ | ⟨-, -, -, hf⟩ <;>
        rw [hf] at hz ⊢
      · obtain ⟨rfl, -⟩ := moveOn_some hz
        simp [toController] at ha
      · simp at hz; subst hz; simp [bump] at ha
  · rw [he] at hz
    obtain ⟨rfl, -⟩ := moveOn_some hz
    simp [toController] at ha
  · rw [he] at hz; simp at hz

/-- A settle that leaves a notice awaiting no answer leaves it as it was, with no effect. -/
theorem settle_not_awaiting {l : Limits} {σ : State} {z y : Notice}
    (hy : (settle l σ z).1 = some y) (ha : y.awaiting = false) :
    y = z ∧ (settle l σ z).2 = [] := by
  cases hm : mustMove l σ z
  · rw [settle_of_stay hm] at hy ⊢; simp at hy; exact ⟨hy.symm, rfl⟩
  · rw [settle_of_move hm] at hy
    obtain ⟨rfl, -⟩ := moveOn_some hy
    simp [toController] at ha

theorem sends_named {y : Notice} {effs : List Effect} (h : Sends y effs) :
    ∃ g ∈ effs, g.id = y.id ∧ ∀ t, g ≠ .start y.id t := by
  unfold Sends at h
  split at h
  · obtain ⟨f, hf, hd⟩ := h
    obtain ⟨kf, rfl⟩ := deliversAttempt_eq hd
    exact ⟨_, hf, rfl, by intro t h'; cases h'⟩
  · obtain ⟨f, hf, hd⟩ := h
    obtain ⟨kf, rfl⟩ := escalatesAttempt_eq hd
    exact ⟨_, hf, rfl, by intro t h'; cases h'⟩

/-- Clause 1: with one notice of each id, a step that publishes a notice leaves it awaiting the
answer. -/
theorem sends_awaiting {l : Limits} {s : State} {e : Event} {n : Id} {y : Notice} (hu : Unique s)
    (hy : find n (step l s e).1.notices = some y) (hs : Sends y (step l s e).2) :
    y.awaiting = true := by
  cases ha : y.awaiting
  · exfalso
    have hyn : y.id = n := (find_some hy).2
    obtain ⟨g, hg, hgi, hgs⟩ := sends_named hs
    rw [hyn] at hgi hgs
    cases hx : find n s.notices with
    | some x =>
      obtain ⟨hf, -, -, hnamed⟩ := step_held (l := l) (e := e) hu hx
      rw [hf] at hy
      cases hz : (evolve l s e x).1 with
      | none => rw [hz] at hy; simp at hy
      | some z =>
        rw [hz] at hy
        simp only [Option.bind_some] at hy
        obtain ⟨rfl, hset⟩ := settle_not_awaiting hy ha
        have hev := evolve_not_awaiting hz ha
        rcases hnamed g hg hgi with h | ⟨t, ht⟩ | ⟨z', hz', h⟩
        · rw [hev] at h; simp at h
        · exact hgs t ht
        · rw [hz] at hz'; cases hz'; rw [hset] at h; simp at h
    | none =>
      by_cases hr : ∃ t k tm, e = .raise n t k tm
      · obtain ⟨t, k, tm, rfl⟩ := hr
        obtain ⟨hf, -, -, -⟩ := step_new (l := l) (t := t) (k := k) (tm := tm) hu hx
        rw [hf] at hy
        cases hz : (publish l (clocked s (.raise n t k tm)) (fresh (clocked s (.raise n t k tm)) n t k)).1 with
        | none => rw [hz] at hy; simp at hy
        | some z =>
          rw [hz] at hy
          simp only [Option.bind_some] at hy
          obtain ⟨rfl, -⟩ := settle_not_awaiting hy ha
          rw [publish_some_awaiting hz] at ha
          cases ha
      · rw [(step_absent hx (fun t k tm h => hr ⟨t, k, tm, h⟩)).1] at hy
        cases hy
  · rfl

/-- The event's own change leaves a notice that awaits an answer as it is, at every event but that
answer and Envoy's receipt that a session took it. -/
theorem evolve_awaiting {l : Limits} {s : State} {e : Event} {x : Notice} (ha : x.awaiting = true)
    (hna : ¬ AnswerOf e x) (hnr : ¬ ReachedBy e x) : evolve l s e x = (some x, []) := by
  cases e with
  | result n a o tm =>
    have : ¬ (n = x.id ∧ x.attempts = a) := fun h => hna ⟨h.1, h.2.symm⟩
    simp [evolve, this]
  | expired n t tm =>
    by_cases hn : n = x.id
    · subst hn
      simp [evolve, expire, ha]
    · simp [evolve, hn]
  | taken n t tm =>
    have hn : n ≠ x.id := hnr
    simp [evolve, hn]
  | _ => rfl

/-- Clause 2: with one notice of each id, a notice that awaits an answer stays as it is, and the step
names it only to start its target, until the event that answers its current publish or Envoy's
receipt that a session took it. -/
theorem awaiting_stays {l : Limits} {s : State} {e : Event} {n : Id} {x : Notice} (hu : Unique s)
    (hx : find n s.notices = some x) (ha : x.awaiting = true) (hna : ¬ AnswerOf e x)
    (hnr : ¬ ReachedBy e x) :
    find n (step l s e).1.notices = some x ∧ ∀ g ∈ (step l s e).2, g.id = n → ∃ t, g = .start n t := by
  obtain ⟨hf, -, -, hnamed⟩ := step_held (l := l) (e := e) hu hx
  have hev := evolve_awaiting (l := l) (s := s) ha hna hnr
  have hst : settle l (mid l s e).1 x = (some x, []) :=
    settle_of_stay (by simp [mustMove, ha])
  refine ⟨by rw [hf, hev]; simp [hst], fun g hg hgn => ?_⟩
  rcases hnamed g hg hgn with h | h | ⟨z, hz, h⟩
  · rw [hev] at h; simp at h
  · exact h
  · rw [hev] at hz; cases hz; rw [hst] at h; simp at h

/-- `no_move_while_awaiting`. -/
theorem noMoveWhileAwaiting : NoMoveWhileAwaiting step :=
  ⟨fun _ _ _ _ _ hu hy hs => sends_awaiting hu hy hs,
   fun _ _ _ _ _ hu hx ha hna hnr => awaiting_stays hu hx ha hna hnr⟩

end Notice
