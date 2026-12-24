import Engine.Proofs.R9A.ReleaseOrdering
import Engine.Proofs.R9A.DelayedReleaseSample
import Engine.Proofs.R9A.StartProgressArchitect

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def ArchitectCleared (r : Runner Original) (origin : Nat) (key : EscalationKey) (n : Nat) : Prop :=
  (IssueReplaced r n key ∨ ∃ x y, (world (r.state origin)).dispatch.issues key.issue = some x ∧
    (world (r.state n)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch) ∨
  (world (r.state n)).openPersonWait key

private def ArchitectAuthored (r : Runner Original) (b : Boundary) (key : EscalationKey) (n : Nat) : Prop :=
  ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ SubmittedStart r b n id ticket

private theorem liveArchitectBornInInterval (r : Runner Original) (boot : Boots r) (n m : Nat) (key : EscalationKey)
    (later : n ≤ m) (idle : ¬ LiveOrReplacing (world (r.state n)) key)
    (live : LiveOrReplacing (world (r.state m)) key) :
    ∃ j, n ≤ j ∧ j < m ∧ ∃ id ticket, ticket.key = key ∧ ticket.role = .architect ∧ StartWritten r j id ticket := by
  obtain ⟨id, attempt, found, exactKey, exactRole, phase⟩ := live
  obtain ⟨ticket, stored, keyAgrees, roleAgrees⟩ := attemptTicketMatches r boot m id attempt found
  obtain ⟨j, earlier, written⟩ := startTicketOrigin r boot m id ticket stored
  have lower : n ≤ j := by
    apply Nat.le_of_not_gt
    intro old
    obtain ⟨prior, known, priorKey, priorRole⟩ := storedStartHasExactAttempt r boot n id ticket
      (startTicketPersists r (j+1) id ticket written.2.1 n old)
    have ended : prior.phase = .ended := by
      cases state : prior.phase with
      | pending => exact (idle ⟨id, prior, known, priorKey.trans (keyAgrees.trans exactKey),
          priorRole.trans (roleAgrees.trans exactRole), Or.inr state⟩).elim
      | running => exact (idle ⟨id, prior, known, priorKey.trans (keyAgrees.trans exactKey),
          priorRole.trans (roleAgrees.trans exactRole), Or.inl state⟩).elim
      | ended => rfl
    have equal := Option.some.inj ((endedAttemptPersists r n id prior known ended m later).symm.trans found)
    subst attempt
    rcases phase with state | state <;> cases ended.symm.trans state
  exact ⟨j, lower, earlier, id, ticket, keyAgrees.trans exactKey, roleAgrees.trans exactRole, written⟩

private theorem offeredAtRelease {r : Runner Original} {b : Boundary} {n : Nat} {key : EscalationKey}
    (owed : ArchitectOwed (r.state n) key) (opened : (fleet (r.state n)).startsOpen)
    (due : ((fleet (r.state n)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state n)).now) :
    OfferedStart r b n key := by
  obtain ⟨row, found, _, stepless, _, _⟩ := owed.2.2
  refine ⟨owed, opened, due, row, found, stepless, ?_⟩
  intro id a stored keyAgrees notEnded _ architect
  apply owed.2.1
  refine ⟨id, a, stored, keyAgrees, architect, ?_⟩
  cases phase : a.phase with
  | pending => exact Or.inr rfl
  | running => exact Or.inl rfl
  | ended => exact (notEnded phase).elim

private theorem afterDueHasAnExit (r : Runner Original) (input : InputTrace) (boot : Boots r) (service : Temporal r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (begin : Nat) (key : EscalationKey)
    (offered : OfferedStart r (project r input) begin key)
    (joint : JointLaunchAvailability r (project r input) (.architect key)) :
    ∃ m ≥ begin, ArchitectCleared r begin key m ∨ ArchitectAuthored r (project r input) key m := by
  obtain ⟨m, later, exit⟩ := architectStartProgress r input boot service cfg begin key offered joint
  refine ⟨m, later, ?_⟩
  rcases exit with authored | replaced | wait | paused | changed
  · exact Or.inr authored
  · exact Or.inl (Or.inl (Or.inl replaced))
  · exact Or.inl (Or.inr wait)
  · exact (serviceExcludesPermanentPause r boot service cfg m (ArchitectOwed · key) paused).elim
  · exact Or.inl (Or.inl (Or.inr changed))

private theorem dueDebtBeforeFirstExit (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (begin finish : Nat) (key : EscalationKey) (owed : ArchitectOwed (r.state begin) key)
    (due : ((fleet (r.state begin)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state begin)).now)
    (unresolved : ∀ k, begin ≤ k → k < finish →
      ¬ (ArchitectCleared r begin key k ∨ ArchitectAuthored r (project r input) key k)) :
    ∀ k, begin ≤ k → k < finish → (timed (r.state k)).unsentStartOwed := by
  obtain ⟨initial, res, occupied, resKey, found, keyed, live, _, paid⟩ := owed.1
  have seed : (timed (r.state begin)).current key := ⟨initial, found, keyed.symm, live⟩
  have current (k : Nat) (first : begin ≤ k) (before : k < finish) : (timed (r.state k)).current key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le first
    clear first
    induction d with
    | zero => exact seed
    | succ d prior =>
      exact (currentOrIssueReplacement r (begin+d) key (prior (by omega))).resolve_right
        (fun moved => unresolved (begin+d+1) (by omega) before (Or.inl (Or.inl (Or.inl moved))))
  have slot (k : Nat) (first : begin ≤ k) (before : k < finish) : (fleet (r.state k)).hasAdmittedSlot key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le first
    clear first
    induction d with
    | zero => exact ⟨res, occupied, resKey, paid⟩
    | succ d prior =>
      exact currentAdmittedSlotPersists r boot (begin+d) key
        (current _ (by omega) (by omega)) (prior (by omega))
  have idle (k : Nat) (first : begin ≤ k) (before : k < finish) : ¬ LiveOrReplacing (world (r.state k)) key := by
    intro running
    obtain ⟨j, later, earlier, id, ticket, exactKey, architect, written⟩ := liveArchitectBornInInterval r boot begin k key first owed.2.1 running
    exact unresolved j later (Nat.lt_trans earlier before) (Or.inr ⟨id, ticket, exactKey, architect,
      writtenStartWasSubmitted r (project r input) limits cfg j id ticket written⟩)
  intro k first before
  have owns := boundedModeEpochKeepsNativeOwnership r cfg begin k key initial.modeEpoch owed.2.2
    (fun m lower upper => current m lower (Nat.lt_of_le_of_lt upper before))
    (fun m lower upper row read => Classical.byContradiction fun changed =>
      unresolved m lower (Nat.lt_of_le_of_lt upper before)
        (Or.inl (Or.inl (Or.inr ⟨initial, row, found, read, Ne.symm changed⟩)))) k first (Nat.le_refl _)
  have noWait : ¬ (world (r.state k)).openPersonWait key := fun waiting =>
    unresolved k first before (Or.inl (Or.inr waiting))
  obtain ⟨row, read, currentKey, active⟩ := current k first before
  obtain ⟨reservation, held, selected, committed⟩ := slot k first before
  have nowDue := retryRemainsDueWithoutArchitect r begin k key first due
    (fun j lower earlier => idle j lower (Nat.lt_trans earlier before))
  exact dueArchitectOwesReleaseStart
    ⟨⟨row, reservation, held, selected, read, currentKey.symm, active, noWait, committed⟩, idle k first before, owns⟩ nowDue

/-- An eligible architect either clears its exact debt or writes its real
start intent before any later episode can overtake that debt. -/
theorem dueArchitectClearsOrAuthorsInReleaseGap (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (cfg : (r.state 0).native.limits = some limits)
    (begin episode : Nat) (key : EscalationKey) (positive : 0 < episode)
    (ready : (fleet (r.state begin)).release = .ready episode) (owed : ArchitectOwed (r.state begin) key)
    (due : ((fleet (r.state begin)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state begin)).now)
    (joint : JointLaunchAvailability r (project r input) (.architect key)) :
    ∃ m ≥ begin, (∀ k, begin ≤ k → k ≤ m → (fleet (r.state k)).release = .ready episode) ∧
      (ArchitectCleared r begin key m ∨ ArchitectAuthored r (project r input) key m) := by
  obtain ⟨bound, later, exits⟩ := afterDueHasAnExit r input boot service cfg begin key
    (offeredAtRelease owed ⟨episode, ready⟩ due) joint
  obtain ⟨m, since, actual, earlier⟩ := firstAtOrAfter
    (p := fun k => ArchitectCleared r begin key k ∨ ArchitectAuthored r (project r input) key k)
    begin bound ⟨bound, later, Nat.le_refl _, exits⟩
  refine ⟨m, since, ?_, actual⟩
  exact owedStartHoldsReleaseInterval r begin m episode positive ready
    (fun k lo hi => ⟨bootKeepsReleaseDrainPolicy r boot k, dueDebtBeforeFirstExit r input boot cfg begin m key owed due earlier k lo hi⟩)

#print axioms dueArchitectClearsOrAuthorsInReleaseGap

private theorem noEarlyArchitectBeforeDue (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (begin first : Nat) (key : EscalationKey)
    (initial : ¬ LiveOrReplacing (world (r.state begin)) key)
    (notEligible : ∀ k, begin ≤ k → k < first →
      ¬ (((fleet (r.state begin)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state k)).now ∧
        (fleet (r.state k)).startsOpen)) :
    ∀ k, begin ≤ k → k ≤ first →
      ¬ LiveOrReplacing (world (r.state k)) key ∧
      (fleet (r.state k)).engine.retries key = (fleet (r.state begin)).engine.retries key := by
  intro k lower upper
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le lower
  clear lower
  induction d with
  | zero => exact ⟨initial, rfl⟩
  | succ d prior =>
    have previous := prior (by omega)
    have retry := (retryFrameAt r (begin+d) key previous.1).trans previous.2
    refine ⟨?_, retry⟩
    intro live
    obtain ⟨j, low, high, id, ticket, same, role, written⟩ :=
      liveArchitectBornInInterval r boot (begin+d) (begin+d+1) key (Nat.le_succ _) previous.1 live
    have exactCut : j = begin+d := by omega
    subst j
    have submission := writtenStartWasSubmitted r (project r input) limits cfg (begin+d) id ticket written
    have offered := (submission.2.resolve_right (by intro worker; cases role.symm.trans worker.1)).2
    rw [same] at offered
    have due := offered.2.2.1
    rw [previous.2] at due
    exact notEligible (begin+d) (by omega) (by omega) ⟨due, offered.2.1⟩

/-- Before the first eligible restart cut, the retry cannot author an
architect early. Without an actual clearance the same debt lasts through
closed releases and the first open cut where its original deadline is due. -/
theorem delayedArchitectDebtSurvivesUntilDue (r : Runner Original) (input : InputTrace) (boot : Boots r)
    {limits : Limits} (cfg : (r.state 0).native.limits = some limits) (begin first : Nat) (key : EscalationKey)
    (owed : ArchitectOwed (r.state begin) key)
    (notEligible : ∀ k, begin ≤ k → k < first →
      ¬ (((fleet (r.state begin)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state k)).now ∧
        (fleet (r.state k)).startsOpen))
    (noClear : ∀ k, begin ≤ k → k ≤ first → ¬ ArchitectCleared r begin key k) :
    ∀ k, begin ≤ k → k ≤ first → ArchitectOwed (r.state k) key ∧
      (fleet (r.state k)).engine.retries key = (fleet (r.state begin)).engine.retries key := by
  obtain ⟨initial, res, occupied, resKey, found, keyed, live, _, paid⟩ := owed.1
  have current (k : Nat) (low : begin ≤ k) (high : k ≤ first) : (timed (r.state k)).current key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le low
    clear low
    induction d with
    | zero => exact ⟨initial, found, keyed.symm, live⟩
    | succ d prior =>
      exact (currentOrIssueReplacement r (begin+d) key (prior (by omega))).resolve_right
        (fun moved => noClear (begin+d+1) (by omega) high (Or.inl (Or.inl moved)))
  have slot (k : Nat) (low : begin ≤ k) (high : k ≤ first) : (fleet (r.state k)).hasAdmittedSlot key := by
    obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le low
    clear low
    induction d with
    | zero => exact ⟨res, occupied, resKey, paid⟩
    | succ d prior =>
      exact currentAdmittedSlotPersists r boot (begin+d) key
        (current _ (by omega) (by omega)) (prior (by omega))
  intro k low high
  have owns := boundedModeEpochKeepsNativeOwnership r cfg begin k key initial.modeEpoch owed.2.2
    (fun m after before => current m after (Nat.le_trans before high))
    (fun m after before row read => Classical.byContradiction fun changed =>
      noClear m after (Nat.le_trans before high) (Or.inl (Or.inr ⟨initial, row, found, read, Ne.symm changed⟩)))
      k low (Nat.le_refl _)
  have noWait : ¬ (world (r.state k)).openPersonWait key :=
    fun waiting => noClear k low high (Or.inr waiting)
  obtain ⟨row, actual, exactKey, active⟩ := current k low high
  obtain ⟨res, held, same, committed⟩ := slot k low high
  obtain ⟨idle, retry⟩ := noEarlyArchitectBeforeDue r input boot cfg begin first key owed.2.1 notEligible k low high
  exact ⟨⟨⟨row, res, held, same, actual, exactKey.symm, active, noWait, committed⟩, idle, owns⟩, retry⟩

#print axioms delayedArchitectDebtSurvivesUntilDue

end Engine.V7.Contracts.Proofs.R9A
