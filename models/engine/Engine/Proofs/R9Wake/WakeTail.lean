import Engine.Proofs.R9Wake.WakeCycle
import Engine.Proofs.R9Wake.WakeReplayScope

namespace Engine.V7.Contracts.Proofs.R9.WakeTail

open Engine.V6 TimedFleet WakeCycle

private def elapsedEpoch : Nat → Nat
  | 0 => 0
  | n + 1 => elapsedEpoch n + 2

private theorem epochValue (n : Nat) : elapsedEpoch n = 2 * n := by
  induction n with
  | zero => rfl
  | succ n ih => simp only [elapsedEpoch, ih]; omega

private noncomputable def round (merge : OpaqueMerge.State) : (n : Nat) → Cut merge n (elapsedEpoch n)
  | 0 => firstCut merge
  | n + 1 => nextCut (round merge n)

private theorem samplesStep (merge : OpaqueMerge.State) (n : Nat) :
    RuleRunner.Step Original (sample (round merge (n / 6)) (n % 6)) (owner (n % 6))
      (event (round merge (n / 6)) (n % 6)) (sample (round merge ((n + 1) / 6)) ((n + 1) % 6)) := by
  by_cases final : n % 6 = 5
  · have nextRound : (n + 1) / 6 = n / 6 + 1 := by omega
    have firstPhase : (n + 1) % 6 = 0 := by omega
    rw [nextRound, firstPhase, final]
    exact closeRound (round merge (n / 6))
  · have sameRound : (n + 1) / 6 = n / 6 := by omega
    have nextPhase : (n + 1) % 6 = n % 6 + 1 := by omega
    rw [sameRound, nextPhase]
    exact inside _ _ (by omega)

noncomputable def tail (merge : OpaqueMerge.State) : Runner Original where
  state n := sample (round merge (n / 6)) (n % 6)
  owner n := owner (n % 6)
  event n := event (round merge (n / 6)) (n % 6)
  sender _ := WakeFirstDrain.initialMail merge
  senderEvent _ := none
  originalUntil := 0
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    refine ⟨samplesStep merge n, rfl, Or.inr (Or.inl ?_)⟩
    simp [RuleRunner.Rules.allowsNormal, (sampleFrame (round merge (n / 6)) (n % 6)).quiet]

theorem tailTracked (merge : OpaqueMerge.State) (n : Nat) :
    ∃ cursor, ((tail merge).state n).gap = some cursor :=
  sampleTracked (round merge (n / 6)) (n % 6)

theorem tailFrame (merge : OpaqueMerge.State) (n : Nat) :
    Frame merge ((tail merge).state n) (n / 6 + if n % 6 < 3 then 0 else 1)
      (2 * (n / 6) + if n % 6 < 5 then 1 else 2)
      (if n % 6 < 5 then .draining .a2 .a1 else .active .a2) := by
  rw [← epochValue]
  exact sampleFrame (round merge (n / 6)) (n % 6)

theorem tailDisjoint (merge : OpaqueMerge.State) (n : Nat) :
    (∃ c, ((tail merge).state n).gap = some c ∧ c.connected = false) ∨
      ∃ epoch, DutyDrainAt ((tail merge).state n) 0 epoch := by
  by_cases drained : n % 6 < 5
  · right
    have frame := tailFrame merge n
    simp only [ite_eq_left drained] at frame
    have ctrl := frameControl frame
    exact ⟨_, congrArg NativeDrain.Control.epoch ctrl, .a1, congrArg NativeDrain.Control.phase ctrl⟩
  · left
    have last : n % 6 = 5 := by omega
    change ∃ c, (sample (round merge (n / 6)) (n % 6)).gap = some c ∧ c.connected = false
    rw [last]
    exact lastDisconnected (round merge (n / 6))

theorem tailClock (merge : OpaqueMerge.State) : ClockRuns (tail merge) := by
  intro n deadline
  let m := 6 * (n + deadline)
  have f := (tailFrame merge m).fleet
  have now : ((tail merge).state m).fleet.now = n + deadline := by
    rw [f]
    change m / 6 + (if m % 6 < 3 then 0 else 1) = n + deadline
    have division : m / 6 = n + deadline := by dsimp [m]; omega
    have remainder : m % 6 = 0 := by dsimp [m]; omega
    rw [division, remainder] <;> rfl
  exact ⟨m, by dsimp [m]; omega, by change deadline ≤ ((tail merge).state m).fleet.now; omega⟩

