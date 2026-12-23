import Engine.Proofs.R9ARecovery.DecisionOrigin
import Engine.Proofs.R9ARecovery.DecisionWindow
import Engine.Proofs.R9ARecovery.AuthorSlot
import Engine.Proofs.R9ARecovery.FenceSettlement

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem a2Row {row : Issue} (mode : NativeDrain.issueMode row = .a2) : row.stepless = true := by
  cases flag : row.stepless <;> simp [NativeDrain.issueMode, flag] at mode ⊢

private theorem decisionWithoutFence (r : Runner Original) (boot : Boots r) (temporal : Temporal r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits) (origin query id : Nat) (d : AuthoredDecision)
    (unwritten : (world (r.state origin)).agents.decisions id = none)
    (author : (world (r.state (origin+1))).agents.decisions id = some d)
    (fresh : ((r.state (origin+1)).native.drain.rows d.key.issue).dispositions (.workDecision, id) = none)
    (current : ∀ n ≥ origin+1, (timed (r.state n)).current d.key)
    (window : ∀ n ≥ origin+1, ActiveStampWindow (r.state n) d.key.issue d.modeEpoch .a2) :
    ∃ m ≥ query, (world (r.state m)).dispatch.decided id ≠ none ∨ AuthoredDecisionRefused (r.state m) id d := by
  have sameNative (cut : Nat) (later : origin+1 ≤ cut) : (timed (r.state cut)).current d.key ∧
      ∀ row, (world (r.state cut)).dispatch.issues d.key.issue = some row → row.stepless = true := by
    refine ⟨current cut later, ?_⟩
    intro row present
    obtain ⟨_, _, actual, found, _, mode⟩ := window cut later
    have same := Option.some.inj (found.symm.trans present)
    subst actual
    exact a2Row mode
  have fromQueue (n transport : Nat) (request : (fleet (r.state n)).workRequests transport = some (.commit id d)) :
      ∃ m ≥ query, (world (r.state m)).dispatch.decided id ≠ none ∨ AuthoredDecisionRefused (r.state m) id d := by
    obtain ⟨m, _, outcome⟩ := storedNativeDecisionHasDurableOutcome r boot temporal.2.1 limits configured
      origin n id transport d unwritten author request sameNative
    refine ⟨max query m, Nat.le_max_left _ _, ?_⟩
    rcases outcome with committed | refused
    · have still := recordedDecisionPersists r m (max query m) id (Nat.le_max_right _ _) d.work committed
      exact Or.inl (by rw [still]; intro impossible; cases impossible)
    · exact Or.inr (authoredDecisionRefusalPersists r m (max query m) id d (Nat.le_max_right _ _) refused)
  by_cases committed : ∃ n ≥ origin+1, (world (r.state n)).dispatch.decided id ≠ none
  · obtain ⟨n, _, written⟩ := committed
    cases saved : (world (r.state n)).dispatch.decided id with
    | none => exact (written saved).elim
    | some work =>
      have still := recordedDecisionPersists r n (max query n) id (Nat.le_max_right _ _) work saved
      exact ⟨max query n, Nat.le_max_left _ _, Or.inl (by rw [still]; intro impossible; cases impossible)⟩
  by_cases rejected : ∃ n ≥ origin+1, (world (r.state n)).dispatch.workRejections id ≠ none
  · obtain ⟨n, later, rejected⟩ := rejected
    cases saved : (world (r.state n)).dispatch.workRejections id with
    | none => exact (rejected saved).elim
    | some envelope =>
      have atQuery := authoredDecisionPersists r (origin+1) n id later d author
      rcases storedRejectionHasExactOutcome r boot n id envelope.decision envelope.transport
          (by cases envelope; exact saved) with sent | refused
      · obtain ⟨birth, earlier, _, queued, _, ready⟩ :=
          storedWorkRequestHasPendingBirth r boot n envelope.transport (.commit id envelope.decision) sent
        obtain ⟨_, _, _, _, _, _, original, _⟩ := ready
        have kept := authoredDecisionPersists r birth n id (Nat.le_of_lt earlier) envelope.decision original
        have same := Option.some.inj (kept.symm.trans atQuery)
        exact fromQueue n envelope.transport (by simpa only [same] using sent)
      · have same := Option.some.inj (refused.1.symm.trans atQuery)
        have exactRefusal : AuthoredDecisionRefused (r.state n) id d := by simpa only [same] using refused
        exact ⟨max query n, Nat.le_max_left _ _, Or.inr (authoredDecisionRefusalPersists r n (max query n) id d
          (Nat.le_max_right _ _) exactRefusal)⟩
  obtain ⟨born, earlier, owed, _, _, _, stored, debtKey, _, _⟩ :=
    storedDecisionHasExactAuthoredDebt r boot (origin+1) id d author
  obtain ⟨m, later, ⟨transport, queued⟩ | ⟨signed, transport, next, envelope, reply, recorded, scope⟩⟩ :=
    stableAuthoredDecisionSubmitsOrRecordsRefusal r boot temporal limits configured (origin+1) id d owed debtKey (by
      intro n later
      obtain ⟨phase, epoch, row, visible, rowEpoch, mode⟩ := window n later
      obtain ⟨actual, found, key, active⟩ := current n later
      have same := Option.some.inj (found.symm.trans visible)
      subst actual
      have stamp := activeWindowKeepsDisposition r limits configured (origin+1) n d.key.issue d.modeEpoch .a2
        (.workDecision, id) (by intro gen impossible; cases impossible) later (fun m after _ => window m after)
      exact ⟨R9A.existingIssueKeepsMode r boot n d.key.issue row visible,
        ⟨row, visible, key, a2Row mode, phase, epoch.trans rowEpoch.symm⟩, stamp.trans fresh,
        authoredDecisionPersists r (origin+1) n id later d author,
        decisionDebtPersists r born n id (by omega) owed stored,
        Classical.byContradiction (fun found => committed ⟨n, later, found⟩),
        Classical.byContradiction (fun found => rejected ⟨n, later, found⟩),
        row, visible, key, active, a2Row mode, rowEpoch⟩)
  · exact fromQueue m transport queued
  · have refused : AuthoredDecisionRefused (r.state m) id d := ⟨signed, transport, Or.inr envelope, reply, next, recorded, scope⟩
    exact ⟨max query m, Nat.le_max_left _ _, Or.inr (authoredDecisionRefusalPersists r m (max query m) id d
      (Nat.le_max_right _ _) refused)⟩

