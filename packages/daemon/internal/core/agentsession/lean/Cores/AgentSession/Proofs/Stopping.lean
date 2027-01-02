import Cores.AgentSession.Proofs.Lemmas.Calls

namespace AgentSession

open Lemmas

private def Effect.busy : Effect → Bool
  | .runTool _ | .callModel _ _ | .startTurn _ _ | .compact _ _ => true
  | _ => false

private def Free (l : List Effect) : Prop := ∀ x ∈ l, x.busy = false

private def Calm (r : State × List Effect) : Prop := Stopping r.1 → Free r.2

private theorem stopping_blocked {s : State} (h : Stopping s) : blocked s = true := by
  unfold Stopping at h
  rcases h with h | h <;> simp [blocked, h]

private theorem free_nil : Free [] := by simp [Free]

private theorem calm_of_free {r : State × List Effect} (h : Free r.2) : Calm r := fun _ => h

private theorem calm_of_unblocked {r : State × List Effect} {s : State}
    (hs : r.1.stops = s.stops) (hh : r.1.held = s.held) (hb : blocked s = false) : Calm r := by
  intro h
  have h' := stopping_blocked h
  unfold blocked at h' hb
  rw [hs, hh, hb] at h'
  exact absurd h' Bool.false_ne_true

private theorem endTurn_free (s : State) (c : TurnCode) (b : String) : Free (endTurn s c b).2 := by
  simp [Free, endTurn, Effect.busy]

private theorem stopTurn_free (s : State) (c : TurnCode) : Free (stopTurn s c).2 := by
  intro x hx
  unfold stopTurn at hx
  split at hx
  · split at hx
    · simp only [List.cons_append, List.mem_cons, List.mem_append, List.mem_map] at hx
      rcases hx with rfl | ⟨k, -, rfl⟩ | hx
      · rfl
      · rfl
      · exact endTurn_free _ _ _ x hx
    · simp only [List.mem_cons, List.mem_map] at hx
      rcases hx with rfl | ⟨k, -, rfl⟩ <;> rfl
  · simp at hx

private theorem tryComplete_free (s : State) : Free (tryComplete s).2 := by
  intro x hx
  rcases tryComplete_effects s x hx with ⟨r, i, rfl⟩ | ⟨r, ins, rfl⟩ <;> rfl

private theorem thenComplete_free (r : State × List Effect) (h : Free r.2) :
    Free (thenComplete r).2 := by
  intro x hx
  simp only [thenComplete_snd, List.mem_append] at hx
  rcases hx with hx | hx
  · exact h x hx
  · exact tryComplete_free _ x hx

private theorem limitReached_free (s : State) (t : Int64) : Free (limitReached s t).2 := by
  unfold limitReached Free
  split <;> simp [Effect.busy]

private theorem compactFailed_free (s : State) (r stopping interrupted : Bool) :
    Free (compactFailed s r stopping interrupted).2 := by
  unfold compactFailed
  dsimp only
  split
  · exact tryComplete_free _
  · exact thenComplete_free _ (stopTurn_free _ _)

private theorem callModel_calm (s : State) : Calm (callModel s) := by
  unfold callModel
  split
  · exact calm_of_free free_nil
  · rename_i hb
    exact calm_of_unblocked (s := s) rfl rfl (by simpa using hb)

