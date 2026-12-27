import Cores.AgentSession.Props


namespace AgentSession









private theorem step_of_lost (s : State) (e : Event) (h : s.lost = true) : step s e = (s, []) := by
  simp [step, h]
/-! ## Settling stops -/

@[simp] private theorem settleStop_seq (r : Stop) (w : List Int64) : (settleStop r w).1.seq = r.seq := by
  unfold settleStop; split <;> rfl

@[simp] private theorem settleStop_asked (r : Stop) (w : List Int64) : (settleStop r w).1.asked = r.asked := by
  unfold settleStop; split <;> rfl

@[simp] private theorem settleStop_completing (r : Stop) (w : List Int64) :
    (settleStop r w).1.completing = true := by
  unfold settleStop; split <;> simp_all

private theorem settleStop_count (r : Stop) (w : List Int64) (a : Int64) :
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

private theorem settleStop_bound (r : Stop) (w : List Int64) (h : ∀ q ∈ r.settled, q < r.seq) :
    ∀ q ∈ (settleStop r w).1.settled, q < (settleStop r w).1.seq := by
  unfold settleStop
  split
  · exact h
  · intro q hq
    simp only [List.partition_eq_filter_filter, List.mem_filter, decide_eq_true_eq] at hq
    exact hq.2

private theorem settleStops_seqs (rs : List Stop) (w : List Int64) :
    (settleStops rs w).1.map (·.seq) = rs.map (·.seq) := by
  induction rs generalizing w with
  | nil => rfl
  | cons r rs ih => simp [settleStops, ih]

private theorem settleStops_asked (rs : List Stop) (w : List Int64) :
    (settleStops rs w).1.map (·.asked) = rs.map (·.asked) := by
  induction rs generalizing w with
  | nil => rfl
  | cons r rs ih => simp [settleStops, ih]

private theorem settleStops_completing (rs : List Stop) (w : List Int64) :
    ∀ y ∈ (settleStops rs w).1, y.completing = true := by
  induction rs generalizing w with
  | nil => simp [settleStops]
  | cons r rs ih =>
    intro y hy
    simp only [settleStops, List.mem_cons] at hy
    rcases hy with rfl | hy
    · exact settleStop_completing _ _
    · exact ih _ y hy

private theorem settleStops_nil_iff (rs : List Stop) (w : List Int64) :
    (settleStops rs w).1 = [] ↔ rs = [] := by
  cases rs <;> simp [settleStops]

private theorem settleStops_count (rs : List Stop) (w : List Int64) (a : Int64) :
    ((settleStops rs w).2.1).count a + ((settleStops rs w).1.flatMap (·.settled)).count a =
      w.count a + (rs.flatMap (·.settled)).count a := by
  induction rs generalizing w with
  | nil => simp [settleStops]
  | cons r rs ih =>
    have h1 := ih (settleStop r w).2
    have h2 := settleStop_count r w a
    simp only [settleStops, List.flatMap_cons, List.count_append] at h1 ⊢
    omega

private theorem settleStops_bound (rs : List Stop) (w : List Int64)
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

private theorem settleStops_effects (rs : List Stop) (w : List Int64) :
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

/-! ## `tryComplete` -/

private theorem tryComplete_cases (s : State) :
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

/-- The fields `tryComplete` leaves as they are. -/
private theorem tryComplete_frame (s : State) :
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

@[simp] private theorem tryComplete_phase (s : State) : (tryComplete s).1.phase = s.phase := (tryComplete_frame s).1
@[simp] private theorem tryComplete_cancel (s : State) : (tryComplete s).1.cancel = s.cancel := (tryComplete_frame s).2.1
@[simp] private theorem tryComplete_calling (s : State) : (tryComplete s).1.calling = s.calling :=
  (tryComplete_frame s).2.2.1
@[simp] private theorem tryComplete_calls (s : State) : (tryComplete s).1.calls = s.calls :=
  (tryComplete_frame s).2.2.2.1
@[simp] private theorem tryComplete_held (s : State) : (tryComplete s).1.held = s.held :=
  (tryComplete_frame s).2.2.2.2.1
@[simp] private theorem tryComplete_awaiting (s : State) : (tryComplete s).1.awaiting = s.awaiting :=
  (tryComplete_frame s).2.2.2.2.2.1
@[simp] private theorem tryComplete_awaitingEvidence (s : State) :
    (tryComplete s).1.awaitingEvidence = s.awaitingEvidence := (tryComplete_frame s).2.2.2.2.2.2.1
@[simp] private theorem tryComplete_compacting (s : State) : (tryComplete s).1.compacting = s.compacting :=
  (tryComplete_frame s).2.2.2.2.2.2.2.1
@[simp] private theorem tryComplete_started (s : State) : (tryComplete s).1.started = s.started :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.1
@[simp] private theorem tryComplete_taken (s : State) : (tryComplete s).1.taken = s.taken :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.1
@[simp] private theorem tryComplete_joined (s : State) : (tryComplete s).1.joined = s.joined :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.1
@[simp] private theorem tryComplete_turn (s : State) : (tryComplete s).1.turn = s.turn :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.1
@[simp] private theorem tryComplete_step (s : State) : (tryComplete s).1.step = s.step :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.2.1
@[simp] private theorem tryComplete_code (s : State) : (tryComplete s).1.code = s.code :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.2.2.1
@[simp] private theorem tryComplete_lost (s : State) : (tryComplete s).1.lost = s.lost :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.2.2.2.1
@[simp] private theorem tryComplete_seq (s : State) : (tryComplete s).1.seq = s.seq :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1
@[simp] private theorem tryComplete_endedBy (s : State) : (tryComplete s).1.endedBy = s.endedBy :=
  (tryComplete_frame s).2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.2.1

private theorem tryComplete_stops_nil (s : State) : (tryComplete s).1.stops = [] ↔ s.stops = [] := by
  rcases tryComplete_cases s with h | ⟨h, -⟩ | ⟨h, -⟩ <;> rw [h]
  · simp [settleStops_nil_iff]

private theorem tryComplete_stops_seqs (s : State) :
    (tryComplete s).1.stops.map (·.seq) = s.stops.map (·.seq) := by
  rcases tryComplete_cases s with h | ⟨h, -⟩ | ⟨h, -⟩ <;> rw [h]
  · simp [settleStops_seqs]

/-- Every effect of `tryComplete` neither runs, kills nor compacts. -/
private theorem tryComplete_effects (s : State) :
    ∀ x ∈ (tryComplete s).2, (∃ r i, x = .endProcesses r i) ∨ ∃ r ins, x = .completeStop r ins := by
  rcases tryComplete_cases s with h | ⟨h, -⟩ | ⟨h, -⟩ <;> rw [h]
  · simp
  · simp
  · intro x hx
    obtain ⟨r, ins, h, -⟩ := settleStops_effects _ _ x hx
    exact Or.inr ⟨r, ins, h⟩

/-! ## `resumeWaiting` and `thenComplete` -/

private theorem resumeWaiting_cases (s : State) :
    resumeWaiting s = (s, []) ∨
    (resumeWaiting s = startTurn s s.waiting ∧
      (!blocked s && s.phase == .idle && !s.waiting.isEmpty) = true) := by
  unfold resumeWaiting
  split
  · rename_i h; exact Or.inr ⟨rfl, h⟩
  · exact Or.inl rfl

private theorem resumeWaiting_frame (s : State) :
    (resumeWaiting s).1.stops = s.stops ∧ (resumeWaiting s).1.held = s.held ∧
    (resumeWaiting s).1.calls = s.calls ∧ (resumeWaiting s).1.awaiting = s.awaiting ∧
    (resumeWaiting s).1.awaitingEvidence = s.awaitingEvidence ∧
    (resumeWaiting s).1.compacting = s.compacting ∧ (resumeWaiting s).1.lost = s.lost ∧
    (resumeWaiting s).1.seq = s.seq := by
  rcases resumeWaiting_cases s with h | ⟨h, -⟩ <;> rw [h] <;> simp [startTurn]

@[simp] private theorem resumeWaiting_stops (s : State) : (resumeWaiting s).1.stops = s.stops :=
  (resumeWaiting_frame s).1
@[simp] private theorem resumeWaiting_held (s : State) : (resumeWaiting s).1.held = s.held :=
  (resumeWaiting_frame s).2.1
@[simp] private theorem resumeWaiting_calls (s : State) : (resumeWaiting s).1.calls = s.calls :=
  (resumeWaiting_frame s).2.2.1
@[simp] private theorem resumeWaiting_awaiting (s : State) : (resumeWaiting s).1.awaiting = s.awaiting :=
  (resumeWaiting_frame s).2.2.2.1
@[simp] private theorem resumeWaiting_awaitingEvidence (s : State) :
    (resumeWaiting s).1.awaitingEvidence = s.awaitingEvidence := (resumeWaiting_frame s).2.2.2.2.1
@[simp] private theorem resumeWaiting_compacting (s : State) :
    (resumeWaiting s).1.compacting = s.compacting := (resumeWaiting_frame s).2.2.2.2.2.1
@[simp] private theorem resumeWaiting_lost (s : State) : (resumeWaiting s).1.lost = s.lost :=
  (resumeWaiting_frame s).2.2.2.2.2.2.1

private theorem resumeWaiting_effects (s : State) :
    ∀ x ∈ (resumeWaiting s).2, ∃ t ins, x = .startTurn t ins := by
  rcases resumeWaiting_cases s with h | ⟨h, -⟩ <;> rw [h] <;> simp [startTurn]

@[simp] private theorem thenComplete_fst (r : State × List Effect) :
    (thenComplete r).1 = (tryComplete r.1).1 := rfl
@[simp] private theorem thenComplete_snd (r : State × List Effect) :
    (thenComplete r).2 = r.2 ++ (tryComplete r.1).2 := rfl

/-! ## Which branch emits what -/

/-- An effect that neither runs, kills nor compacts. -/
def Effect.benign : Effect → Bool
  | .runTool _ | .killTool _ | .compact _ _ => false
  | _ => true

private theorem startTurn_benign (s : State) (i : List Int64) : ∀ x ∈ (startTurn s i).2, x.benign = true := by
  simp [startTurn, Effect.benign]

private theorem callModel_benign (s : State) : ∀ x ∈ (callModel s).2, x.benign = true := by
  unfold callModel; split <;> simp [Effect.benign]

private theorem endTurn_benign (s : State) (c : TurnCode) {b : String} :
    ∀ x ∈ (endTurn s c b).2, x.benign = true := by
  simp [endTurn, Effect.benign]

private theorem tryComplete_benign (s : State) : ∀ x ∈ (tryComplete s).2, x.benign = true := by
  intro x hx
  rcases tryComplete_effects s x hx with ⟨r, i, rfl⟩ | ⟨r, ins, rfl⟩ <;> rfl

private theorem resumeWaiting_benign (s : State) : ∀ x ∈ (resumeWaiting s).2, x.benign = true := by
  intro x hx
  obtain ⟨t, ins, rfl⟩ := resumeWaiting_effects s x hx
  rfl

private theorem afterClose_benign (s : State) : ∀ x ∈ (afterClose s).2, x.benign = true := by
  unfold afterClose
  split
  · split
    · exact endTurn_benign _ _
    · split
      · exact endTurn_benign _ _
      · exact callModel_benign _
  · simp

private theorem input_benign (s : State) (q : Int64) (w : Bool) : ∀ x ∈ (input s q w).2, x.benign = true := by
  unfold input
  split
  · simp
  · split
    · simp
    · exact startTurn_benign _ _

private theorem turnStarted_benign (s : State) (t : Int64) : ∀ x ∈ (turnStarted s t).2, x.benign = true := by
  unfold turnStarted
  split
  · split
    · exact endTurn_benign _ _
    · exact callModel_benign _
  · simp

private theorem addCalls_mem {t q : Int64} {cs : List Call} {tcs : List ToolCall} {x : Effect}
    (h : x ∈ (addCalls t q cs tcs).2) : ∃ id p, x = .planTool id p := by
  induction tcs generalizing cs with
  | nil => simp [addCalls] at h
  | cons tc rest ih =>
    unfold addCalls at h
    split at h
    · exact ih h
    · simp only [List.mem_cons] at h
      rcases h with h | h
      · exact ⟨_, _, h⟩
      · exact ih h

private theorem reply_benign (s : State) (q t k r : Int64) (calls : List ToolCall) (final : Bool)
    (fault : Fault) : ∀ x ∈ (reply s q t k r calls final fault).2, x.benign = true := by
  intro x hx
  unfold reply at hx
  split at hx
  · split at hx
    · exact endTurn_benign _ _ x hx
    · split at hx
      · exact afterClose_benign _ x hx
      · dsimp only at hx
        split at hx
        · obtain ⟨id, p, rfl⟩ := addCalls_mem hx
          rfl
        · split at hx
          · exact callModel_benign _ x hx
          · exact endTurn_benign _ _ x hx
  · simp at hx

