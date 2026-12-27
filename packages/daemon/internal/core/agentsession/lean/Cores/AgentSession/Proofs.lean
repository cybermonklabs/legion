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


/-! ## cancelKillsRunning -/

/-- What a stop does to a starting or running turn with no standing cancel. -/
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
        simp only [seqOfFresh, turnStarted, endTurn, callModel]
        split
        · split
          · split <;> exact Or.inl (by simpa using hc)
          · exact Or.inl hc
        · exact Or.inl hc
      | reply q t k r calls final fault =>
        simp only [seqOfFresh, reply, endTurn, callModel]
        split
        · split
          · split
            · exact Or.inl (by simpa [replied, markShown] using hc)
            · split
              · exact Or.inl hc
              · split <;> exact Or.inl (by simpa [replied, markShown] using hc)
          · exact Or.inl hc
        · exact Or.inl hc
      | toolPlanned q id ends =>
        simp only [seqOfFresh, toolPlanned]
        split
        · split <;> exact Or.inl hc
        · exact Or.inl hc
      | toolStarted q id =>
        simp only [toolStarted, advance]
        split <;> split <;> exact Or.inl hc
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
        simp only [seqOfFresh, checkpoint]
        split <;> exact Or.inl hc
      | sessionEnded q c =>
        simp only [seqOfFresh, sessionEnded]
        split
        · split
          · split <;> exact Or.inl hc
          · exact Or.inl hc
        · exact Or.inl hc
      | childEndPublished q =>
        simp only [seqOfFresh, childEndPublished]
        split
        · split <;> exact Or.inl hc
        · exact Or.inl hc
      | closeRequested q =>
        simp only [seqOfFresh, closeRequested, endSessionClosed, cancelRequested]
        repeat' split
        all_goals first
          | exact Or.inl hc
          | exact Or.inl (stopTurn_cancel_ne _ _ hc)
      | limitReached t =>
        simp only [limitReached]
        split <;> exact Or.inl hc
      | opened p => exact Or.inl hc
      | leaseLost => exact Or.inl hc
      | compactFailed r stopping interrupted =>
        simp only [compactFailed]
        split <;> exact Or.inl (stopTurn_cancel_ne _ _ hc) <;> exact Or.inl (tryComplete_cancel_ne _ hc)
      | recovered live exited missing => exact Or.inl hc
      | contextFull m =>
        simp only [contextFull]
        split
        · exact Or.inl hc
        · split <;> exact Or.inl hc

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
    simp only [step, hl, Bool.false_eq_true, ite_false, toolResult] at hopen ⊢
    by_cases hk : (!known (advance s q).calls id) = true
    · simp [hk]
    by_cases ho : (!hasOpen (advance s q).calls id) = true
    · simp [hk, ho]
    rw [ite_eq_right_of_eq_false _ _ (eq_false hk)] at hopen ⊢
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
    have n1 : ¬ (!known (advance s q).calls id) = true := by simp [h1, hk]
    have n2 : ¬ (!hasOpen (advance s q).calls id) = true := by simp [h1, ho]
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
    have hs : step s (.compactFailed r false false) =
        stopTurn { s with compacting := false, method := "", coversTo := 0 }
          (failedCompactionCode r) := by
      cases r <;> simp [step, hl, compactFailed, failedCompactionCode]
    rw [hs]
    exact stopTurn_spec _ _ hp hcan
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

/-! ## noLostInput -/

@[simp] private theorem pending_seq (s : State) (q : Int64) :
    pending { s with seq := q } = pending s := rfl

@[simp] private theorem pending_startTurn (s : State) (ins : List Int64) :
    pending (startTurn s ins).1 = s.started ++ (s.taken ++ (s.joined ++ ins)) := by
  simp [pending, startTurn]

@[simp] private theorem pending_callModel (s : State) : pending (callModel s).1 = pending s := by
  simp [pending, callModel]

@[simp] private theorem pending_endTurn (s : State) (code : TurnCode) (b : String) :
    pending (endTurn s code b).1 = pending s := by
  unfold pending endTurn settleInputs
  split <;> simp [List.append_assoc]

@[simp] private theorem pending_replied (s : State) (r : Int64) (u : Fault) :
    pending (replied s r u) = pending s := by
  cases u <;> simp [pending, replied, Fault.answered, List.append_assoc]
  case stepLimit =>
    cases s.waiting <;> simp [List.takeWhile, List.dropWhile]

@[simp] private theorem pending_markShown (s : State) (r : Int64) (u : Fault) :
    pending (markShown s r u) = pending s := rfl

