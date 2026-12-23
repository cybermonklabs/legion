import Engine.Proofs.R9A.BackoffFrame
import Engine.Proofs.R9A.StartProgressArchitect
import Engine.Proofs.R9A.StableArchitect
import Engine.Proofs.R9.WorkingMode
import Engine.Proofs.R9.WorkingOutcomes
import Engine.Proofs.R9.WorkingLegacy

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- Until an architect becomes live or pending, the retry row of this
same run is immutable, even across clock, release and replay moves. -/
theorem architectRetryRowUnchanged (r : Runner Original) (n m : Nat) (key : EscalationKey)
    (later : n ≤ m) (idle : ∀ j, n ≤ j → j < m → ¬ LiveOrReplacing (world (r.state j)) key) :
    (fleet (r.state m)).engine.retries key = (fleet (r.state n)).engine.retries key := by
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
  clear later
  induction d with
  | zero => rfl
  | succ d before =>
    exact (R9A.retryFrameAt r (n + d) key (idle (n + d) (by omega) (by omega))).trans
      (before (fun j lower upper => idle j lower (by omega)))

private theorem owedAtDueIsOffer (r : Runner Original) (b : Boundary) (m : Nat) (key : EscalationKey)
    (owed : ArchitectOwed (r.state m) key) (openGate : (fleet (r.state m)).startsOpen)
    (due : (((fleet (r.state m)).engine.retries key).getD {}).nextAt ≤ (timed (r.state m)).now) :
    OfferedStart r b m key := by
  obtain ⟨row, found, _, stepless, _, _⟩ := owed.2.2
  refine ⟨owed, openGate, due, row, found, stepless, ?_⟩
  intro id attempt known belongs notEnded _ architect
  apply owed.2.1
  refine ⟨id, attempt, known, belongs, architect, ?_⟩
  cases phase : attempt.phase with
  | pending => exact Or.inr rfl
  | running => exact Or.inl rfl
  | ended => exact (notEnded phase).elim

/-- If the native debt persists without a release pause, increasing time
reaches an actual backed-off offer. This uses the original retry row,
not a new deadline or a premise promising a launch. -/
theorem persistentArchitectOwedBecomesDue (r : Runner Original) (b : Boundary) (clock : ClockRuns r)
    (n : Nat) (key : EscalationKey)
    (still : ∀ j ≥ n, ArchitectOwed (r.state j) key ∧ (fleet (r.state j)).startsOpen) :
    ∃ m ≥ n, OfferedStart r b m key := by
  obtain ⟨m, later, due⟩ := clock n (((fleet (r.state n)).engine.retries key).getD {}).nextAt
  have unchanged := architectRetryRowUnchanged r n m key later (fun j lo _ => (still j lo).1.2.1)
  exact ⟨m, later, owedAtDueIsOffer r b m key (still m later).1 (still m later).2 (by rw [unchanged]; exact due)⟩

