import Engine.Proofs.R9ARecovery.WorkerAvailabilityControl
import Engine.Proofs.R9A.AlternatingTimed

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private abbrev workerRoot : EscalationKey := ⟨0, 0⟩
private abbrev workerRow : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private abbrev source (merge : OpaqueMerge.State) := (workerAlternatingTail merge {}).state 0

private theorem initialChoiceIdle (merge : OpaqueMerge.State) : NativeChoice.idleScope (source merge).fleet workerRoot := by
  refine ⟨⟨workerRow, rfl, rfl, Or.inl rfl⟩, ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩, ?_, ?_, ?_⟩
  · intro _ _ impossible
    cases impossible
  · intro _ _ impossible
    cases impossible
  · intro duty openDuty
    cases duty with
    | work id =>
      obtain ⟨row, found, _, unanswered⟩ := openDuty
      change put (fun _ => none) 4 (some (⟨workerRoot, 0, 1⟩ : OwedRecord)) id = some row at found
      by_cases same : id = 4
      · subst id
        cases unanswered
      · simp [put, same] at found
    | refusal id => obtain ⟨_, found, _, _⟩ := openDuty; cases found
    | parent key => obtain ⟨_, _, ⟨_, found⟩, _, _⟩ := openDuty; cases found

private theorem freshChoiceAfterWorkCommit (merge : OpaqueMerge.State) :
    (source merge).native.choice.candidate workerRoot 0 := by
  refine Or.inr ⟨⟨initialChoiceIdle merge, 3, rfl, rfl⟩, ?_, ?_, rfl⟩
  · intro ready
    exact ready.1.2.2.2.2 (.work 4) ⟨⟨workerRoot, 0, 1⟩, rfl, rfl, rfl⟩
  · intro old prior
    rcases prior with ⟨prior, _⟩ | ⟨ready, _, _, _⟩
    · rcases prior with ⟨prior, _⟩ | ⟨ready, _, _, _⟩
      · exact prior.1 rfl
      · exact ready.1.2.2.2.2 (.work 4) ⟨⟨workerRoot, 0, 1⟩, rfl, rfl, rfl⟩
    · exact ready.1.2.2.2.2 (.work 4) ⟨⟨workerRoot, 0, 1⟩, rfl, rfl, rfl⟩

private inductive CycleEdge : RuleRunner.Event → Prop where
  | crash : CycleEdge (.drain (.crash 0))
  | reconnect (mark : Nat) : CycleEdge (.gap (.reconnect mark))
  | tick : CycleEdge (.gap (.fleet .tick))
  | disconnect : CycleEdge (.gap .disconnect)
  | boot : CycleEdge (.drain (.boot 0))

