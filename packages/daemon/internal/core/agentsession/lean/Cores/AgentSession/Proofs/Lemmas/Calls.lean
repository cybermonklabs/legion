import Cores.AgentSession.Proofs.Lemmas.Effects

namespace AgentSession

def Keeps (a b : List Call) : Prop :=
  ∀ id, startedOrDone a id = true → startedOrDone b id = true

end AgentSession

namespace AgentSession.Lemmas

theorem keeps_refl (a : List Call) : Keeps a a := fun _ h => h

theorem keeps_of_eq {a b : List Call} (h : a = b) : Keeps a b := h ▸ keeps_refl a

theorem keeps_append (a d : List Call) : Keeps a (a ++ d) := by
  intro id h
  simp only [startedOrDone, List.any_append, Bool.or_eq_true] at h ⊢
  exact Or.inl h

theorem keeps_map (a : List Call) (f : Call → Call)
    (hf : ∀ c, c.status.settled = true → (f c).status.settled = true ∧ (f c).id = c.id) :
    Keeps a (a.map f) := by
  intro id h
  simp only [startedOrDone, List.any_map, List.any_eq_true, Function.comp_apply, Bool.and_eq_true,
    beq_iff_eq] at h ⊢
  obtain ⟨c, hc, hid, hs⟩ := h
  exact ⟨c, hc, (hf c hs).2.trans hid, (hf c hs).1⟩

theorem recoverCalls_map (s : State) (found : List String) (cs : List Call) :
    (recoverCalls s found cs).1 = cs.map fun c => (recoverCall s found c).1 := by
  induction cs with
  | nil => rfl
  | cons c cs ih => simp [recoverCalls, ih]

theorem recoverCall_settled (s : State) (found : List String) (c : Call) (h : c.status.settled = true) :
    (recoverCall s found c).1.status.settled = true ∧ (recoverCall s found c).1.id = c.id := by
  unfold recoverCall
  split <;> (try split) <;> (try split) <;> (try split) <;> simp_all [CallStatus.settled]

@[simp] theorem settleInputs_calls (s : State) (c : TurnCode) :
    (settleInputs s c).calls = s.calls := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_cancel (s : State) (c : TurnCode) :
    (settleInputs s c).cancel = s.cancel := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_phase (s : State) (c : TurnCode) :
    (settleInputs s c).phase = s.phase := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_seq (s : State) (c : TurnCode) :
    (settleInputs s c).seq = s.seq := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_turn (s : State) (c : TurnCode) :
    (settleInputs s c).turn = s.turn := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_step (s : State) (c : TurnCode) :
    (settleInputs s c).step = s.step := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_started (s : State) (c : TurnCode) :
    (settleInputs s c).started = s.started := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_waiting (s : State) (c : TurnCode) :
    (settleInputs s c).waiting = s.waiting := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_calling (s : State) (c : TurnCode) :
    (settleInputs s c).calling = s.calling := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_lost (s : State) (c : TurnCode) :
    (settleInputs s c).lost = s.lost := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_floor (s : State) (c : TurnCode) :
    (settleInputs s c).floor = s.floor := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_coversTo (s : State) (c : TurnCode) :
    (settleInputs s c).coversTo = s.coversTo := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_compacting (s : State) (c : TurnCode) :
    (settleInputs s c).compacting = s.compacting := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_method (s : State) (c : TurnCode) :
    (settleInputs s c).method = s.method := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_parent (s : State) (c : TurnCode) :
    (settleInputs s c).parent = s.parent := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_code (s : State) (c : TurnCode) :
    (settleInputs s c).code = s.code := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_endedBy (s : State) (c : TurnCode) :
    (settleInputs s c).endedBy = s.endedBy := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_stops (s : State) (c : TurnCode) :
    (settleInputs s c).stops = s.stops := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_held (s : State) (c : TurnCode) :
    (settleInputs s c).held = s.held := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_awaiting (s : State) (c : TurnCode) :
    (settleInputs s c).awaiting = s.awaiting := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_awaitingEvidence (s : State) (c : TurnCode) :
    (settleInputs s c).awaitingEvidence = s.awaitingEvidence := by
  unfold settleInputs; split <;> rfl

@[simp] theorem settleInputs_shown (s : State) (c : TurnCode) :
    (settleInputs s c).shown = s.shown := by
  unfold settleInputs; split <;> rfl

@[simp] theorem stopTurn_calls (s : State) (code : TurnCode) :
    (stopTurn s code).1.calls = s.calls := by
  unfold stopTurn
  split
  · split <;> simp [endTurn, stoppedState]
  · rfl

theorem stopTurn_of_cancel (s : State) (code : TurnCode) (h : s.cancel ≠ .none) :
    stopTurn s code = (s, []) := by
  unfold stopTurn
  rw [ite_eq_right_of_eq_false _ _ (eq_false (by simp [h]))]

@[simp] theorem advance_calls (s : State) (q : Int64) : (advance s q).calls = s.calls := by
  unfold advance; split <;> rfl

@[simp] theorem advance_cancel (s : State) (q : Int64) : (advance s q).cancel = s.cancel := by
  unfold advance; split <;> rfl

theorem toolStarted_calls (s : State) (id : String) (q : Int64) (i : Incarnation) :
    (toolStarted s id q i).calls = if known s.calls id then s.calls.map (fun c =>
        if c.id == id && (c.status == .planning || c.status == .planned) then
          { c with status := .started } else c)
      else s.calls ++ [tombstone s id q] := by
  unfold toolStarted
  dsimp only
  split <;> split <;> rfl

