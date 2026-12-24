import Engine.Proofs.R9.WorkingArchitect
import Engine.Proofs.R9.WorkingLegacy
import Engine.Proofs.R9ADelivery.DrainOrigin
import Engine.Proofs.R9.WakePendingMode

namespace Engine.V7.Contracts.Proofs.R9

open Engine.V6 TimedFleet

/-- The covered compare-and-set either gives the unchanged run to the
legacy decider or restores the same native owed start and retry clock.
A terminal cut is a run replacement, not a compare-and-set exit. -/
theorem actualDrainDischargesArchitectOwed (r : Runner Original) (boot : Boots r) {limits : Limits}
    (config : (r.state 0).native.limits = some limits) (n fence old : Nat) (key : EscalationKey)
    (owed : ArchitectOwed (r.state n) key) (later : n ≤ fence)
    (selected : IssueFenceAt r key.issue old fence .a2 .a1)
    (drain : CutoverOwed r (fence + 1) key)
    (noReplacement : ∀ j ≥ n, ¬ IssueReplaced r j key)
    (idle : ∀ j ≥ n, ¬ LiveOrReplacing (world (r.state j)) key)
    (noWait : ∀ j ≥ n, ¬ (world (r.state j)).openPersonWait key) :
    ArchitectCutoverExit r n fence key := by
  obtain ⟨first, res, held, sameKey, found, keyed, active, _, paid⟩ := owed.1
  have current := R9A.noReplacementKeepsCurrent r n key ⟨first, found, keyed.symm, active⟩ noReplacement
  have kept := sameCurrentKeepsExactReservation r boot n (fence + 1) key res held sameKey paid
    (current n (Nat.le_refl _)) (current (fence + 1) (by omega))
  obtain ⟨_, _, occupied, _⟩ := kept (fence + 1) (by omega) (Nat.le_refl _)
  obtain ⟨atFenceRow, atFenceKnown, atFenceKey, _⟩ := current fence later
  obtain ⟨_, _, atFenceHeld, _⟩ := kept fence later (Nat.le_succ _)
  have sameIssue := congrArg EscalationKey.issue sameKey
  have alignment := heldReservationActiveModeAligned r boot config fence res atFenceHeld atFenceRow .a2
    (by rwa [sameIssue]) (by rw [sameIssue]; exact selected.1)
  have preEpoch : atFenceRow.modeEpoch = old := by
    rw [sameIssue] at alignment
    exact alignment.2.symm.trans selected.2.1
  have starts := R9ADelivery.fenceStartsAndAdvances r ((r.configurationIsImmutable fence).trans config) selected
  have originalDrain := drain
  obtain ⟨row, owner, target, heldRes, _, _, keptRes, resKey, phase, epoch, m, afterFence, through, ends⟩ := drain
  have exactRes := Outbox.occupiedReservationsAgree r boot (fence + 1) heldRes res keptRes occupied
    (congrArg EscalationKey.issue (resKey.trans sameKey.symm))
  subst heldRes
  obtain ⟨rfl, rfl⟩ := OpaqueModeDrain.Phase.draining.inj (phase.symm.trans starts.1)
  have newEpoch : row.modeEpoch = old + 1 := epoch.symm.trans starts.2
  have notTerminal : ¬ CutoverTerminalExit r m key row.modeEpoch res := by
    intro terminal
    obtain ⟨finalRow, finalAt, _, stopped | closed⟩ := terminal.2.1
    · obtain ⟨_, stop, belongs, _, saved, _⟩ := stopped
      exact noReplacement (m + 1) (by omega) ⟨finalRow, finalAt, Or.inr (Or.inl ⟨stop, saved, belongs⟩)⟩
    · exact noReplacement (m + 1) (by omega) ⟨finalRow, finalAt, Or.inl closed.2.1⟩
  obtain ⟨abort, conclusion, installed⟩ := ends.resolve_right notTerminal
  have actual : CutoverConclusion r m key.issue (old + 1) .a2 .a1 abort := by rwa [← newEpoch]
  have sameSlot : CutoverRunAt (r.state (m + 1)) key (if abort then old + 2 else old + 1) res := by
    simpa only [newEpoch] using installed
  refine ⟨res, old, ⟨selected.1, selected.2.1, .a1, selected.2.2⟩, originalDrain, paid,
    (fun j lo hi => kept j lo (Nat.le_trans hi (Nat.le_succ _))),
    ⟨⟨atFenceRow, atFenceKnown, atFenceKey.symm, preEpoch⟩, atFenceHeld, sameKey⟩,
    m, by omega, abort, ?_, actual, sameSlot, ?_⟩
  · intro j lower upper
    have preserved := through j (Nat.succ_le_of_lt lower) upper
    simpa only [newEpoch, IssueDrainPhase] using preserved
  · obtain ⟨⟨currentRow, known, identifies, stamp⟩, still, belongs⟩ := sameSlot
    have atCut := actual.2.2.2.2.2.1
    have era := actual.2.2.2.2.2.2.1
    cases abort with
    | false =>
      have aligned := heldReservationActiveModeAligned r boot config (m + 1) res still currentRow .a1
        (by rw [sameIssue]; exact known) (by rw [sameIssue]; exact atCut)
      have legacy : currentRow.stepless = false := by
        cases flag : currentRow.stepless <;> simp [NativeDrain.issueMode, flag] at aligned ⊢
      exact installedLegacyClassifiesWorking r boot config (m + 1) key currentRow res
        ⟨⟨currentRow, known, identifies, rfl⟩, still, belongs⟩ known legacy atCut
        (era.trans stamp.symm)
    | true =>
      have aligned := heldReservationActiveModeAligned r boot config (m + 1) res still currentRow .a2
        (by rw [sameIssue]; exact known) (by rw [sameIssue]; exact atCut)
      have native : currentRow.stepless = true := by
        cases flag : currentRow.stepless <;> simp [NativeDrain.issueMode, flag] at aligned ⊢
      have owns : RuleRunner.nativeDeciderOwns (r.state (m + 1)).native.drain (timed (r.state (m + 1))) key :=
        ⟨currentRow, known, identifies.symm, native, atCut, era.trans stamp.symm⟩
      obtain ⟨currentIssue, currentAt, currentKey, isActive⟩ := current (m + 1) (by omega)
      have payment : res.route = .alreadyWorking ∨
          ∃ reply, (fleet (r.state (m + 1))).grantReplies res.id = some (.committed reply) :=
        paid.imp (fun direct => direct) (fun ⟨reply, recorded⟩ =>
          ⟨reply, Outbox.grantReplyPersists r n res.id (.committed reply) recorded (m + 1) (by omega)⟩)
      have resumed : ArchitectOwed (r.state (m + 1)) key :=
        ⟨⟨currentIssue, res, still, belongs, currentAt, currentKey.symm, isActive, noWait _ (by omega), payment⟩,
          idle _ (by omega), owns⟩
      have retry := architectRetryRowUnchanged r n (m + 1) key (by omega) (fun j lo _ => idle j lo)
      refine ⟨m + 1, Nat.lt_succ_self _, ?_, resumed, ?_⟩
      · intro k lower upper
        have same : k = m + 1 := by omega
        subst k
        exact ⟨⟨⟨currentRow, known, identifies, stamp⟩, still, belongs⟩, atCut, era⟩
      · rw [retry]