private theorem workerCycleEdge (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (n : Nat) :
    CycleEdge ((workerAlternatingTail merge sender).event n) := by
  let k := n / 5
  obtain ⟨_, crash, _, reconnect, _, tick, _, disconnect, _, boot⟩ := workerAlternatingLabels merge sender k
  have phase : n = 5*k ∨ n = 5*k+1 ∨ n = 5*k+2 ∨ n = 5*k+3 ∨ n = 5*k+4 := by
    dsimp [k]
    omega
  rcases phase with same | same | same | same | same
  · rw [same, crash]; exact .crash
  · obtain ⟨mark, reconnect⟩ := reconnect
    rw [same, reconnect]; exact .reconnect mark
  · rw [same, tick]; exact .tick
  · rw [same, disconnect]; exact .disconnect
  · rw [same, boot]; exact .boot

private abbrev choiceSnapshot (s : RuleRunner.State) :=
  ({ s.fleet with now := 0 } : TimedFleet.State, s.native.choice, s.native.duties,
    s.native.limits, s.native.pendingInput)

private theorem cycleChoiceFrame {s t : RuleRunner.State} {p e}
    (label : CycleEdge e) (step : RuleRunner.Step Original s p e t) :
    choiceSnapshot t = choiceSnapshot s := by
  cases label
  case crash =>
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    rfl
  case boot =>
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    rfl
  case reconnect =>
    cases step
    cases ‹GapControls.Step _ _ _ _ _› <;>
      cases h : s.native.limits <;> simp [choiceSnapshot, RuleRunner.NativeState.captureGap,
        RuleRunner.NativeState.afterFleet, h, GapControls.State.reconcile]
  case disconnect =>
    cases step
    cases ‹GapControls.Step _ _ _ _ _›
    cases h : s.native.limits <;> simp [choiceSnapshot, RuleRunner.NativeState.captureGap,
      RuleRunner.NativeState.afterFleet, h]
  case tick =>
    cases step
    cases ‹GapControls.Step _ _ _ _ _›
    cases ‹TimedFleet.Step _ _ _ _›
    cases h : s.native.limits <;>
      simp [choiceSnapshot, RuleRunner.NativeState.captureGap, RuleRunner.NativeState.captureFleet,
        RuleRunner.NativeState.afterFleet, NativeDuties.State.captureFleet, NativeChoice.observesFleet,
        GapControls.State.afterFleet, h]

private theorem workerChoiceSnapshot (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (n : Nat) :
    choiceSnapshot ((workerAlternatingTail merge sender).state n) = choiceSnapshot (source merge) := by
  induction n with
  | zero => rfl
  | succ n earlier =>
    exact (cycleChoiceFrame (workerCycleEdge merge sender n)
      ((workerAlternatingTail merge sender).valid n).1).trans earlier

private theorem workerChoiceEnabled (merge : OpaqueMerge.State) (sender : RuleRunner.SenderState) (n : Nat) :
    let s := (workerAlternatingTail merge sender).state n
    ∃ t, RuleRunner.Step Original s .dispatch (.openChoice workerRoot 5) t ∧
      RuleRunner.NativeUrgency.permits Original s (.openChoice workerRoot 5) := by
  let s := (workerAlternatingTail merge sender).state n
  have snapshot := workerChoiceSnapshot merge sender n
  have fleetEq := congrArg Prod.fst snapshot
  have native := congrArg Prod.snd snapshot
  have choice := congrArg Prod.fst native
  have duties := congrArg (fun x => x.2.1) native
  have cfg := (congrArg (fun x => x.2.2.1) native).trans (show (source merge).native.limits = some {} from rfl)
  have quiet := (congrArg (fun x => x.2.2.2) native).trans (show (source merge).native.pendingInput = none from rfl)
  have available : s.native.choice.candidate workerRoot 0 := by
    change s.native.choice = (source merge).native.choice at choice
    rw [choice]
    exact freshChoiceAfterWorkCommit merge
  have idle : NativeChoice.idleScope s.fleet workerRoot := by
    change NativeChoice.idleScope ({ s.fleet with now := 0 } : TimedFleet.State) workerRoot
    rw [fleetEq]
    exact initialChoiceIdle merge
  have fresh : NativeDuties.FreshOwed s.native.duties s.fleet 5 := by
    change NativeDuties.FreshOwed s.native.duties ({ s.fleet with now := 0 } : TimedFleet.State) 5
    change s.native.duties = (source merge).native.duties at duties
    rw [duties, fleetEq]
    exact ⟨rfl, rfl⟩
  have undecided : (world s).dispatch.decided 5 = none :=
    (congrArg (fun f : TimedFleet.State => (NativeDuties.world f).dispatch.decided 5) fleetEq).trans rfl
  exact ⟨_, .openChoice s workerRoot 5 0 {} cfg available idle fresh undecided,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet]))⟩

/-- The first worker tape cannot be mistaken for a fair control. Committing
its work opens a new choice candidate, and every sample of its five-edge
tail enables the same fresh choice without ever taking it. -/
theorem workerJoinedAlternationLacksChoiceService (merge : OpaqueMerge.State) :
    ¬ Temporal (workerJoinedAlternation merge) := by
  let tape := workerAlternatingPrefix merge
  let tail := workerAlternatingTail merge (tape.sender 21)
  let r := workerJoinedAlternation merge
  intro fair
  obtain ⟨_, _, _, _, _, _, _, choice, _⟩ := fair.2.1
  have served := choice workerRoot 21 (by
    intro k _
    obtain ⟨t, move, permits⟩ := workerChoiceEnabled merge (tape.sender 21) k
    have same : r.state (21+k) = tail.state k := tape.joinStateAtTail tail rfl rfl rfl k
    refine ⟨21+k, by omega, .openChoice workerRoot 5, t, ⟨5, rfl⟩, ?_, ?_⟩
    · change RuleRunner.Step Original (r.state (21+k)) .dispatch _ t
      rw [same]
      exact move
    · change RuleRunner.NativeUrgency.permits Original (r.state (21+k)) _
      rw [same]
      exact permits)
  obtain ⟨m, late, _, owed, taken⟩ := served
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le late
  have same : r.event (21+k) = tail.event k := tape.joinEventAtTail tail rfl rfl rfl k
  have actual := workerCycleEdge merge (tape.sender 21) k
  rw [← same, taken] at actual
  cases actual

#print axioms workerJoinedAlternationLacksChoiceService

#print axioms freshChoiceAfterWorkCommit

end Engine.V7.Contracts.Proofs.R9A
