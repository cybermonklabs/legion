import Engine.Proofs.R9Wake.WakeFair
import Engine.Proofs.R9Wake.WakeInputs
import Engine.Proofs.R9Wake.WakeReplayObstruction
import Engine.Proofs.R9.PersonWake

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet
open WakeRun (run suffixState)
open WakeFirstDrain (key)
open WakeTail (tail tailFrame tailDisjoint)

private theorem afterTape (merge : OpaqueMerge.State) (n : Nat) (late : 24 ≤ n) :
    (run merge).state n = (tail merge).state (n - 24) := by
  have shift : n = 24 + (n - 24) := by omega
  exact (congrArg (run merge).state shift).trans (suffixState merge (n - 24))

private theorem keepsWakeDebt (merge : OpaqueMerge.State) (n : Nat) (late : 24 ≤ n) :
    CurrentWait ((run merge).state n) key 2 ∧ (world ((run merge).state n)).dispatch.personAnswers 2 = some () ∧
    (fleet ((run merge).state n)).hasAdmittedSlot key ∧
    DutyClock ((run merge).state n) (.work 4) = some (0, 1) ∧
    ((run merge).state n).native.duties.sources 4 = some (.answer 2, key) ∧
    ((run merge).state n).native.pendingInput = none ∧
    (fleet ((run merge).state n)).occupied = (fleet ((run merge).state 24)).occupied := by
  rw [afterTape merge n late]
  have f := tailFrame merge (n - 24)
  obtain ⟨wait, answer, slot, record⟩ := WakeBody.bodyWait f.fleet
  refine ⟨wait, answer, slot, by simp [DutyClock, record], by rw [f.duties]; rfl, f.quiet, ?_⟩
  rw [afterTape merge 24 (by decide)]
  change ((tail merge).state (n - 24)).fleet.fleet.occupied =
    ((tail merge).state 0).fleet.fleet.occupied
  rw [f.fleet, (tailFrame merge 0).fleet] <;> rfl

private theorem noJointWake (merge : OpaqueMerge.State) (n : Nat) (late : 24 ≤ n) :
    ¬ (RuleRunner.nativeDeciderOwns ((run merge).state n).native.drain (timed ((run merge).state n)) key ∧
      ∀ c, ((run merge).state n).gap = some c → c.connected = true) := by
  rw [afterTape merge n late]
  rintro ⟨owns, connected⟩
  rcases tailDisjoint merge (n - 24) with ⟨c, tracked, offline⟩ | ⟨_, _, _, draining⟩
  · have contrary := offline.symm.trans (connected c tracked)
    cases contrary
  · obtain ⟨_, _, _, _, active, _⟩ := owns
    have contrary := active.symm.trans draining
    cases contrary

private theorem noReplacement (merge : OpaqueMerge.State) (n : Nat) (late : 24 ≤ n) :
    ∃ row, (world ((run merge).state n)).dispatch.issues key.issue = some row ∧ row.key key.issue = key ∧
      row.closed ≠ some key ∧ (∀ stop, row.stopped = some stop → stop.stopped ≠ key) := by
  rw [afterTape merge n late]
  have f := (tailFrame merge (n - 24)).fleet
  change ∃ row, (NativeDrain.world ((tail merge).state (n - 24)).fleet).dispatch.issues 0 = some row ∧ _
  rw [f]
  refine ⟨_, WakeBody.bodyRow merge _ _, rfl, ?_, ?_⟩
  · intro impossible
    cases impossible
  · intro stop impossible
    cases impossible

private theorem noLegacy (merge : OpaqueMerge.State) (n : Nat) (late : 24 ≤ n) :
    (((run merge).state n).native.drain.ledger ((run merge).state n).fleet 0).phase ≠ .active .a1 := by
  rw [afterTape merge n late]
  have control := WakeCycle.frameControl (tailFrame merge (n - 24))
  have phase := congrArg NativeDrain.Control.phase control
  intro legacy
  change (((tail merge).state (n - 24)).native.drain.ledger
    ((tail merge).state (n - 24)).fleet 0).toControl.phase = .active .a1 at legacy
  rw [legacy] at phase
  split at phase <;> cases phase

