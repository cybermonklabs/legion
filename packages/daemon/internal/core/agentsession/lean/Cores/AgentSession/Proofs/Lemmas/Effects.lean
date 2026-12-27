import Cores.AgentSession.Proofs.Lemmas.Stops

namespace AgentSession

def Effect.benign : Effect → Bool
  | .runTool _ | .killTool _ | .compact _ _ => false
  | _ => true

end AgentSession

namespace AgentSession.Lemmas

theorem startTurn_benign (s : State) (i : List Int64) : ∀ x ∈ (startTurn s i).2, x.benign = true := by
  simp [startTurn, Effect.benign]

theorem callModel_benign (s : State) : ∀ x ∈ (callModel s).2, x.benign = true := by
  unfold callModel; split <;> simp [Effect.benign]

theorem endTurn_benign (s : State) (c : TurnCode) {b : String} :
    ∀ x ∈ (endTurn s c b).2, x.benign = true := by
  simp [endTurn, Effect.benign]

theorem tryComplete_benign (s : State) : ∀ x ∈ (tryComplete s).2, x.benign = true := by
  intro x hx
  rcases tryComplete_effects s x hx with ⟨r, i, rfl⟩ | ⟨r, ins, rfl⟩ <;> rfl

theorem resumeWaiting_benign (s : State) : ∀ x ∈ (resumeWaiting s).2, x.benign = true := by
  intro x hx
  obtain ⟨t, ins, rfl⟩ := resumeWaiting_effects s x hx
  rfl

theorem afterClose_benign (s : State) : ∀ x ∈ (afterClose s).2, x.benign = true := by
  unfold afterClose
  split
  · split
    · exact endTurn_benign _ _
    · split
      · exact endTurn_benign _ _
      · exact callModel_benign _
  · simp

theorem input_benign (s : State) (q : Int64) (w : Bool) : ∀ x ∈ (input s q w).2, x.benign = true := by
  unfold input
  split
  · simp
  · split
    · simp
    · exact startTurn_benign _ _

theorem turnStarted_benign (s : State) (t : Int64) : ∀ x ∈ (turnStarted s t).2, x.benign = true := by
  unfold turnStarted
  split
  · split
    · exact endTurn_benign _ _
    · exact callModel_benign _
  · simp

theorem addCalls_append (t q : Int64) (cs : List Call) (tcs : List ToolCall) :
    ∃ d, (addCalls t q cs tcs).1 = cs ++ d := by
  induction tcs generalizing cs with
  | nil => exact ⟨[], by simp [addCalls]⟩
  | cons tc rest ih =>
    unfold addCalls
    split
    · exact ih cs
    · obtain ⟨d, hd⟩ := ih (cs ++ [⟨tc.id, tc.placement, t, .planning, q, 0, false⟩])
      exact ⟨⟨tc.id, tc.placement, t, .planning, q, 0, false⟩ :: d, by simp [hd]⟩

theorem addCalls_mem {t q : Int64} {cs : List Call} {tcs : List ToolCall} {x : Effect}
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

theorem reply_benign (s : State) (q t k r : Int64) (calls : List ToolCall) (final : Bool)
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

theorem toolResult_benign (s : State) (id : String) (q : Int64) (r : ResultStatus) :
    ∀ x ∈ (toolResult s id q r).2, x.benign = true := by
  intro x hx
  unfold toolResult at hx
  split at hx
  · simp at hx
  · split at hx
    · simp at hx
    · exact afterClose_benign _ x hx

theorem cancelApplied_benign (s : State) (q t : Int64) (c : TurnCode) :
    ∀ x ∈ (cancelApplied s q t c).2, x.benign = true := by
  unfold cancelApplied
  split
  · exact afterClose_benign _
  · simp

theorem turnEnded_benign (s : State) (q t : Int64) (c : TurnCode) :
    ∀ x ∈ (turnEnded s q t c).2, x.benign = true := by
  unfold turnEnded
  split
  · split
    · exact tryComplete_benign _
    · exact resumeWaiting_benign _
  · simp

theorem stopTurn_mem (s : State) (code : TurnCode) :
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