#print axioms actualDrainDischargesArchitectOwed

/-- Every native architect debt can use the exact Working arm once the
actual admitted drain service is supplied. The no-launch cases select a
recorded replacement, an unanswered wait, or the real cutover. -/
theorem nativeArchitectDebtClassifies (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (service : Temporal r) {limits : Limits} (config : (r.state 0).native.limits = some limits)
    (n : Nat) (key : EscalationKey) (owed : ArchitectOwed (r.state n) key)
    (drains : ∀ j, (timed (r.state j)).current key → (fleet (r.state j)).hasAdmittedSlot key →
      ∀ old target, IssueDrainPhase (r.state j) key.issue old target → CutoverOwed r j key) :
    ExecutableDuty r (project r input) n key := by
  apply Or.inr
  apply Or.inl
  refine ⟨owed, ?_⟩
  by_cases joint : JointLaunchAvailability r (project r input) (.architect key)
  · by_cases submitted : ∃ m ≥ n, ∃ id ticket, ticket.key = key ∧ SubmittedStart r (project r input) m id ticket
    · obtain ⟨m, later, id, ticket, exactKey, selected⟩ := submitted
      exact ⟨m, later, Or.inr (Or.inr (Or.inl fun _ => ⟨id, ticket, selected, exactKey⟩))⟩
    by_cases replaced : ∃ m ≥ n, IssueReplaced r m key
    · obtain ⟨m, later, changed⟩ := replaced
      exact ⟨m, later, Or.inl changed⟩
    by_cases permitted : ∃ m ≥ n, ∃ ask, CurrentWait (r.state m) key ask ∧
        (world (r.state m)).dispatch.personAnswers ask = none
    · obtain ⟨m, later, wait⟩ := permitted
      exact ⟨m, later, Or.inr (Or.inr (Or.inr (Or.inl wait)))⟩
    obtain ⟨fence, later, offered | changed | wait | ⟨old, marker⟩⟩ :=
      architectOwedReachesExactExit r input boot service config n key owed joint
    · exact (submitted ⟨fence, later, offered⟩).elim
    · exact (replaced ⟨fence, later, changed⟩).elim
    · exact (permitted ⟨fence, later, wait⟩).elim
    · have noReplacement (j : Nat) (after : n ≤ j) : ¬ IssueReplaced r j key :=
        fun changed => replaced ⟨j, after, changed⟩
      obtain ⟨row, _, _, _, found, identifies, active, initialWait, _⟩ := owed.1
      have current := R9A.noReplacementKeepsCurrent r n key ⟨row, found, identifies.symm, active⟩ noReplacement
      have noWait (j : Nat) (after : n ≤ j) : ¬ (world (r.state j)).openPersonWait key :=
        fun waiting => permitted (firstUnansweredWaitWasPermitted r boot config n j key after initialWait current waiting)
      have idle (j : Nat) (after : n ≤ j) : ¬ LiveOrReplacing (world (r.state j)) key := by
        intro live
        obtain ⟨m, later, id, ticket, same, _, written⟩ :=
          R9A.newLiveArchitectHasStart r boot n j key after owed.2.1 live
        exact submitted ⟨m, later, id, ticket, same,
          R9A.writtenStartWasSubmitted r (project r input) limits config m id ticket written⟩
      obtain ⟨phase, generation, target, event⟩ := marker
      have different := actualFenceDifferent r ((r.configurationIsImmutable fence).trans config)
        (show IssueFenceAt r key.issue old fence .a2 target from ⟨phase, generation, event⟩)
      have exactFence : IssueFenceAt r key.issue old fence .a2 .a1 := by
        cases target
        · exact ⟨phase, generation, event⟩
        · exact (different rfl).elim
      have laterCut : n ≤ fence + 1 := by omega
      have nextCurrent := current (fence + 1) laterCut
      obtain ⟨_, res, held, belongs, _, _, _, _, paid⟩ := owed.1
      have keeps := sameCurrentKeepsExactReservation r boot n (fence + 1) key res held belongs paid
        (current n (Nat.le_refl _)) nextCurrent
      obtain ⟨_, _, still, sameKey⟩ := keeps (fence + 1) laterCut (Nat.le_refl _)
      have payment : res.route = .alreadyWorking ∨
          ∃ reply, (fleet (r.state (fence + 1))).grantReplies res.id = some (.committed reply) :=
        paid.imp (fun direct => direct) (fun ⟨reply, recorded⟩ =>
          ⟨reply, Outbox.grantReplyPersists r n res.id (.committed reply) recorded (fence + 1) laterCut⟩)
      have started := R9ADelivery.fenceStartsAndAdvances r ((r.configurationIsImmutable fence).trans config) exactFence
      have drain := drains (fence + 1) nextCurrent ⟨res, still, sameKey, payment⟩ .a2 .a1 started.1
      have exit := actualDrainDischargesArchitectOwed r boot config n fence old key owed later exactFence
        drain noReplacement idle noWait
      exact ⟨fence, later, Or.inr (Or.inr (Or.inr (Or.inr exit)))⟩
  · exact ⟨n, Nat.le_refl _, Or.inr (Or.inr (Or.inl fun available => (joint available).elim))⟩

#print axioms nativeArchitectDebtClassifies

end Engine.V7.Contracts.Proofs.R9