private theorem resumeWaiting_calm (s : State) : Calm (resumeWaiting s) := by
  unfold resumeWaiting
  split
  · rename_i hg
    have hb : blocked s = false := by
      simp only [Bool.and_eq_true, Bool.not_eq_true'] at hg
      exact hg.1.1
    exact calm_of_unblocked (s := s) rfl rfl hb
  · exact calm_of_free free_nil

private theorem afterClose_calm (s : State) : Calm (afterClose s) := by
  unfold afterClose
  split
  · split
    · exact calm_of_free (endTurn_free _ _ _)
    · split
      · exact calm_of_free (endTurn_free _ _ _)
      · exact callModel_calm s
  · exact calm_of_free free_nil

private theorem input_calm (s : State) (q : Int64) (w : Bool) : Calm (input s q w) := by
  unfold input
  split
  · exact calm_of_free free_nil
  · split
    · exact calm_of_free free_nil
    · rename_i h
      have hb : blocked s = false := by
        simp only [Bool.or_eq_true, not_or] at h
        simpa using h.2
      exact calm_of_unblocked (s := s) rfl rfl hb

private theorem turnStarted_calm (s : State) (t : Int64) : Calm (turnStarted s t) := by
  unfold turnStarted
  split
  · split
    · exact calm_of_free (endTurn_free _ _ _)
    · exact callModel_calm _
  · exact calm_of_free free_nil

private theorem reply_calm (s : State) (q t k r : Int64) (calls : List ToolCall) (final : Bool)
    (fault : Fault) : Calm (reply s q t k r calls final fault) := by
  unfold reply
  split
  · split
    · exact calm_of_free (endTurn_free _ _ _)
    · split
      · exact afterClose_calm _
      · rename_i h
        have hb : blocked s = false := by
          simp only [Bool.or_eq_true, not_or] at h
          simpa using h.1
        dsimp only
        split
        · exact calm_of_unblocked (s := s) rfl rfl hb
        · split
          · exact callModel_calm _
          · exact calm_of_free (endTurn_free _ _ _)
  · exact calm_of_free free_nil

private theorem toolPlanned_calm (s : State) (id : String) (ends : Bool) :
    Calm (toolPlanned s id ends) := by
  unfold toolPlanned
  split
  · split
    · rename_i h
      have hb : blocked s = false := by
        simp only [Bool.and_eq_true] at h
        simpa using h.2
      exact calm_of_unblocked (s := s) rfl rfl hb
    · exact calm_of_free free_nil
  · exact calm_of_free free_nil

private theorem toolResult_calm (s : State) (id : String) (q : Int64) (r : ResultStatus) :
    Calm (toolResult s id q r) := by
  unfold toolResult
  split
  · exact calm_of_free free_nil
  · split
    · exact calm_of_free free_nil
    · exact afterClose_calm _

private theorem cancelApplied_calm (s : State) (q t : Int64) (code : TurnCode) :
    Calm (cancelApplied s q t code) := by
  unfold cancelApplied
  split
  · exact afterClose_calm _
  · exact calm_of_free free_nil

private theorem turnEnded_calm (s : State) (q t : Int64) (code : TurnCode) :
    Calm (turnEnded s q t code) := by
  unfold turnEnded
  split
  · split
    · exact calm_of_free (tryComplete_free _)
    · exact resumeWaiting_calm _
  · exact calm_of_free free_nil

private theorem contextFull_calm (s : State) (m : String) : Calm (contextFull s m) := by
  unfold contextFull
  split
  · exact calm_of_free free_nil
  · split
    · exact calm_of_free (by simp [Free, Effect.busy])
    · dsimp only
      split
      · rename_i hb _
        exact calm_of_unblocked (s := s) rfl rfl (by simpa using hb)
      · exact calm_of_free (by simp [Free, Effect.busy])

private theorem fresh_calm (s : State) (q : Int64) (f : State → State × List Effect)
    (hf : ∀ s', Calm (f s')) : Calm (seqOfFresh s q f) := by
  unfold seqOfFresh
  split
  · exact hf _
  · exact calm_of_free free_nil