@[simp] private theorem pending_afterClose (s : State) : pending (afterClose s).1 = pending s := by
  unfold afterClose
  split
  · split
    · simp
    · split <;> simp
  · rfl

@[simp] private theorem pending_stopTurn (s : State) (code : TurnCode) :
    pending (stopTurn s code).1 = pending s := by
  unfold stopTurn
  split
  · split <;> simp only [pending_endTurn] <;> simp [pending, stoppedState]
  · rfl

@[simp] private theorem pending_advance (s : State) (q : Int64) :
    pending (advance s q) = pending s := by
  unfold advance
  split <;> rfl

/-- A wrapper that applies `f` to the state of a later seq keeps what `f` keeps. -/
private theorem pending_seqOfFresh (s : State) (q : Int64) (f : State → State × List Effect)
    (hf : ∀ s', pending (f s').1 = pending s') : pending (seqOfFresh s q f).1 = pending s := by
  unfold seqOfFresh
  split
  · rw [hf]; rfl
  · rfl

/-! Each branch keeps the inputs the session holds, but for an input, which adds one, and a
`turn_ended`, whose record lists those a reply confirmed. -/

private theorem pending_toolStarted (s : State) (id : String) (q : Int64) :
    pending (toolStarted s id q) = pending s := by
  unfold toolStarted
  split <;> rfl

private theorem pending_toolResult (s : State) (id : String) (q : Int64) (r : ResultStatus) :
    pending (toolResult s id q r).1 = pending s := by
  unfold toolResult
  split
  · simp [pending]
  · split
    · rfl
    · simp only [pending_afterClose]
      simp [pending]

private theorem pending_turnStarted (s : State) (t : Int64) :
    pending (turnStarted s t).1 = pending s := by
  unfold turnStarted
  split
  · split <;> simp only [pending_endTurn, pending_callModel] <;> simp [pending]
  · rfl

private theorem pending_reply (s : State) (q t k r : Int64) (cs : List ToolCall) (f : Bool)
    (u : Fault) : pending (reply s q t k r cs f u).1 = pending s := by
  unfold reply
  split
  · split
    · simp only [pending_endTurn, pending_markShown, pending_replied]
    · split
      · change pending (markShown (replied s r u) r u) = pending s
        simp only [pending_markShown, pending_replied]
      · split <;> simp only [pending_endTurn, pending_callModel, pending_markShown, pending_replied]
  · rfl

private theorem pending_toolPlanned (s : State) (id : String) (ends : Bool) :
    pending (toolPlanned s id ends).1 = pending s := by
  unfold toolPlanned
  split <;> rfl

private theorem pending_cancelApplied (s : State) (q t : Int64) (c : TurnCode) :
    pending (cancelApplied s q t c).1 = pending s := by
  unfold cancelApplied
  split
  · simp only [pending_afterClose]
    simp [pending]
  · rfl

private theorem pending_closeRequested (s : State) : pending (closeRequested s).1 = pending s := by
  unfold closeRequested
  split
  · rfl
  · split
    · rfl
    · split
      · rfl
      · simp only [cancelRequested, pending_stopTurn]
        rfl

private theorem pending_contextFull (s : State) (m : String) :
    pending (contextFull s m).1 = pending s := by
  unfold contextFull
  split
  · rfl
  · split <;> rfl

private theorem pending_sessionEnded (s : State) : pending (sessionEnded s).1 = pending s := by
  unfold sessionEnded
  split
  · split <;> rfl
  · rfl

private theorem pending_childEndPublished (s : State) :
    pending (childEndPublished s) = pending s := by
  unfold childEndPublished
  split <;> rfl

private theorem pending_checkpoint (s : State) (c : Int64) :
    pending (checkpoint s c) = pending s := rfl

/-- An input of an open session adds its seq to the inputs the session holds. -/
private theorem pending_input (s : State) (q : Int64) (w : Bool) :
    pending (input s q w).1 = pending s ++ (if w && s.session == .active then [q] else []) := by
  by_cases h : (!w || s.session != .active) = true
  · have hw : (w && s.session == .active) = false := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', bne_iff_ne, ne_eq] at h
      rcases h with h | h
      · simp [h]
      · simp [beq_eq_false_iff_ne, h]
    simp [input, h, hw]
  · have hw : (w && s.session == .active) = true := by
      simp only [Bool.or_eq_true, Bool.not_eq_true', not_or, Bool.not_eq_false,
        bne_iff_ne, ne_eq, Decidable.not_not] at h
      simp [h.1, h.2]
    by_cases hp : (s.phase != .idle) = true
    · simp [input, h, hw, hp, pending, List.append_assoc]
    · simp [input, h, hw, hp, pending, startTurn, List.append_assoc]

