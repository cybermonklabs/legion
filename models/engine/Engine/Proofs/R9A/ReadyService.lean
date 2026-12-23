import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- The owning issue's boot makes the exact durably saved frame consumable.
Acceptance uses the saved arrival clock, not the later recovery clock, and
requires no further runtime input or Envoy reconnect. -/
theorem savedReadyRecoveryEnabled (s : RuleRunner.State) (id : SessionId) (frame : RuleRunner.SavedReady)
    (recorded : s.native.savedReady id = some frame) (valid : s.validReady id frame)
    (up : (s.native.drain.ledger s.fleet frame.ticket.key.issue).process ≠ .crashed)
    (olderRetired : Original.permitsEpoch s.fleet frame.ticket.key)
    (keeps : s.keepsMode s.fleet) (quiet : s.native.pendingInput = none) :
    ∃ next, RuleRunner.Step Original s .daemon (.recoverReady id) next ∧
      RuleRunner.NativeUrgency.permits Original s (.recoverReady id) ∧
      next.fleet.results id = some (.running s.fleet.now) ∧ next.native.savedReady id = none := by
  have admissible := valid
  obtain ⟨pending, _, outbox, _, stamp, exactId, exactKind, phase, modeEpoch, noReceipt, noDisposition,
    row, found, key, active, stepless, rowEpoch, mode⟩ := admissible
  let w := world s
  let old : Attempt := ⟨frame.ticket.key, frame.ticket.role, .pending⟩
  let next : World := { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts id (some { old with phase := .running })
    workerOutbox := w.daemon.emitWorkerTurn id old.role
    architectAuthority := if old.role = .architect then put w.daemon.architectAuthority old.key (some id)
      else w.daemon.architectAuthority } }
  let t := NativeTiming.acceptReady s.fleet id frame.ticket next
  have ready : Move w .daemon (.receiveRunning id) next :=
    .receiveRunning w id old row pending.2.2 rfl outbox found key
  have keepMode : s.keepsMode t := by
    intro i attached
    have before := keeps i attached
    by_cases worker : frame.ticket.role = .worker <;>
      simpa [RuleRunner.observeMode, t, NativeTiming.acceptReady, worker, next, w] using before
  have authorized : Original.authorizesReady s frame.ticket :=
    ⟨Or.inl ⟨row, found, key, active⟩, Or.inr olderRetired⟩
  have canCommit : Original.permitsDrainFleet s (.connected id) t := by
    unfold RuleRunner.Rules.permitsDrainFleet
    split
    · trivial
    · refine ⟨?_, ?_, ?_⟩
      · intro i x known
        have same : (NativeDrain.world t).dispatch.issues i = some x := by
          by_cases worker : frame.ticket.role = .worker <;>
            simpa [NativeDrain.world, t, NativeTiming.acceptReady, worker, next, w] using known
        exact ⟨x, same, rfl, rfl⟩
      · rintro i ⟨kind, j⟩ effect absent
        cases kind <;> cases absent
      · rintro i ⟨kind, j⟩ committed
        cases kind <;> try cases committed
        have idMatch : id = j := by
          change (decide (id = j ∧ _) && _) = true at committed
          exact (of_decide_eq_true (Bool.and_eq_true_iff.mp committed).1).1
        subst j
        have issueMatch : frame.ticket.key.issue = i := by
          change (_ && ((world s).daemon.attempts id).any _) = true at committed
          have exactAttempt := (Bool.and_eq_true_iff.mp committed).2
          rw [pending.2.2] at exactAttempt
          exact (of_decide_eq_true exactAttempt).1
        subst i
        refine ⟨?_, ?_⟩
        · intro effect captured
          have same := Option.some.inj (stamp.symm.trans captured)
          subst effect
          exact ⟨row, found, Or.inl ⟨up, phase, modeEpoch, rowEpoch, mode⟩, noReceipt, noDisposition, stepless⟩
        · intro absent
          cases absent.symm.trans stamp
  exact ⟨_, .recoverReady s id frame next recorded valid authorized ready keepMode canCommit,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])), by simp [NativeTiming.acceptReady, put],
    by simp [put]⟩

#print axioms savedReadyRecoveryEnabled

end Engine.V7.Contracts.Proofs.R9A
