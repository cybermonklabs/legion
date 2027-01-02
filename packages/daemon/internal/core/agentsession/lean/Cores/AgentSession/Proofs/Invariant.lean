import Cores.AgentSession.Props

namespace AgentSession

private theorem settleStops_nil_iff (rs : List Stop) (w : List Int64) :
    (settleStops rs w).1 = [] ↔ rs = [] := by
  cases rs <;> simp [settleStops]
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
@[simp] private theorem tryComplete_held (s : State) : (tryComplete s).1.held = s.held :=
  (tryComplete_frame s).2.2.2.2.1
private theorem tryComplete_stops_nil (s : State) : (tryComplete s).1.stops = [] ↔ s.stops = [] := by
  rcases tryComplete_cases s with h | ⟨h, -⟩ | ⟨h, -⟩ <;> rw [h]
  · simp [settleStops_nil_iff]
private theorem resumeWaiting_cases (s : State) :
    resumeWaiting s = (s, []) ∨
    (resumeWaiting s = startTurn s s.waiting ∧
      (!blocked s && s.phase == .idle && !s.waiting.isEmpty) = true) := by
  unfold resumeWaiting
  split
  · rename_i h; exact Or.inr ⟨rfl, h⟩
  · exact Or.inl rfl
@[simp] private theorem settleInputs_cancel (s : State) (c : TurnCode) :
    (settleInputs s c).cancel = s.cancel := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_phase (s : State) (c : TurnCode) :
    (settleInputs s c).phase = s.phase := by
  unfold settleInputs; split <;> rfl
@[simp] private theorem settleInputs_stops (s : State) (c : TurnCode) :
    (settleInputs s c).stops = s.stops := by
  unfold settleInputs; split <;> rfl

@[simp] private theorem settleInputs_held (s : State) (c : TurnCode) :
    (settleInputs s c).held = s.held := by
  unfold settleInputs; split <;> rfl
private theorem tryComplete_inv (s : State) (h : StopInvariant s) :
    StopInvariant (tryComplete s).1 := by
  unfold StopInvariant at h ⊢
  rw [tryComplete_cancel, tryComplete_phase, tryComplete_held]
  intro hb
  apply h
  rcases hb with hs | hh
  · exact Or.inl (fun he => hs ((tryComplete_stops_nil s).2 he))
  · exact Or.inr hh