@[simp] private theorem endListed_setSeq (s : State) (q : Int64) :
    endListed { s with seq := q } = endListed s := rfl

@[simp] private theorem settleInputs_setSeq (s : State) (q : Int64) (c : TurnCode) :
    settleInputs { s with seq := q } c = { settleInputs s c with seq := q } := by
  unfold settleInputs endWaits
  split <;> rfl

/-- A `turn_ended` of the current turn leaves the inputs a reply confirmed to its record, and keeps
the rest. -/
private theorem pending_turnEnded (s : State) (q t : Int64) (c : TurnCode) :
    (if s.phase != .idle && t == s.turn then
        endListed (if s.phase == .ending then s else settleInputs s c) else []) ++
        pending (turnEnded s q t c).1 = pending s := by
  by_cases h : (s.phase != .idle && t == s.turn) = true
  · simp only [h, ite_true, turnEnded, endedState, settleInputs, endListed]
    repeat' split
    all_goals simp_all [pending, endSessionClosed, startTurn, List.append_assoc]
  · simp [h, turnEnded]

/-! Every `EndTurn` a branch emits lists what its code's rule lists of the state it leaves. -/

private theorem endTurn_lists (s : State) (code : TurnCode) (b : String) :
    ∀ c ins y, .endTurn c ins y ∈ (endTurn s code b).2 → ins = endListed (endTurn s code b).1 := by
  simp +contextual [endTurn, endListed]

@[simp] private theorem taken_endTurn (s : State) (code : TurnCode) (b : String) :
    (endTurn s code b).1.taken = (settleInputs s code).taken := rfl

@[simp] private theorem taken_callModel (s : State) : (callModel s).1.taken = s.taken := rfl

@[simp] private theorem started_endTurn (s : State) (code : TurnCode) (b : String) :
    (endTurn s code b).1.started = s.started := by simp [endTurn]

@[simp] private theorem started_callModel (s : State) : (callModel s).1.started = s.started := rfl

private theorem afterClose_lists (s : State) :
    ∀ c ins y, .endTurn c ins y ∈ (afterClose s).2 → ins = endListed (afterClose s).1 := by
  unfold afterClose
  split
  · split
    · exact endTurn_lists _ _ _
    · split
      · exact endTurn_lists _ _ _
      · simp [callModel]
  · simp

private theorem stopTurn_lists (s : State) (code : TurnCode) :
    ∀ c ins y, .endTurn c ins y ∈ (stopTurn s code).2 → ins = endListed (stopTurn s code).1 := by
  unfold stopTurn
  split
  · split
    · intro c ins y h
      simp only [List.cons_append, List.mem_cons, List.mem_append, List.mem_map] at h
      rcases h with h | ⟨k, -, h⟩ | h
      · simp at h
      · simp at h
      · simpa [endTurn, endListed, endWaits, stoppedState] using
          endTurn_lists (stoppedState s code) code "" c ins y h
    · intro c ins y h
      simp only [List.mem_cons, List.mem_map] at h
      rcases h with h | ⟨k, -, h⟩ <;> simp at h
  · simp