/-- A query may start after the decision was authored, refused, cancelled,
or transferred. Every outcome names the original authored decision, and a
transfer retains both its own write and its actual installing cut. -/
theorem recoveryAuthoredDecisionRecordsOutcome (r : Runner Original) (boot : Boots r) (temporal : Temporal r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits) (covers : AdmittedFenceCoverage r)
    (n id : Nat) (key : EscalationKey) (owed : OwedRecord)
    (known : (world (r.state n)).dispatch.obligations id = some owed) (scope : owed.key = key)
    (intent : ∃ m ≥ n, (world (r.state m)).agents.decisions id ≠ none) :
    ∃ m ≥ n, (world (r.state m)).dispatch.decided id ≠ none ∨ IssueReplaced r m key ∨
      (∃ d, d.key = key ∧ AuthoredDecisionRefused (r.state m) id d) ∨
      ∃ d, d.key = key ∧ WorkDecisionDrainedBy r m id d := by
  obtain ⟨sample, later, authored⟩ := intent
  cases selected : (world (r.state sample)).agents.decisions id with
  | none => exact (authored selected).elim
  | some d =>
    have exactKey : d.key = key := (authoredDecisionUsesObservedDebt r boot n sample id owed d later known selected).1.symm.trans scope
    rw [← exactKey]
    by_cases replaced : ∃ m ≥ n, IssueReplaced r m d.key
    · obtain ⟨m, later, actual⟩ := replaced
      exact ⟨m, later, Or.inr (Or.inl actual)⟩
    obtain ⟨origin, _, writer, row, unwritten, author, atSource, authority, atStart, opened⟩ :=
      authoredDecisionOpensExactNativeWindow r boot limits configured sample id d selected
    obtain ⟨initial, initialSlot⟩ := authorHasCurrentAdmittedRun r boot origin d.architectAttempt d.key writer
      atSource authority.1.symm authority.2.2.2.2
    have current := noLateReplacementKeepsSourceRun r origin n d.key initial (fun j after bad => replaced ⟨j, after, bad⟩)
    have survives (k : Nat) (since : origin ≤ k) :
        (timed (r.state k)).current d.key ∧ (fleet (r.state k)).hasAdmittedSlot d.key :=
      ⟨current k since, survivingRunRetainsAdmittedSlot r boot origin k d.key since initialSlot (fun j after _ => current j after)⟩
    let stamp : OpaqueModeDrain.Effect := ⟨id, .workDecision, .a2, d.modeEpoch⟩
    have active : ActiveStampWindow (r.state (origin+1)) d.key.issue d.modeEpoch .a2 :=
      ⟨opened.active, opened.epoch, row, atStart, opened.rowEpoch, opened.mode⟩
    rcases activeWindowPersistsOrFirstFence r limits configured (origin+1) d.key.issue d.modeEpoch .a2 active with
      same | ⟨fence, later, target, fenced, activeThrough⟩
    · obtain ⟨m, after, committed | refused⟩ := decisionWithoutFence r boot temporal limits configured origin n id d
        unwritten author opened.undisposed (fun j after => current j (by omega)) same
      · exact ⟨m, after, Or.inl committed⟩
      · exact ⟨m, after, Or.inr (Or.inr (Or.inl ⟨d, rfl, refused⟩))⟩
    · obtain ⟨install, afterFence, ⟨abort, concluded⟩, first⟩ := coveredAdmittedFenceReachesExactConclusion r boot
        temporal.2.1 limits configured covers fence d.modeEpoch d.key .a2 target
        (activeThrough fence later (Nat.le_refl _)) fenced (fun j since => survives j (by omega))
      obtain ⟨write, result, afterAuthor, earlier, written, settled⟩ := firstFenceConclusionSettlesOriginalEffect
        r boot limits configured (origin+1) fence install d.key stamp target abort later afterFence opened.queued opened.undisposed
        (by intro gen impossible; cases impossible) (by intro impossible; cases impossible) activeThrough fenced concluded first
        (fun j since => current j (by omega))
      by_cases completed : result = .completed
      · subst result
        have decided : (world (r.state write)).dispatch.decided id ≠ none := by
          intro missing
          have noneReceipt := Outbox.decisionReceiptAbsent r boot limits configured write d.key.issue id missing
          obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, receipt, stored, _⟩ := written.2
          change ((r.state write).native.drain.rows d.key.issue).receipts (.workDecision, id) = some receipt at stored
          rw [noneReceipt] at stored
          cases stored
        cases saved : (world (r.state write)).dispatch.decided id with
        | none => exact (decided saved).elim
        | some work =>
          have kept := recordedDecisionPersists r write (max n write) id (Nat.le_max_right _ _) work saved
          exact ⟨max n write, Nat.le_max_left _ _, Or.inl (by rw [kept]; intro impossible; cases impossible)⟩
      · have signed := authoredDecisionPersists r (origin+1) write id afterAuthor d author
        have drain : WorkDecisionDrainAt r (origin+1) write id d stamp result :=
          ⟨afterAuthor, author, signed, rfl, rfl, opened.queued, written, fun impossible => (completed impossible).elim⟩
        let m := max n (install+1)
        have retained : NativeRecoverySettledBy r write m d.key stamp result := by
          cases result with
          | transferred deadline =>
            obtain ⟨cas, before, actual⟩ := settled
            exact ⟨cas, Nat.lt_of_lt_of_le before (Nat.le_max_right _ _), actual⟩
          | cancelled | completed | grantHandedOver => exact Nat.lt_of_lt_of_le settled (Nat.le_max_right _ _)
        have history := durableDecisionDispositionAtLaterCut r (origin+1) write m id d stamp result drain retained
          (Nat.le_trans (Nat.succ_le_succ (Nat.le_of_lt earlier)) (Nat.le_max_right _ _))
        exact ⟨m, Nat.le_max_left _ _, Or.inr (Or.inr (Or.inr ⟨d, rfl, history⟩))⟩

#print axioms recoveryAuthoredDecisionRecordsOutcome

end Engine.V7.Contracts.Proofs.R9ARecovery