theorem thenComplete_mem (r : State × List Effect)
    (h : ∀ x ∈ r.2, x.benign = true ∨ ∃ k, x = .killTool k) :
    ∀ x ∈ (thenComplete r).2, x.benign = true ∨ ∃ k, x = .killTool k := by
  intro x hx
  simp only [thenComplete_snd, List.mem_append] at hx
  rcases hx with hx | hx
  · exact h x hx
  · exact Or.inl (tryComplete_benign _ x hx)

theorem toolPlanned_mem (s : State) (id : String) (ends : Bool) :
    ∀ x ∈ (toolPlanned s id ends).2,
      x = .runTool id ∧ s.cancel = .none ∧ mayRun s.calls id = true := by
  unfold toolPlanned
  repeat' split
  all_goals simp_all

theorem limitReached_mem (s : State) (t : Int64) :
    ∀ x ∈ (limitReached s t).2, x.benign = true ∨ ∃ k, x = .killTool k := by
  unfold limitReached
  split
  · intro x hx
    simp only [List.mem_cons, List.mem_map] at hx
    rcases hx with rfl | ⟨k, -, rfl⟩
    · exact Or.inl rfl
    · exact Or.inr ⟨k, rfl⟩
  · simp

theorem compactFailed_mem (s : State) (r stopping interrupted : Bool) :
    ∀ x ∈ (compactFailed s r stopping interrupted).2, x.benign = true ∨ ∃ k, x = .killTool k := by
  unfold compactFailed
  split
  · intro x hx; exact Or.inl (tryComplete_benign _ x hx)
  · exact thenComplete_mem _ (stopTurn_mem _ _)

theorem stopRequested_mem (s : State) (q : Int64) (o : List String) :
    ∀ x ∈ (stopRequested s q o).2, x.benign = true ∨ ∃ k, x = .killTool k := by
  unfold stopRequested
  exact thenComplete_mem _ (stopTurn_mem _ _)

@[simp] theorem completeRefused_effects (s : State) (r : Int64) : (completeRefused s r).2 = [] := by
  unfold completeRefused; split <;> rfl

theorem contextFull_mem (s : State) (m : String) :
    ∀ x ∈ (contextFull s m).2, x.benign = true ∨
      (x = .compact m (boundary s) ∧ s.floor < boundary s ∧ boundary s ≤ s.seq ∧
        boundary s ≤ s.shown ∧ validBoundary s.calls (boundary s) = true) := by
  unfold contextFull
  dsimp only
  repeat' split
  all_goals simp_all [Effect.benign]

theorem recoverCall_mem (s : State) (found : List String) (c : Call) :
    ∀ x ∈ (recoverCall s found c).2, x.benign = true ∨ x = .killTool c.id ∨
      (x = .runTool c.id ∧ s.cancel = .none ∧ mayRun s.calls c.id = true) := by
  unfold recoverCall
  repeat' split
  all_goals simp_all [Effect.benign]

theorem recoverCalls_mem (s : State) (found : List String) (cs : List Call) :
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

@[simp] theorem recoverCalls_no_endTurn (s : State) (found : List String) (cs : List Call) :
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

theorem keepCompact_spec (s : State) (h : keepCompact s = true) :
    s.floor < s.coversTo ∧ s.coversTo ≤ s.seq ∧ s.coversTo ≤ s.shown ∧
      validBoundary s.calls s.coversTo = true := by
  simp only [keepCompact, Bool.and_eq_true, decide_eq_true_eq] at h
  exact ⟨h.1.1.1.1.2, h.1.1.1.2, h.1.1.2, h.2⟩

theorem repeatStops_benign (l : List Stop) :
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

theorem repeats_benign (c : Prop) [Decidable c] (l : List Stop) :
    ∀ x ∈ (if c then repeatStops l else (l, [], [])).2.2, x.benign = true := by
  intro x hx
  by_cases h : c
  · simp only [h, ite_true] at hx
    exact repeatStops_benign l x hx
  · simp [h] at hx

theorem recovered_mem (s : State) (live exited : List String) :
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

theorem step_mem (s : State) (e : Event) (x : Effect) (hx : x ∈ (step s e).2) :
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

end AgentSession.Lemmas