private theorem toolResult_benign (s : State) (id : String) (q : Int64) (r : ResultStatus) :
    ∀ x ∈ (toolResult s id q r).2, x.benign = true := by
  intro x hx
  unfold toolResult at hx
  split at hx
  · simp at hx
  · split at hx
    · simp at hx
    · exact afterClose_benign _ x hx

private theorem cancelApplied_benign (s : State) (q t : Int64) (c : TurnCode) :
    ∀ x ∈ (cancelApplied s q t c).2, x.benign = true := by
  unfold cancelApplied
  split
  · exact afterClose_benign _
  · simp

private theorem turnEnded_benign (s : State) (q t : Int64) (c : TurnCode) :
    ∀ x ∈ (turnEnded s q t c).2, x.benign = true := by
  unfold turnEnded
  split
  · split
    · exact tryComplete_benign _
    · exact resumeWaiting_benign _
  · simp

private theorem stopTurn_mem (s : State) (code : TurnCode) :
    ∀ x ∈ (stopTurn s code).2, x.benign = true ∨ ∃ k, x = .killTool k := by
  unfold stopTurn
  split
  · split
    · intro x hx
      simp only [List.cons_append, List.mem_cons, List.mem_append, List.mem_map] at hx
      rcases hx with rfl | ⟨k, -, rfl⟩ | hx
      · exact Or.inl rfl
      · exact Or.inr ⟨k, rfl⟩
      · exact Or.inl (endTurn_benign _ _ x hx)
    · intro x hx
      simp only [List.mem_cons, List.mem_map] at hx
      rcases hx with rfl | ⟨k, -, rfl⟩
      · exact Or.inl rfl
      · exact Or.inr ⟨k, rfl⟩
  · simp

private theorem thenComplete_mem (r : State × List Effect)
    (h : ∀ x ∈ r.2, x.benign = true ∨ ∃ k, x = .killTool k) :
    ∀ x ∈ (thenComplete r).2, x.benign = true ∨ ∃ k, x = .killTool k := by
  intro x hx
  simp only [thenComplete_snd, List.mem_append] at hx
  rcases hx with hx | hx
  · exact h x hx
  · exact Or.inl (tryComplete_benign _ x hx)

private theorem toolPlanned_mem (s : State) (id : String) (ends : Bool) :
    ∀ x ∈ (toolPlanned s id ends).2,
      x = .runTool id ∧ s.cancel = .none ∧ mayRun s.calls id = true := by
  unfold toolPlanned
  repeat' split
  all_goals simp_all

private theorem limitReached_mem (s : State) (t : Int64) :
    ∀ x ∈ (limitReached s t).2, x.benign = true ∨ ∃ k, x = .killTool k := by
  unfold limitReached
  split
  · intro x hx
    simp only [List.mem_cons, List.mem_map] at hx
    rcases hx with rfl | ⟨k, -, rfl⟩
    · exact Or.inl rfl
    · exact Or.inr ⟨k, rfl⟩
  · simp

private theorem compactFailed_mem (s : State) (r stopping interrupted : Bool) :
    ∀ x ∈ (compactFailed s r stopping interrupted).2, x.benign = true ∨ ∃ k, x = .killTool k := by
  unfold compactFailed
  split
  · intro x hx; exact Or.inl (tryComplete_benign _ x hx)
  · exact thenComplete_mem _ (stopTurn_mem _ _)

private theorem stopRequested_mem (s : State) (q : Int64) (o : List String) :
    ∀ x ∈ (stopRequested s q o).2, x.benign = true ∨ ∃ k, x = .killTool k := by
  unfold stopRequested
  exact thenComplete_mem _ (stopTurn_mem _ _)

@[simp] private theorem completeRefused_effects (s : State) (r : Int64) : (completeRefused s r).2 = [] := by
  unfold completeRefused; split <;> rfl

private theorem contextFull_mem (s : State) (m : String) :
    ∀ x ∈ (contextFull s m).2, x.benign = true ∨
      (x = .compact m (boundary s) ∧ s.floor < boundary s ∧ boundary s ≤ s.seq ∧
        boundary s ≤ s.shown ∧ validBoundary s.calls (boundary s) = true) := by
  unfold contextFull
  dsimp only
  repeat' split
  all_goals simp_all [Effect.benign]

private theorem recoverCall_mem (s : State) (found : List String) (c : Call) :
    ∀ x ∈ (recoverCall s found c).2, x.benign = true ∨ x = .killTool c.id ∨
      (x = .runTool c.id ∧ s.cancel = .none ∧ mayRun s.calls c.id = true) := by
  unfold recoverCall
  repeat' split
  all_goals simp_all [Effect.benign]

private theorem recoverCalls_mem (s : State) (found : List String) (cs : List Call) :
    ∀ x ∈ (recoverCalls s found cs).2, x.benign = true ∨ (∃ k, x = .killTool k) ∨
      (∃ id, x = .runTool id ∧ s.cancel = .none ∧ mayRun s.calls id = true) := by
  induction cs with
  | nil => simp [recoverCalls]
  | cons c cs ih =>
    intro x hx
    simp only [recoverCalls, List.mem_append] at hx
    rcases hx with h | h
    · rcases recoverCall_mem s found c x h with h | h | h
      · exact Or.inl h
      · exact Or.inr (Or.inl ⟨_, h⟩)
      · exact Or.inr (Or.inr ⟨_, h⟩)
    · exact ih x h

/-- Recovering a call never ends a turn: the end comes from the phase, not from a call's record. -/
@[simp] private theorem recoverCalls_no_endTurn (s : State) (found : List String) (cs : List Call) :
    ∀ c ins y, .endTurn c ins y ∉ (recoverCalls s found cs).2 := by
  induction cs with
  | nil => simp [recoverCalls]
  | cons k ks ih =>
    intro c ins y h
    simp only [recoverCalls, List.mem_append] at h
    rcases h with h | h
    · revert h
      unfold recoverCall
      split <;> (try split) <;> (try split) <;> (try split) <;> simp
    · exact ih c ins y h

private theorem keepCompact_spec (s : State) (h : keepCompact s = true) :
    s.floor < s.coversTo ∧ s.coversTo ≤ s.seq ∧ s.coversTo ≤ s.shown ∧
      validBoundary s.calls s.coversTo = true := by
  simp only [keepCompact, Bool.and_eq_true, decide_eq_true_eq] at h
  exact ⟨h.1.1.1.1.2, h.1.1.1.2, h.1.1.2, h.2⟩

/-- Re-emitted completions of the completing stops are benign. -/
private theorem repeatStops_benign (l : List Stop) :
    ∀ x ∈ (repeatStops l).2.2, x.benign = true := by
  induction l with
  | nil => simp [repeatStops]
  | cons r rs ih =>
    simp only [repeatStops]
    split
    · intro x hx
      simp only [List.mem_cons] at hx
      rcases hx with rfl | hx
      · rfl
      · exact ih x hx
    · exact ih

private theorem repeats_benign (c : Prop) [Decidable c] (l : List Stop) :
    ∀ x ∈ (if c then repeatStops l else (l, [], [])).2.2, x.benign = true := by
  intro x hx
  by_cases h : c
  · simp only [h, ite_true] at hx
    exact repeatStops_benign l x hx
  · simp [h] at hx

private theorem recovered_mem (s : State) (live exited : List String) :
    ∀ x ∈ (recovered s live exited).2, x.benign = true ∨ (∃ k, x = .killTool k) ∨
      (∃ id, x = .runTool id ∧ s.cancel = .none ∧ mayRun s.calls id = true) ∨
      (x = .compact s.method s.coversTo ∧ s.floor < s.coversTo ∧ s.coversTo ≤ s.seq ∧
        s.coversTo ≤ s.shown ∧ validBoundary s.calls s.coversTo = true) := by
  intro x hx
  unfold recovered at hx
  simp only [List.mem_append] at hx
  rcases hx with ((((((h | h) | h) | h) | h) | h) | h)
  · split at h <;> simp_all [Effect.benign]
  · split at h <;> simp_all [Effect.benign]
  · rcases recoverCalls_mem s _ _ x h with h | h | h
    · exact Or.inl h
    · exact Or.inr (Or.inl h)
    · exact Or.inr (Or.inr (Or.inl h))
  · repeat' split at h
    all_goals simp_all [Effect.benign]
  · split at h
    · simp_all [Effect.benign]
    · split at h
      · rename_i hk
        simp only [List.mem_cons, List.not_mem_nil, or_false] at h
        exact Or.inr (Or.inr (Or.inr ⟨h, keepCompact_spec s hk⟩))
      · simp at h
  · exact Or.inl (repeats_benign _ _ x h)
  · exact Or.inl (tryComplete_benign _ x h)

