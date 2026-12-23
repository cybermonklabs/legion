import Engine.Proofs.R9A.ReleaseDebtSnapshot
import Engine.Proofs.R9A.ReleaseTicketExit
import Engine.Proofs.R9A.StartStampOrigin
import Engine.Proofs.R9A.NativeLeaseFrame

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private theorem authoredPendingAtNextCut (r : Runner Original) (boot : Boots r) (n id : Nat) (ticket : StartClock)
    (written : StartWritten r n id ticket) : PendingStart (r.state (n+1)) id ticket := by
  have notSent : (timed (r.state (n+1))).sent id = none := by
    cases actual : (timed (r.state (n+1))).sent id with
    | none => rfl
    | some token =>
      cases token
      obtain ⟨earlier, before, present, _⟩ := startSendOrigin r boot (n+1) id ticket actual written.2.1
      cases written.1.symm.trans (startTicketPersists r earlier id ticket present n (by omega))
  refine ⟨written.2.1, notSent, ?_, written.2.2⟩
  rw [launchResultsUnchanged r n id ticket.key (startWrittenHasLabel r n id ticket written)]
  exact (unusedTicketHasNoAttemptOrResult r boot n id written.1).2

private theorem authoringDoesNotPause (r : Runner Original) (author id : Nat) (ticket : StartClock)
    (written : StartWritten r author id ticket) (episode : Nat) (ready : (fleet (r.state author)).release = .ready episode) :
    (fleet (r.state (author+1))).release = .ready episode := by
  apply readyReleasePersistsUntilPause _ _ _ ready
  intro next begins
  have stamp := startWrittenHasLabel r author id ticket written
  change timedEvent (r.event author) = some (.beginRelease next) at begins
  change timedEvent (r.event author) = some (.start ticket.key id) ∨
    timedEvent (r.event author) = some (.worker ticket.key id) at stamp
  rw [begins] at stamp
  rcases stamp with impossible | impossible <;> cases impossible

private theorem currentUntilClear (r : Runner Original) (author finish : Nat) (key : EscalationKey)
    (initial : (timed (r.state author)).current key)
    (noReplace : ∀ k, author < k → k ≤ finish → ¬ IssueReplaced r k key) :
    ∀ k, author ≤ k → k ≤ finish → (timed (r.state k)).current key := by
  intro k first last
  obtain ⟨d, rfl⟩ := Nat.exists_eq_add_of_le first
  clear first
  induction d with
  | zero => exact initial
  | succ d prior =>
    exact (currentOrIssueReplacement r (author+d) key (prior (by omega))).resolve_right
      (fun replaced => noReplace (author+d+1) (by omega) last replaced)

private theorem selectedCancelRequiresDrain (r : Runner Original) (input : InputTrace) (n id : Nat)
    (ticket : StartClock) (pending : PendingStart (r.state n) id ticket)
    (cancelled : (project r input).cancelledStart n id) :
    NativeDrain.InDrain (r.state n).native.drain (timed (r.state n)) ticket.key.issue := by
  obtain ⟨issue, event⟩ := cancelled
  have move := (r.nativeStepAt n _ event (by intro _ impossible; cases impossible)).drainEffect
  obtain ⟨_, draining, _, _, ⟨other, stored, exactIssue, _, _⟩, _, _⟩ := move.cancelledStartExactly
  have same : other = ticket := Option.some.inj (stored.1.symm.trans pending.1)
  subst other
  exact exactIssue.symm ▸ draining

