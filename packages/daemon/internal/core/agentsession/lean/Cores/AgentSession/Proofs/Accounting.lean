import Cores.AgentSession.Proofs.Lemmas.Calls

namespace AgentSession

open Lemmas

private theorem perm_of_eq {a b : List Int64} (h : a = b) : a.Perm b := h ▸ List.Perm.refl a

@[simp] private theorem pending_seq (s : State) (q : Int64) :
    pending { s with seq := q } = pending s := rfl

@[simp] private theorem pending_callModel (s : State) : pending (callModel s).1 = pending s := by
  unfold callModel
  split
  · rfl
  · simp [pending]

@[simp] private theorem pending_endTurn (s : State) (code : TurnCode) (b : String) :
    pending (endTurn s code b).1 = pending s := by
  unfold pending endTurn settleInputs
  split <;> simp [List.append_assoc]

private theorem takeWhile_dropWhile_append (p : Int64 → Bool) (l rest : List Int64) :
    l.takeWhile p ++ (l.dropWhile p ++ rest) = l ++ rest := by
  rw [← List.append_assoc, List.takeWhile_append_dropWhile]

@[simp] private theorem pending_replied (s : State) (r : Int64) (u : Fault) :
    pending (replied s r u) = pending s := by
  cases u <;> simp [pending, replied, Fault.answered, List.append_assoc, takeWhile_dropWhile_append]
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

@[simp] private theorem pending_resumeWaiting (s : State) :
    pending (resumeWaiting s).1 = pending s := by
  rcases resumeWaiting_cases s with h | ⟨h, -⟩ <;> rw [h]
  simp [pending, startTurn]

private theorem pending_toolStarted (s : State) (id : String) (q : Int64) (i : Incarnation) :
    pending (toolStarted s id q i) = pending s := by
  unfold toolStarted noteIncarnation
  dsimp only
  split <;> split <;> rfl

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
      · simp only [pending_afterClose, pending_markShown, pending_replied]
      · dsimp only
        split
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

private theorem pending_contextFull (s : State) (m : String) :
    pending (contextFull s m).1 = pending s := by
  unfold contextFull
  split
  · rfl
  · split
    · rfl
    · dsimp only
      split <;> rfl

private theorem pending_thenComplete (r : State × List Effect) :
    (pending r.1).Perm (pending (thenComplete r).1) := by
  rw [thenComplete_fst]
  exact tryComplete_pending _

private theorem perm_tryComplete (s t : State) (h : pending t = pending s) :
    (pending s).Perm (pending (tryComplete t).1) := h ▸ tryComplete_pending t

private theorem pending_input (s : State) (q : Int64) (w : Bool) :
    (pending s ++ (if w then [q] else [])).Perm (pending (input s q w).1) := by
  cases w
  · simp [input]
  · apply List.perm_iff_count.mpr
    intro a
    unfold input
    simp only [Bool.not_true, Bool.false_eq_true, ite_false, ite_true]
    split <;> simp [pending, startTurn, List.count_append, List.count_cons] <;> omega

private theorem settled_split (rs : List Stop) (req : Int64) :
    (rs.flatMap (·.settled)).Perm
      ((rs.flatMap fun r => if r.seq == req then r.settled else []) ++
        (rs.filter fun r => r.seq != req).flatMap (·.settled)) := by
  induction rs with
  | nil => simp
  | cons r rs ih =>
    apply List.perm_iff_count.mpr
    intro a
    have := ih.count_eq a
    by_cases h : r.seq = req
    · simp [h, List.count_append] at this ⊢
      omega
    · simp [h, List.count_append] at this ⊢
      omega

private theorem refused_split (rs : List Stop) (req : Int64) :
    (rs.flatMap (·.settled)).Perm ((rs.filter (refused req)).flatMap (·.settled) ++
      (rs.map fun r => if refused req r then { r with completing := false, settled := [] } else r).flatMap
        (·.settled)) := by
  induction rs with
  | nil => simp
  | cons r rs ih =>
    apply List.perm_iff_count.mpr
    intro a
    have := ih.count_eq a
    by_cases h : refused req r = true
    · simp [h, List.count_append] at this ⊢
      omega
    · simp [h, List.count_append] at this ⊢
      omega

private theorem markAsked_settled (rs : List Stop) (req : Int64) :
    (markAsked rs req).flatMap (·.settled) = rs.flatMap (·.settled) := by
  induction rs with
  | nil => rfl
  | cons r rs ih =>
    simp only [markAsked, List.map_cons, List.flatMap_cons] at ih ⊢
    rw [ih]
    split <;> rfl

