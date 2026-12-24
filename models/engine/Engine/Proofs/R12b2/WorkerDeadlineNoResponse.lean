import Engine.Proofs.R12b2.WorkerDeadlineStatement
import Engine.Proofs.R12b2.WorkInputs

namespace Engine.V7.Proofs.R12b2.WorkerDeadlineNoResponse

open Engine.V6 Contracts TimedFleet FairContinuation
open Contracts.Proofs.R12b2

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def input : InputTrace := WorkTail.workScript .heartbeat

private def meter (s : RuleRunner.State) : RuleRunner.State :=
  let f := { s.fleet with now := s.fleet.now + 1 }
  { s with fleet := f, native := { s.native with spent := NativeTiming.meters s.fleet s.native.spent f.now } }

private theorem meterStep (s : RuleRunner.State) (sender : RuleRunner.SenderState)
    (cfg : s.native.limits = some {}) (mode : s.modeIssue = none) (gap : s.gap = none)
    (input : s.native.pendingInput = none) (release : s.native.pendingRelease = none) :
    ComposedStep Original s sender .daemon (.fleet .tick) none (meter s) sender := by
  let f : TimedFleet.State := { s.fleet with now := s.fleet.now + 1 }
  have normal : Original.allowsNormal s.native := by unfold RuleRunner.Rules.allowsNormal; rw [input]; trivial
  have allowed : Original.permitsNativeFleet s .tick f := by
    unfold RuleRunner.Rules.permitsNativeFleet; rw [cfg]; exact ⟨normal, trivial⟩
  have drain : Original.permitsDrainFleet s .tick f := by
    unfold RuleRunner.Rules.permitsDrainFleet; rw [cfg]
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ h; cases kind <;> cases h
    · rintro _ ⟨kind, _⟩ h; cases kind <;> cases h
  have step : RuleRunner.Step Original s .daemon (.fleet .tick)
      { s with fleet := f, native := s.native.captureFleet s.fleet .tick f } :=
    .fleet _ (.native (.tick _)) (by intro _ h; rw [mode] at h; cases h) gap trivial (Or.inl rfl) allowed drain
  have eq := clockNativeMeter s (s.fleet.now + 1) cfg release
  change s.native.captureFleet s.fleet .tick f = _ at eq
  rw [eq] at step
  exact ⟨step, rfl, Or.inr (Or.inl normal)⟩

private def state (merge : OpaqueMerge.State) : Nat → RuleRunner.State
  | 0 => (WorkerLaunch.runningPrefix merge).state 16
  | n + 1 => meter (state merge n)

private def LiveWithoutEffect (s : RuleRunner.State) : Prop :=
  s.native.limits = some {} ∧ s.modeIssue = none ∧ s.gap = none ∧ s.native.pendingInput = none ∧
  s.native.pendingRelease = none ∧ (world s).daemon.attempts 7 = some ⟨key, .worker, .running⟩ ∧
  (world s).daemon.clocks 7 = some 0 ∧ (world s).dispatch.issues 0 = some row ∧
  s.native.workers.exhausted 7 = none

private theorem stable (merge : OpaqueMerge.State) (n : Nat) : LiveWithoutEffect (state merge n) := by
  induction n with
  | zero => exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩
  | succ n prior => exact prior

private def tail (merge : OpaqueMerge.State) : Runner Original where
  state := state merge
  owner := fun _ => .daemon
  event := fun _ => .fleet .tick
  sender := fun _ => (WorkerLaunch.runningPrefix merge).sender 16
  senderEvent := fun _ => none
  valid n := by
    obtain ⟨cfg, mode, gap, input, release, _⟩ := stable merge n
    exact meterStep _ _ cfg mode gap input release

private def silentClock (merge : OpaqueMerge.State) : Runner Original :=
  (WorkerLaunch.runningPrefix merge).join (tail merge) rfl rfl rfl

