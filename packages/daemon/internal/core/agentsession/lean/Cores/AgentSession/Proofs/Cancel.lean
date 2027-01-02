import Cores.AgentSession.Proofs.Lemmas.Calls

namespace AgentSession

open Lemmas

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

/-- info: 'AgentSession.cancelKillsRunning' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms cancelKillsRunning

end AgentSession