private theorem pending_completeRefused (s : State) (request : Int64) :
    (pending s).Perm (pending (completeRefused s request).1) := by
  unfold completeRefused
  split
  · apply List.perm_iff_count.mpr
    intro a
    have h1 := (refused_split s.stops request).count_eq a
    have h2 := (List.mergeSort_perm (s.waiting ++ (s.stops.filter (refused request)).flatMap (·.settled))
      (fun a b => decide (a ≤ b))).count_eq a
    simp only [pending, List.count_append] at h1 h2 ⊢
    omega
  · exact List.Perm.refl _

private theorem pending_stopComplete (s : State) (request : Int64) :
    (pending s).Perm ((s.stops.flatMap fun r => if r.seq == request then r.settled else []) ++
      pending (stopComplete s request).1) := by
  unfold stopComplete
  dsimp only
  rw [pending_resumeWaiting]
  apply List.perm_iff_count.mpr
  intro a
  have := (settled_split s.stops request).count_eq a
  simp only [pending, List.count_append] at this ⊢
  omega

private theorem endedState_pending (s : State) (q : Int64) (c : TurnCode) :
    pending s = endListed (if s.phase == .ending then s else settleInputs s c) ++
      pending (endedState s q c) := by
  unfold endedState pending endListed settleInputs
  split
  · simp [List.append_assoc]
  · split <;> simp [List.append_assoc]

private theorem pending_turnEnded (s : State) (q t : Int64) (c : TurnCode) :
    (pending s).Perm ((if s.phase != .idle && t == s.turn then
        endListed (if s.phase == .ending then s else settleInputs s c) else []) ++
      pending (turnEnded s q t c).1) := by
  unfold turnEnded
  by_cases h : (s.phase != .idle && t == s.turn) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h), ite_eq_left_of_eq_true _ _ (eq_true h)]
    rw [endedState_pending s q c]
    apply List.Perm.append_left
    split
    · exact tryComplete_pending _
    · exact perm_of_eq (pending_resumeWaiting _).symm
  · rw [ite_eq_right_of_eq_false _ _ (eq_false h), ite_eq_right_of_eq_false _ _ (eq_false h)]
    exact List.Perm.refl _

@[simp] private theorem endListed_setSeq (s : State) (q : Int64) :
    endListed { s with seq := q } = endListed s := rfl

@[simp] private theorem settleInputs_setSeq (s : State) (q : Int64) (c : TurnCode) :
    settleInputs { s with seq := q } c = { settleInputs s c with seq := q } := by
  unfold settleInputs endWaits
  split <;> rfl