private theorem noSource (merge : OpaqueMerge.State) (n obligation : Nat) :
    (project (silentClock merge) input).sourceCommit n ≠ some (.session 7 0, key, obligation) := by
  let r := silentClock merge
  classical
  have fallback (source : Option (SourceId × EscalationKey × Nat)) :
      source = (if h : ∃ x : SourceId × EscalationKey × Nat, ∃ report,
        x.1 = .report report ∧ ActualReport r n report x.2.1 x.2.2
        then some (Classical.choose h) else none) → source ≠ some (.session 7 0, key, obligation) := by
    rintro rfl chosen
    split at chosen
    · rename_i found
      obtain ⟨_, tag, _⟩ := Classical.choose_spec found
      rw [congrArg Prod.fst (Option.some.inj chosen)] at tag
      cases tag
    · cases chosen
  change (project r input).sourceCommit n ≠ _
  apply fallback
  by_cases early : n < 16
  · have event : r.event n = (WorkerLaunch.runningPrefix merge).event n :=
      (((WorkerLaunch.runningPrefix merge).joinBefore (tail merge) rfl rfl rfl).2 n early).2.1
    simp only [project, event]
    rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | rfl | omega
  · have sample : 16 + (n - 16) = n := by omega
    have eq := (WorkerLaunch.runningPrefix merge).joinEventAtTail (tail merge) rfl rfl rfl (n - 16)
    rw [sample] at eq
    have event : r.event n = .fleet .tick := eq
    simp only [project, event] <;> rfl

/-- The deadline predicate rejects a booted, overdue worker that receives no
response and stays running. The deliberately unserviced clock tail is a
statement control, not a fair-original counterexample. -/
theorem overdueWorkerWithoutResponse (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, Boots r ∧
      (∀ m ≥ 17, (world (r.state m)).daemon.attempts 7 = some ⟨key, .worker, .running⟩) ∧
      ¬ DueWorkerWithRetirement r (project r input) := by
  let r := silentClock merge
  have snap (n : Nat) (late : 16 ≤ n) : r.state n = state merge (n - 16) := by
    have idx : 16 + (n - 16) = n := by omega
    have eq := (WorkerLaunch.runningPrefix merge).joinStateAtTail (tail merge) rfl rfl rfl (n - 16)
    rw [idx] at eq
    exact eq
  have edge (n : Nat) (late : 16 ≤ n) : r.event n = .fleet .tick := by
    have idx : 16 + (n - 16) = n := by omega
    have eq := (WorkerLaunch.runningPrefix merge).joinEventAtTail (tail merge) rfl rfl rfl (n - 16)
    rw [idx] at eq
    exact eq
  have stableAt (n : Nat) (late : 16 ≤ n) : LiveWithoutEffect (r.state n) := by
    rw [snap n late]
    exact stable merge (n - 16)
  have initial := ((WorkerLaunch.runningPrefix merge).joinBefore (tail merge) rfl rfl rfl).1 0 (by decide)
  have initialState : r.state 0 = (WorkerLaunch.runningPrefix merge).state 0 := initial.1
  have boot : Boots r := by
    unfold Boots
    rw [initialState]
    exact ⟨⟨_, _, _, rfl⟩, ⟨.a2, rfl⟩, (by intro _ h; cases h), (by intro _ h; cases h), initial.2.trans rfl, rfl⟩
  refine ⟨r, boot, fun m late => (stableAt m (by omega)).2.2.2.2.2.1, ?_⟩
  intro deadline
  have now : 0 + (project r input).workerLimit 0 ≤ (timed (r.state 17)).now := by
    change 0 + r.limits.worker 0 ≤ (timed (r.state 17)).now
    unfold Runner.limits
    rw [initialState, snap 17 (by decide)]
    exact Nat.le_refl 1
  have atDue := stableAt 17 (by decide)
  obtain ⟨m, later, activity | replaced | exhausted | ordinary | retired⟩ | ⟨m, owed, source, _⟩ :=
    deadline 17 7 key 0 atDue.2.2.2.2.2.1 atDue.2.2.2.2.2.2.1 now
  · have before := (stableAt m (by omega)).2.2.2.2.2.2.1
    have after := (stableAt (m + 1) (by omega)).2.2.2.2.2.2.1
    exact activity.1 (before.trans after.symm)
  · obtain ⟨x, found, close | ⟨stop, written, same⟩ | newer⟩ := replaced
    all_goals
      have eq : row = x := Option.some.inj ((stableAt m (by omega)).2.2.2.2.2.2.2.1.symm.trans found)
      subst x
    · cases close
    · cases written
    · exact newer rfl
  · obtain ⟨_, _, written, _, _⟩ := exhausted
    rw [(stableAt (m + 1) (by omega)).2.2.2.2.2.2.2.2] at written
    cases written
  · have event := ordinary.1
    rw [edge m (by omega)] at event
    cases event
  · have event := retired.1
    rw [edge m (by omega)] at event
    cases event
  · exact noSource merge m owed source

#print axioms overdueWorkerWithoutResponse

end Engine.V7.Proofs.R12b2.WorkerDeadlineNoResponse
