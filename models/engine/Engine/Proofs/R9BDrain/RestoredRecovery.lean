import Engine.Proofs.R9BSilent.LatestAbortRetirement
import Engine.Proofs.R9BSilent.RestoredDrainOutcome

namespace Engine.V7.Contracts.Proofs.R9BDrain

open Engine.V6 TimedFleet

/-- A later abort can supply the witness, but never the generation of an
older abort. Keep the exact admitted slot until its stale reader retires. -/
theorem repeatedAbortsExposeRestoredDebt (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (daemon : DaemonService r)
    (limits : Limits) (config : ∀ j, (r.state j).native.limits = some limits)
    (first reader oldStamp duty : Nat) (owed : OwedRecord) (res : Admission.Reservation)
    (firstCurrent : (timed (r.state first)).current owed.key)
    (firstAbort : ∃ epoch target, CutoverConclusion r first owed.key.issue epoch .a2 target true)
    (onlyAborts : ∀ m ≥ first, Outbox.DrainExitLabel (r.state m) (r.event m) owed.key.issue →
      ∃ epoch target, CutoverConclusion r m owed.key.issue epoch .a2 target true)
    (persists : ∀ k ≥ first+1,
      (∀ j, first+1 ≤ j → j < k → r.event j ≠ .retireOlder reader) →
      (timed (r.state k)).current owed.key ∧ (world (r.state k)).currentArchitect owed.key reader)
    (aborts : ∀ j ≥ first+1, ∃ m ≥ j, ∃ epoch target ticket,
      CutoverConclusion r m owed.key.issue epoch .a2 target true ∧
      (timed (r.state m)).current owed.key ∧ (world (r.state m)).currentArchitect owed.key reader ∧
      (timed (r.state m)).starts reader = some ticket ∧ ticket.key = owed.key ∧ ticket.role = .architect ∧
      ((r.state m).native.drain.rows owed.key.issue).effects (.start, reader) = some ⟨reader, .start, .a2, oldStamp⟩ ∧
      oldStamp < epoch+1)
    (keepsSlot : ∀ m ≥ first, ∀ epoch target, CutoverConclusion r m owed.key.issue epoch .a2 target true →
      CutoverRunAt (r.state (m+1)) owed.key (epoch+1) res ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (m+1))).grantReplies res.id = some (.committed grant)))
    (keepsDebt : ∀ j ≥ first+1,
      (world (r.state j)).dispatch.obligations duty = some owed ∧ (world (r.state j)).dispatch.decided duty = none) :
    ∃ abort ≥ first, ∃ retired > abort, ∃ epoch target,
      CutoverConclusion r abort owed.key.issue epoch .a2 target true ∧ r.event retired = .retireOlder reader ∧
      (∀ j, abort < j → j ≤ retired+1 → CutoverRunAt (r.state j) owed.key (epoch+1) res) ∧
      DutyOpen (r.state (retired+1)) owed.key (.work duty) ∧
      (ArchitectOwed (r.state (retired+1)) owed.key ∨
        PermittedSilentWait r (project r input) (retired+1) owed.key duty owed) := by
  obtain ⟨abort, after, retired, later, epoch, target, actual, selected, readerAt, owns, window⟩ :=
    R9BSilent.repeatedAbortRetiresWithinLastRestoredGeneration r boot first reader oldStamp owed.key limits daemon config
      firstCurrent firstAbort onlyAborts persists aborts
  obtain ⟨firstRun, firstGrant⟩ := keepsSlot abort after epoch target actual
  have reservation (d : Nat) (through : abort+1+d ≤ retired) :
      res ∈ (fleet (r.state (abort+1+d))).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state (abort+1+d))).grantReplies res.id = some (.committed grant)) := by
    induction d with
    | zero => exact ⟨firstRun.2.1, firstGrant⟩
    | succ d prior =>
      obtain ⟨held, grant⟩ := prior (by omega)
      exact R9.currentAdmittedReservationStays r boot (abort+1+d) owed.key res
        (window _ (by omega) (by omega)).1 firstRun.2.2 held grant
  have admitted (j : Nat) (past : abort < j) (through : j ≤ retired) :
      res ∈ (fleet (r.state j)).occupied ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state j)).grantReplies res.id = some (.committed grant)) := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le (show abort+1 ≤ j by omega)
    exact reservation d through
  have runAt (j : Nat) (past : abort < j) (through : j ≤ retired) : CutoverRunAt (r.state j) owed.key (epoch+1) res := by
    obtain ⟨_, owns, era⟩ := window j past through
    obtain ⟨row, stored, key, _, _, stamp⟩ := owns
    exact ⟨⟨row, stored, key.symm, stamp.symm.trans era⟩, (admitted j past through).1, firstRun.2.2⟩
  have read := (window retired later (Nat.le_refl _)).1
  have held := admitted retired later (Nat.le_refl _)
  obtain ⟨stored, unhandled⟩ := keepsDebt retired (by omega)
  obtain ⟨closedRun, _, openDebt, onward⟩ := R9BSilent.staleRetirementKeepsRestoredDebt r input boot causal daemon
    retired reader duty (epoch+1) owed res selected read readerAt (runAt retired later (Nat.le_refl _))
    ⟨res, held.1, firstRun.2.2, held.2⟩ owns stored unhandled
  refine ⟨abort, after, retired, later, epoch, target, actual, selected, ?_, openDebt, onward⟩
  intro j past through
  by_cases earlier : j ≤ retired
  · exact runAt j past earlier
  · have same : j = retired+1 := by omega
    exact same ▸ closedRun

#print axioms repeatedAbortsExposeRestoredDebt

end Engine.V7.Contracts.Proofs.R9BDrain