private theorem resumeWaiting_inv (s : State) (h : StopInvariant s) :
    StopInvariant (resumeWaiting s).1 := by
  rcases resumeWaiting_cases s with he | ⟨he, hc⟩
  · simpa [he] using h
  · have hb : blocked s = false := by
      simp only [Bool.and_eq_true, Bool.not_eq_true'] at hc
      exact hc.1.1
    have hb' := hb
    simp [blocked] at hb'
    have hs : s.stops = [] := hb'.1
    have hh : s.held = [] := hb'.2
    rw [he]
    simp [StopInvariant, startTurn, hs, hh]

private theorem stopTurn_inv (s : State) (code : TurnCode) :
    StopInvariant (stopTurn s code).1 := by
  by_cases ht : ((s.phase == .starting || s.phase == .running) && s.cancel == .none) = true
  · unfold stopTurn
    rw [ite_eq_left_of_eq_true _ _ (eq_true ht)]
    split <;> simp [StopInvariant, endTurn, stoppedState]
  · unfold stopTurn
    rw [ite_eq_right_of_eq_false _ _ (eq_false ht)]
    unfold StopInvariant
    intro _
    by_cases hc : s.cancel = .none
    · cases hp : s.phase <;> simp_all
    · exact Or.inl hc


private theorem invariant_frame (a b : State) (h : StopInvariant a)
    (hs : b.stops = a.stops) (hh : b.held = a.held)
    (hc : b.cancel = a.cancel) (hp : b.phase = a.phase) : StopInvariant b := by
  simpa [StopInvariant, hs, hh, hc, hp] using h

private theorem endTurn_inv (s : State) (code : TurnCode) (by_ : String) :
    StopInvariant (endTurn s code by_).1 := by
  simp [StopInvariant, endTurn]

private theorem callModel_inv (s : State) (h : StopInvariant s) :
    StopInvariant (callModel s).1 := by
  unfold callModel
  split
  · exact h
  · rename_i hb
    have hfalse : blocked s = false := by simpa using hb
    have hempty : s.stops = [] ∧ s.held = [] := by simpa [blocked] using hfalse
    simp [StopInvariant, hempty.1, hempty.2]

private theorem afterClose_inv (s : State) (h : StopInvariant s) :
    StopInvariant (afterClose s).1 := by
  unfold afterClose
  split
  · split
    · exact endTurn_inv _ _ _
    · split
      · exact endTurn_inv _ _ _
      · exact callModel_inv _ h
  · exact h


private theorem fresh_inv (s : State) (q : Int64) (f : State → State × List Effect)
    (h : StopInvariant s) (hf : ∀ s', StopInvariant s' → StopInvariant (f s').1) :
    StopInvariant (seqOfFresh s q f).1 := by
  unfold seqOfFresh
  split
  · apply hf
    simpa [StopInvariant] using h
  · exact h

private theorem input_inv (s : State) (q : Int64) (wake : Bool) (h : StopInvariant s) :
    StopInvariant (input s q wake).1 := by
  unfold input
  split
  · exact h
  · split
    · simpa [StopInvariant] using h
    · rename_i hb
      simp only [Bool.or_eq_true, not_or] at hb
      have hempty : s.stops = [] ∧ s.held = [] := by simpa [blocked] using hb.2
      simp [StopInvariant, startTurn, hempty.1, hempty.2]

private theorem turnStarted_inv (s : State) (t : Int64) (h : StopInvariant s) :
    StopInvariant (turnStarted s t).1 := by
  unfold turnStarted
  split
  · rename_i ht
    split
    · exact endTurn_inv _ _ _
    · rename_i hc
      simp only [Bool.and_eq_true, beq_iff_eq] at ht
      have hcancel : s.cancel = .none := by simpa using hc
      have hempty : s.stops = [] ∧ s.held = [] := by
        by_cases hs : s.stops = []
        · by_cases hh : s.held = []
          · exact ⟨hs, hh⟩
          · have bad := h (Or.inr hh)
            simp [hcancel, ht.1] at bad
        · have bad := h (Or.inl hs)
          simp [hcancel, ht.1] at bad
      apply callModel_inv
      simp [StopInvariant, hempty.1, hempty.2]
  · exact h

private theorem reply_inv (s : State) (q t k r : Int64) (calls : List ToolCall)
    (final : Bool) (fault : Fault) (h : StopInvariant s) :
    StopInvariant (reply s q t k r calls final fault).1 := by
  unfold reply
  split
  · split
    · exact endTurn_inv _ _ _
    · split
      · apply afterClose_inv
        simpa [StopInvariant, replied, markShown] using h
      · dsimp only
        split
        · simpa [StopInvariant, replied, markShown] using h
        · split
          · apply callModel_inv
            simpa [StopInvariant, replied, markShown] using h
          · exact endTurn_inv _ _ _
  · exact h

private theorem toolStarted_inv (s : State) (id : String) (q : Int64) (i : Incarnation)
    (h : StopInvariant s) : StopInvariant (toolStarted s id q i) := by
  unfold toolStarted
  dsimp only
  split <;> split <;> simpa [StopInvariant, noteIncarnation] using h


private theorem toolPlanned_inv (s : State) (id : String) (ends : Bool) (h : StopInvariant s) :
    StopInvariant (toolPlanned s id ends).1 := by
  unfold toolPlanned
  split <;> simpa [StopInvariant] using h

private theorem advance_inv (s : State) (q : Int64) (h : StopInvariant s) :
    StopInvariant (advance s q) := by
  unfold advance
  split <;> simpa [StopInvariant] using h

private theorem toolResult_inv (s : State) (id : String) (q : Int64) (status : ResultStatus)
    (h : StopInvariant s) : StopInvariant (toolResult s id q status).1 := by
  unfold toolResult
  split
  · simpa [StopInvariant] using h
  · split
    · exact h
    · apply afterClose_inv
      simpa [StopInvariant] using h

private theorem cancelApplied_inv (s : State) (q t : Int64) (code : TurnCode)
    (h : StopInvariant s) : StopInvariant (cancelApplied s q t code).1 := by
  unfold cancelApplied
  split
  · apply afterClose_inv
    simp [StopInvariant]
  · exact h

private theorem turnEnded_inv (s : State) (q t : Int64) (code : TurnCode)
    (h : StopInvariant s) : StopInvariant (turnEnded s q t code).1 := by
  unfold turnEnded
  split
  · split
    · apply tryComplete_inv
      simp [StopInvariant, endedState]
    · apply resumeWaiting_inv
      simp [StopInvariant, endedState]
  · exact h

private theorem contextFull_inv (s : State) (method : String) (h : StopInvariant s) :
    StopInvariant (contextFull s method).1 := by
  by_cases h1 : s.compacting = true
  · simpa [contextFull, h1] using h
  · by_cases h2 : blocked s = true
    · simpa [contextFull, h1, h2] using h
    · by_cases h3 : (decide (s.floor < boundary s) && decide (boundary s ≤ s.seq) &&
          decide (boundary s ≤ s.shown) && validBoundary s.calls (boundary s)) = true
      · simpa [contextFull, h1, h2, h3, StopInvariant] using h
      · simpa [contextFull, h1, h2, h3] using h


private theorem filterStops_inv (s : State) (p : Stop → Bool) (h : StopInvariant s) :
    StopInvariant { s with stops := s.stops.filter p } := by
  unfold StopInvariant at h ⊢
  intro hb
  apply h
  rcases hb with hs | hh
  · exact Or.inl (fun he => hs (by simp [he]))
  · exact Or.inr hh

private theorem filterHolds_inv (s : State) (p : String → Bool) (h : StopInvariant s) :
    StopInvariant { s with held := s.held.filter p } := by
  unfold StopInvariant at h ⊢
  intro hb
  apply h
  rcases hb with hs | hh
  · exact Or.inl hs
  · exact Or.inr (fun he => hh (by simp [he]))

private theorem completeRefused_inv (s : State) (request : Int64) (h : StopInvariant s) :
    StopInvariant (completeRefused s request).1 := by
  unfold completeRefused
  split
  · simpa [StopInvariant] using h
  · exact h

private theorem recovered_inv (s : State) (live exited : List String) (h : StopInvariant s) :
    StopInvariant (recovered s live exited).1 := by
  unfold recovered
  dsimp only
  apply tryComplete_inv
  unfold StopInvariant at h ⊢
  intro hb
  apply h
  rcases hb with hs | hh
  · left
    intro he
    simp [he, repeatStops] at hs
  · exact Or.inr hh

theorem stopInv : StopInv step := by
  refine ⟨by unfold StopInvariant; decide, ?_⟩
  intro s e h
  unfold step
  split
  · exact h
  · cases e with
    | opened p => exact h
    | input q wake => exact fresh_inv s q _ h (fun s' => input_inv s' q wake)
    | turnStarted q t => exact fresh_inv s q _ h (fun s' => turnStarted_inv s' t)
    | reply q t k r calls final fault =>
      exact fresh_inv s q _ h (fun s' => reply_inv s' q t k r calls final fault)
    | toolPlanned q id ends => exact fresh_inv s q _ h (fun s' => toolPlanned_inv s' id ends)
    | toolStarted q id i => exact toolStarted_inv _ _ _ _ (advance_inv s q h)
    | toolResult q id status => exact toolResult_inv _ _ _ _ (advance_inv s q h)
    | cancelRequested q => exact fresh_inv s q _ h (fun s' _ => stopTurn_inv s' .cancelled)
    | cancelApplied q t code => exact fresh_inv s q _ h (fun s' => cancelApplied_inv s' q t code)
    | turnEnded q t code => exact fresh_inv s q _ h (fun s' => turnEnded_inv s' q t code)
    | checkpoint q c =>
      apply fresh_inv s q _ h
      intro s' hs
      apply tryComplete_inv
      simpa [StopInvariant, checkpoint] using hs
    | leaseLost => exact h
    | recovered live exited missing => exact recovered_inv s live exited h
    | contextFull method => exact contextFull_inv s method h
    | compactFailed history stopping interrupted =>
      change StopInvariant (compactFailed s history stopping interrupted).1
      unfold compactFailed
      dsimp only
      split
      · apply tryComplete_inv
        simpa [StopInvariant] using h
      · apply tryComplete_inv
        exact stopTurn_inv _ _
    | limitReached t =>
      change StopInvariant (limitReached s t).1
      unfold limitReached
      split <;> exact h
    | stopRequested q origins =>
      apply fresh_inv s q _ h
      intro s' _
      exact tryComplete_inv _ (stopTurn_inv _ _)
    | childrenStopping q request children =>
      apply fresh_inv s q _ h
      intro s' hs
      apply tryComplete_inv
      simpa [StopInvariant, markAsked] using hs
    | childStopped q child request =>
      apply fresh_inv s q _ h
      intro s' hs
      apply tryComplete_inv
      simpa [StopInvariant] using hs
    | stopComplete q request =>
      apply fresh_inv s q _ h
      intro s' hs
      apply resumeWaiting_inv
      simpa [StopInvariant] using filterStops_inv s' (fun r => r.seq != request) hs
    | holdSet q origins =>
      exact fresh_inv s q _ h (fun s' _ => stopTurn_inv _ .cancelled)
    | holdReleased q origin =>
      apply fresh_inv s q _ h
      intro s' hs
      apply resumeWaiting_inv
      exact filterHolds_inv s' (· != origin) hs
    | processesEnded q i generation cutoff scope =>
      apply fresh_inv s q _ h
      intro s' hs
      apply tryComplete_inv
      simpa [StopInvariant] using hs
    | processesLost q i => exact fresh_inv s q _ h (by intro s' hs; simpa [StopInvariant, processesLost] using hs)
    | callsFenced q i =>
      apply fresh_inv s q _ h
      intro s' hs
      apply tryComplete_inv
      simpa [StopInvariant] using hs
    | evidenceAsked q request unresolved =>
      apply fresh_inv s q _ h
      intro s' hs
      unfold evidenceAsked
      split <;> simpa [StopInvariant] using hs
    | completeRefused request => exact completeRefused_inv s request h
    | retryStops => exact tryComplete_inv s h
    | launchReserved q i =>
      exact fresh_inv s q _ h (by intro s' hs; simpa [StopInvariant, noteIncarnation] using hs)

example :
    let events : List Event := [.input 1 true, .turnStarted 2 1, .stopRequested 3 []]
    let s := (runWith step default events).1
    s.stops ≠ [] ∧ s.phase = .ending ∧ StopInvariant s := by
  dsimp only
  unfold StopInvariant
  decide

/-- info: 'AgentSession.stopInv' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stopInv

end AgentSession