@[simp] theorem toolStarted_cancel (s : State) (id : String) (q : Int64) (i : Incarnation) :
    (toolStarted s id q i).cancel = s.cancel := by
  unfold toolStarted
  dsimp only
  split <;> split <;> rfl

theorem turnEnded_calls (s : State) (q t : Int64) (c : TurnCode) :
    (turnEnded s q t c).1.calls =
      if s.phase != .idle && t == s.turn then closeUnstarted s.calls q else s.calls := by
  unfold turnEnded
  by_cases h1 : (s.phase != .idle && t == s.turn) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h1), ite_eq_left_of_eq_true _ _ (eq_true h1)]
    split <;> simp [endedState]
  · rw [ite_eq_right_of_eq_false _ _ (eq_false h1), ite_eq_right_of_eq_false _ _ (eq_false h1)]

theorem resumeWaiting_cancel (s : State) :
    (resumeWaiting s).1.cancel = s.cancel ∨ ∃ t ins, (resumeWaiting s).2 = [.startTurn t ins] := by
  rcases resumeWaiting_cases s with h | ⟨h, -⟩
  · exact Or.inl (by rw [h])
  · exact Or.inr ⟨_, _, by rw [h]; rfl⟩

theorem turnEnded_cancel (s : State) (q t : Int64) (c : TurnCode) :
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

theorem keeps_closeUnstarted (cs : List Call) (q : Int64) : Keeps cs (closeUnstarted cs q) := by
  unfold closeUnstarted
  exact keeps_map _ _ (by intro c hs; split <;> simp_all [CallStatus.settled])

@[simp] theorem callModel_calls (s : State) : (callModel s).1.calls = s.calls := by
  unfold callModel; split <;> rfl

@[simp] theorem callModel_cancel (s : State) : (callModel s).1.cancel = s.cancel := by
  unfold callModel; split <;> rfl

theorem afterClose_fields (s : State) :
    (afterClose s).1.calls = s.calls ∧ (afterClose s).1.cancel = s.cancel := by
  unfold afterClose
  split
  · split
    · simp [endTurn]
    · split <;> simp [endTurn]
  · simp

theorem step_keeps (s : State) (e : Event) (hc : e.isCheckpoint = false) :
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

theorem known_iff (cs : List Call) (id : String) : known cs id = true ↔ ∃ c ∈ cs, c.id = id := by
  simp [known]

theorem settles_map (cs : List Call) (id : String) (f : Call → Call) (hk : known cs id = true)
    (hf : ∀ c ∈ cs, c.id = id → (f c).id = id ∧ (f c).status.settled = true) :
    startedOrDone (cs.map f) id = true := by
  obtain ⟨d, hd, hid⟩ := (known_iff _ _).mp hk
  simp only [startedOrDone, List.any_map, List.any_eq_true, Function.comp_apply, Bool.and_eq_true,
    beq_iff_eq]
  exact ⟨d, hd, hf d hd hid⟩

theorem tombstone_settles (s : State) (cs : List Call) (id : String) (q : Int64) :
    startedOrDone (cs ++ [tombstone s id q]) id = true := by
  simp [startedOrDone, tombstone, CallStatus.settled]

theorem noOpen_settles (cs : List Call) (id : String) (hk : known cs id = true)
    (ho : hasOpen cs id = false) : startedOrDone cs id = true := by
  obtain ⟨d, hd, hid⟩ := (known_iff _ _).mp hk
  simp only [hasOpen, List.any_eq_false, Bool.and_eq_true, beq_iff_eq, bne_iff_ne, ne_eq, not_and,
    Decidable.not_not] at ho
  simp only [startedOrDone, List.any_eq_true, Bool.and_eq_true, beq_iff_eq]
  exact ⟨d, hd, hid, by simp [ho d hd hid, CallStatus.settled]⟩

theorem toolStarted_settles (s : State) (id : String) (q : Int64) (i : Incarnation) :
    startedOrDone (toolStarted s id q i).calls id = true := by
  rw [toolStarted_calls]
  split
  · rename_i hk
    refine settles_map _ _ _ hk fun c _ hc => ⟨by split <;> simp [hc], ?_⟩
    split
    · rfl
    · cases hs : c.status <;> simp_all [CallStatus.settled]
  · exact tombstone_settles _ _ _ _

theorem toolResult_settles (s : State) (id : String) (q : Int64) (r : ResultStatus) :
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

theorem step_reports (s : State) (e : Event) (id : String) (h : e.reports id = true) :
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

theorem mayRun_unsettled (cs : List Call) (id : String) (h : mayRun cs id = true) :
    startedOrDone cs id = false := by
  simp only [mayRun, Bool.and_eq_true, List.all_eq_true, Bool.or_eq_true, bne_iff_ne, ne_eq,
    beq_iff_eq] at h
  simp only [startedOrDone, List.any_eq_false, Bool.and_eq_true, beq_iff_eq, not_and]
  intro c hc hid
  rcases h.1 c hc with (h1 | h1) | h1
  · exact absurd hid h1
  · simp [h1, CallStatus.settled]
  · simp [h1, CallStatus.settled]

theorem tryComplete_pending (s : State) :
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

theorem stopTurn_spec (s : State) (code : TurnCode)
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

end AgentSession.Lemmas
