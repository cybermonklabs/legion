import Cores.AgentSession.Props

namespace AgentSession.Lemmas

theorem step_of_lost (s : State) (e : Event) (h : s.lost = true) : step s e = (s, []) := by
  simp [step, h]

@[simp] theorem settleStop_seq (r : Stop) (w : List Int64) : (settleStop r w).1.seq = r.seq := by
  unfold settleStop; split <;> rfl

@[simp] theorem settleStop_asked (r : Stop) (w : List Int64) : (settleStop r w).1.asked = r.asked := by
  unfold settleStop; split <;> rfl

@[simp] theorem settleStop_completing (r : Stop) (w : List Int64) :
    (settleStop r w).1.completing = true := by
  unfold settleStop; split <;> simp_all

theorem settleStop_count (r : Stop) (w : List Int64) (a : Int64) :
    ((settleStop r w).2).count a + ((settleStop r w).1.settled).count a = w.count a + r.settled.count a := by
  unfold settleStop
  split
  · rfl
  · rw [List.partition_eq_filter_filter]
    change (List.filter (fun q => !decide (q < r.seq)) (r.settled ++ w)).count a +
      (List.filter (fun q => decide (q < r.seq)) (r.settled ++ w)).count a =
        w.count a + r.settled.count a
    have h := (List.filter_append_perm (fun q => decide (q < r.seq)) (r.settled ++ w)).count_eq a
    simp only [List.count_append] at h
    omega

theorem settleStop_bound (r : Stop) (w : List Int64) (h : ∀ q ∈ r.settled, q < r.seq) :
    ∀ q ∈ (settleStop r w).1.settled, q < (settleStop r w).1.seq := by
  unfold settleStop
  split
  · exact h
  · intro q hq
    simp only [List.partition_eq_filter_filter, List.mem_filter, decide_eq_true_eq] at hq
    exact hq.2

theorem settleStops_seqs (rs : List Stop) (w : List Int64) :
    (settleStops rs w).1.map (·.seq) = rs.map (·.seq) := by
  induction rs generalizing w with
  | nil => rfl
  | cons r rs ih => simp [settleStops, ih]

theorem settleStops_asked (rs : List Stop) (w : List Int64) :
    (settleStops rs w).1.map (·.asked) = rs.map (·.asked) := by
  induction rs generalizing w with
  | nil => rfl
  | cons r rs ih => simp [settleStops, ih]

theorem settleStops_completing (rs : List Stop) (w : List Int64) :
    ∀ y ∈ (settleStops rs w).1, y.completing = true := by
  induction rs generalizing w with
  | nil => simp [settleStops]
  | cons r rs ih =>
    intro y hy
    simp only [settleStops, List.mem_cons] at hy
    rcases hy with rfl | hy
    · exact settleStop_completing _ _
    · exact ih _ y hy

theorem settleStops_nil_iff (rs : List Stop) (w : List Int64) :
    (settleStops rs w).1 = [] ↔ rs = [] := by
  cases rs <;> simp [settleStops]

theorem settleStops_count (rs : List Stop) (w : List Int64) (a : Int64) :
    ((settleStops rs w).2.1).count a + ((settleStops rs w).1.flatMap (·.settled)).count a =
      w.count a + (rs.flatMap (·.settled)).count a := by
  induction rs generalizing w with
  | nil => simp [settleStops]
  | cons r rs ih =>
    have h1 := ih (settleStop r w).2
    have h2 := settleStop_count r w a
    simp only [settleStops, List.flatMap_cons, List.count_append] at h1 ⊢
    omega

theorem settleStops_bound (rs : List Stop) (w : List Int64)
    (h : ∀ r ∈ rs, ∀ q ∈ r.settled, q < r.seq) :
    ∀ y ∈ (settleStops rs w).1, ∀ q ∈ y.settled, q < y.seq := by
  induction rs generalizing w with
  | nil => simp [settleStops]
  | cons r rs ih =>
    intro y hy
    simp only [settleStops, List.mem_cons] at hy
    rcases hy with rfl | hy
    · exact settleStop_bound r w (h r (List.mem_cons_self ..))
    · exact ih _ (fun x hx => h x (List.mem_cons_of_mem _ hx)) y hy

theorem settleStops_effects (rs : List Stop) (w : List Int64) :
    ∀ x ∈ (settleStops rs w).2.2, ∃ r ins, x = .completeStop r ins ∧
      ∃ y ∈ (settleStops rs w).1, y.seq = r ∧ y.completing = true ∧ y.settled = ins := by
  induction rs generalizing w with
  | nil => simp [settleStops]
  | cons r rs ih =>
    intro x hx
    simp only [settleStops, List.mem_append] at hx
    rcases hx with hx | hx
    · split at hx
      · simp at hx
      · simp only [List.mem_singleton] at hx
        exact ⟨_, _, hx, (settleStop r w).1, List.mem_cons_self .., by simp, by simp, rfl⟩
    · obtain ⟨r', ins, h1, y, hy, h2⟩ := ih _ x hx
      exact ⟨r', ins, h1, y, List.mem_cons_of_mem _ hy, h2⟩