/-- Pending release windows do not pause the original retry clock. If
the exact native debt never changes, the existing architect service
actually submits it once the clock reaches that row's deadline. -/
theorem persistentArchitectOwedSubmits (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (joint : JointLaunchAvailability r (project r input) (.architect key))
    (still : ∀ j ≥ n, ArchitectOwed (r.state j) key) :
    ∃ m ≥ n, ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧
      SubmittedStart r (project r input) m id ticket := by
  obtain ⟨due, later, elapsed⟩ := service.2.2.2.1 n (((fleet (r.state n)).engine.retries key).getD {}).nextAt
  have unchanged := architectRetryRowUnchanged r n due key later (fun j fromStart _ => (still j fromStart).2.1)
  have atDue : (((fleet (r.state due)).engine.retries key).getD {}).nextAt ≤ (timed (r.state due)).now := by
    rw [unchanged]
    exact elapsed
  obtain ⟨m, after, result⟩ := R9A.stableDueArchitectSubmits r input boot service config due key joint (by
    intro j since
    have past := Nat.le_trans later since
    exact ⟨still j past, R9A.retryRemainsDueWithoutArchitect r due j key since atDue
      (fun k fromDue _ => (still k (Nat.le_trans later fromDue)).2.1)⟩)
  exact ⟨m, Nat.le_trans later after, result⟩

private theorem firstOpenWaitWithin (r : Runner Original) (n upper : Nat) (key : EscalationKey)
    (existsWait : ∃ m, n ≤ m ∧ m ≤ upper ∧ (world (r.state m)).openPersonWait key) :
    ∃ m, n ≤ m ∧ m ≤ upper ∧ (world (r.state m)).openPersonWait key ∧
      ∀ j, n ≤ j → j < m → ¬ (world (r.state j)).openPersonWait key := by
  induction upper with
  | zero =>
    obtain ⟨m, after, last, waiting⟩ := existsWait
    exact ⟨m, after, last, waiting, by intro j lo hi; omega⟩
  | succ upper prior =>
    by_cases earlier : ∃ m, n ≤ m ∧ m ≤ upper ∧ (world (r.state m)).openPersonWait key
    · obtain ⟨m, lower, last, waiting, first⟩ := prior earlier
      exact ⟨m, lower, Nat.le_trans last (Nat.le_succ _), waiting, first⟩
    · obtain ⟨m, lower, last, waiting⟩ := existsWait
      refine ⟨m, lower, last, waiting, ?_⟩
      exact fun j after before openWait => earlier ⟨j, after, by omega, openWait⟩

theorem firstUnansweredWaitWasPermitted (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n m : Nat) (key : EscalationKey)
    (later : n ≤ m) (initialNoWait : ¬ (world (r.state n)).openPersonWait key)
    (current : ∀ j ≥ n, (timed (r.state j)).current key)
    (waiting : (world (r.state m)).openPersonWait key) :
    ∃ j ≥ n, ∃ ask, CurrentWait (r.state j) key ask ∧ (world (r.state j)).dispatch.personAnswers ask = none := by
  obtain ⟨first, fromStart, _, actualWait, earlier⟩ :=
    firstOpenWaitWithin r n m key ⟨m, later, Nat.le_refl _, waiting⟩
  have strictlyLater : n < first := by
    by_cases exactCut : first = n
    · exact (initialNoWait (exactCut ▸ actualWait)).elim
    · omega
  obtain ⟨previous, rfl⟩ : ∃ p, first = p + 1 := ⟨first - 1, by omega⟩
  have configured (j : Nat) := (r.configurationIsImmutable j).trans config
  exact ⟨previous + 1, fromStart, firstOpenWaitHasCurrentIntent r boot configured previous key
    (current (previous + 1) fromStart) (earlier previous (by omega) (Nat.lt_succ_self _)) actualWait⟩

#print axioms firstUnansweredWaitWasPermitted

/-- A native architect debt advances to an actual submission, replacement,
permitted wait, or the selected fence of its native decider. -/
theorem architectOwedReachesExactArchitectExit (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (owed : ArchitectOwed (r.state n) key)
    (joint : JointLaunchAvailability r (project r input) (.architect key)) :
    ∃ m ≥ n, (∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r (project r input) m id ticket) ∨
      IssueReplaced r m key ∨
      (∃ ask, CurrentWait (r.state m) key ask ∧ (world (r.state m)).dispatch.personAnswers ask = none) ∨
      ∃ old, DutyFenceAt r key.issue old m := by
  apply Classical.byContradiction
  intro absent
  have noReplacement (m : Nat) (later : n ≤ m) : ¬ IssueReplaced r m key :=
    fun gone => absent ⟨m, later, Or.inr (Or.inl gone)⟩
  obtain ⟨initial, res, held, belongs, found, keyed, active, initialNoWait, grant⟩ := owed.1
  have initialCurrent : (timed (r.state n)).current key := ⟨initial, found, keyed.symm, active⟩
  have current := R9A.noReplacementKeepsCurrent r n key initialCurrent noReplacement
  have noWait (m : Nat) (later : n ≤ m) : ¬ (world (r.state m)).openPersonWait key := by
    intro waiting
    obtain ⟨first, fromStart, permitted⟩ :=
      firstUnansweredWaitWasPermitted r boot config n m key later initialNoWait current waiting
    exact absent ⟨first, fromStart, Or.inr (Or.inr (Or.inl permitted))⟩
  have sameMode (m : Nat) (later : n ≤ m) (row : Issue)
      (stored : (world (r.state m)).dispatch.issues key.issue = some row) : row.modeEpoch = initial.modeEpoch := by
    apply Classical.byContradiction
    intro different
    obtain ⟨k, after, _, nativeThrough, fence | conclusion⟩ := firstOwnedModeExit r config n m key initial row later
      owed.2.2 initialCurrent (current m later) found stored different
    · exact absent ⟨k, after, Or.inr (Or.inr (Or.inr ⟨initial.modeEpoch, fence⟩))⟩
    · obtain ⟨generation, chosen⟩ := conclusion
      obtain ⟨_, _, _, _, actual, _⟩ := actualConclusion r boot config k key.issue generation chosen
      obtain ⟨_, _, _, _, native, _⟩ := nativeThrough k after (Nat.le_refl _)
      cases native.symm.trans actual.2.2.1
  have owns := R9A.stableModeEpochKeepsNativeOwnership r config n key initial owed.2.2 current sameMode
  have idle (m : Nat) (later : n ≤ m) : ¬ LiveOrReplacing (world (r.state m)) key := by
    intro live
    obtain ⟨j, after, id, ticket, exactKey, exactRole, written⟩ := R9A.newLiveArchitectHasStart r boot n m key later owed.2.1 live
    exact absent ⟨j, after, Or.inl ⟨id, ticket, exactKey, exactRole,
      R9A.writtenStartWasSubmitted r (project r input) limits config j id ticket written⟩⟩
  have slot (m : Nat) (later : n ≤ m) : (fleet (r.state m)).hasAdmittedSlot key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le later
    clear later
    induction d with
    | zero => exact ⟨res, held, belongs, grant⟩
    | succ d prior => exact currentAdmittedSlotStays r boot (n + d) key (current _ (by omega)) prior
  obtain ⟨m, later, launch, ticket, same, role, submitted⟩ :=
    persistentArchitectOwedSubmits r input boot service config n key joint (by
      intro m later
      obtain ⟨row, known, belongs, active⟩ := current m later
      obtain ⟨res, held, exactKey, grant⟩ := slot m later
      exact ⟨⟨row, res, held, exactKey, known, belongs.symm, active, noWait m later, grant⟩, idle m later, owns m later⟩)
  exact absent ⟨m, later, Or.inl ⟨launch, ticket, same, role, submitted⟩⟩

theorem architectOwedReachesExactExit (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (owed : ArchitectOwed (r.state n) key)
    (joint : JointLaunchAvailability r (project r input) (.architect key)) :
    ∃ m ≥ n, (∃ id ticket, ticket.key = key ∧ SubmittedStart r (project r input) m id ticket) ∨
      IssueReplaced r m key ∨
      (∃ ask, CurrentWait (r.state m) key ask ∧ (world (r.state m)).dispatch.personAnswers ask = none) ∨
      ∃ old, DutyFenceAt r key.issue old m := by
  obtain ⟨m, after, start | exit⟩ := architectOwedReachesExactArchitectExit r input boot service config n key owed joint
  · obtain ⟨id, ticket, belongs, _, submitted⟩ := start
    exact ⟨m, after, Or.inl ⟨id, ticket, belongs, submitted⟩⟩
  · exact ⟨m, after, Or.inr exit⟩

#print axioms architectOwedReachesExactArchitectExit
#print axioms architectOwedReachesExactExit
#print axioms persistentArchitectOwedSubmits
#print axioms architectRetryRowUnchanged
#print axioms persistentArchitectOwedBecomesDue

end Engine.V7.Contracts.Proofs.R9
