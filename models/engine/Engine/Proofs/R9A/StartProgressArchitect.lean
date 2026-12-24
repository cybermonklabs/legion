import Engine.Proofs.R9A.StableArchitect
import Engine.Proofs.R9A.AdmittedSlotFrame
import Engine.Proofs.R9A.AttemptDebt
import Engine.Proofs.R9A.BackoffFrame
import Engine.Proofs.R9A.CurrentRunFrame
import Engine.Proofs.R9A.NativeLeaseFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

/-- The architect arm of StartProgress: the exact current launch is
submitted, or the issue, wait, or mode clears its native duty. The
contract's pause alternative is allowed but unnecessary under Temporal. -/
theorem architectStartProgress (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits) :
    ∀ n key, OfferedStart r (project r input) n key →
      JointLaunchAvailability r (project r input) (.architect key) → ∃ m ≥ n,
      (∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r (project r input) m id ticket) ∨
      IssueReplaced r m key ∨ (world (r.state m)).openPersonWait key ∨ PausedFrom r m (ArchitectOwed · key) ∨
      (∃ x y, (world (r.state n)).dispatch.issues key.issue = some x ∧
        (world (r.state m)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch) := by
  intro n key offered joint
  apply Classical.byContradiction
  intro noProgress
  obtain ⟨⟨wanted, firstIdle, firstOwns⟩, _, due, initialRow, initialLookup, _⟩ := offered
  have noReplaced (m : Nat) (later : n ≤ m) : ¬ IssueReplaced r m key :=
    fun replaced => noProgress ⟨m, later, Or.inr (Or.inl replaced)⟩
  have noWait (m : Nat) (later : n ≤ m) : ¬ (world (r.state m)).openPersonWait key :=
    fun waiting => noProgress ⟨m, later, Or.inr (Or.inr (Or.inl waiting))⟩
  have noMode (m : Nat) (later : n ≤ m) (row : Issue)
      (found : (world (r.state m)).dispatch.issues key.issue = some row) : row.modeEpoch = initialRow.modeEpoch := by
    apply Classical.byContradiction
    intro changed
    exact noProgress ⟨m, later, Or.inr (Or.inr (Or.inr (Or.inr ⟨initialRow, row, initialLookup, found, Ne.symm changed⟩)))⟩
  obtain ⟨x, firstRes, held, resKey, found, keyed, active, _, paid⟩ := wanted
  have firstCurrent : (timed (r.state n)).current key := ⟨x, found, keyed.symm, active⟩
  have steady := noReplacementKeepsCurrent r n key firstCurrent noReplaced
  have owned := stableModeEpochKeepsNativeOwnership r cfg n key initialRow firstOwns steady noMode
  have slots (m : Nat) (later : n ≤ m) : (fleet (r.state m)).hasAdmittedSlot key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction d with
    | zero => exact ⟨firstRes, held, resKey, paid⟩
    | succ d old => exact currentAdmittedSlotPersists r boot (n + d) key (steady _ (by omega)) old
  have idle (m : Nat) (later : n ≤ m) : ¬ LiveOrReplacing (world (r.state m)) key := by
    intro live
    obtain ⟨j, later, id, ticket, exactKey, role, written⟩ := newLiveArchitectHasStart r boot n m key later firstIdle live
    exact noProgress ⟨j, later, Or.inl ⟨id, ticket, exactKey, role,
      writtenStartWasSubmitted r (project r input) limits cfg j id ticket written⟩⟩
  obtain ⟨m, later, id, ticket, exactKey, role, written⟩ := stableDueArchitectSubmits r input boot service cfg n key joint (by
    intro m later
    obtain ⟨row, current, keyed, live⟩ := steady m later
    obtain ⟨res, held, same, paid⟩ := slots m later
    have whenDue := retryRemainsDueWithoutArchitect r n m key later due (fun j lower _ => idle j lower)
    exact ⟨⟨⟨row, res, held, same, current, keyed.symm, live, noWait m later, paid⟩, idle m later, owned m later⟩, whenDue⟩)
  exact noProgress ⟨m, later, Or.inl ⟨id, ticket, exactKey, role, written⟩⟩

#print axioms architectStartProgress

end Engine.V7.Contracts.Proofs.R9A