theorem tailEpochs (merge : OpaqueMerge.State) (i epoch : Nat) :
    ∃ last, ∀ n ≥ last, ¬ DrainAtEpoch ((tail merge).state n) i epoch := by
  refine ⟨6 * epoch, ?_⟩
  intro n late drained
  have f := tailFrame merge n
  have ctl := frameControl f
  by_cases root : i = 0
  · subst i
    have exactEpoch := congrArg NativeDrain.Control.epoch ctl
    change (((tail merge).state n).native.drain.ledger ((tail merge).state n).fleet 0).toControl.epoch =
      2 * (n / 6) + (if n % 6 < 5 then 1 else 2) at exactEpoch
    have same := drained.1
    change (((tail merge).state n).native.drain.ledger ((tail merge).state n).fleet 0).toControl.epoch = epoch at same
    rw [same] at exactEpoch
    split at exactEpoch <;> omega
  · obtain ⟨_, old, target, phase⟩ := drained
    change (((tail merge).state n).native.drain.ledger ((tail merge).state n).fleet i).toControl.phase = _ at phase
    simp [NativeDrain.State.ledger, f.control, f.fleet, put, root,
      WakeBody.otherIssueAbsent merge _ _ i root] at phase

theorem replaysRecur (merge : OpaqueMerge.State) :
    Services (tail merge) .daemon (fun input => ∃ mark, input = .gap (.reconnect mark)) := by
  intro n _
  let m := 6 * n
  have zero : m % 6 = 0 := by dsimp [m]; omega
  refine ⟨m, by dsimp [m]; omega, ?_, ?_⟩
  · change owner (m % 6) = _
    rw [zero]; rfl
  · change ∃ mark, event (round merge (m / 6)) (m % 6) = _
    rw [zero]
    exact ⟨_, rfl⟩

/-- Each side of the wake gate opens infinitely often, but at different
samples: replay at phase one, native ownership at phase five. -/
theorem separateAvailabilityRecurs (merge : OpaqueMerge.State) (n : Nat) :
    (∃ m ≥ n, ∃ c, ((tail merge).state m).gap = some c ∧ c.connected = true) ∧
    ∃ m ≥ n, RuleRunner.nativeDeciderOwns ((tail merge).state m).native.drain
      (timed ((tail merge).state m)) WakeFirstDrain.key := by
  constructor
  · let m := 6 * n + 1
    have phase : m % 6 = 1 := by dsimp [m]; omega
    refine ⟨m, by dsimp [m]; omega, ?_⟩
    change ∃ c, (sample (round merge (m / 6)) (m % 6)).gap = some c ∧ c.connected = true
    rw [phase]
    exact firstReplayConnected (round merge (m / 6))
  · let m := 6 * n + 5
    have phase : ¬ m % 6 < 5 := by dsimp [m]; omega
    have f := tailFrame merge m
    simp only [ite_eq_right phase] at f
    have ctl := frameControl f
    let epoch := 2 * (m / 6) + 2
    refine ⟨m, by dsimp [m]; omega, WakeBody.rowAt epoch, ?_, rfl, rfl,
      congrArg NativeDrain.Control.phase ctl, congrArg NativeDrain.Control.epoch ctl⟩
    change (NativeDrain.world ((tail merge).state m).fleet).dispatch.issues 0 = _
    rw [f.fleet]
    exact WakeBody.bodyRow merge _ _

theorem tailEvent (merge : OpaqueMerge.State) (n : Nat) :
    ∃ r : Nat, (tail merge).event n = match n % 6 with
      | 0 => .gap (.reconnect r)
      | 1 => .dutyDrain 0 (2 * (n / 6)) (.work 4) ⟨WakeBody.answerDebt, .carry⟩
      | 2 => .gap (.fleet .tick)
      | 3 => .gap .disconnect
      | 4 => .drain (.abortSwitch 0 (2 * (n / 6) + 1))
      | _ => .drain (.fence 0 .a1) := by
  refine ⟨(round merge (n / 6)).cursor.published, ?_⟩
  change event (round merge (n / 6)) (n % 6) = _
  generalize h : n % 6 = j
  rcases j with _ | _ | _ | _ | _ | _ <;> simp only [event, epochValue]

#print axioms tail
#print axioms tailFrame
#print axioms tailTracked
#print axioms tailDisjoint
#print axioms tailClock
#print axioms tailEpochs
#print axioms replaysRecur
#print axioms separateAvailabilityRecurs
#print axioms tailEvent

end Engine.V7.Contracts.Proofs.R9.WakeTail