/-- An authored and protected start sends before the next pause, or the
first authorized clearance appears in that same interval. -/
theorem issuedReleaseStartSendsOrClears (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (begin author ep id : Nat) (ticket : StartClock)
    (positive : 0 < ep) (after : begin ≤ author)
    (within : ∀ k, begin ≤ k → k ≤ author → (fleet (r.state k)).release = .ready ep)
    (submitted : SubmittedStart r (project r input) author id ticket)
    (marked : (r.state (author+1)).native.releaseDebt.issued id)
    (joint : JointLaunchAvailability r (project r input) (.send id ticket))
    (clears : Nat → Prop)
    (authorizedClear : ∀ m ≥ author, IssueReplaced r m ticket.key ∨
      (∃ row, (world (r.state m)).dispatch.issues ticket.key.issue = some row ∧
        row.modeEpoch ≠ (project r input).attemptMode id) → clears m) :
    ∃ m > author, (∀ k, begin ≤ k → k ≤ m → (fleet (r.state k)).release = .ready ep) ∧
      (clears m ∨ StartSent r m id ticket.key) := by
  classical
  have authored := submitted.1
  have authorReady := within author after (Nat.le_refl _)
  have firstReady := authoringDoesNotPause r author id ticket authored ep authorReady
  have pending := authoredPendingAtNextCut r boot author id ticket authored
  obtain ⟨m, later, still, exit⟩ := protectedTicketLeavesBySendOrObsolete r input boot causal service cfg
    (author+1) id ticket pending joint (by
      intro k lower _
      exact Or.inr (issuedReleaseDebtPersists r (author+1) id marked k lower))
  have firstCurrent := Ownership.startIntentCurrent r author id ticket.key (startWrittenHasLabel r author id ticket authored)
  obtain ⟨initial, initialRow, _, modeStamp, _⟩ := nativeStartStampWasWritten r input cfg author id ticket authored
  have firstOwns : RuleRunner.nativeDeciderOwns (r.state author).native.drain (timed (r.state author)) ticket.key :=
    submitted.2.elim (fun h => h.2.1.2.2) (fun h => h.2.2.1)
  have reaches : ∃ q ≥ author+1, q ≤ m ∧ (clears q ∨ StartSent r q id ticket.key) := by
    by_cases hasClear : ∃ k ≥ author+1, k ≤ m ∧ clears k
    · obtain ⟨k, a, b, cleared⟩ := hasClear
      exact ⟨k, a, b, Or.inl cleared⟩
    · rcases exit with sent | ⟨noLonger, _⟩
      · exact ⟨m, later, Nat.le_refl _, Or.inr sent⟩
      · have noClear (j : Nat) (lo : author+1 ≤ j) (hi : j ≤ m) : ¬ clears j :=
          fun clear => hasClear ⟨j, lo, hi, clear⟩
        have noReplace (j : Nat) (lo : author < j) (hi : j ≤ m) : ¬ IssueReplaced r j ticket.key := by
          intro replaced
          exact noClear j (by omega) hi (authorizedClear j (Nat.le_of_lt lo) (Or.inl replaced))
        have current := currentUntilClear r author m ticket.key firstCurrent noReplace
        have sameMode (j : Nat) (lo : author ≤ j) (hi : j ≤ m) (row : Issue)
            (read : (world (r.state j)).dispatch.issues ticket.key.issue = some row) : row.modeEpoch = initial.modeEpoch := by
          by_cases atStart : j = author
          · subst j
            cases Option.some.inj (read.symm.trans initialRow)
            rfl
          · apply Classical.byContradiction
            intro changed
            exact noClear j (by omega) hi (authorizedClear j lo (Or.inr ⟨row, read, fun eq => changed (eq.trans modeStamp)⟩))
        rcases noLonger with inactive | stale | cancelled
        · exact (inactive (current m (by omega) (Nat.le_refl _))).elim
        · exact (noClear m later (Nat.le_refl _) (authorizedClear m (by omega) (Or.inr stale))).elim
        · have owns := boundedModeEpochKeepsNativeOwnership r cfg author m ticket.key initial.modeEpoch firstOwns
            current sameMode m (by omega) (Nat.le_refl _)
          obtain ⟨_, _, _, _, active, _⟩ := owns
          obtain ⟨_, _, _, draining⟩ := selectedCancelRequiresDrain r input m id ticket
            (still m later (Nat.le_refl _)) cancelled
          cases active.symm.trans draining
  obtain ⟨bound, boundAfter, boundBefore, action⟩ := reaches
  obtain ⟨q, qAfter, selected, earlier⟩ := firstAtOrAfter
    (p := fun k => clears k ∨ StartSent r k id ticket.key) (author+1) bound
    ⟨bound, boundAfter, Nat.le_refl _, action⟩
  have qBound : q ≤ bound := by
    apply Classical.byContradiction
    intro tooLate
    exact earlier bound boundAfter (by omega) action
  have current : ∀ k, author ≤ k → k < q → (timed (r.state k)).current ticket.key := by
    intro k lower before
    apply currentUntilClear r author k ticket.key firstCurrent
    · intro j lo hi replaced
      exact earlier j (by omega) (by omega) (Or.inl (authorizedClear j (Nat.le_of_lt lo) (Or.inl replaced)))
    · exact lower
    · exact Nat.le_refl _
  have interval := owedStartHoldsReleaseInterval r (author+1) q ep positive firstReady (fun k lower before =>
    ⟨bootKeepsReleaseDrainPolicy r boot k, pendingOwesReleaseStart (still k lower (by omega)) (current k (by omega) before)⟩)
  refine ⟨q, qAfter, ?_, selected⟩
  intro k start before
  by_cases first : k ≤ author
  · exact within k start first
  · exact interval k (by omega) before

#print axioms issuedReleaseStartSendsOrClears

end Engine.V7.Contracts.Proofs.R9A