private theorem step_calm (s : State) (e : Event) (hr : e.isRecovered = false) : Calm (step s e) := by
  unfold step
  split
  · exact calm_of_free free_nil
  · cases e with
    | opened p => exact calm_of_free free_nil
    | input q w => exact fresh_calm s q (input · q w) fun s' => input_calm s' q w
    | turnStarted q t => exact fresh_calm s q (turnStarted · t) fun s' => turnStarted_calm s' t
    | reply q t k r calls final fault =>
      exact fresh_calm s q (reply · q t k r calls final fault)
        fun s' => reply_calm s' q t k r calls final fault
    | toolPlanned q id ends =>
      exact fresh_calm s q (toolPlanned · id ends) fun s' => toolPlanned_calm s' id ends
    | toolStarted q id i => exact calm_of_free free_nil
    | toolResult q id st => exact toolResult_calm _ id q st
    | cancelRequested q =>
      exact fresh_calm s q cancelRequested fun s' => calm_of_free (stopTurn_free s' .cancelled)
    | limitReached t => exact calm_of_free (limitReached_free s t)
    | cancelApplied q t c =>
      exact fresh_calm s q (cancelApplied · q t c) fun s' => cancelApplied_calm s' q t c
    | turnEnded q t code =>
      exact fresh_calm s q (turnEnded · q t code) fun s' => turnEnded_calm s' q t code
    | checkpoint q c =>
      exact fresh_calm s q (fun s' => tryComplete (checkpoint s' c))
        fun s' => calm_of_free (tryComplete_free _)
    | leaseLost => exact calm_of_free free_nil
    | recovered live exited missing => simp [Event.isRecovered] at hr
    | contextFull m => exact contextFull_calm s m
    | compactFailed h st i => exact calm_of_free (compactFailed_free s h st i)
    | stopRequested q origins =>
      exact fresh_calm s q (stopRequested · q origins)
        fun s' => calm_of_free (by unfold stopRequested; exact thenComplete_free _ (stopTurn_free _ _))
    | childrenStopping q request children =>
      exact fresh_calm s q (childrenStopping · request children)
        fun s' => calm_of_free (by unfold childrenStopping; exact tryComplete_free _)
    | childStopped q child request =>
      exact fresh_calm s q (childStopped · child request)
        fun s' => calm_of_free (by unfold childStopped; exact tryComplete_free _)
    | stopComplete q request =>
      exact fresh_calm s q (stopComplete · request)
        fun s' => by unfold stopComplete; exact resumeWaiting_calm _
    | holdSet q origins =>
      exact fresh_calm s q (holdSet · origins)
        fun s' => calm_of_free (by unfold holdSet; exact stopTurn_free _ _)
    | holdReleased q origin =>
      exact fresh_calm s q (holdReleased · origin)
        fun s' => by unfold holdReleased; exact resumeWaiting_calm _
    | processesEnded q i g c sc =>
      exact fresh_calm s q (processesEnded · i c sc)
        fun s' => calm_of_free (by unfold processesEnded; exact tryComplete_free _)
    | processesLost q i =>
      exact fresh_calm s q (processesLost · i) fun s' => calm_of_free (by simp [processesLost, Free])
    | callsFenced q i =>
      exact fresh_calm s q (callsFenced · i)
        fun s' => calm_of_free (by unfold callsFenced; exact tryComplete_free _)
    | evidenceAsked q r u =>
      exact fresh_calm s q (fun s' => (evidenceAsked s' r, [])) fun s' => calm_of_free free_nil
    | completeRefused r => exact calm_of_free (by simp [Free])
    | retryStops => exact calm_of_free (tryComplete_free s)
    | launchReserved q i =>
      exact fresh_calm s q (fun s' => (noteIncarnation s' q i, [])) fun s' => calm_of_free free_nil

private theorem repeatStops_free (l : List Stop) : Free (repeatStops l).2.2 := by
  induction l with
  | nil => simp [Free, repeatStops]
  | cons r rs ih =>
    simp only [repeatStops]
    split
    · intro x hx
      simp only [List.mem_cons] at hx
      rcases hx with rfl | hx
      · rfl
      · exact ih x hx
    · exact ih

private theorem repeatStops_nil (l : List Stop) : (repeatStops l).1 = [] ↔ l = [] := by
  cases l with
  | nil => simp [repeatStops]
  | cons r rs => simp only [repeatStops]; split <;> simp

private theorem recoverCalls_free (s : State) (found : List String) (cs : List Call)
    (hb : blocked s = true) : Free (recoverCalls s found cs).2 := by
  induction cs with
  | nil => simp [Free, recoverCalls]
  | cons c cs ih =>
    have hc : Free (recoverCall s found c).2 := by
      unfold recoverCall Free
      repeat' split
      all_goals simp_all [Effect.busy]
    intro x hx
    simp only [recoverCalls, List.mem_append] at hx
    rcases hx with hx | hx
    · exact hc x hx
    · exact ih x hx

