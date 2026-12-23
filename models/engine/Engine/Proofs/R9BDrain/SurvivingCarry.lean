import Engine.Proofs.R9BDrain.OpenCarry
import Engine.Proofs.R9BSilent.AdmittedConclusion
import Engine.Proofs.R9A.ReceiptProgress
import Engine.Proofs.Outbox.IssueBasis

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- Surviving a native fence with unsettled debt forces an actual covered
installation of the exact same admitted run, reservation, and work clock. -/
theorem survivingWorkFenceInstallsExactCarry (r : Runner Original) (boot : Boots r)
    (service : Temporal r) (limits : Limits) (config : ∀ j, (r.state j).native.limits = some limits)
    (fence old id : Nat) (owed : OwedRecord) (res : Admission.Reservation)
    (fenced : IssueFenceAt r owed.key.issue old fence .a2 .a1)
    (current : (timed (r.state fence)).current owed.key)
    (held : res ∈ (fleet (r.state fence)).occupied) (belongs : res.key = owed.key)
    (admitted : res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state fence)).grantReplies res.id = some (.committed grant))
    (stored : (world (r.state fence)).dispatch.obligations id = some owed)
    (survives : ∀ k ≥ fence, ¬ IssueReplaced r k owed.key ∧ (world (r.state k)).dispatch.decided id = none)
    (covers : (∀ j ≥ fence+1, (timed (r.state j)).current owed.key) →
      (∀ j ≥ fence+1, ¬ Outbox.DrainExitLabel (r.state j) (r.event j) owed.key.issue) →
      ∃ k ≥ fence+1, ∀ j ≥ k,
        (r.state j).native.drain.coveredAtSwitch (timed (r.state j)) owed.key.issue (old+2) ∧
        (r.state j).native.dutyDrain.covered (timed (r.state j)) owed.key.issue .a2 old) :
    CutoverRunAt (r.state fence) owed.key old res ∧
    ∃ m > fence, ∃ abort debt,
      (r.state (fence+1)).native.dutyDrain.snapshots (owed.key.issue, old, .work id) = some debt ∧
      debt.key = owed.key ∧ debt.since = owed.since ∧ debt.deadline = owed.deadline ∧
      debt.nudged = (world (r.state fence)).daemon.nudged id ∧
      (∀ j, fence < j → j ≤ m → CutoverRunAt (r.state j) owed.key (old+1) res ∧
        IssueDrainPhase (r.state j) owed.key.issue .a2 .a1 ∧
        ((r.state j).native.drain.ledger (timed (r.state j)) owed.key.issue).epoch = old+1 ∧
        (world (r.state j)).dispatch.obligations id = some owed) ∧
      CutoverConclusion r m owed.key.issue (old+1) .a2 .a1 abort ∧
      CutoverRunAt (r.state (m+1)) owed.key (if abort then old+2 else old+1) res ∧
      (r.state (m+1)).native.dutyDrain.successors (owed.key.issue, old, .work id) =
        some ⟨debt, if abort then .a2 else .a1, if abort then old+2 else old+1⟩ ∧
      (world (r.state (m+1))).dispatch.obligations id = some owed := by
  have still (j : Nat) (after : fence ≤ j) : (timed (r.state j)).current owed.key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le after
    clear after
    induction d with
    | zero => exact current
    | succ d ih =>
      rcases R9.currentOrLaterRunEpoch r (fence+d) owed.key ih with next | ⟨row, seen, higher⟩
      · exact next
      · exact ((survives (fence+d+1) (by omega)).1
          ⟨row, seen, Or.inr (Or.inr (fun same => by rw [← same] at higher; omega))⟩).elim
  have mode (j : Nat) (after : fence+1 ≤ j) : (r.state j).keepsMode (timed (r.state j)) := by
    obtain ⟨row, found, _, _⟩ := still j (by omega)
    exact R9A.existingIssueKeepsMode r boot j owed.key.issue row found
  obtain ⟨fenceRow, found, stamp⟩ := R9ADelivery.fenceReadsAlignedRow r (config fence) fenced
  obtain ⟨row, saved, same, _⟩ := current
  have eq := Option.some.inj (saved.symm.trans found)
  subst fenceRow
  have before : CutoverRunAt (r.state fence) owed.key old res := ⟨⟨row, saved, same.symm, stamp⟩, held, belongs⟩
  obtain ⟨phase, epoch⟩ := R9ADelivery.fenceStartsAndAdvances r (config fence) fenced
  obtain ⟨afterHeld, afterGrant⟩ := R9.currentAdmittedReservationStays r boot fence owed.key res
    (still fence (Nat.le_refl _)) belongs held admitted
  obtain ⟨m, later, window, result⟩ := R9BSilent.coveredAdmittedDrainReachesFirstBreak r boot service.2.1 limits config
    (fence+1) (old+1) owed.key res .a2 .a1 (still _ (Nat.le_succ _)) afterHeld belongs afterGrant phase epoch mode (by
      intro currentAt noExit
      obtain ⟨k, past, coverage⟩ := covers currentAt noExit
      exact ⟨k, past, fun j a => by simpa only [Nat.add_sub_cancel] using coverage j a⟩)
  rcases result with ⟨abort, actual, installed⟩ | ⟨row, visible, newer, _⟩
  · have openAt (j : Nat) (after : fence ≤ j) : (world (r.state j)).dispatch.obligations id = some owed :=
      (R9.recordedWakeRowsPersist r fence j after).2.2 id owed stored
    obtain ⟨debt, snapshot, key, since, deadline, nudged, writes⟩ := selectedOpenWorkInstallsExactCarry r boot limits config
      fence m old id owed abort fenced (by omega) (still fence (Nat.le_refl _)) stored (survives fence (Nat.le_refl _)).2
      (fun j a b => (window j (by omega) b).2.1) (fun j a _ => still j (by omega))
      (fun j a _ => (survives j (by omega)).2) actual
    exact ⟨before, m, by omega, abort, debt, snapshot, key, since, deadline, nudged,
      (fun j a b => ⟨(window j (by omega) b).1, (window j (by omega) b).2.1,
        (window j (by omega) b).2.2, openAt j (by omega)⟩), actual,
      (by cases abort <;> exact installed), writes, openAt (m+1) (by omega)⟩
  · exact ((survives (m+1) (by omega)).1 ⟨row, visible, Or.inr (Or.inr (fun same => by rw [← same] at newer; omega))⟩).elim

#print axioms survivingWorkFenceInstallsExactCarry

end Engine.V7.Contracts.Proofs.R9BDrain