private theorem step_pending (s : State) (e : Event) (hr : e.isRecovered = false) :
    (pending s ++ admits s e).Perm (listsAt s e ++ pending (step s e).1) := by
  cases hl : s.lost with
  | true =>
    rw [step_of_lost s e hl]
    cases e <;> simp [admits, listsAt, hl]
  | false =>
    have fresh : ∀ (q : Int64) (f : State → State × List Effect),
        (∀ s', (pending s').Perm (pending (f s').1)) →
        (pending s).Perm (pending (seqOfFresh s q f).1) := by
      intro q f hf
      unfold seqOfFresh
      split
      · exact hf { s with seq := q }
      · exact List.Perm.refl _
    have quiet : admits s e = [] → listsAt s e = [] → (pending s).Perm (pending (step s e).1) →
        (pending s ++ admits s e).Perm (listsAt s e ++ pending (step s e).1) := by
      intro ha hli hp
      rw [ha, hli, List.append_nil, List.nil_append]
      exact hp
    cases e with
    | input q w =>
      by_cases hq : s.seq < q
      · have h := pending_input { s with seq := q } q w
        simp only [pending_seq] at h
        simpa [step, hl, admits, listsAt, seqOfFresh, hq] using h
      · simp [step, hl, admits, listsAt, seqOfFresh, hq]
    | turnEnded q t code =>
      by_cases hq : s.seq < q
      · have h := pending_turnEnded { s with seq := q } q t code
        simp only [pending_seq] at h
        by_cases hp : s.phase = .ending
        · simpa [step, hl, admits, listsAt, seqOfFresh, hq, endListed, hp] using h
        · by_cases hw : code = .costLimit ∨ code = .stepLimit
          · simpa [step, hl, admits, listsAt, seqOfFresh, hq, endListed, hp, settleInputs, endWaits, hw]
              using h
          · simpa [step, hl, admits, listsAt, seqOfFresh, hq, endListed, hp, settleInputs, endWaits, hw]
              using h
      · simp [step, hl, admits, listsAt, seqOfFresh, hq]
    | stopComplete q request =>
      by_cases hq : s.seq < q
      · have h := pending_stopComplete { s with seq := q } request
        simp only [pending_seq] at h
        simpa [step, hl, admits, listsAt, seqOfFresh, hq] using h
      · simp [step, hl, admits, listsAt, seqOfFresh, hq]
    | recovered live exited missing => simp [Event.isRecovered] at hr
    | opened p =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact List.Perm.refl _
    | turnStarted q t =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact fresh q _ fun s' => perm_of_eq (pending_turnStarted s' t).symm
    | reply q t k r cs f u =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact fresh q _ fun s' => perm_of_eq (pending_reply s' q t k r cs f u).symm
    | toolPlanned q id ends =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact fresh q _ fun s' => perm_of_eq (pending_toolPlanned s' id ends).symm
    | toolStarted q id i =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact perm_of_eq (by rw [pending_toolStarted, pending_advance])
    | toolResult q id st =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact perm_of_eq (by rw [pending_toolResult, pending_advance])
    | cancelRequested q =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact fresh q _ fun s' => perm_of_eq (pending_stopTurn s' .cancelled).symm
    | limitReached t =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      unfold limitReached
      split <;> exact List.Perm.refl _
    | cancelApplied q t c =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact fresh q _ fun s' => perm_of_eq (pending_cancelApplied s' q t c).symm
    | checkpoint q c =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      refine fresh q _ fun s' => ?_
      have h : pending (checkpoint s' c) = pending s' := rfl
      exact h ▸ tryComplete_pending (checkpoint s' c)
    | leaseLost =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact List.Perm.refl _
    | contextFull m =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact perm_of_eq (pending_contextFull s m).symm
    | compactFailed hrf stopping interrupted =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      unfold compactFailed
      dsimp only
      split
      · refine perm_tryComplete s _ ?_
        rfl
      · refine List.Perm.trans ?_ (pending_thenComplete _)
        rw [pending_stopTurn]
        exact List.Perm.refl _
    | stopRequested q origins =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      refine fresh q _ fun s' => ?_
      unfold stopRequested
      refine List.Perm.trans ?_ (pending_thenComplete _)
      rw [pending_stopTurn]
      exact perm_of_eq (by simp [pending])
    | childrenStopping q request children =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      refine fresh q _ fun s' => ?_
      unfold childrenStopping
      refine List.Perm.trans (perm_of_eq ?_) (tryComplete_pending _)
      simp [pending, markAsked_settled]
    | childStopped q child request =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      refine fresh q _ fun s' => ?_
      unfold childStopped
      refine perm_tryComplete s' _ ?_
      rfl
    | holdSet q origins =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      refine fresh q _ fun s' => ?_
      unfold holdSet
      rw [pending_stopTurn]
      exact List.Perm.refl _
    | holdReleased q origin =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      refine fresh q _ fun s' => ?_
      unfold holdReleased
      rw [pending_resumeWaiting]
      exact List.Perm.refl _
    | processesEnded q i g c sc =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      refine fresh q _ fun s' => ?_
      unfold processesEnded
      refine perm_tryComplete s' _ ?_
      rfl
    | processesLost q i =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact fresh q _ fun s' => List.Perm.refl _
    | callsFenced q i =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      refine fresh q _ fun s' => ?_
      unfold callsFenced
      refine perm_tryComplete s' _ ?_
      rfl
    | evidenceAsked q request unresolved =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      refine fresh q _ fun s' => ?_
      unfold evidenceAsked
      split <;> exact List.Perm.refl _
    | completeRefused request =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact pending_completeRefused s request
    | retryStops =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact tryComplete_pending s
    | launchReserved q i =>
      refine quiet rfl rfl ?_
      simp only [step, hl, Bool.false_eq_true, ite_false]
      exact fresh q _ fun s' => List.Perm.refl _

private def Lists (r : State × List Effect) : Prop :=
  ∀ c ins y, .endTurn c ins y ∈ r.2 → ins = endListed r.1

private theorem lists_of_none {r : State × List Effect} (h : ∀ c ins y, .endTurn c ins y ∉ r.2) :
    Lists r := fun c ins y hx => absurd hx (h c ins y)

private theorem endTurn_lists (s : State) (code : TurnCode) (b : String) : Lists (endTurn s code b) := by
  intro c ins y h
  simp only [endTurn, List.mem_singleton, Effect.endTurn.injEq] at h
  rw [h.2.1]
  rfl

private theorem callModel_lists (s : State) : Lists (callModel s) := by
  unfold callModel
  split <;> exact lists_of_none (by simp)

private theorem afterClose_lists (s : State) : Lists (afterClose s) := by
  unfold afterClose
  split
  · split
    · exact endTurn_lists _ _ _
    · split
      · exact endTurn_lists _ _ _
      · exact callModel_lists _
  · exact lists_of_none (by simp)

private theorem tryComplete_none (s : State) (c : TurnCode) (ins : List Int64) (y : String) :
    .endTurn c ins y ∉ (tryComplete s).2 := by
  intro h
  rcases tryComplete_effects s _ h with ⟨r, i, h⟩ | ⟨r, i, h⟩ <;> simp at h

private theorem resumeWaiting_none (s : State) (c : TurnCode) (ins : List Int64) (y : String) :
    .endTurn c ins y ∉ (resumeWaiting s).2 := by
  intro h
  obtain ⟨t, i, h⟩ := resumeWaiting_effects s _ h
  simp at h

private theorem stopTurn_lists (s : State) (code : TurnCode) : Lists (stopTurn s code) := by
  unfold stopTurn
  split
  · split
    · intro c ins y h
      simp only [List.cons_append, List.mem_cons, List.mem_append, List.mem_map] at h
      rcases h with h | ⟨k, -, h⟩ | h
      · simp at h
      · simp at h
      · exact endTurn_lists (stoppedState s code) code "" c ins y h
    · exact lists_of_none (by simp)
  · exact lists_of_none (by simp)

private theorem thenComplete_lists (r : State × List Effect) (h : Lists r) : Lists (thenComplete r) := by
  intro c ins y hx
  simp only [thenComplete_snd, List.mem_append] at hx
  rcases hx with hx | hx
  · rw [h c ins y hx, thenComplete_fst]
    simp [endListed]
  · exact absurd hx (tryComplete_none _ _ _ _)

private theorem fresh_lists (s : State) (q : Int64) (f : State → State × List Effect)
    (hf : ∀ s', Lists (f s')) : Lists (seqOfFresh s q f) := by
  unfold seqOfFresh
  split
  · exact hf _
  · exact lists_of_none (by simp)

private theorem repeatStops_none (l : List Stop) (c : TurnCode) (ins : List Int64) (y : String) :
    .endTurn c ins y ∉ (repeatStops l).2.2 := by
  induction l with
  | nil => simp [repeatStops]
  | cons r rs ih =>
    simp only [repeatStops]
    split
    · simp only [List.mem_cons, not_or]
      exact ⟨by simp, ih⟩
    · exact ih

private theorem recovered_lists (s : State) (live exited : List String) : Lists (recovered s live exited) := by
  have hl : endListed (recovered s live exited).1 = endListed s := by
    unfold recovered endListed
    simp only [tryComplete_started, tryComplete_taken]
  intro c ins y hx
  rw [hl]
  unfold recovered at hx
  simp only [List.mem_append] at hx
  rcases hx with ((((((h | h) | h) | h) | h) | h) | h)
  · split at h <;> simp at h
  · split at h <;> simp at h
  · exact absurd h (recoverCalls_no_endTurn _ _ _ _ _ _)
  · repeat' split at h
    all_goals simp_all
  · repeat' split at h
    all_goals simp at h
  · repeat' split at h
    all_goals first
      | exact absurd h (repeatStops_none _ _ _ _)
      | simp at h
  · exact absurd h (tryComplete_none _ _ _ _)

private theorem step_lists (s : State) (e : Event) : Lists (step s e) := by
  unfold step
  split
  · exact lists_of_none (by simp)
  · cases e with
    | opened p => exact lists_of_none (by simp)
    | input q w =>
      refine fresh_lists s q (input · q w) fun s' => ?_
      unfold input
      repeat' split
      all_goals exact lists_of_none (by simp [startTurn])
    | turnStarted q t =>
      refine fresh_lists s q (turnStarted · t) fun s' => ?_
      unfold turnStarted
      split
      · split
        · exact endTurn_lists _ _ _
        · exact callModel_lists _
      · exact lists_of_none (by simp)
    | reply q t k r cs f u =>
      refine fresh_lists s q (reply · q t k r cs f u) fun s' => ?_
      unfold reply
      split
      · split
        · exact endTurn_lists _ _ _
        · split
          · exact afterClose_lists _
          · dsimp only
            split
            · intro c ins y h
              obtain ⟨id, p, hp⟩ := addCalls_mem h
              simp at hp
            · split
              · exact callModel_lists _
              · exact endTurn_lists _ _ _
      · exact lists_of_none (by simp)
    | toolPlanned q id ends =>
      refine fresh_lists s q (toolPlanned · id ends) fun s' => ?_
      unfold toolPlanned
      repeat' split
      all_goals exact lists_of_none (by simp)
    | toolStarted q id i => exact lists_of_none (by simp)
    | toolResult q id st =>
      show Lists (toolResult (advance s q) id q st)
      unfold toolResult
      split
      · exact lists_of_none (by simp)
      · split
        · exact lists_of_none (by simp)
        · exact afterClose_lists _
    | cancelRequested q => exact fresh_lists s q cancelRequested fun s' => stopTurn_lists _ _
    | limitReached t =>
      show Lists (limitReached s t)
      unfold limitReached
      split <;> exact lists_of_none (by simp)
    | cancelApplied q t c =>
      refine fresh_lists s q (cancelApplied · q t c) fun s' => ?_
      unfold cancelApplied
      split
      · exact afterClose_lists _
      · exact lists_of_none (by simp)
    | turnEnded q t code =>
      refine fresh_lists s q (turnEnded · q t code) fun s' => ?_
      unfold turnEnded
      split
      · split
        · exact lists_of_none (tryComplete_none _)
        · exact lists_of_none (resumeWaiting_none _)
      · exact lists_of_none (by simp)
    | checkpoint q c =>
      exact fresh_lists s q (fun s' => tryComplete (checkpoint s' c)) fun s' =>
        lists_of_none (tryComplete_none _)
    | leaseLost => exact lists_of_none (by simp)
    | recovered live exited missing => exact recovered_lists s live exited
    | contextFull m =>
      show Lists (contextFull s m)
      unfold contextFull
      split
      · exact lists_of_none (by simp)
      · split
        · exact lists_of_none (by simp)
        · dsimp only
          split <;> exact lists_of_none (by simp)
    | compactFailed hrf stopping interrupted =>
      show Lists (compactFailed s hrf stopping interrupted)
      unfold compactFailed
      dsimp only
      split
      · exact lists_of_none (tryComplete_none _)
      · exact thenComplete_lists _ (stopTurn_lists _ _)
    | stopRequested q origins =>
      exact fresh_lists s q (stopRequested · q origins) fun s' =>
        thenComplete_lists _ (stopTurn_lists _ _)
    | childrenStopping q request children =>
      exact fresh_lists s q (childrenStopping · request children) fun s' =>
        lists_of_none (tryComplete_none _)
    | childStopped q child request =>
      exact fresh_lists s q (childStopped · child request) fun s' => lists_of_none (tryComplete_none _)
    | stopComplete q request =>
      exact fresh_lists s q (stopComplete · request) fun s' => lists_of_none (resumeWaiting_none _)
    | holdSet q origins => exact fresh_lists s q (holdSet · origins) fun s' => stopTurn_lists _ _
    | holdReleased q origin =>
      exact fresh_lists s q (holdReleased · origin) fun s' => lists_of_none (resumeWaiting_none _)
    | processesEnded q i g c sc =>
      exact fresh_lists s q (processesEnded · i c sc) fun s' => lists_of_none (tryComplete_none _)
    | processesLost q i =>
      exact fresh_lists s q (processesLost · i) fun s' => lists_of_none (by simp [processesLost])
    | callsFenced q i =>
      exact fresh_lists s q (callsFenced · i) fun s' => lists_of_none (tryComplete_none _)
    | evidenceAsked q request unresolved =>
      exact fresh_lists s q (fun s' => (evidenceAsked s' request, [])) fun s' => lists_of_none (by simp)
    | completeRefused request => exact lists_of_none (by simp)
    | retryStops => exact lists_of_none (tryComplete_none _)
    | launchReserved q i =>
      exact fresh_lists s q (fun s' => (noteIncarnation s' q i, [])) fun s' => lists_of_none (by simp)

theorem noLostInput : NoLostInput step := ⟨step_pending, step_lists⟩

example : ¬ ([1, 2] : List Int64).Perm [1, 1] ∧ ¬ ([1, 2] : List Int64).Perm [1] := by decide

/-- info: 'AgentSession.noLostInput' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noLostInput

end AgentSession
