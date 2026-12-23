import Engine.Proofs.R9.DrainEnable
import Engine.Proofs.R9.DrainConclusionFrame

namespace Engine.V7.Contracts.Proofs.R9BSilent

open Engine.V6
open NativeDutyDrain (Debt)

/-- An open work duty with the same source and nudge as at the fence can be
proposed for the next owner at a quiet cut of the exact frozen native drain. -/
theorem workCarryOffered (s : RuleRunner.State) (issue epoch id : Nat)
    (target : OpaqueModeDrain.Mode) (debt : Debt)
    (configured : s.native.limits.isSome)
    (live : (s.native.drain.ledger s.fleet issue).process ≠ .crashed)
    (generation : (s.native.drain.ledger s.fleet issue).epoch = epoch + 1)
    (draining : (s.native.drain.ledger s.fleet issue).phase = .draining .a2 target)
    (quiet : s.native.pendingInput = none)
    (frozen : s.native.dutyDrain.growingCuts (issue, epoch) = none)
    (snapshot : s.native.dutyDrain.snapshots (issue, epoch, .work id) = some debt)
    (openDuty : NativeDutyDrain.eligible s.fleet issue (.work id) = some debt)
    (noFinal : s.native.dutyDrain.dispositions (issue, epoch, .work id) = none)
    (noProposal : s.native.dutyDrain.proposals (issue, epoch, .work id) = none) :
    let e : RuleRunner.Event := .dutyDrain issue epoch (.work id) ⟨debt, .carry⟩
    ∃ t, RuleRunner.Step Original s .dispatch e t ∧
      RuleRunner.NativeUrgency.permits Original s e ∧ DutyDispositionSelects issue epoch (.work id) s e := by
  have allowed : s.dutyDrainMayRecord issue epoch (.work id) ⟨debt, .carry⟩ :=
    ⟨configured, live, generation, noFinal, target, draining, Or.inl ⟨noProposal,
      .carry debt debt ((NativeDutyDrain.State.frozenCut frozen).trans snapshot) openDuty
        ⟨rfl, rfl, rfl, fun _ eq => eq⟩⟩⟩
  exact ⟨_, .dutyDrain _ _ _ _ _ allowed,
    Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, quiet])), _, rfl, allowed⟩

/-- Finishing a covered carry installs the original debt, not a refreshed
clock. Before writing, the handler still tests for handling or invalidation. -/
theorem exactWorkSuccessor (s : NativeDutyDrain.State) (f : TimedFleet.State)
    (issue epoch installed id : Nat) (owner : OpaqueModeDrain.Mode) (debt : Debt)
    (noFinal : s.dispositions (issue, epoch, .work id) = none)
    (noSuccessor : s.successors (issue, epoch, .work id) = none)
    (proposal : s.proposals (issue, epoch, .work id) = some ⟨debt, .carry⟩)
    (pending : (NativeDuties.world f).dispatch.decided id = none)
    (live : ∀ row, (NativeDuties.world f).dispatch.issues debt.key.issue = some row →
      row.key debt.key.issue = debt.key ∧ row.closed ≠ some debt.key ∧
        ∀ stop, row.stopped = some stop → stop.stopped ≠ debt.key)
    (current : NativeDutyDrain.eligible f issue (.work id) = some debt) :
    (s.conclude f issue .a2 epoch owner installed).successors (issue, epoch, .work id) =
      some ⟨debt, owner, installed⟩ := by
  have resolution := NativeDutyDrain.State.resolveCarry noFinal proposal
    (fun handled => handled pending) (by
      rintro (⟨row, found, changed | closed | ⟨stop, stopped, same⟩⟩ | impossible)
      · exact changed (live row found).1.symm
      · exact (live row found).2.1 closed
      · exact (live row found).2.2 stop stopped same
      · cases impossible) current
  exact (NativeDutyDrain.State.concludesTypedDuty (owner := owner) (installed := installed)
    noFinal noSuccessor resolution).2

