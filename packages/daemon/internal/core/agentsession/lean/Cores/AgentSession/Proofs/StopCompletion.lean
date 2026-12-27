import Cores.AgentSession.Proofs.Lemmas.Calls

namespace AgentSession

open Lemmas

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

/-- info: 'AgentSession.stopAfterWork' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stopAfterWork

end AgentSession
