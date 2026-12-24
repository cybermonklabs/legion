import Engine.Proofs.R9A.FreshStart
import Engine.Proofs.R9A.LaunchFrame
import Engine.Proofs.R9A.AdmittedSlotFrame
import Engine.Proofs.R9A.CurrentRunFrame
import Engine.Proofs.R9ARecovery.IssueFootprint

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- A running architect on an observed exact run must have launched on
that active run. Its admitted slot survives until a real run replacement. -/
theorem authorHasCurrentAdmittedRun (r : Runner Original) (boot : Boots r) (n id : Nat)
    (key : EscalationKey) (row : Issue) (known : (world (r.state n)).dispatch.issues key.issue = some row)
    (scope : row.key key.issue = key) (author : (world (r.state n)).currentArchitect key id) :
    (timed (r.state n)).current key ∧ (fleet (r.state n)).hasAdmittedSlot key := by
  obtain ⟨ticket, saved, ticketKey, role⟩ :=
    R9A.attemptTicketMatches r boot n id ⟨key, .architect, .running⟩ author.2
  obtain ⟨launch, earlier, written⟩ := R9A.startTicketOrigin r boot n id ticket saved
  have selected : Seen r launch (.start key id) := by
    rcases R9A.startWrittenHasLabel r launch id ticket written with architect | worker
    · simpa only [ticketKey] using architect
    · have other := R9A.workerLabelWritesExactTicket r launch id ticket.key worker
      have impossible := Option.some.inj (written.2.1.symm.trans other.2.1)
      have wrong := congrArg StartClock.role impossible
      change ticket.role = .worker at wrong
      rw [role] at wrong
      cases wrong
  obtain ⟨_, wanted, _⟩ := R9A.architectLaunchWrites r launch id key selected
  obtain ⟨initial, reservation, held, belongs, initialKnown, initialScope, active, _, granted⟩ := wanted
  have currentAtLaunch : (timed (r.state launch)).current key := ⟨initial, initialKnown, initialScope.symm, active⟩
  have inWindow (m : Nat) (past : launch ≤ m) (before : m ≤ n) : (timed (r.state m)).current key := by
    obtain ⟨current, present, lower⟩ := R9A.issueRunEpochNeverDecreases r launch key.issue initial initialKnown m past
    obtain ⟨last, observed, upper⟩ := R9A.issueRunEpochNeverDecreases r m key.issue current present n before
    have same := Option.some.inj (observed.symm.trans known)
    subst last
    have eq : current.row.basis.epoch = key.epoch := by
      have left := congrArg EscalationKey.epoch initialScope
      have right := congrArg EscalationKey.epoch scope
      change initial.row.basis.epoch = key.epoch at left
      change row.row.basis.epoch = key.epoch at right
      omega
    have currentKey : current.key key.issue = key := by
      change (⟨key.issue, current.row.basis.epoch⟩ : EscalationKey) = key
      cases key with
      | mk issue epoch => exact congrArg (EscalationKey.mk issue) eq
    exact currentAtSameLaterKey r launch m key past currentAtLaunch current present currentKey
  have slots (k : Nat) (before : launch+k ≤ n) : (fleet (r.state (launch+k))).hasAdmittedSlot key := by
    induction k with
    | zero => exact ⟨reservation, held, belongs, granted⟩
    | succ k previous =>
      have past : launch+k ≤ n := by omega
      exact R9A.currentAdmittedSlotPersists r boot (launch+k) key (inWindow (launch+k) (by omega) past) (previous past)
  obtain ⟨k, exactCut⟩ := Nat.exists_eq_add_of_le (Nat.le_of_lt earlier)
  have present := slots k (by omega)
  exact ⟨inWindow n (Nat.le_of_lt earlier) (Nat.le_refl _), exactCut.symm ▸ present⟩

#print axioms authorHasCurrentAdmittedRun