private theorem seqOfFresh_lists (s : State) (q : Int64) (f : State → State × List Effect)
    (hf : ∀ s' c ins y, .endTurn c ins y ∈ (f s').2 → ins = endListed (f s').1) :
    ∀ c ins y, .endTurn c ins y ∈ (seqOfFresh s q f).2 → ins = endListed (seqOfFresh s q f).1 := by
  unfold seqOfFresh
  split
  · exact hf _
  · simp

-- The case split unfolds every branch of `step`, which takes more than the default budget.
set_option maxHeartbeats 1000000 in
private theorem step_lists (s : State) (e : Event) :
    ∀ c ins y, .endTurn c ins y ∈ (step s e).2 → ins = endListed (step s e).1 := by
  intro c ins y h
  unfold step at h ⊢
  split at h
  · simp at h
  · cases e <;>
      simp only [seqOfFresh, advance, input, turnStarted, reply, toolPlanned, toolStarted,
        toolResult, cancelRequested, closeRequested, limitReached, cancelApplied, turnEnded,
        checkpoint, sessionEnded, childEndPublished, compactFailed, contextFull, recovered,
        stopTurn, afterClose, endSessionClosed, endListed] at h ⊢ <;>
      repeat' split at h
    all_goals first
      | (obtain ⟨id, p, hp⟩ := addCalls_mem h
         exact absurd hp (by simp))
      | (obtain ⟨h1, -, -⟩ := toolPlanned_mem _ _ _ _ h
         exact absurd h1 (by simp))
      | exact absurd h (recoverCalls_no_endTurn _ _ _ _ _ _)
      | (simp_all [endTurn, callModel, startTurn, replied, stoppedState, endedState, endListed]
         done)
      | (repeat' split <;>
         first
           | exact absurd h (recoverCalls_no_endTurn _ _ _ _ _ _)
           | simp_all [endTurn, endListed])

theorem noLostInput : NoLostInput step := by
  refine ⟨?_, step_lists⟩
  intro s e hr
  unfold step
  split
  · rename_i hl
    cases e <;> simp_all [pending, admits, listsAt, Event.isRecovered]
  · rename_i hl
    have hl' : s.lost = false := by simpa using hl
    cases e with
    | recovered l x m => simp [Event.isRecovered] at hr
    | opened p => simp [admits, listsAt, pending]
    | leaseLost => simp [admits, listsAt, pending]
    | input q w =>
      simp only [admits, listsAt, hl', Bool.not_false, Bool.and_true, List.nil_append]
      by_cases hq : s.seq < q
      · have h := pending_input { s with seq := q } q w
        simp only [pending_seq] at h
        simp only [seqOfFresh, hq, ite_true, h, decide_true, Bool.and_true]
      · simp [seqOfFresh, hq]
    | turnEnded q t c =>
      simp only [admits, listsAt, hl', Bool.not_false, Bool.true_and, List.append_nil]
      by_cases hq : s.seq < q
      · have h := pending_turnEnded { s with seq := q } q t c
        simp only [pending_seq, settleInputs_setSeq, endListed_setSeq, apply_ite endListed] at h
        simp only [seqOfFresh, hq, ite_true, decide_true, Bool.true_and]
        simpa [apply_ite endListed] using h.symm
      · simp [seqOfFresh, hq]
    | turnStarted q t =>
      simpa [admits, listsAt] using
        (pending_seqOfFresh s q _ fun s' => pending_turnStarted s' t).symm
    | reply q t k r cs f u =>
      simpa [admits, listsAt] using
        (pending_seqOfFresh s q _ fun s' => pending_reply s' q t k r cs f u).symm
    | toolPlanned q id ends =>
      simpa [admits, listsAt] using
        (pending_seqOfFresh s q _ fun s' => pending_toolPlanned s' id ends).symm
    | toolStarted q id => simpa [admits, listsAt] using (pending_toolStarted (advance s q) id q).symm
    | toolResult q id st => simpa [admits, listsAt] using (pending_toolResult (advance s q) id q st).symm
    | cancelRequested q =>
      simpa [admits, listsAt] using
        (pending_seqOfFresh s q _ (fun s' => by
          simp [cancelRequested, pending_stopTurn s' .cancelled])).symm
    | closeRequested q =>
      simpa [admits, listsAt] using (pending_seqOfFresh s q _ pending_closeRequested).symm
    | limitReached t =>
      simp only [admits, listsAt, List.append_nil, List.nil_append, limitReached]
      split <;> rfl
    | cancelApplied q t c =>
      simpa [admits, listsAt] using
        (pending_seqOfFresh s q _ fun s' => pending_cancelApplied s' q t c).symm
    | checkpoint q c =>
      simpa [admits, listsAt] using
        (pending_seqOfFresh s q _ fun s' => by simpa using pending_checkpoint s' c).symm
    | sessionEnded q c =>
      simpa [admits, listsAt] using (pending_seqOfFresh s q _ pending_sessionEnded).symm
    | childEndPublished q =>
      simpa [admits, listsAt] using
        (pending_seqOfFresh s q _ fun s' => by simpa using pending_childEndPublished s').symm
    | compactFailed r stopping interrupted =>
      have hc : pending (compactFailed s r stopping interrupted).1 = pending s := by
        unfold compactFailed
        split
        · rw [pending_tryComplete]; simp [pending]
        · rw [pending_thenComplete, pending_stopTurn]; simp [pending]
      simpa [admits, listsAt] using hc.symm
    | contextFull m => simpa [admits, listsAt] using (pending_contextFull s m).symm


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
/-- info: 'AgentSession.noLostInput' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noLostInput

end AgentSession