/-- What a step can emit: nothing once the lease is lost; else effects that neither run, kill nor
compact, a `RunTool` only of a call the state knows and holds no sign of having started (and no
cancel), a `KillTool`, or a `Compact` above the newest checkpoint that splits no call. -/
private theorem step_mem (s : State) (e : Event) (x : Effect) (hx : x ∈ (step s e).2) :
    s.lost = false ∧ (x.benign = true ∨
      (∃ id, x = .runTool id ∧ s.cancel = .none ∧ mayRun s.calls id = true ∧
        ∀ i, e.reports i = false) ∨
      (∃ k, x = .killTool k) ∨
      (∃ m b, x = .compact m b ∧ s.floor < b ∧ b ≤ s.seq ∧ b ≤ s.shown ∧
        validBoundary s.calls b = true)) := by
  unfold step at hx
  split at hx
  · simp at hx
  · rename_i hl
    refine ⟨by simpa using hl, ?_⟩
    have fresh : ∀ (q : Int64) (f : State → State × List Effect),
        (∀ s', ∀ y ∈ (f s').2, y.benign = true ∨ ∃ k, y = .killTool k) →
        x ∈ (seqOfFresh s q f).2 → x.benign = true ∨ ∃ k, x = .killTool k := by
      intro q f hf hx
      simp only [seqOfFresh] at hx
      split at hx
      · exact hf _ x hx
      · simp at hx
    have bk : (x.benign = true ∨ ∃ k, x = .killTool k) →
        (x.benign = true ∨ (∃ id, x = .runTool id ∧ s.cancel = .none ∧ mayRun s.calls id = true ∧
          ∀ i, e.reports i = false) ∨ (∃ k, x = .killTool k) ∨
        (∃ m b, x = .compact m b ∧ s.floor < b ∧ b ≤ s.seq ∧ b ≤ s.shown ∧
          validBoundary s.calls b = true)) :=
      fun h => h.elim Or.inl fun h => Or.inr (Or.inr (Or.inl h))
    have tc : ∀ (q : Int64) (f : State → State), x ∈ (seqOfFresh s q fun s' => tryComplete (f s')).2 →
        x.benign = true ∨ ∃ k, x = .killTool k :=
      fun q f hx => fresh q _ (fun s' y hy => Or.inl (tryComplete_benign _ y hy)) hx
    have rw' : ∀ (q : Int64) (f : State → State), x ∈ (seqOfFresh s q fun s' => resumeWaiting (f s')).2 →
        x.benign = true ∨ ∃ k, x = .killTool k :=
      fun q f hx => fresh q _ (fun s' y hy => Or.inl (resumeWaiting_benign _ y hy)) hx
    cases e with
    | opened p => simp at hx
    | input q w => exact bk (fresh q _ (fun s' y hy => Or.inl (input_benign s' q w y hy)) hx)
    | turnStarted q t => exact bk (fresh q _ (fun s' y hy => Or.inl (turnStarted_benign s' t y hy)) hx)
    | reply q t k r calls final fault =>
      exact bk (fresh q _ (fun s' y hy => Or.inl (reply_benign s' q t k r calls final fault y hy)) hx)
    | toolPlanned q id ends =>
      simp only [seqOfFresh] at hx
      split at hx
      · obtain ⟨h1, h2, h3⟩ := toolPlanned_mem _ _ _ x hx
        exact Or.inr (Or.inl ⟨id, h1, h2, h3, fun _ => rfl⟩)
      · simp at hx
    | toolStarted q id i => simp at hx
    | toolResult q id st => exact Or.inl (toolResult_benign _ _ _ st x hx)
    | cancelRequested q => exact bk (fresh q _ (fun s' => stopTurn_mem s' .cancelled) hx)
    | limitReached t => exact bk (limitReached_mem _ _ x hx)
    | cancelApplied q t c =>
      exact bk (fresh q _ (fun s' y hy => Or.inl (cancelApplied_benign s' q t c y hy)) hx)
    | turnEnded q t c => exact bk (fresh q _ (fun s' y hy => Or.inl (turnEnded_benign s' q t c y hy)) hx)
    | checkpoint q c => exact bk (tc q (checkpoint · c) hx)
    | leaseLost => simp at hx
    | compactFailed r stopping interrupted => exact bk (compactFailed_mem _ r stopping interrupted x hx)
    | recovered live exited missing =>
      rcases recovered_mem _ _ _ x hx with h | h | ⟨id, h1, h2, h3⟩ | ⟨h1, h2, h3, h4, h5⟩
      · exact Or.inl h
      · exact Or.inr (Or.inr (Or.inl h))
      · exact Or.inr (Or.inl ⟨id, h1, h2, h3, fun _ => rfl⟩)
      · exact Or.inr (Or.inr (Or.inr ⟨_, _, h1, h2, h3, h4, h5⟩))
    | contextFull m =>
      rcases contextFull_mem _ _ x hx with h | ⟨h1, h2, h3, h4, h5⟩
      · exact Or.inl h
      · exact Or.inr (Or.inr (Or.inr ⟨_, _, h1, h2, h3, h4, h5⟩))
    | stopRequested q o => exact bk (fresh q _ (fun s' => stopRequested_mem s' q o) hx)
    | childrenStopping q r c => exact bk (tc q (fun s' => { s' with
        stops := markAsked s'.stops r, awaiting := addChildren s'.awaiting c }) hx)
    | childStopped q c r => exact bk (tc q (fun s' => { s' with awaiting := removeChild s'.awaiting c r }) hx)
    | stopComplete q r =>
      exact bk (fresh q _ (fun s' y hy => Or.inl (resumeWaiting_benign _ y hy)) hx)
    | holdSet q o =>
      exact bk (fresh q _ (fun s' => stopTurn_mem { s' with held := holdUnion s'.held o } .cancelled) hx)
    | holdReleased q o =>
      exact bk (rw' q (fun s' => { s' with held := s'.held.filter (· != o) }) hx)
    | processesEnded q i g c sc =>
      exact bk (fresh q _ (fun s' y hy => Or.inl (tryComplete_benign _ y hy)) hx)
    | processesLost q i => exact bk (fresh q _ (fun s' y hy => by simp [processesLost] at hy) hx)
    | callsFenced q i => exact bk (fresh q _ (fun s' y hy => Or.inl (tryComplete_benign _ y hy)) hx)
    | evidenceAsked q r u => exact bk (fresh q _ (fun s' y hy => by simp at hy) hx)
    | completeRefused r => simp at hx
    | retryStops => exact Or.inl (tryComplete_benign _ x hx)
    | launchReserved q i => exact bk (fresh q _ (fun s' y hy => by simp at hy) hx)

/-! ## checkpointKeepsPairs -/

private theorem splits_iff (c : Call) (b : Int64) : splits c b = true ↔ Splits c b := by
  simp [splits, Splits]

private theorem validBoundary_iff (cs : List Call) (b : Int64) :
    validBoundary cs b = true ↔ ∀ c ∈ cs, ¬ Splits c b := by
  unfold validBoundary
  rw [List.all_eq_true]
  refine forall_congr' fun c => imp_congr_right fun _ => ?_
  rw [← splits_iff]
  cases splits c b <;> simp

private theorem addCalls_append (t q : Int64) (cs : List Call) (tcs : List ToolCall) :
    ∃ d, (addCalls t q cs tcs).1 = cs ++ d := by
  induction tcs generalizing cs with
  | nil => exact ⟨[], by simp [addCalls]⟩
  | cons tc rest ih =>
    unfold addCalls
    split
    · exact ih cs
    · obtain ⟨d, hd⟩ := ih (cs ++ [⟨tc.id, tc.placement, t, .planning, q, 0, false⟩])
      exact ⟨⟨tc.id, tc.placement, t, .planning, q, 0, false⟩ :: d, by simp [hd]⟩

/-- Each call a reply plans is recorded with `opened` = the reply's seq. -/
private theorem addCalls_planned (t q : Int64) (cs : List Call) (tcs : List ToolCall) (id : String)
    (p : Placement) (h : .planTool id p ∈ (addCalls t q cs tcs).2) :
    ∃ c ∈ (addCalls t q cs tcs).1, c.id = id ∧ c.opened = q ∧ c.status = .planning := by
  induction tcs generalizing cs with
  | nil => simp [addCalls] at h
  | cons tc rest ih =>
    by_cases hk : known cs tc.id = true
    · simp only [addCalls, hk, ↓reduceIte] at h ⊢
      exact ih cs h
    · simp only [addCalls, hk, Bool.false_eq_true, ↓reduceIte, List.mem_cons] at h ⊢
      rcases h with h | h
      · simp only [Effect.planTool.injEq] at h
        obtain ⟨rfl, -⟩ := h
        obtain ⟨d, hd⟩ := addCalls_append t q (cs ++ [⟨tc.id, tc.placement, t, .planning, q, 0, false⟩]) rest
        rw [hd]
        exact ⟨⟨tc.id, tc.placement, t, .planning, q, 0, false⟩, by simp, rfl, rfl, rfl⟩
      · exact ih _ h

private theorem afterClose_no_plan (s : State) (id : String) (p : Placement) :
    .planTool id p ∉ (afterClose s).2 := by
  unfold afterClose callModel
  repeat' split
  all_goals simp_all [endTurn]

private theorem reply_planned (s : State) (q t k r : Int64) (cs : List ToolCall) (f : Bool)
    (u : Fault) (id : String) (p : Placement) (h : .planTool id p ∈ (reply s q t k r cs f u).2) :
    ∃ c ∈ (reply s q t k r cs f u).1.calls, c.id = id ∧ c.opened = q ∧ c.status = .planning := by
  unfold reply at h ⊢
  by_cases h1 : (s.phase == .running && s.calling && t == s.turn && k == s.step) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h1)] at h ⊢
    by_cases h2 : (u != .none) = true
    · rw [ite_eq_left_of_eq_true _ _ (eq_true h2)] at h
      simp [endTurn] at h
    · rw [ite_eq_right_of_eq_false _ _ (eq_false h2)] at h ⊢
      by_cases hb : (blocked s || s.cancel != .none) = true
      · rw [ite_eq_left_of_eq_true _ _ (eq_true hb)] at h
        exact absurd h (afterClose_no_plan _ _ _)
      · rw [ite_eq_right_of_eq_false _ _ (eq_false hb)] at h ⊢
        dsimp only at h ⊢
        by_cases h3 : ((addCalls s.turn q s.calls cs).2 != []) = true
        · rw [ite_eq_left_of_eq_true _ _ (eq_true h3)] at h ⊢
          exact addCalls_planned _ _ _ _ _ _ h
        · rw [ite_eq_right_of_eq_false _ _ (eq_false h3)] at h
          by_cases h4 : (!f || (markShown (replied s r u) r u).waiting != []) = true
          · rw [ite_eq_left_of_eq_true _ _ (eq_true h4)] at h
            unfold callModel at h
            split at h <;> simp at h
          · rw [ite_eq_right_of_eq_false _ _ (eq_false h4)] at h
            simp [endTurn] at h
  · rw [ite_eq_right_of_eq_false _ _ (eq_false h1)] at h
    simp at h

theorem checkpointKeepsPairs : CheckpointKeepsPairs step := by
  refine ⟨?_, ?_⟩
  · intro s e m b hx
    obtain ⟨-, h⟩ := step_mem s e _ hx
    rcases h with h | ⟨_, h, -⟩ | ⟨_, h⟩ | ⟨m', b', h, h1, h2, h3, h4⟩
    · simp [Effect.benign] at h
    · simp at h
    · simp at h
    · simp only [Effect.compact.injEq] at h
      obtain ⟨-, rfl⟩ := h
      exact ⟨h1, h2, h3, (validBoundary_iff _ _).mp h4⟩
  · intro s q t k r cs f u id p h
    by_cases hl : s.lost = true
    · simp [step, hl] at h
    · have hl' : s.lost = false := by simpa using hl
      by_cases hq : s.seq < q
      · have hs : step s (.reply q t k r cs f u) = reply { s with seq := q } q t k r cs f u := by
          simp [step, hl', seqOfFresh, hq]
        rw [hs] at h ⊢
        exact reply_planned _ _ _ _ _ _ _ _ _ _ h
      · simp [step, hl', seqOfFresh, hq] at h

/-! ## noSecondRun -/

/-- Every call `a` knows as started, marked or done, `b` knows so too. -/
def Keeps (a b : List Call) : Prop :=
  ∀ id, startedOrDone a id = true → startedOrDone b id = true

private theorem keeps_refl (a : List Call) : Keeps a a := fun _ h => h

private theorem keeps_of_eq {a b : List Call} (h : a = b) : Keeps a b := h ▸ keeps_refl a

private theorem keeps_append (a d : List Call) : Keeps a (a ++ d) := by
  intro id h
  simp only [startedOrDone, List.any_append, Bool.or_eq_true] at h ⊢
  exact Or.inl h

private theorem keeps_map (a : List Call) (f : Call → Call)
    (hf : ∀ c, c.status.settled = true → (f c).status.settled = true ∧ (f c).id = c.id) :
    Keeps a (a.map f) := by
  intro id h
  simp only [startedOrDone, List.any_map, List.any_eq_true, Function.comp_apply, Bool.and_eq_true,
    beq_iff_eq] at h ⊢
  obtain ⟨c, hc, hid, hs⟩ := h
  exact ⟨c, hc, (hf c hs).2.trans hid, (hf c hs).1⟩

private theorem recoverCalls_map (s : State) (found : List String) (cs : List Call) :
    (recoverCalls s found cs).1 = cs.map fun c => (recoverCall s found c).1 := by
  induction cs with
  | nil => rfl
  | cons c cs ih => simp [recoverCalls, ih]

private theorem recoverCall_settled (s : State) (found : List String) (c : Call) (h : c.status.settled = true) :
    (recoverCall s found c).1.status.settled = true ∧ (recoverCall s found c).1.id = c.id := by
  unfold recoverCall
  split <;> (try split) <;> (try split) <;> (try split) <;> simp_all [CallStatus.settled]

/-- A turn's end settles its input lists and nothing else. -/
@[simp] private theorem settleInputs_calls (s : State) (c : TurnCode) :
    (settleInputs s c).calls = s.calls := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_cancel (s : State) (c : TurnCode) :
    (settleInputs s c).cancel = s.cancel := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_phase (s : State) (c : TurnCode) :
    (settleInputs s c).phase = s.phase := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_seq (s : State) (c : TurnCode) :
    (settleInputs s c).seq = s.seq := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_turn (s : State) (c : TurnCode) :
    (settleInputs s c).turn = s.turn := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_step (s : State) (c : TurnCode) :
    (settleInputs s c).step = s.step := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_started (s : State) (c : TurnCode) :
    (settleInputs s c).started = s.started := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_waiting (s : State) (c : TurnCode) :
    (settleInputs s c).waiting = s.waiting := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_calling (s : State) (c : TurnCode) :
    (settleInputs s c).calling = s.calling := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_lost (s : State) (c : TurnCode) :
    (settleInputs s c).lost = s.lost := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_floor (s : State) (c : TurnCode) :
    (settleInputs s c).floor = s.floor := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_coversTo (s : State) (c : TurnCode) :
    (settleInputs s c).coversTo = s.coversTo := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_compacting (s : State) (c : TurnCode) :
    (settleInputs s c).compacting = s.compacting := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_method (s : State) (c : TurnCode) :
    (settleInputs s c).method = s.method := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_parent (s : State) (c : TurnCode) :
    (settleInputs s c).parent = s.parent := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_code (s : State) (c : TurnCode) :
    (settleInputs s c).code = s.code := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_endedBy (s : State) (c : TurnCode) :
    (settleInputs s c).endedBy = s.endedBy := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_stops (s : State) (c : TurnCode) :
    (settleInputs s c).stops = s.stops := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_held (s : State) (c : TurnCode) :
    (settleInputs s c).held = s.held := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_awaiting (s : State) (c : TurnCode) :
    (settleInputs s c).awaiting = s.awaiting := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_awaitingEvidence (s : State) (c : TurnCode) :
    (settleInputs s c).awaitingEvidence = s.awaitingEvidence := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_shown (s : State) (c : TurnCode) :
    (settleInputs s c).shown = s.shown := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem stopTurn_calls (s : State) (code : TurnCode) :
    (stopTurn s code).1.calls = s.calls := by
  unfold stopTurn
  split
  · split <;> simp [endTurn, stoppedState]
  · rfl

/-- Under a standing cancel a stop changes nothing. -/
private theorem stopTurn_of_cancel (s : State) (code : TurnCode) (h : s.cancel ≠ .none) :
    stopTurn s code = (s, []) := by
  unfold stopTurn
  rw [ite_eq_right_of_eq_false _ _ (eq_false (by simp [h]))]

@[simp] private theorem advance_calls (s : State) (q : Int64) : (advance s q).calls = s.calls := by
  unfold advance; split <;> rfl

@[simp] private theorem advance_cancel (s : State) (q : Int64) : (advance s q).cancel = s.cancel := by
  unfold advance; split <;> rfl

/-- A `tool_started` updates the call it names, or remembers it as done, and records the
incarnation's evidence wait. -/
private theorem toolStarted_calls (s : State) (id : String) (q : Int64) (i : Incarnation) :
    (toolStarted s id q i).calls = if known s.calls id then s.calls.map (fun c =>
        if c.id == id && (c.status == .planning || c.status == .planned) then
          { c with status := .started } else c)
      else s.calls ++ [tombstone s id q] := by
  unfold toolStarted
  dsimp only
  split <;> split <;> rfl

@[simp] private theorem toolStarted_cancel (s : State) (id : String) (q : Int64) (i : Incarnation) :
    (toolStarted s id q i).cancel = s.cancel := by
  unfold toolStarted
  dsimp only
  split <;> split <;> rfl

/-- A `turn_ended` of the current turn closes the calls that never started, and changes no call
otherwise. -/
private theorem turnEnded_calls (s : State) (q t : Int64) (c : TurnCode) :
    (turnEnded s q t c).1.calls =
      if s.phase != .idle && t == s.turn then closeUnstarted s.calls q else s.calls := by
  unfold turnEnded
  by_cases h1 : (s.phase != .idle && t == s.turn) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h1), ite_eq_left_of_eq_true _ _ (eq_true h1)]
    split <;> simp [endedState]
  · rw [ite_eq_right_of_eq_false _ _ (eq_false h1), ite_eq_right_of_eq_false _ _ (eq_false h1)]

/-- `resumeWaiting` keeps the cancel, or starts the next turn. -/
private theorem resumeWaiting_cancel (s : State) :
    (resumeWaiting s).1.cancel = s.cancel ∨ ∃ t ins, (resumeWaiting s).2 = [.startTurn t ins] := by
  rcases resumeWaiting_cases s with h | ⟨h, -⟩
  · exact Or.inl (by rw [h])
  · exact Or.inr ⟨_, _, by rw [h]; rfl⟩

/-- A `turn_ended` keeps the stop that stands, or starts the next turn. -/
private theorem turnEnded_cancel (s : State) (q t : Int64) (c : TurnCode) :
    (turnEnded s q t c).1.cancel = s.cancel ∨
      ∃ t' ins, (turnEnded s q t c).2 = [.startTurn t' ins] := by
  unfold turnEnded
  by_cases h1 : (s.phase != .idle && t == s.turn) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h1)]
    split
    · exact Or.inl (by simp [endedState, apply_ite State.cancel])
    · rcases resumeWaiting_cancel (endedState s q c) with h | h
      · exact Or.inl (by rw [h]; simp [endedState, apply_ite State.cancel])
      · exact Or.inr h
  · rw [ite_eq_right_of_eq_false _ _ (eq_false h1)]; exact Or.inl rfl

private theorem keeps_closeUnstarted (cs : List Call) (q : Int64) : Keeps cs (closeUnstarted cs q) := by
  unfold closeUnstarted
  exact keeps_map _ _ (by intro c hs; split <;> simp_all [CallStatus.settled])

@[simp] private theorem callModel_calls (s : State) : (callModel s).1.calls = s.calls := by
  unfold callModel; split <;> rfl

@[simp] private theorem callModel_cancel (s : State) : (callModel s).1.cancel = s.cancel := by
  unfold callModel; split <;> rfl

private theorem afterClose_fields (s : State) :
    (afterClose s).1.calls = s.calls ∧ (afterClose s).1.cancel = s.cancel := by
  unfold afterClose
  split
  · split
    · simp [endTurn]
    · split <;> simp [endTurn]
  · simp

/-- Only a checkpoint forgets a call; every other step keeps each call it knows as settled. -/
private theorem step_keeps (s : State) (e : Event) (hc : e.isCheckpoint = false) :
    Keeps s.calls (step s e).1.calls := by
  have fresh : ∀ (q : Int64) (f : State → State × List Effect),
      (∀ s', Keeps s'.calls (f s').1.calls) → Keeps s.calls (seqOfFresh s q f).1.calls := by
    intro q f hf
    unfold seqOfFresh
    split
    · exact hf { s with seq := q }
    · exact keeps_refl _
  have same : ∀ (q : Int64) (f : State → State × List Effect),
      (∀ s', (f s').1.calls = s'.calls) → Keeps s.calls (seqOfFresh s q f).1.calls :=
    fun q f hf => fresh q f fun s' => keeps_of_eq (hf s').symm
  unfold step
  split
  · exact keeps_refl _
  · cases e with
    | checkpoint q c => simp [Event.isCheckpoint] at hc
    | opened p => exact keeps_refl _
    | leaseLost => exact keeps_refl _
    | compactFailed r stopping interrupted =>
      simp only [compactFailed]
      split <;> simp [thenComplete_fst, stopTurn_calls, keeps_refl]
    | contextFull m =>
      simp only [contextFull]
      repeat' split
      all_goals exact keeps_refl _
    | recovered live exited missing =>
      simp only [recovered, tryComplete_calls, recoverCalls_map]
      exact keeps_map _ _ (recoverCall_settled _ _)
    | toolStarted q id i =>
      rw [toolStarted_calls, advance_calls]
      split
      · refine keeps_map _ _ ?_
        intro c hs
        split <;> simp_all [CallStatus.settled]
      · exact keeps_append _ _
    | toolResult q id st =>
      simp only [toolResult, advance]
      split
      · split
        · exact keeps_append _ _
        · split
          · exact keeps_refl _
          · rw [(afterClose_fields _).1]
            exact keeps_map _ _ (by intro c hs; split <;> simp_all [CallStatus.settled])
      · split
        · exact keeps_append _ _
        · split
          · exact keeps_refl _
          · rw [(afterClose_fields _).1]
            exact keeps_map _ _ (by intro c hs; split <;> simp_all [CallStatus.settled])
    | input q w =>
      simp only [seqOfFresh, input, startTurn]
      split
      · split
        · exact keeps_refl _
        · split <;> exact keeps_refl _
      · exact keeps_refl _
    | turnStarted q t =>
      simp only [seqOfFresh, turnStarted]
      repeat' split
      all_goals first
        | exact keeps_of_eq (by simp [endTurn])
        | exact keeps_refl _
    | reply q t k r calls final fault =>
      simp only [seqOfFresh, reply]
      repeat' split
      all_goals first
        | (apply keeps_of_eq; simp [endTurn, replied, markShown, (afterClose_fields _).1]; done)
        | exact keeps_refl _
        | (obtain ⟨d, hd⟩ := addCalls_append (s.turn) q s.calls calls
           simp only [hd]
           exact keeps_append _ _)
    | toolPlanned q id ends =>
      simp only [seqOfFresh, toolPlanned]
      split
      · split
        · exact keeps_map _ _ (by intro c hs; split <;> simp_all [CallStatus.settled])
        · exact keeps_refl _
      · exact keeps_refl _
    | cancelRequested q => exact same q _ fun s' => stopTurn_calls _ _
    | cancelApplied q t c =>
      simp only [seqOfFresh, cancelApplied]
      split
      · split
        · rw [(afterClose_fields _).1]
          exact keeps_closeUnstarted _ _
        · exact keeps_refl _
      · exact keeps_refl _
    | turnEnded q t c =>
      refine fresh q _ fun s' => ?_
      rw [turnEnded_calls]
      split
      · exact keeps_closeUnstarted _ _
      · exact keeps_refl _
    | limitReached t =>
      simp only [limitReached]
      split <;> exact keeps_refl _
    | stopRequested q o =>
      exact same q _ fun s' => by simp [stopRequested]
    | childrenStopping q r c => exact same q _ fun s' => by simp [childrenStopping]
    | childStopped q c r => exact same q _ fun s' => by simp [childStopped]
    | stopComplete q r => exact same q _ fun s' => by simp [stopComplete]
    | holdSet q o => exact same q _ fun s' => by simp [holdSet]
    | holdReleased q o => exact same q _ fun s' => by simp [holdReleased]
    | processesEnded q i g c sc => exact same q _ fun s' => by simp [processesEnded]
    | processesLost q i => exact same q _ fun s' => by simp [processesLost]
    | callsFenced q i => exact same q _ fun s' => by simp [callsFenced]
    | evidenceAsked q r u => exact same q _ fun s' => by simp [evidenceAsked]; split <;> rfl
    | completeRefused r =>
      simp only [completeRefused]
      split <;> exact keeps_refl _
    | retryStops => exact keeps_of_eq (tryComplete_calls _).symm
    | launchReserved q i => exact same q _ fun s' => by simp [noteIncarnation]

private theorem known_iff (cs : List Call) (id : String) : known cs id = true ↔ ∃ c ∈ cs, c.id = id := by
  simp [known]

/-- A map that leaves each call of `id` settled leaves `id` settled, where the list knows it. -/
private theorem settles_map (cs : List Call) (id : String) (f : Call → Call) (hk : known cs id = true)
    (hf : ∀ c ∈ cs, c.id = id → (f c).id = id ∧ (f c).status.settled = true) :
    startedOrDone (cs.map f) id = true := by
  obtain ⟨d, hd, hid⟩ := (known_iff _ _).mp hk
  simp only [startedOrDone, List.any_map, List.any_eq_true, Function.comp_apply, Bool.and_eq_true,
    beq_iff_eq]
  exact ⟨d, hd, hf d hd hid⟩

private theorem tombstone_settles (s : State) (cs : List Call) (id : String) (q : Int64) :
    startedOrDone (cs ++ [tombstone s id q]) id = true := by
  simp [startedOrDone, tombstone, CallStatus.settled]

private theorem noOpen_settles (cs : List Call) (id : String) (hk : known cs id = true)
    (ho : hasOpen cs id = false) : startedOrDone cs id = true := by
  obtain ⟨d, hd, hid⟩ := (known_iff _ _).mp hk
  simp only [hasOpen, List.any_eq_false, Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, not_and,
    Decidable.not_not] at ho
  simp only [startedOrDone, List.any_eq_true, Bool.and_eq_true, beq_iff_eq]
  exact ⟨d, hd, hid, by simp [ho d hd hid, CallStatus.settled]⟩

private theorem toolStarted_settles (s : State) (id : String) (q : Int64) (i : Incarnation) :
    startedOrDone (toolStarted s id q i).calls id = true := by
  rw [toolStarted_calls]
  split
  · rename_i hk
    refine settles_map _ _ _ hk fun c _ hc => ⟨by split <;> simp [hc], ?_⟩
    split
    · rfl
    · cases hs : c.status <;> simp_all [CallStatus.settled]
  · exact tombstone_settles _ _ _ _

private theorem toolResult_settles (s : State) (id : String) (q : Int64) (r : ResultStatus) :
    startedOrDone (toolResult s id q r).1.calls id = true := by
  unfold toolResult
  split
  · exact tombstone_settles _ _ _ _
  · rename_i hk
    simp only [Bool.not_eq_true', Bool.not_eq_false] at hk
    split
    · rename_i ho
      simp only [Bool.not_eq_true'] at ho
      exact noOpen_settles _ _ hk ho
    · rw [(afterClose_fields _).1]
      refine settles_map _ _ _ hk fun c _ hc => ⟨by split <;> simp [hc], ?_⟩
      split
      · rfl
      · simp_all [CallStatus.settled]

/-- A fact that a call started or finished leaves it settled in the state, whatever the state knew. -/
private theorem step_reports (s : State) (e : Event) (id : String) (h : e.reports id = true) :
    startedOrDone (step s e).1.calls id = true ∨ (step s e).1.lost = true := by
  unfold step
  split
  · rename_i hl
    exact Or.inr hl
  · left
    cases e with
    | toolStarted q c i =>
      simp only [Event.reports, beq_iff_eq] at h
      subst h
      exact toolStarted_settles _ _ _ _
    | toolResult q c st =>
      simp only [Event.reports, beq_iff_eq] at h
      subst h
      exact toolResult_settles _ _ _ st
    | _ => simp [Event.reports] at h

private theorem mayRun_unsettled (cs : List Call) (id : String) (h : mayRun cs id = true) :
    startedOrDone cs id = false := by
  simp only [mayRun, Bool.and_eq_true, List.all_eq_true, Bool.or_eq_true, bne_iff_ne, ne_eq,
    beq_iff_eq] at h
  simp only [startedOrDone, List.any_eq_false, Bool.and_eq_true, beq_iff_eq, not_and]
  intro c hc hid
  rcases h.1 c hc with (h1 | h1) | h1
  · exact absurd hid h1
  · simp [h1, CallStatus.settled]
  · simp [h1, CallStatus.settled]

theorem noSecondRun : NoSecondRun step := by
  intro s pre e id hpre hrun
  have key : ∀ (pre : List Event) (s : State), (∀ x ∈ pre, x.isCheckpoint = false) →
      (startedOrDone s.calls id = true ∨ s.lost = true ∨ ∃ x ∈ pre, x.reports id = true) →
      (startedOrDone (runWith step s pre).1.calls id = true ∨ (runWith step s pre).1.lost = true) := by
    intro pre
    induction pre with
    | nil =>
      intro s _ h
      simpa [runWith] using h
    | cons x xs ih =>
      intro s hc h
      simp only [runWith]
      apply ih _ (fun y hy => hc y (List.mem_cons_of_mem _ hy))
      rcases h with h | h | ⟨y, hy, hr⟩
      · exact Or.inl (step_keeps s x (hc x (List.mem_cons_self ..)) id h)
      · exact Or.inr (Or.inl (by rw [step_of_lost s x h]; exact h))
      · simp only [List.mem_cons] at hy
        rcases hy with rfl | hy
        · rcases step_reports s y id hr with h | h
          · exact Or.inl h
          · exact Or.inr (Or.inl h)
        · exact Or.inr (Or.inr ⟨y, hy, hr⟩)
  have blocked : ¬ (startedOrDone (runWith step s pre).1.calls id = true ∨
      (runWith step s pre).1.lost = true) := by
    obtain ⟨hl, h⟩ := step_mem _ e _ hrun
    rcases h with h | ⟨id', h, -, hm, -⟩ | ⟨_, h⟩ | ⟨_, _, h, -⟩
    · simp [Effect.benign] at h
    · simp only [Effect.runTool.injEq] at h
      subst h
      rw [mayRun_unsettled _ _ hm, hl]
      simp
    · simp at h
    · simp at h
  refine ⟨?_, ?_, ?_⟩
  · cases h : startedOrDone s.calls id
    · rfl
    · exact absurd (key pre s hpre (Or.inl h)) blocked
  · intro x hx
    cases h : x.reports id
    · rfl
    · exact absurd (key pre s hpre (Or.inr (Or.inr ⟨x, hx, h⟩))) blocked
  · obtain ⟨-, h⟩ := step_mem _ e _ hrun
    rcases h with h | ⟨id', h, -, -, hr⟩ | ⟨_, h⟩ | ⟨_, _, h, -⟩
    · simp [Effect.benign] at h
    · exact hr id
    · simp at h
    · simp at h


private theorem tryComplete_pending (s : State) :
    (pending s).Perm (pending (tryComplete s).1) := by
  rcases tryComplete_cases s with h | ⟨h, -⟩ | ⟨h, -⟩
  · rw [h]
  · rw [h]; exact List.Perm.refl _
  · rw [h]
    apply List.perm_iff_count.mpr
    intro a
    simp only [pending, List.count_append]
    have hc := settleStops_count s.stops s.waiting a
    omega


private theorem stopTurn_spec (s : State) (code : TurnCode)
    (hp : s.phase = .starting ∨ s.phase = .running) (hcan : s.cancel = .none) :
    (∃ ks, .applyCancel s.turn ks code ∈ (stopTurn s code).2) ∧
    (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (stopTurn s code).2) ∧
    (∀ id, .runTool id ∉ (stopTurn s code).2) ∧
    (stopTurn s code).1.cancel ≠ .none ∧ (stopTurn s code).1.code = code ∧
    (s.phase = .running → (∀ c ∈ s.calls, c.status = .done) →
      ∃ ins, .endTurn code ins "" ∈ (stopTurn s code).2) := by
  have hkill : ∀ c ∈ s.calls, mayHaveProcess c = true → c.id ∈ killList s.calls := by
    intro c hc' hm
    simp only [killList, List.mem_map, List.mem_filter]
    exact ⟨c, ⟨hc', by simpa [mayHaveProcess] using hm⟩, rfl⟩
  have hcond : ((s.phase == .starting || s.phase == .running) && s.cancel == .none) = true := by
    rcases hp with hp | hp <;> simp [hp, hcan]
  unfold stopTurn
  rw [ite_eq_left_of_eq_true _ _ (eq_true hcond)]
  split
  · refine ⟨⟨killList s.calls, by simp⟩, fun c hc' hm => ?_, fun id => by simp [endTurn],
      by simp [endTurn, stoppedState], by simp [endTurn, stoppedState],
      fun _ _ => ⟨endListed (settleInputs (stoppedState s code) code), by simp [endTurn, stoppedState]⟩⟩
    simp only [List.cons_append, List.mem_cons, List.mem_append, List.mem_map]
    exact Or.inr (Or.inl ⟨c.id, hkill c hc' hm, rfl⟩)
  · rename_i h
    refine ⟨⟨killList s.calls, by simp⟩, fun c hc' hm => ?_, fun id => by simp,
      by simp [stoppedState], by simp [stoppedState], fun hr hall => ?_⟩
    · simp only [List.mem_cons, List.mem_map]
      exact Or.inr ⟨c.id, hkill c hc' hm, rfl⟩
    · have hno : anyOpen s.calls = false := by
        simp only [anyOpen, List.any_eq_false, bne_iff_ne, ne_eq, Decidable.not_not]
        exact hall
      exact absurd (by simp [hr, hno]) h

private theorem stopTurn_cancel_ne (s : State) (code : TurnCode) (h : s.cancel ≠ .none) :
    (stopTurn s code).1.cancel ≠ .none := by
  rw [stopTurn_of_cancel s code h]
  exact h

private theorem reply_cancel (s : State) (q t k r : Int64) (calls : List ToolCall)
    (final : Bool) (fault : Fault) (hc : s.cancel ≠ .none) :
    (reply s q t k r calls final fault).1.cancel ≠ .none := by
  unfold reply
  split
  · split
    · simpa [endTurn, replied, markShown] using hc
    · have hb : (blocked s || s.cancel != .none) = true := by simp [hc]
      rw [ite_eq_left_of_eq_true _ _ (eq_true hb), (afterClose_fields _).2]
      simpa [replied, markShown] using hc
  · exact hc

private theorem fresh_cancel (s : State) (q : Int64) (f : State → State × List Effect)
    (hc : s.cancel ≠ .none)
    (hf : ∀ s', s'.cancel ≠ .none → (f s').1.cancel ≠ .none) :
    (seqOfFresh s q f).1.cancel ≠ .none := by
  unfold seqOfFresh
  split
  · exact hf _ hc
  · exact hc

private theorem fresh_resume_cancel (s : State) (q : Int64) (f : State → State)
    (hc : s.cancel ≠ .none) (hf : ∀ s', (f s').cancel = s'.cancel) :
    (seqOfFresh s q (fun s' => resumeWaiting (f s'))).1.cancel ≠ .none ∨
      ∃ t ins, (seqOfFresh s q (fun s' => resumeWaiting (f s'))).2 = [.startTurn t ins] := by
  unfold seqOfFresh
  split
  · rcases resumeWaiting_cancel (f { s with seq := q }) with he | he
    · exact Or.inl (by rw [he, hf]; exact hc)
    · exact Or.inr he
  · exact Or.inl hc

theorem cancelKillsRunning : CancelKillsRunning step := by
  refine ⟨?_, ?_, ?_⟩
  · intro s q hl hq hp hc
    have hs : step s (.cancelRequested q) = stopTurn { s with seq := q } .cancelled := by
      simp [step, hl, seqOfFresh, hq, cancelRequested]
    obtain ⟨-, hk, -, hcan', -, -⟩ := stopTurn_spec { s with seq := q } .cancelled hp hc
    rw [hs]
    exact ⟨hk, hcan'⟩
  · intro s e id hc hx
    obtain ⟨-, h⟩ := step_mem s e _ hx
    rcases h with h | ⟨_, h, h2, -⟩ | ⟨_, h⟩ | ⟨_, _, h, -⟩
    · simp [Effect.benign] at h
    · exact hc h2
    · simp at h
    · simp at h
  · intro s e hc
    unfold step
    split
    · exact Or.inl hc
    · cases e with
      | input q w =>
        simp only [seqOfFresh, input, startTurn]
        split
        · split
          · exact Or.inl hc
          · split
            · exact Or.inl hc
            · exact Or.inr ⟨_, _, rfl⟩
        · exact Or.inl hc
      | turnStarted q t =>
        apply Or.inl
        apply fresh_cancel s q _ hc
        intro s' hc'
        unfold turnStarted
        repeat' split
        all_goals first
          | exact hc'
          | simpa [endTurn] using hc'
      | reply q t k r calls final fault =>
        exact Or.inl (fresh_cancel s q _ hc (fun s' hc' => reply_cancel s' q t k r calls final fault hc'))
      | toolPlanned q id ends =>
        simp only [seqOfFresh, toolPlanned]
        split
        · split <;> exact Or.inl hc
        · exact Or.inl hc
      | toolStarted q id i =>
        exact Or.inl (by simpa using hc)
      | toolResult q id st =>
        simp only [toolResult, advance]
        split <;> split
        all_goals first
          | exact Or.inl hc
          | (split
             · exact Or.inl hc
             · exact Or.inl (by rw [(afterClose_fields _).2]; exact hc))
      | cancelRequested q =>
        simp only [seqOfFresh, cancelRequested]
        split
        · exact Or.inl (stopTurn_cancel_ne _ _ hc)
        · exact Or.inl hc
      | cancelApplied q t c =>
        simp only [seqOfFresh, cancelApplied]
        split
        · split
          · exact Or.inl (by rw [(afterClose_fields _).2]; simp)
          · exact Or.inl hc
        · exact Or.inl hc
      | turnEnded q t c =>
        simp only [seqOfFresh]
        split
        · rcases turnEnded_cancel { s with seq := q } q t c with h | h
          · exact Or.inl (by rw [h]; exact hc)
          · exact Or.inr (by simpa using h)
        · exact Or.inl hc
      | checkpoint q c =>
        apply Or.inl
        exact fresh_cancel s q _ hc (by intro s' hc'; simpa [checkpoint] using hc')
      | stopRequested q origins =>
        apply Or.inl
        apply fresh_cancel s q _ hc
        intro s' hc'
        simp [stopRequested, thenComplete, stopTurn, hc']
      | childrenStopping q request children =>
        apply Or.inl
        exact fresh_cancel s q _ hc (by intro s' hc'; simpa [childrenStopping, markAsked] using hc')
      | childStopped q child request =>
        apply Or.inl
        exact fresh_cancel s q _ hc (by intro s' hc'; simpa [childStopped] using hc')
      | stopComplete q request =>
        exact fresh_resume_cancel s q (fun s' => { s' with
          stops := s'.stops.filter (fun r => r.seq != request),
          asking := if (s'.stops.filter (fun r => r.seq != request)).isEmpty then 0 else s'.asking,
          evidenceRound := if (s'.stops.filter (fun r => r.seq != request)).isEmpty then 0 else s'.evidenceRound })
          hc (fun _ => rfl)
      | holdSet q origins =>
        apply Or.inl
        exact fresh_cancel s q _ hc (by intro s' hc'; simp [holdSet, stopTurn, hc'])
      | holdReleased q origin =>
        exact fresh_resume_cancel s q (fun s' => { s' with held := s'.held.filter (· != origin) })
          hc (fun _ => rfl)
      | processesEnded q i generation cutoff scope =>
        apply Or.inl
        exact fresh_cancel s q _ hc (by intro s' hc'; simpa [processesEnded] using hc')
      | processesLost q i =>
        apply Or.inl
        exact fresh_cancel s q _ hc (by intro s' hc'; simpa [processesLost] using hc')
      | callsFenced q i =>
        apply Or.inl
        exact fresh_cancel s q _ hc (by intro s' hc'; simpa [callsFenced] using hc')
      | evidenceAsked q request unresolved =>
        apply Or.inl
        apply fresh_cancel s q _ hc
        intro s' hc'
        unfold evidenceAsked
        split <;> simpa using hc'
      | completeRefused request =>
        apply Or.inl
        change (completeRefused s request).1.cancel ≠ .none
        unfold completeRefused
        split <;> simpa using hc
      | retryStops => exact Or.inl (by simpa using hc)
      | launchReserved q i =>
        apply Or.inl
        exact fresh_cancel s q _ hc (by intro s' hc'; simpa [noteIncarnation] using hc')
      | limitReached t =>
        simp only [limitReached]
        split <;> exact Or.inl hc
      | opened p => exact Or.inl hc
      | leaseLost => exact Or.inl hc
      | compactFailed r stopping interrupted =>
        apply Or.inl
        unfold compactFailed
        dsimp only
        split
        · simpa using hc
        · simp [thenComplete, stopTurn, hc]
      | recovered live exited missing => exact Or.inl (by simpa [recovered] using hc)
      | contextFull m =>
        apply Or.inl
        change (contextFull s m).1.cancel ≠ .none
        by_cases h1 : s.compacting = true
        · simpa [contextFull, h1] using hc
        · by_cases hb : blocked s = true
          · simpa [contextFull, h1, hb] using hc
          · by_cases h3 : (decide (s.floor < boundary s) && decide (boundary s ≤ s.seq) &&
                decide (boundary s ≤ s.shown) && validBoundary s.calls (boundary s)) = true
            · simpa [contextFull, h1, hb, h3] using hc
            · simpa [contextFull, h1, hb, h3] using hc

/-! ## endsTurnAfterAllResults -/

private theorem advance_fields (s : State) (q : Int64) :
    (advance s q).calls = s.calls ∧ (advance s q).phase = s.phase ∧
      (advance s q).calling = s.calling ∧ (advance s q).cancel = s.cancel ∧
      (advance s q).taken = s.taken ∧ (advance s q).turn = s.turn := by
  unfold advance
  split <;> exact ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

private theorem afterClose_ends (s : State) (hp : s.phase = .running) (hc : s.calling = false)
    (hcan : s.cancel = .none) (hall : ∀ c ∈ s.calls, c.status = .done)
    (hex : ∃ c ∈ s.calls, c.turn = s.turn ∧ c.endsTurn = true) :
    ∃ who ins, (afterClose s).2 = [.endTurn .done ins who] ∧
      ∃ c ∈ s.calls, c.id = who ∧ c.turn = s.turn ∧ c.endsTurn = true := by
  have hno : anyOpen s.calls = false := by
    simp only [anyOpen, List.any_eq_false, bne_iff_ne, ne_eq, Decidable.not_not]
    exact hall
  obtain ⟨c0, hc0, ht0, he0⟩ := hex
  have h1 : (s.phase == .running && !s.calling && !anyOpen s.calls) = true := by simp [hp, hc, hno]
  have h2 : ¬ (s.cancel != .none) = true := by simp [hcan]
  unfold afterClose
  rw [ite_eq_left_of_eq_true _ _ (eq_true h1), ite_eq_right_of_eq_false _ _ (eq_false h2)]
  cases hf : endsBy s.calls s.turn with
  | none =>
    exfalso
    simp only [endsBy, Option.map_eq_none_iff, List.find?_eq_none] at hf
    have := hf c0 hc0
    simp [ht0, he0, hall c0 hc0] at this
  | some who =>
    refine ⟨who, _, rfl, ?_⟩
    simp only [endsBy, Option.map_eq_some_iff] at hf
    obtain ⟨c, hfind, rfl⟩ := hf
    have hpred := List.find?_some hfind
    simp only [Bool.and_eq_true, beq_iff_eq] at hpred
    exact ⟨c, List.mem_of_find?_eq_some hfind, rfl, hpred.1.1, hpred.1.2⟩

/-- While a call is open, `afterClose` emits nothing. -/
private theorem afterClose_waits (s : State) (h : anyOpen (afterClose s).1.calls = true) :
    (afterClose s).2 = [] := by
  rw [(afterClose_fields s).1] at h
  unfold afterClose
  split
  · rename_i hc
    simp [h] at hc
  · rfl

private theorem toolResult_waits (s : State) (q : Int64) (id : String) (r : ResultStatus)
    (hopen : anyOpen (step s (.toolResult q id r)).1.calls = true) :
    (step s (.toolResult q id r)).2 = [] := by
  cases hl : s.lost with
  | true => simp [step, hl]
  | false =>
    simp only [step, hl, Bool.false_eq_true, ite_false, toolResult, advance_calls,
      Bool.not_eq_true'] at hopen ⊢
    by_cases hk : known s.calls id = false
    · simp [hk]
    · by_cases ho : hasOpen s.calls id = false
      · simp [hk, ho]
      · rw [ite_eq_right_of_eq_false _ _ (eq_false hk)] at hopen ⊢
        rw [ite_eq_right_of_eq_false _ _ (eq_false ho)] at hopen ⊢
        exact afterClose_waits _ hopen

theorem endsTurnAfterAllResults : EndsTurnAfterAllResults step := by
  refine ⟨toolResult_waits, ?_⟩
  intro s q id r hl hp hc hcan ho hall hex
  obtain ⟨h1, h2, h3, h4, h5, h6⟩ := advance_fields s q
  have hk : known s.calls id = true := by
    simp only [hasOpen, List.any_eq_true, Bool.and_eq_true, beq_iff_eq] at ho
    obtain ⟨c, hc', hid, -⟩ := ho
    exact (known_iff _ _).mpr ⟨c, hc', hid⟩
  obtain ⟨X, hX⟩ : ∃ X : State, X = { advance s q with
      calls := (advance s q).calls.map fun c =>
        if c.id == id && c.status != .done then
          { c with status := .done, closed := q, endsTurn := c.endsTurn && r == .ok } else c } :=
    ⟨_, rfl⟩
  have hs : step s (.toolResult q id r) = afterClose X := by
    have n1 : ¬ (!known (advance s q).calls id) = true := by simp [hk]
    have n2 : ¬ (!hasOpen (advance s q).calls id) = true := by simp [ho]
    rw [hX]
    simp only [step, hl, Bool.false_eq_true, ite_false]
    unfold toolResult
    rw [ite_eq_right_of_eq_false _ _ (eq_false n1), ite_eq_right_of_eq_false _ _ (eq_false n2)]
  rw [hs, (afterClose_fields X).1] at hall hex
  rw [hs, (afterClose_fields X).1]
  obtain ⟨who, ins, hw, c, hc1, hid, ht, he⟩ := afterClose_ends X (by rw [hX]; exact h2.trans hp)
    (by rw [hX]; exact h3.trans hc) (by rw [hX]; exact h4.trans hcan) hall (by
      obtain ⟨c, hc1, ht, he⟩ := hex
      exact ⟨c, hc1, by rw [ht, hX]; exact h6.symm, he⟩)
  exact ⟨who, ins, hw, c, hc1, hid, by rw [ht, hX]; exact h6, he⟩

/-! ## limitKillsRunning -/

private theorem closeUnstarted_done (cs : List Call) (q : Int64)
    (h : ∀ c ∈ cs, c.status ≠ .started ∧ c.status ≠ .marking) :
    anyOpen (closeUnstarted cs q) = false := by
  simp only [anyOpen, closeUnstarted, List.any_map, List.any_eq_false, Function.comp_apply]
  intro c hc
  obtain ⟨h1, h2⟩ := h c hc
  split <;> cases hs : c.status <;> simp_all

/-- A completion pass after a stop keeps what the stop decided and adds only benign effects. -/
private theorem thenComplete_spec (s : State) (code : TurnCode)
    (h : (∃ ks, .applyCancel s.turn ks code ∈ (stopTurn s code).2) ∧
      (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (stopTurn s code).2) ∧
      (∀ id, .runTool id ∉ (stopTurn s code).2) ∧
      (stopTurn s code).1.cancel ≠ .none ∧ (stopTurn s code).1.code = code ∧
      (s.phase = .running → (∀ c ∈ s.calls, c.status = .done) →
        ∃ ins, .endTurn code ins "" ∈ (stopTurn s code).2)) :
    (∃ ks, .applyCancel s.turn ks code ∈ (thenComplete (stopTurn s code)).2) ∧
    (∀ c ∈ s.calls, mayHaveProcess c = true → .killTool c.id ∈ (thenComplete (stopTurn s code)).2) ∧
    (∀ id, .runTool id ∉ (thenComplete (stopTurn s code)).2) ∧
    (thenComplete (stopTurn s code)).1.cancel ≠ .none ∧
    (thenComplete (stopTurn s code)).1.code = code ∧
    (s.phase = .running → (∀ c ∈ s.calls, c.status = .done) →
      ∃ ins, .endTurn code ins "" ∈ (thenComplete (stopTurn s code)).2) := by
  obtain ⟨⟨ks, hks⟩, hkill, hrun, hcan, hcode, hend⟩ := h
  refine ⟨⟨ks, by simp [hks]⟩, fun c hc hm => by simp [hkill c hc hm], fun id hx => ?_,
    by simpa using hcan, by simpa using hcode, fun hp hall => ?_⟩
  · rcases List.mem_append.mp (by simpa using hx) with h | h
    · exact hrun id h
    · simpa [Effect.benign] using tryComplete_benign _ _ h
  · obtain ⟨ins, hins⟩ := hend hp hall
    exact ⟨ins, by simp [hins]⟩

theorem limitKillsRunning : LimitKillsRunning step := by
  refine ⟨?_, ?_, ?_⟩
  · intro s hl hp hcan
    have hkill : ∀ c ∈ s.calls, mayHaveProcess c = true → c.id ∈ killList s.calls := by
      intro c hc' hm
      simp only [killList, List.mem_map, List.mem_filter]
      exact ⟨c, ⟨hc', by simpa [mayHaveProcess] using hm⟩, rfl⟩
    have hcond : (s.turn == s.turn && (s.phase == .starting || s.phase == .running) &&
        s.cancel == .none) = true := by
      rcases hp with hp | hp <;> simp [hp, hcan]
    have hs : step s (.limitReached s.turn) =
        (s, Effect.applyCancel s.turn (killList s.calls) .costLimit ::
          (killList s.calls).map .killTool) := by
      simp only [step, hl, Bool.false_eq_true, ite_false, limitReached]
      rw [ite_eq_left_of_eq_true _ _ (eq_true hcond)]
    rw [hs]
    refine ⟨⟨killList s.calls, by simp⟩, fun c hc' hm => ?_, fun id => by simp, rfl⟩
    simp only [List.mem_cons, List.mem_map]
    exact Or.inr ⟨c.id, hkill c hc' hm, rfl⟩
  · intro s r hl hp hcan
    obtain ⟨Y, hY⟩ : ∃ Y : State, Y = { s with compacting := false, method := "", coversTo := 0 } :=
      ⟨_, rfl⟩
    have hs : step s (.compactFailed r false false) =
        thenComplete (stopTurn Y (failedCompactionCode r)) := by
      rw [hY]; cases r <;> simp [step, hl, compactFailed, failedCompactionCode]
    have hfields : Y.turn = s.turn ∧ Y.calls = s.calls ∧ Y.phase = s.phase ∧ Y.cancel = s.cancel := by
      rw [hY]; exact ⟨rfl, rfl, rfl, rfl⟩
    rw [hs]
    have := thenComplete_spec Y (failedCompactionCode r)
      (stopTurn_spec Y _ (by rw [hfields.2.2.1]; exact hp) (by rw [hfields.2.2.2]; exact hcan))
    rw [hfields.1, hfields.2.1, hfields.2.2.1] at this
    exact this
  · intro s q code hl hq hp hc
    have hcond : (s.phase != .idle && s.cancel != .cancelled && s.turn == s.turn) = true := by
      simp [hp, hc]
    have hs : step s (.cancelApplied q s.turn code) = afterClose
        { s with
          seq := q, cancel := .cancelled, code := code, calling := false,
          calls := closeUnstarted s.calls q } := by
      simp only [step, hl, Bool.false_eq_true, ite_false, seqOfFresh, hq, ite_true, cancelApplied]
      rw [ite_eq_left_of_eq_true _ _ (eq_true hcond)]
    rw [hs]
    refine ⟨by rw [(afterClose_fields _).2], ?_, fun id hx => ?_, fun hr hns => ?_⟩
    · unfold afterClose
      split <;> simp [endTurn]
    · have := afterClose_benign _ _ hx
      simp [Effect.benign] at this
    · have hno : anyOpen (closeUnstarted s.calls q) = false := closeUnstarted_done _ _ hns
      unfold afterClose
      rw [ite_eq_left_of_eq_true _ _ (eq_true (by simp [hr, hno])),
        ite_eq_left_of_eq_true _ _ (eq_true (by simp))]
      exact ⟨_, List.mem_singleton_self _⟩

/-! ## stopAfterWork -/

private theorem settleStop_new_bound (r : Stop) (w : List Int64) (h : r.completing = false) :
    ∀ q ∈ (settleStop r w).1.settled, q < r.seq := by
  unfold settleStop
  rw [ite_eq_right_of_eq_false _ _ (eq_false (by simp [h]))]
  intro q hq
  simp only [List.partition_eq_filter_filter, List.mem_filter, decide_eq_true_eq] at hq
  exact hq.2

private theorem settleStops_bounds (rs : List Stop) (w : List Int64) :
    ∀ r ins, Effect.completeStop r ins ∈ (settleStops rs w).2.2 → ∀ q ∈ ins, q < r := by
  induction rs generalizing w with
  | nil => simp [settleStops]
  | cons r rs ih =>
    intro r' ins hx
    simp only [settleStops, List.mem_append] at hx
    rcases hx with hx | hx
    · split at hx
      · simp at hx
      · rename_i hco
        simp only [List.mem_singleton, Effect.completeStop.injEq] at hx
        obtain ⟨rfl, rfl⟩ := hx
        exact settleStop_new_bound r w (by simpa using hco)
    · exact ih _ _ _ hx

private theorem settleStops_keeps_completing (rs : List Stop) (w : List Int64) :
    ∀ y ∈ rs, y.completing = true → y ∈ (settleStops rs w).1 := by
  induction rs generalizing w with
  | nil => simp
  | cons r rs ih =>
    intro y hy hco
    rcases List.mem_cons.mp hy with rfl | hy
    · have : settleStop y w = (y, w) := by
        unfold settleStop; rw [ite_eq_left_of_eq_true _ _ (eq_true (by simp [hco]))]
      simp [settleStops, this]
    · exact List.mem_cons_of_mem _ (ih _ _ hy hco)

private theorem quiet_spec (s : State) (h : quiet s = true) :
    s.phase = .idle ∧ anyOpen s.calls = false ∧ s.compacting = false ∧ s.awaiting = [] ∧
      ∀ x ∈ s.stops, x.asked = true := by
  unfold quiet at h
  simp only [Bool.and_eq_true, beq_iff_eq, Bool.not_eq_true', List.isEmpty_iff,
    List.all_eq_true] at h
  refine ⟨?_, ?_, ?_, ?_, ?_⟩ <;> simp_all

private theorem tryComplete_asked (s : State) (h : ∀ x ∈ s.stops, x.asked = true) :
    ∀ x ∈ (tryComplete s).1.stops, x.asked = true := by
  rcases tryComplete_cases s with hc | ⟨hc, -⟩ | ⟨hc, -⟩ <;> rw [hc]
  · exact h
  · exact h
  · intro x hx
    have hm : x.asked ∈ (settleStops s.stops s.waiting).1.map (·.asked) :=
      List.mem_map_of_mem (by simpa using hx)
    rw [settleStops_asked] at hm
    obtain ⟨y, hy, hxy⟩ := List.mem_map.mp hm
    exact hxy ▸ h y hy

private theorem tryComplete_keeps_completing (s : State) :
    ∀ y ∈ s.stops, y.completing = true → y ∈ (tryComplete s).1.stops := by
  intro y hy hco
  rcases tryComplete_cases s with hc | ⟨hc, -⟩ | ⟨hc, -⟩ <;> rw [hc]
  · exact hy
  · exact hy
  · simpa using settleStops_keeps_completing s.stops s.waiting y hy hco

/-- Every completion a step emits names a stop the state holds, after all its work ended. -/
private theorem tryComplete_stop_spec (s : State) (r : Int64) (ins : List Int64)
    (h : Effect.completeStop r ins ∈ (tryComplete s).2) :
    (∃ x ∈ (tryComplete s).1.stops, x.seq = r ∧ x.completing = true ∧ x.settled = ins) ∧
    (∀ x ∈ (tryComplete s).1.stops, x.asked = true) ∧ (tryComplete s).1.phase = .idle ∧
    anyOpen (tryComplete s).1.calls = false ∧ (tryComplete s).1.compacting = false ∧
    (tryComplete s).1.awaitingEvidence = [] ∧ (tryComplete s).1.awaiting = [] ∧
    ∀ q ∈ ins, q < r := by
  rcases tryComplete_cases s with hc | ⟨hc, -⟩ | ⟨hc, hq, -, he⟩
  · rw [hc] at h; simp at h
  · rw [hc] at h; simp at h
  · obtain ⟨hp, ho, hcomp, haw, hasked⟩ := quiet_spec s hq
    have hstops := tryComplete_asked s hasked
    rw [hc] at h
    obtain ⟨r', ins', heq, y, hy, h1, h2, h3⟩ := settleStops_effects s.stops s.waiting _ h
    simp only [Effect.completeStop.injEq] at heq
    obtain ⟨rfl, rfl⟩ := heq
    refine ⟨⟨y, by rw [hc]; simpa using hy, h1, h2, h3⟩, hstops, ?_, ?_, ?_, ?_, ?_,
      settleStops_bounds s.stops s.waiting _ _ h⟩
    · rw [hc]; simpa using hp
    · rw [hc]; simpa using ho
    · rw [hc]; simpa using hcomp
    · rw [hc]; simpa using he
    · rw [hc]; simpa using haw

private theorem repeatStops_asked (l : List Stop) : (repeatStops l).1.map (·.asked) = l.map (·.asked) := by
  induction l with
  | nil => rfl
  | cons r rs ih => simp only [repeatStops]; split <;> simp [ih]

private theorem repeatStops_effects (l : List Stop) :
    ∀ x ∈ (repeatStops l).2.2, ∃ r ins, x = .completeStop r ins ∧
      (∃ y ∈ (repeatStops l).1, y.seq = r ∧ y.completing = true ∧ y.settled = ins) ∧
      ∀ q ∈ ins, q < r := by
  induction l with
  | nil => simp [repeatStops]
  | cons r rs ih =>
    simp only [repeatStops]
    split
    · rename_i hco
      intro x hx
      simp only [List.mem_cons] at hx
      rcases hx with rfl | hx
      · refine ⟨r.seq, (r.settled.partition fun q => decide (q < r.seq)).1, rfl,
          ⟨{ r with settled := (r.settled.partition fun q => decide (q < r.seq)).1 },
            List.mem_cons_self .., rfl, hco, rfl⟩, fun q hq => ?_⟩
        simp only [List.partition_eq_filter_filter, List.mem_filter, decide_eq_true_eq] at hq
        exact hq.2
      · obtain ⟨r', ins, h1, ⟨y, hy, h2⟩, h3⟩ := ih x hx
        exact ⟨r', ins, h1, ⟨y, List.mem_cons_of_mem _ hy, h2⟩, h3⟩
    · intro x hx
      obtain ⟨r', ins, h1, ⟨y, hy, h2⟩, h3⟩ := ih x hx
      exact ⟨r', ins, h1, ⟨y, List.mem_cons_of_mem _ hy, h2⟩, h3⟩

private theorem recoverCalls_no_complete (s : State) (found : List String) (cs : List Call)
    (r : Int64) (ins : List Int64) : Effect.completeStop r ins ∉ (recoverCalls s found cs).2 := by
  induction cs with
  | nil => simp [recoverCalls]
  | cons c cs ih =>
    simp only [recoverCalls, List.mem_append, not_or]
    refine ⟨?_, ih⟩
    unfold recoverCall
    repeat' split
    all_goals simp

private theorem stopTurn_no_complete (s : State) (code : TurnCode) (r : Int64) (ins : List Int64) :
    Effect.completeStop r ins ∉ (stopTurn s code).2 := by
  unfold stopTurn
  split
  · split <;> simp [endTurn]
  · simp

@[simp] private theorem advance_awaitingEvidence (s : State) (q : Int64) :
    (advance s q).awaitingEvidence = s.awaitingEvidence := by
  unfold advance; split <;> rfl

private theorem callModel_no_complete (s : State) (r : Int64) (ins : List Int64) :
    Effect.completeStop r ins ∉ (callModel s).2 := by
  unfold callModel
  split <;> simp

@[simp] private theorem afterClose_awaitingEvidence (s : State) :
    (afterClose s).1.awaitingEvidence = s.awaitingEvidence := by
  unfold afterClose callModel
  repeat' split
  all_goals simp [endTurn]


/-- What a completion says about the state it leaves. -/
private def StopSettled (t : State) (r : Int64) (ins : List Int64) : Prop :=
  (∃ x ∈ t.stops, x.seq = r ∧ x.completing = true ∧ x.settled = ins) ∧
  (∀ x ∈ t.stops, x.asked = true) ∧ t.phase = .idle ∧
  anyOpen t.calls = false ∧ t.compacting = false ∧
  t.awaitingEvidence = [] ∧ t.awaiting = [] ∧ ∀ q ∈ ins, q < r

private theorem afterClose_no_complete (s : State) (r : Int64) (ins : List Int64) :
    Effect.completeStop r ins ∉ (afterClose s).2 := by
  unfold afterClose callModel
  repeat' split
  all_goals simp [endTurn]

private theorem resumeWaiting_no_complete (s : State) (r : Int64) (ins : List Int64) :
    Effect.completeStop r ins ∉ (resumeWaiting s).2 := by
  intro hx
  obtain ⟨t, i, hti⟩ := resumeWaiting_effects s _ hx
  simp at hti

private theorem input_no_complete (s : State) (q : Int64) (w : Bool) (r : Int64) (ins : List Int64) :
    Effect.completeStop r ins ∉ (input s q w).2 := by
  unfold input
  repeat' split
  all_goals simp [startTurn]

private theorem turnStarted_no_complete (s : State) (t : Int64) (r : Int64) (ins : List Int64) :
    Effect.completeStop r ins ∉ (turnStarted s t).2 := by
  unfold turnStarted callModel
  repeat' split
  all_goals simp [endTurn]

private theorem reply_no_complete (s : State) (q t k rq : Int64) (calls : List ToolCall)
    (final : Bool) (fault : Fault) (r : Int64) (ins : List Int64) :
    Effect.completeStop r ins ∉ (reply s q t k rq calls final fault).2 := by
  intro hx
  unfold reply at hx
  split at hx
  · split at hx
    · simp [endTurn] at hx
    · split at hx
      · exact afterClose_no_complete _ _ _ hx
      · dsimp only at hx
        repeat' split at hx
        all_goals first
          | exact callModel_no_complete _ _ _ hx
          | (obtain ⟨id, p, hp⟩ := addCalls_mem (by simpa using hx); simp at hp)
          | (simp [endTurn] at hx; done)
  · simp at hx

private theorem toolPlanned_no_complete (s : State) (id : String) (ends : Bool) (r : Int64)
    (ins : List Int64) : Effect.completeStop r ins ∉ (toolPlanned s id ends).2 := by
  unfold toolPlanned
  repeat' split
  all_goals simp

private theorem toolResult_no_complete (s : State) (id : String) (q : Int64) (st : ResultStatus)
    (r : Int64) (ins : List Int64) : Effect.completeStop r ins ∉ (toolResult s id q st).2 := by
  unfold toolResult
  repeat' split
  · simp
  · simp
  · exact afterClose_no_complete _ _ _

private theorem cancelApplied_no_complete (s : State) (q t : Int64) (code : TurnCode) (r : Int64)
    (ins : List Int64) : Effect.completeStop r ins ∉ (cancelApplied s q t code).2 := by
  unfold cancelApplied
  split
  · exact afterClose_no_complete _ _ _
  · simp

private theorem limitReached_no_complete (s : State) (t : Int64) (r : Int64) (ins : List Int64) :
    Effect.completeStop r ins ∉ (limitReached s t).2 := by
  unfold limitReached
  split <;> simp

private theorem contextFull_no_complete (s : State) (m : String) (r : Int64) (ins : List Int64) :
    Effect.completeStop r ins ∉ (contextFull s m).2 := by
  unfold contextFull
  repeat' split
  all_goals simp
  all_goals split <;> simp

private theorem stopSettled_fresh (s : State) (q : Int64) (f : State → State × List Effect)
    (hf : ∀ s' r' ins', Effect.completeStop r' ins' ∈ (f s').2 → StopSettled (f s').1 r' ins')
    (r : Int64) (ins : List Int64) (h : Effect.completeStop r ins ∈ (seqOfFresh s q f).2) :
    StopSettled (seqOfFresh s q f).1 r ins := by
  unfold seqOfFresh at h ⊢
  by_cases hq : s.seq < q
  · rw [ite_eq_left hq] at h ⊢
    exact hf _ r ins h
  · rw [ite_eq_right hq] at h
    simp at h

private theorem stopSettled_fresh_none (s : State) (q : Int64) (f : State → State × List Effect)
    (hf : ∀ s' r' ins', Effect.completeStop r' ins' ∉ (f s').2)
    (r : Int64) (ins : List Int64) (h : Effect.completeStop r ins ∈ (seqOfFresh s q f).2) :
    StopSettled (seqOfFresh s q f).1 r ins := by
  refine absurd h ?_
  unfold seqOfFresh
  by_cases hq : s.seq < q
  · rw [ite_eq_left hq]; exact hf _ r ins
  · rw [ite_eq_right hq]; simp

private theorem stopSettled_thenComplete (base : State × List Effect) (r : Int64) (ins : List Int64)
    (hno : Effect.completeStop r ins ∉ base.2)
    (h : Effect.completeStop r ins ∈ (thenComplete base).2) :
    StopSettled (thenComplete base).1 r ins := by
  simp only [thenComplete, List.mem_append] at h
  rcases h with h | h
  · exact absurd h hno
  · exact tryComplete_stop_spec base.1 r ins h

private theorem turnEnded_stop_spec (s : State) (q t : Int64) (code : TurnCode) (r : Int64)
    (ins : List Int64) (h : Effect.completeStop r ins ∈ (turnEnded s q t code).2) :
    StopSettled (turnEnded s q t code).1 r ins := by
  by_cases hc : (s.phase != .idle && t == s.turn) = true
  · by_cases hb : blocked (endedState s q code) = true
    · have he : turnEnded s q t code = tryComplete (endedState s q code) := by
        unfold turnEnded
        rw [ite_eq_left_of_eq_true _ _ (eq_true hc), ite_eq_left_of_eq_true _ _ (eq_true hb)]
      rw [he] at h ⊢
      exact tryComplete_stop_spec _ r ins h
    · have he : turnEnded s q t code = resumeWaiting (endedState s q code) := by
        unfold turnEnded
        rw [ite_eq_left_of_eq_true _ _ (eq_true hc), ite_eq_right_of_eq_false _ _ (eq_false hb)]
      rw [he] at h
      exact absurd h (resumeWaiting_no_complete _ _ _)
  · have he : turnEnded s q t code = (s, []) := by
      unfold turnEnded
      rw [ite_eq_right_of_eq_false _ _ (eq_false hc)]
    rw [he] at h
    simp at h

private theorem compactFailed_stop_spec (s : State) (hr stopping interrupted : Bool) (r : Int64)
    (ins : List Int64) (h : Effect.completeStop r ins ∈ (compactFailed s hr stopping interrupted).2) :
    StopSettled (compactFailed s hr stopping interrupted).1 r ins := by
  by_cases hc : (stopping || interrupted) = true
  · have he : compactFailed s hr stopping interrupted =
        tryComplete { s with compacting := false, method := "", coversTo := 0 } := by
      unfold compactFailed
      rw [ite_eq_left_of_eq_true _ _ (eq_true hc)]
    rw [he] at h ⊢
    exact tryComplete_stop_spec _ r ins h
  · have he : compactFailed s hr stopping interrupted =
        thenComplete (stopTurn { s with compacting := false, method := "", coversTo := 0 }
          (if hr then .historyRefused else .contextOverflow)) := by
      unfold compactFailed
      rw [ite_eq_right_of_eq_false _ _ (eq_false hc)]
    rw [he] at h ⊢
    exact stopSettled_thenComplete _ r ins (stopTurn_no_complete _ _ r ins) h

/-- The state a recovery rebuilds, before its completion pass. -/
private def recoveredCore (s : State) (live exited : List String) : State :=
  { s with
    calls := (recoverCalls s (live ++ exited) s.calls).1,
    compacting := (s.compacting && blocked s) || keepCompact s,
    asking := s.evidenceRound,
    method := if (s.compacting && blocked s) || keepCompact s then s.method else "",
    coversTo := if (s.compacting && blocked s) || keepCompact s then s.coversTo else 0 }

private def recoveredRepeats (s : State) (live exited : List String) :
    List Stop × List Int64 × List Effect :=
  if quiet (recoveredCore s live exited) && (recoveredCore s live exited).awaitingEvidence.isEmpty
  then repeatStops (recoveredCore s live exited).stops
  else ((recoveredCore s live exited).stops, [], [])

private def recoveredBase (s : State) (live exited : List String) : State :=
  { recoveredCore s live exited with
    stops := (recoveredRepeats s live exited).1,
    waiting := (recoveredCore s live exited).waiting ++ (recoveredRepeats s live exited).2.1 }

private theorem recovered_state (s : State) (live exited : List String) :
    (recovered s live exited).1 = (tryComplete (recoveredBase s live exited)).1 := rfl

private theorem recovered_stop_spec (s : State) (live exited : List String) (r : Int64)
    (ins : List Int64) (h : Effect.completeStop r ins ∈ (recovered s live exited).2) :
    StopSettled (recovered s live exited).1 r ins := by
  rw [recovered_state]
  unfold recovered at h
  simp only [List.mem_append] at h
  rcases h with ((((((h | h) | h) | h) | h) | h) | h)
  · split at h <;> simp at h
  · split at h <;> simp at h
  · exact absurd h (recoverCalls_no_complete _ _ _ _ _)
  · split at h
    · simp at h
    · split at h <;> simp at h
  · split at h
    · simp at h
    · split at h <;> simp at h
  · have hrep : Effect.completeStop r ins ∈ (recoveredRepeats s live exited).2.2 := h
    unfold recoveredRepeats at hrep
    split at hrep
    · rename_i hguard
      have hq : quiet (recoveredCore s live exited) = true := by
        simpa using (Bool.and_eq_true _ _ |>.mp hguard).1
      have hev : (recoveredCore s live exited).awaitingEvidence = [] := by
        have := (Bool.and_eq_true _ _ |>.mp hguard).2
        simpa using this
      obtain ⟨hp, ho, hcomp, haw, hasked⟩ := quiet_spec _ hq
      obtain ⟨r', ins', heq, ⟨y, hy, hy1, hy2, hy3⟩, hbound⟩ := repeatStops_effects _ _ hrep
      simp only [Effect.completeStop.injEq] at heq
      obtain ⟨rfl, rfl⟩ := heq
      have hrepeats : (recoveredRepeats s live exited).1 =
          (repeatStops (recoveredCore s live exited).stops).1 := by
        unfold recoveredRepeats
        rw [ite_eq_left_of_eq_true _ _ (eq_true hguard)]
      have hstops : (recoveredBase s live exited).stops =
          (repeatStops (recoveredCore s live exited).stops).1 := hrepeats
      refine ⟨⟨y, tryComplete_keeps_completing _ y (by rw [hstops]; exact hy) hy2, hy1, hy2, hy3⟩,
        ?_, ?_, ?_, ?_, ?_, ?_, hbound⟩
      · refine tryComplete_asked _ ?_
        intro x hx
        rw [hstops] at hx
        have hm : x.asked ∈ (repeatStops (recoveredCore s live exited).stops).1.map (·.asked) :=
          List.mem_map_of_mem hx
        rw [repeatStops_asked] at hm
        obtain ⟨z, hz, hxz⟩ := List.mem_map.mp hm
        exact hxz ▸ hasked z hz
      · rw [tryComplete_phase]; exact hp
      · rw [tryComplete_calls]; exact ho
      · rw [tryComplete_compacting]; exact hcomp
      · rw [tryComplete_awaitingEvidence]; exact hev
      · rw [tryComplete_awaiting]; exact haw
    · simp at hrep
  · exact tryComplete_stop_spec _ r ins h

theorem stopAfterWork : StopAfterWork step := by
  refine ⟨?_, ?_⟩
  · intro s e r ins _ h
    cases hl : s.lost with
    | true => rw [step_of_lost s e hl] at h; simp at h
    | false =>
    simp only [step, hl, Bool.false_eq_true, ite_false] at h ⊢
    cases e with
    | opened p => simp at h
    | input q w =>
      exact stopSettled_fresh_none s q _ (fun s' r' ins' => input_no_complete s' q w r' ins') r ins h
    | turnStarted q t =>
      exact stopSettled_fresh_none s q _ (fun s' r' ins' => turnStarted_no_complete s' t r' ins')
        r ins h
    | reply q t k rq calls final fault =>
      exact stopSettled_fresh_none s q _
        (fun s' r' ins' => reply_no_complete s' q t k rq calls final fault r' ins') r ins h
    | toolPlanned q id ends =>
      exact stopSettled_fresh_none s q _
        (fun s' r' ins' => toolPlanned_no_complete s' id ends r' ins') r ins h
    | toolStarted q id i => simp at h
    | toolResult q id st => exact absurd h (toolResult_no_complete _ id q st r ins)
    | cancelRequested q =>
      exact stopSettled_fresh_none s q _
        (fun s' r' ins' => stopTurn_no_complete s' .cancelled r' ins') r ins h
    | limitReached t => exact absurd h (limitReached_no_complete s t r ins)
    | cancelApplied q t c =>
      exact stopSettled_fresh_none s q _
        (fun s' r' ins' => cancelApplied_no_complete s' q t c r' ins') r ins h
    | turnEnded q t code =>
      exact stopSettled_fresh s q _ (fun s' r' ins' h' => turnEnded_stop_spec s' q t code r' ins' h')
        r ins h
    | checkpoint q c =>
      exact stopSettled_fresh s q _ (fun s' r' ins' h' => tryComplete_stop_spec _ r' ins' h') r ins h
    | leaseLost => simp at h
    | recovered live exited missing => exact recovered_stop_spec s live exited r ins h
    | contextFull m => exact absurd h (contextFull_no_complete s m r ins)
    | compactFailed hrf stopping interrupted =>
      exact compactFailed_stop_spec s hrf stopping interrupted r ins h
    | stopRequested q origins =>
      refine stopSettled_fresh s q _ (fun s' r' ins' h' => ?_) r ins h
      exact stopSettled_thenComplete _ r' ins' (stopTurn_no_complete _ _ r' ins') h'
    | childrenStopping q request children =>
      exact stopSettled_fresh s q _ (fun s' r' ins' h' => tryComplete_stop_spec _ r' ins' h') r ins h
    | childStopped q child request =>
      exact stopSettled_fresh s q _ (fun s' r' ins' h' => tryComplete_stop_spec _ r' ins' h') r ins h
    | stopComplete q request =>
      exact stopSettled_fresh_none s q _ (fun s' r' ins' => resumeWaiting_no_complete _ r' ins')
        r ins h
    | holdSet q origins =>
      exact stopSettled_fresh_none s q _ (fun s' r' ins' => stopTurn_no_complete _ _ r' ins') r ins h
    | holdReleased q origin =>
      exact stopSettled_fresh_none s q _ (fun s' r' ins' => resumeWaiting_no_complete _ r' ins')
        r ins h
    | processesEnded q i generation cutoff scope =>
      exact stopSettled_fresh s q _ (fun s' r' ins' h' => tryComplete_stop_spec _ r' ins' h') r ins h
    | processesLost q i =>
      exact stopSettled_fresh_none s q _ (fun s' r' ins' => by simp [processesLost]) r ins h
    | callsFenced q i =>
      exact stopSettled_fresh s q _ (fun s' r' ins' h' => tryComplete_stop_spec _ r' ins' h') r ins h
    | evidenceAsked q request unresolved =>
      exact stopSettled_fresh_none s q _ (fun s' r' ins' => by simp) r ins h
    | completeRefused request => simp at h
    | retryStops => exact tryComplete_stop_spec s r ins h
    | launchReserved q i =>
      exact stopSettled_fresh_none s q _ (fun s' r' ins' => by simp) r ins h
  · intro s q id status
    cases hl : s.lost with
    | true => rw [step_of_lost s _ hl]
    | false =>
      simp only [step, hl, Bool.false_eq_true, ite_false]
      unfold toolResult
      repeat' split
      all_goals simp

/-! ## The axioms check: `lake build` fails when a theorem rests on any other axiom -/

/-- info: 'AgentSession.noSecondRun' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noSecondRun
/-- info: 'AgentSession.checkpointKeepsPairs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms checkpointKeepsPairs
/-- info: 'AgentSession.cancelKillsRunning' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cancelKillsRunning
/-- info: 'AgentSession.endsTurnAfterAllResults' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms endsTurnAfterAllResults
/-- info: 'AgentSession.limitKillsRunning' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms limitKillsRunning
/-- info: 'AgentSession.stopAfterWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stopAfterWork

end AgentSession