/-- The admitted slot remains available to this authoring run as long as
it survives, irrespective of the current mode or the actor's process. -/
theorem survivingRunRetainsAdmittedSlot (r : Runner Original) (boot : Boots r) (n m : Nat) (key : EscalationKey)
    (later : n ≤ m) (initial : (fleet (r.state n)).hasAdmittedSlot key)
    (current : ∀ j, n ≤ j → j ≤ m → (timed (r.state j)).current key) :
    (fleet (r.state m)).hasAdmittedSlot key := by
  obtain ⟨k, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction k with
  | zero => exact initial
  | succ k previous =>
    have slot := previous (fun j lower upper => current j lower (by omega))
    exact R9A.currentAdmittedSlotPersists r boot (n+k) key (current (n+k) (by omega) (by omega)) slot

#print axioms survivingRunRetainsAdmittedSlot

/-- A later query cannot miss an earlier real replacement. If the run
ever advanced, its old key cannot be installed again by a later mode. -/
theorem noLateReplacementKeepsSourceRun (r : Runner Original) (source query : Nat) (key : EscalationKey)
    (initial : (timed (r.state source)).current key)
    (notReplaced : ∀ m ≥ query, ¬ IssueReplaced r m key) :
    ∀ m ≥ source, (timed (r.state m)).current key := by
  intro m later
  have futureCurrent : (timed (r.state (max m query))).current key := by
    rcases currentRunHasCurrentOrReplacement r source (max m query) key
      (Nat.le_trans later (Nat.le_max_left _ _)) initial with current | replaced
    · exact current
    · exact (notReplaced (max m query) (Nat.le_max_right _ _) replaced).elim
  obtain ⟨x, known, xKey, xLive⟩ := initial
  obtain ⟨middle, seen, lower⟩ := R9A.issueRunEpochNeverDecreases r source key.issue x known m later
  obtain ⟨future, stored, upper⟩ := R9A.issueRunEpochNeverDecreases r m key.issue middle seen (max m query) (Nat.le_max_left _ _)
  obtain ⟨actual, present, scope, _⟩ := futureCurrent
  have same := Option.some.inj (stored.symm.trans present)
  subst actual
  have exactEpoch : middle.row.basis.epoch = key.epoch := by
    have left := congrArg EscalationKey.epoch xKey
    have right := congrArg EscalationKey.epoch scope
    change key.epoch = x.row.basis.epoch at left
    change key.epoch = future.row.basis.epoch at right
    omega
  have exactKey : middle.key key.issue = key := by
    cases key with
    | mk issue epoch => exact congrArg (EscalationKey.mk issue) exactEpoch
  exact currentAtSameLaterKey r source m key later ⟨x, known, xKey, xLive⟩ middle seen exactKey

#print axioms noLateReplacementKeepsSourceRun

/-- An active run at both ends of an interval remains current throughout
it. No earlier replacement can be hidden by a later mode change. -/
theorem sameRunRemainsCurrentBetween (r : Runner Original) (start finish : Nat) (key : EscalationKey)
    (initial : (timed (r.state start)).current key) (final : (timed (r.state finish)).current key) :
    ∀ m, start ≤ m → m ≤ finish → (timed (r.state m)).current key := by
  intro m later earlier
  obtain ⟨x, known, xKey, xLive⟩ := initial
  obtain ⟨middle, seen, lower⟩ := R9A.issueRunEpochNeverDecreases r start key.issue x known m later
  obtain ⟨last, stored, upper⟩ := R9A.issueRunEpochNeverDecreases r m key.issue middle seen finish earlier
  obtain ⟨actual, present, scope, _⟩ := final
  have same := Option.some.inj (stored.symm.trans present)
  subst actual
  have exactEpoch : middle.row.basis.epoch = key.epoch := by
    have left := congrArg EscalationKey.epoch xKey
    have right := congrArg EscalationKey.epoch scope
    change key.epoch = x.row.basis.epoch at left
    change key.epoch = last.row.basis.epoch at right
    omega
  have exactKey : middle.key key.issue = key := by
    cases key with
    | mk issue epoch => exact congrArg (EscalationKey.mk issue) exactEpoch
  exact currentAtSameLaterKey r start m key later ⟨x, known, xKey, xLive⟩ middle seen exactKey

#print axioms sameRunRemainsCurrentBetween

end Engine.V7.Contracts.Proofs.R9ARecovery