/-- A selected disposition for a still-current, unanswered work source
cannot handle or cancel it. Its exact successor debt is the recorded carry. -/
theorem selectedOpenWorkCarryRecords {s t : RuleRunner.State} {issue epoch id : Nat}
    {debt : Debt} {chosen : NativeDutyDrain.Disposition}
    (actual : RuleRunner.Step Original s .dispatch (.dutyDrain issue epoch (.work id) chosen) t)
    (noProposal : s.native.dutyDrain.proposals (issue, epoch, .work id) = none)
    (frozen : s.native.dutyDrain.growingCuts (issue, epoch) = none)
    (snapshot : s.native.dutyDrain.snapshots (issue, epoch, .work id) = some debt)
    (pending : (world s).dispatch.decided id = none)
    (live : ∀ row, (world s).dispatch.issues debt.key.issue = some row →
      row.key debt.key.issue = debt.key ∧ row.closed ≠ some debt.key ∧
        ∀ stop, row.stopped = some stop → stop.stopped ≠ debt.key)
    (current : NativeDutyDrain.eligible s.fleet issue (.work id) = some debt) :
    t.native.dutyDrain.proposals (issue, epoch, .work id) = some ⟨debt, .carry⟩ := by
  cases actual
  expose_names
  obtain ⟨_, _, _, _, _, _, fresh | ⟨prior, found, _⟩⟩ := allowed
  · obtain ⟨_, canRecord⟩ := fresh
    have exactDebt : s.native.dutyDrain.cut s.fleet issue .a2 epoch (.work id) = some debt :=
      (NativeDutyDrain.State.frozenCut frozen).trans snapshot
    cases canRecord with
    | handled _ _ done => exact (done pending).elim
    | cancelled prior found cancelled =>
      have same := Option.some.inj (found.symm.trans exactDebt)
      subst prior
      rcases cancelled with ⟨row, present, changed | closed | ⟨stop, stopped, same⟩⟩ | impossible
      · exact (changed (live row present).1.symm).elim
      · exact ((live row present).2.1 closed).elim
      · exact ((live row present).2.2 stop stopped same).elim
      · cases impossible
    | carry prior now found openNow _ =>
      have same := Option.some.inj (openNow.symm.trans current)
      subst now
      simp [NativeDutyDrain.State.record, put]
  · rw [noProposal] at found
    cases found

/-- Fair selection of an actually available disposition writes the exact
open work proposal. Neither a different duty nor a bare handler label counts. -/
theorem recurringOpenWorkCarryRecorded (r : Runner Original) (n issue epoch id : Nat)
    (debt : Debt) (service : DrainDispositionService r)
    (persists : ∀ k ≥ n,
      (∀ j, n ≤ j → j ≤ k → (r.state j).native.dutyDrain.proposals (issue, epoch, .work id) ≠
        some ⟨debt, .carry⟩) →
      let s := r.state k
      s.native.dutyDrain.proposals (issue, epoch, .work id) = none ∧
      s.native.dutyDrain.growingCuts (issue, epoch) = none ∧
      s.native.dutyDrain.snapshots (issue, epoch, .work id) = some debt ∧
      (world s).dispatch.decided id = none ∧
      (∀ row, (world s).dispatch.issues debt.key.issue = some row →
        row.key debt.key.issue = debt.key ∧ row.closed ≠ some debt.key ∧
          ∀ stop, row.stopped = some stop → stop.stopped ≠ debt.key) ∧
      NativeDutyDrain.eligible s.fleet issue (.work id) = some debt)
    (recurs : (¬ ∃ k ≥ n,
      (r.state k).native.dutyDrain.proposals (issue, epoch, .work id) = some ⟨debt, .carry⟩) →
      ∀ j ≥ n, ∃ k ≥ j, ∃ e t, DutyDispositionSelects issue epoch (.work id) (r.state k) e ∧
        RuleRunner.Step (r.policy k) (r.state k) .dispatch e t ∧
        RuleRunner.NativeUrgency.permits (r.policy k) (r.state k) e) :
    ∃ k ≥ n, (r.state k).native.dutyDrain.proposals (issue, epoch, .work id) = some ⟨debt, .carry⟩ := by
  classical
  apply Classical.byContradiction
  intro missing
  obtain ⟨k, lower, owner, chosen, label, _⟩ := service.2.2.1 issue epoch (.work id) n (recurs missing)
  obtain ⟨unproposed, frozen, snapshot, pending, live, sameDebt⟩ :=
    persists k lower (fun j later _ wrote => missing ⟨j, later, wrote⟩)
  have actual := r.nativeStepAt k _ label (by intro _ impossible; cases impossible)
  have pinned : r.policy k = Original := by simp [Runner.policy]
  rw [pinned, owner] at actual
  exact missing ⟨k + 1, Nat.le_trans lower (Nat.le_succ _),
    selectedOpenWorkCarryRecords actual unproposed frozen snapshot pending live sameDebt⟩

#print axioms recurringOpenWorkCarryRecorded
#print axioms selectedOpenWorkCarryRecords
#print axioms exactWorkSuccessor
#print axioms workCarryOffered

end Engine.V7.Contracts.Proofs.R9BSilent