private theorem recovered_effects (s : State) (live exited : List String) (hb : blocked s = true) :
    ∀ x ∈ (recovered s live exited).2, x.busy = false ∨ x = .startTurn s.turn s.started := by
  intro x hx
  unfold recovered at hx
  simp only [List.mem_append] at hx
  rcases hx with ((((((h | h) | h) | h) | h) | h) | h)
  · split at h <;> simp_all
  · split at h <;> simp_all [Effect.busy]
  · exact Or.inl (recoverCalls_free s _ _ hb x h)
  · repeat' split at h
    all_goals simp_all [Effect.busy]
  · repeat' split at h
    all_goals simp_all [Effect.busy, keepCompact]
  · repeat' split at h
    all_goals first
      | exact Or.inl (repeatStops_free _ x h)
      | simp at h
  · exact Or.inl (tryComplete_free _ x h)

private theorem recovered_blocked (s : State) (live exited : List String)
    (hs : Stopping (recovered s live exited).1) : blocked s = true := by
  have hstops : (recovered s live exited).1.stops = [] ↔ s.stops = [] := by
    unfold recovered
    simp only [tryComplete_stops_nil]
    repeat' split
    all_goals first
      | exact repeatStops_nil _
      | exact Iff.rfl
  have hheld : (recovered s live exited).1.held = s.held := by
    unfold recovered
    simp only [tryComplete_held]
  apply stopping_blocked
  unfold Stopping at hs ⊢
  rcases hs with h | h
  · exact Or.inl (fun h' => h (hstops.mpr h'))
  · exact Or.inr (by rwa [hheld] at h)

private theorem step_stopping (s : State) (e : Event) (hs : Stopping (step s e).1) :
    ∀ x ∈ (step s e).2, x.busy = false ∨ (e.isRecovered = true ∧ x = .startTurn s.turn s.started) := by
  intro x hx
  cases hr : e.isRecovered with
  | false => exact Or.inl (step_calm s e hr hs x hx)
  | true =>
    cases e <;> simp [Event.isRecovered] at hr
    rename_i live exited missing
    cases hl : s.lost with
    | true => rw [step_of_lost s _ hl] at hx; simp at hx
    | false =>
      have hstep : step s (.recovered live exited missing) = recovered s live exited := by
        simp [step, hl]
      rw [hstep] at hs hx
      rcases recovered_effects s live exited (recovered_blocked s live exited hs) x hx with h | h
      · exact Or.inl h
      · exact Or.inr ⟨rfl, h⟩

theorem noWorkWhileStopping : NoWorkWhileStopping step := by
  refine ⟨fun s e _ hs => ⟨fun id h => ?_, fun t k h => ?_, fun t ins h => ?_⟩,
    fun s q origin other ho hne => ?_⟩
  · rcases step_stopping s e hs _ h with h | ⟨-, h⟩ <;> simp [Effect.busy] at h
  · rcases step_stopping s e hs _ h with h | ⟨-, h⟩ <;> simp [Effect.busy] at h
  · rcases step_stopping s e hs _ h with h | ⟨hr, h⟩
    · simp [Effect.busy] at h
    · simp only [Effect.startTurn.injEq] at h
      exact ⟨hr, h.1⟩
  · cases hl : s.lost with
    | true => rw [step_of_lost s _ hl]; exact ho
    | false =>
      simp only [step, hl, Bool.false_eq_true, ite_false, seqOfFresh, holdReleased]
      split
      · rw [resumeWaiting_held]
        simp [ho, hne]
      · exact ho

theorem noCompactWhileStopping : NoCompactWhileStopping step := by
  intro s e hs m b h
  rcases step_stopping s e hs _ h with h | ⟨-, h⟩ <;> simp [Effect.busy] at h

/-- info: 'AgentSession.noWorkWhileStopping' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noWorkWhileStopping

/-- info: 'AgentSession.noCompactWhileStopping' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noCompactWhileStopping

end AgentSession