private theorem noJointAvailability (merge : OpaqueMerge.State) :
    ¬ JointWakeAvailability (run merge) 24 key 2 := by
  intro available
  have each (m : Nat) (later : 24 ≤ m) : WakeRunnable (run merge) 24 m key 2 := by
    obtain ⟨_, answer, held, _, _, quiet, _⟩ := keepsWakeDebt merge m later
    obtain ⟨_, _, initialHeld, _, _, _, _⟩ := keepsWakeDebt merge 24 (by decide)
    obtain ⟨res, member, belongs, _⟩ := initialHeld
    refine ⟨later, ⟨res, belongs, ?_⟩, answer, held, quiet, ?_⟩
    · intro j after _
      obtain ⟨wait, _, _, _, _, _, sameSlot⟩ := keepsWakeDebt merge j after
      exact ⟨CurrentWait.registered wait, sameSlot.symm ▸ member⟩
    · intro j after _ handoff
      obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, legacy, _⟩ := handoff
      exact noLegacy merge j after legacy
  obtain ⟨m, later, _, owns, online⟩ := available 24 (by decide)
    (fun k after => ⟨k, Nat.le_refl _, each k after⟩) 24 (by decide)
  exact noJointWake merge m later ⟨owns, online⟩

/-- Actual tracked boot and outside inputs, followed by a fair infinite run.
Dispatch aborts each switch, and the daemon reconnects in every round. The
same answered ask keeps its debt and held slot, but no native wake, legacy
handoff, or replacement occurs. This refutes the unconditional statement. -/
theorem fairWakeNeedsJointAvailability (merge : OpaqueMerge.State) :
    ∃ r : Runner Original, ∃ input : InputTrace, Boots r ∧ Temporal r ∧ CausalInputs r input ∧
      (∀ n ≥ 24, CurrentWait (r.state n) key 2 ∧ (world (r.state n)).dispatch.personAnswers 2 = some () ∧
        (fleet (r.state n)).hasAdmittedSlot key ∧ DutyClock (r.state n) (.work 4) = some (0, 1) ∧
        (r.state n).native.duties.sources 4 = some (.answer 2, key) ∧ (r.state n).native.pendingInput = none ∧
        (fleet (r.state n)).occupied = (fleet (r.state 24)).occupied) ∧
      (∀ n ≥ 24, ¬ (RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key ∧
        ∀ c, (r.state n).gap = some c → c.connected = true)) ∧
      (∀ n, (∃ m ≥ n, ∃ c, (r.state m).gap = some c ∧ c.connected = true) ∧
        ∃ m ≥ n, RuleRunner.nativeDeciderOwns (r.state m).native.drain (timed (r.state m)) key) ∧
      (¬ JointWakeAvailability r 24 key 2) ∧
      ¬ ∃ m ≥ 24, IssueReplaced r m key ∨ LegacyWakeHandoff r 24 m key 2 ∨
        Seen r m (.base (.engine (.engine (.wakePersonWait key.issue)))) := by
  refine ⟨run merge, WakeInputs.inputs, WakeRun.boots merge,
    WakeRun.temporal merge (WakeFair.tailTemporal merge), WakeInputs.causalInputs merge,
    keepsWakeDebt merge, noJointWake merge, ?_, noJointAvailability merge, ?_⟩
  · intro n
    obtain ⟨⟨j, afterJ, c, tracked, connected⟩, ⟨k, afterK, owned⟩⟩ :=
      WakeTail.separateAvailabilityRecurs merge n
    refine ⟨⟨24 + j, by omega, c, ?_, connected⟩, 24 + k, by omega, ?_⟩
    · simpa only [suffixState] using tracked
    · simpa only [suffixState] using owned
  refine disjointWakeCutsRefuteProgress (run merge) 24 key 2 {} ?_ ?_
    (noReplacement merge) (noLegacy merge) ?_
  · intro n late
    rw [afterTape merge n late]
    exact (tailFrame merge (n - 24)).limits
  · exact fun n late => (keepsWakeDebt merge n late).1
  · intro n late
    rw [afterTape merge n late]
    exact tailDisjoint merge (n - 24)

#print axioms fairWakeNeedsJointAvailability

end Engine.V7.Contracts.Proofs.R9