theorem tryComplete_cases (s : State) :
    tryComplete s = (s, []) ∨
    (tryComplete s = ({ s with asking := newest s },
        [.endProcesses (newest s) (s.awaitingEvidence.map (·.incarnation))]) ∧
      quiet s = true ∧ s.stops ≠ [] ∧ s.awaitingEvidence ≠ []) ∨
    (tryComplete s = ({ s with
        stops := (settleStops s.stops s.waiting).1, waiting := (settleStops s.stops s.waiting).2.1 },
        (settleStops s.stops s.waiting).2.2) ∧
      quiet s = true ∧ s.stops ≠ [] ∧ s.awaitingEvidence = []) := by
  unfold tryComplete
  by_cases h1 : (s.stops.isEmpty || !quiet s) = true
  · exact Or.inl (by rw [ite_eq_left_of_eq_true _ _ (eq_true h1)])
  · rw [ite_eq_right_of_eq_false _ _ (eq_false h1)]
    simp only [Bool.or_eq_true, List.isEmpty_iff, Bool.not_eq_true', not_or, Bool.not_eq_false] at h1
    by_cases h2 : (!s.awaitingEvidence.isEmpty) = true
    · rw [ite_eq_left_of_eq_true _ _ (eq_true h2)]
      simp only [Bool.not_eq_true', List.isEmpty_eq_false_iff] at h2
      dsimp only
      split
      · exact Or.inr (Or.inl ⟨rfl, h1.2, h1.1, h2⟩)
      · exact Or.inl rfl
    · rw [ite_eq_right_of_eq_false _ _ (eq_false h2)]
      simp only [Bool.not_eq_true', List.isEmpty_eq_false_iff, Decidable.not_not] at h2
      exact Or.inr (Or.inr ⟨rfl, h1.2, h1.1, h2⟩)

theorem tryComplete_frame (s : State) :
    (tryComplete s).1.phase = s.phase ∧ (tryComplete s).1.cancel = s.cancel ∧
    (tryComplete s).1.calling = s.calling ∧ (tryComplete s).1.calls = s.calls ∧
    (tryComplete s).1.held = s.held ∧ (tryComplete s).1.awaiting = s.awaiting ∧
    (tryComplete s).1.awaitingEvidence = s.awaitingEvidence ∧
    (tryComplete s).1.compacting = s.compacting ∧ (tryComplete s).1.started = s.started ∧
    (tryComplete s).1.taken = s.taken ∧ (tryComplete s).1.joined = s.joined ∧
    (tryComplete s).1.turn = s.turn ∧ (tryComplete s).1.step = s.step ∧
    (tryComplete s).1.code = s.code ∧ (tryComplete s).1.lost = s.lost ∧
    (tryComplete s).1.floor = s.floor ∧ (tryComplete s).1.seq = s.seq ∧
    (tryComplete s).1.shown = s.shown ∧ (tryComplete s).1.endedBy = s.endedBy ∧
    (tryComplete s).1.method = s.method ∧ (tryComplete s).1.coversTo = s.coversTo ∧
    (tryComplete s).1.parent = s.parent ∧ (tryComplete s).1.evidenceRound = s.evidenceRound := by
  rcases tryComplete_cases s with h | ⟨h, -⟩ | ⟨h, -⟩ <;> rw [h] <;> simp

@[simp] theorem tryComplete_phase (s : State) : (tryComplete s).1.phase = s.phase := (tryComplete_frame s).1
@[simp] theorem tryComplete_cancel (s : State) : (tryComplete s).1.cancel = s.cancel := (tryComplete_frame s).2.1
@[simp] theorem tryComplete_calling (s : State) : (tryComplete s).1.calling = s.calling :=
  (tryComplete_frame s).2.2.1
@[simp] theorem tryComplete_calls (s : State) : (tryComplete s).1.calls = s.calls :=
  (tryComplete_frame s).2.2.2.1
@[simp] theorem tryComplete_held (s : State) : (tryComplete s).1.held = s.held :=
  (tryComplete_frame s).2.2.2.2.1
@[simp] theorem tryComplete_awaiting (s : State) : (tryComplete s).1.awaiting = s.awaiting :=
  (tryComplete_frame s).2.2.2.2.2.1
@[simp] theorem tryComplete_awaitingEvidence (s : State) :
    (tryComplete s).1.awaitingEvidence = s.awaitingEvidence := (tryComplete_frame s).2.2.2.2.2.2.1
@[simp] theorem tryComplete_compacting (s : State) : (tryComplete s).1.compacting = s.compacting :=
  (tryComplete_frame s).2.2.2.2.2.2.2.1
@[simp] theorem tryComplete_started (s : State) : (tryComplete s).1.started = s.started :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.1
@[simp] theorem tryComplete_taken (s : State) : (tryComplete s).1.taken = s.taken :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.1
@[simp] theorem tryComplete_joined (s : State) : (tryComplete s).1.joined = s.joined :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.1
@[simp] theorem tryComplete_turn (s : State) : (tryComplete s).1.turn = s.turn :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.1
@[simp] theorem tryComplete_step (s : State) : (tryComplete s).1.step = s.step :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.2.1
@[simp] theorem tryComplete_code (s : State) : (tryComplete s).1.code = s.code :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.2.2.1
@[simp] theorem tryComplete_lost (s : State) : (tryComplete s).1.lost = s.lost :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.2.2.2.1
@[simp] theorem tryComplete_seq (s : State) : (tryComplete s).1.seq = s.seq :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1
@[simp] theorem tryComplete_endedBy (s : State) : (tryComplete s).1.endedBy = s.endedBy :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1

theorem tryComplete_stops_nil (s : State) : (tryComplete s).1.stops = [] ↔ s.stops = [] := by
  rcases tryComplete_cases s with h | ⟨h, -⟩ | ⟨h, -⟩ <;> rw [h]
  · simp [settleStops_nil_iff]

theorem tryComplete_stops_seqs (s : State) :
    (tryComplete s).1.stops.map (·.seq) = s.stops.map (·.seq) := by
  rcases tryComplete_cases s with h | ⟨h, -⟩ | ⟨h, -⟩ <;> rw [h]
  · simp [settleStops_seqs]

theorem tryComplete_effects (s : State) :
    ∀ x ∈ (tryComplete s).2, (∃ r i, x = .endProcesses r i) ∨ ∃ r ins, x = .completeStop r ins := by
  rcases tryComplete_cases s with h | ⟨h, -⟩ | ⟨h, -⟩ <;> rw [h]
  · simp
  · simp
  · intro x hx
    obtain ⟨r, ins, h, -⟩ := settleStops_effects _ _ x hx
    exact Or.inr ⟨r, ins, h⟩

theorem resumeWaiting_cases (s : State) :
    resumeWaiting s = (s, []) ∨
    (resumeWaiting s = startTurn s s.waiting ∧
      (!blocked s && s.phase == .idle && !s.waiting.isEmpty) = true) := by
  unfold resumeWaiting
  split
  · rename_i h; exact Or.inr ⟨rfl, h⟩
  · exact Or.inl rfl

theorem resumeWaiting_frame (s : State) :
    (resumeWaiting s).1.stops = s.stops ∧ (resumeWaiting s).1.held = s.held ∧
    (resumeWaiting s).1.calls = s.calls ∧ (resumeWaiting s).1.awaiting = s.awaiting ∧
    (resumeWaiting s).1.awaitingEvidence = s.awaitingEvidence ∧
    (resumeWaiting s).1.compacting = s.compacting ∧ (resumeWaiting s).1.lost = s.lost ∧
    (resumeWaiting s).1.seq = s.seq := by
  rcases resumeWaiting_cases s with h | ⟨h, -⟩ <;> rw [h] <;> simp [startTurn]

@[simp] theorem resumeWaiting_stops (s : State) : (resumeWaiting s).1.stops = s.stops :=
  (resumeWaiting_frame s).1
@[simp] theorem resumeWaiting_held (s : State) : (resumeWaiting s).1.held = s.held :=
  (resumeWaiting_frame s).2.1
@[simp] theorem resumeWaiting_calls (s : State) : (resumeWaiting s).1.calls = s.calls :=
  (resumeWaiting_frame s).2.2.1
@[simp] theorem resumeWaiting_awaiting (s : State) : (resumeWaiting s).1.awaiting = s.awaiting :=
  (resumeWaiting_frame s).2.2.2.1
@[simp] theorem resumeWaiting_awaitingEvidence (s : State) :
    (resumeWaiting s).1.awaitingEvidence = s.awaitingEvidence := (resumeWaiting_frame s).2.2.2.2.1
@[simp] theorem resumeWaiting_compacting (s : State) :
    (resumeWaiting s).1.compacting = s.compacting := (resumeWaiting_frame s).2.2.2.2.2.1
@[simp] theorem resumeWaiting_lost (s : State) : (resumeWaiting s).1.lost = s.lost :=
  (resumeWaiting_frame s).2.2.2.2.2.2.1

theorem resumeWaiting_effects (s : State) :
    ∀ x ∈ (resumeWaiting s).2, ∃ t ins, x = .startTurn t ins := by
  rcases resumeWaiting_cases s with h | ⟨h, -⟩ <;> rw [h] <;> simp [startTurn]

@[simp] theorem thenComplete_fst (r : State × List Effect) :
    (thenComplete r).1 = (tryComplete r.1).1 := rfl
@[simp] theorem thenComplete_snd (r : State × List Effect) :
    (thenComplete r).2 = r.2 ++ (tryComplete r.1).2 := rfl

end AgentSession.Lemmas
