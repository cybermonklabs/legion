import Engine.Proofs.R9ADelivery.DrainOrigin
import Engine.Proofs.Ownership.ModePhase
import Engine.Proofs.R9.TerminalLifetime
import Engine.Proofs.R9A.AuthoredStart
import Engine.Proofs.R9A.FreshStart
import Engine.Proofs.R9ADelivery.RunWindow
import Engine.Proofs.R9ADelivery.InitialDrain
import Engine.Proofs.R9ADelivery.DrainAlignment

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet
open OpaqueModeDrain (Mode)

/-- The Dispatch row and native control agree on this installed owner. -/
def ActiveIssueGenerationAt (s : RuleRunner.State) (issue : Nat) (mode : Mode) (epoch : Nat) : Prop :=
  (∃ row, (world s).dispatch.issues issue = some row ∧ row.modeEpoch = epoch ∧ NativeDrain.issueMode row = mode) ∧
  (s.native.drain.ledger (timed s) issue).phase = .active mode ∧
  (s.native.drain.ledger (timed s) issue).epoch = epoch

/-- Active cuts that enclose no exact conclusion belong to the same
installed generation. An intervening fence could not leave its drain. -/
theorem activeCutsWithoutConclusionKeepGeneration (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (first last issue : Nat) {mode : Mode} {epoch : Nat}
    (initial : ActiveIssueGenerationAt (r.state first) issue mode epoch)
    (liveAtLast : ∃ owner, ((r.state last).native.drain.ledger (timed (r.state last)) issue).phase = .active owner)
    (noConclusion : ∀ k, first ≤ k → k < last → ∀ installed,
      ¬ Ownership.Concludes (r.state k) (r.event k) issue installed) :
    ∀ j, first ≤ j → j ≤ last → ActiveIssueGenerationAt (r.state j) issue mode epoch := by
  have activeAt (j : Nat) (after : first ≤ j) (before : j ≤ last) :
      ∃ owner, ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase = .active owner := by
    cases phase : ((r.state j).native.drain.ledger (timed (r.state j)) issue).phase with
    | active owner => exact ⟨owner, rfl⟩
    | draining _ _ =>
      have stays := drainStaysUntilExactConclusion r configured j last issue _ before phase rfl
        (fun k lower upper => noConclusion k (Nat.le_trans after lower) upper)
      obtain ⟨_, active⟩ := liveAtLast
      cases stays.1.symm.trans active
  have through (offset : Nat) (upper : first + offset ≤ last) :
      ActiveIssueGenerationAt (r.state (first + offset)) issue mode epoch := by
    induction offset with
    | zero => exact initial
    | succ offset ih =>
      let k := first + offset
      obtain ⟨⟨row, seen, stamp, owner⟩, active, led⟩ := ih (by omega)
      obtain ⟨after, found, _⟩ := R9.issueModeEpochNeverBackwards r limits configured k issue row seen (k + 1) (Nat.le_succ _)
      obtain ⟨modeAtNext, nextActive⟩ := activeAt (k + 1) (by dsimp [k]; omega) upper
      have cfg := (r.configurationIsImmutable k).trans configured
      obtain ⟨sameStamp, _⟩ := Ownership.activeStampStepWithoutConclusion r k issue row after cfg seen found nextActive
        (fun generation => noConclusion k (by dsimp [k]; omega) (by dsimp [k]; omega) generation)
      obtain ⟨⟨samePhase, sameLedger, _⟩, sameMode⟩ := R9.composedWindow configured (.start, 0) mode
        (by intro generation bad; cases bad) active seen found sameStamp.symm
      exact ⟨⟨after, found, sameStamp.symm.trans stamp, sameMode.trans owner⟩,
        samePhase.trans active, sameLedger.trans led⟩
  intro j lower upper
  obtain ⟨offset, rfl⟩ := Nat.exists_eq_add_of_le lower
  exact through offset upper

theorem lastSelectedCut (selected : Nat → Prop) (first last : Nat)
    (witness : ∃ m, first ≤ m ∧ m < last ∧ selected m) :
    ∃ m, first ≤ m ∧ m < last ∧ selected m ∧ ∀ j, m < j → j < last → ¬ selected j := by
  classical
  induction last with
  | zero => obtain ⟨_, _, impossible, _⟩ := witness; omega
  | succ last ih =>
    by_cases atLast : first ≤ last ∧ selected last
    · exact ⟨last, atLast.1, Nat.lt_succ_self _, atLast.2, fun j lower upper => (by omega : False).elim⟩
    · obtain ⟨m, lower, upper, found⟩ := witness
      have earlier : m < last := by
        by_cases same : m = last
        · subst m
          exact (atLast ⟨lower, found⟩).elim
        · omega
      obtain ⟨cut, lowerCut, upperCut, chosen, afterwards⟩ := ih ⟨m, lower, earlier, found⟩
      refine ⟨cut, lowerCut, by omega, chosen, ?_⟩
      intro j lo hi seen
      by_cases same : j = last
      · exact atLast ⟨by omega, same ▸ seen⟩
      · exact afterwards j lo (by omega) seen

/-- The exact switch that installed the observed decider is the last
conclusion for this issue, not a historical switch to another generation. -/
theorem activeIssueHasInstalledGeneration (r : Runner Original) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (first last issue : Nat) {mode : Mode} {epoch : Nat}
    (initial : ActiveIssueGenerationAt (r.state first) issue mode epoch)
    (liveAtLast : ∃ owner, ((r.state last).native.drain.ledger (timed (r.state last)) issue).phase = .active owner) :
    (∀ k, first ≤ k → k ≤ last → ActiveIssueGenerationAt (r.state k) issue mode epoch) ∨
    ∃ m, first ≤ m ∧ m < last ∧ ∃ installed owner,
      Ownership.Conclusion (r.state m) (r.state (m + 1)) (r.owner m) (r.event m) issue installed owner ∧
      ∀ k, m < k → k ≤ last → ActiveIssueGenerationAt (r.state k) issue owner installed := by
  let picked (k : Nat) := ∃ installed, Ownership.Concludes (r.state k) (r.event k) issue installed
  by_cases someCut : ∃ m, first ≤ m ∧ m < last ∧ picked m
  · obtain ⟨m, lower, upper, ⟨installed, exit⟩, final⟩ := lastSelectedCut picked first last someCut
    obtain ⟨owner, actual⟩ := Ownership.certifiedConclusionAt r m issue installed
      ((r.configurationIsImmutable m).trans configured) exit
    refine Or.inr ⟨m, lower, upper, installed, owner, actual, ?_⟩
    intro k later before
    exact activeCutsWithoutConclusionKeepGeneration r configured (m + 1) last issue
      ⟨actual.reflection, actual.installed.1, actual.installed.2.1⟩ liveAtLast
      (fun j lo hi g ran => final j (by omega) hi ⟨g, ran⟩) k (by omega) before
  · exact Or.inl (activeCutsWithoutConclusionKeepGeneration r configured first last issue initial liveAtLast
      (fun k lower upper installed actual => someCut ⟨k, lower, upper, installed, actual⟩))

#print axioms ActiveIssueGenerationAt
#print axioms lastSelectedCut
#print axioms activeCutsWithoutConclusionKeepGeneration
#print axioms activeIssueHasInstalledGeneration

/-- A running architect has a real earlier A2 launch on this issue run
and its exact admitted reservation. A stale run key cannot seed history. -/
theorem runningArchitectHasNativeLaunch (r : Runner Original) (b : Boundary) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey) (id : SessionId)
    (running : (world (r.state n)).currentArchitect key id) :
    ∃ launch < n, ∃ epoch res,
      ActiveIssueGenerationAt (r.state launch) key.issue .a2 epoch ∧
      (timed (r.state launch)).current key ∧ CutoverRunAt (r.state launch) key epoch res ∧
      (res.route = .alreadyWorking ∨ ∃ grant, (fleet (r.state launch)).grantReplies res.id = some (.committed grant)) := by
  obtain ⟨ticket, known, sameKey, role⟩ :=
    R9A.attemptTicketMatches r boot n id ⟨key, .architect, .running⟩ running.2
  change ticket.key = key at sameKey
  change ticket.role = .architect at role
  obtain ⟨launch, earlier, writes⟩ := R9A.startTicketOrigin r boot n id ticket known
  have submitted := R9A.writtenStartWasSubmitted r b limits configured launch id ticket writes
  rcases submitted.2 with ⟨_, offered⟩ | ⟨worker, _⟩
  · obtain ⟨wanted, _, owns⟩ := offered.1
    rw [sameKey] at wanted owns
    obtain ⟨row, found, _, native, phase, aligned⟩ := owns
    obtain ⟨other, res, held, belongs, visible, rowKey, current, _, grant⟩ := wanted
    have equal := Option.some.inj (visible.symm.trans found)
    subst other
    have mode : NativeDrain.issueMode row = .a2 := by simp [NativeDrain.issueMode, native]
    exact ⟨launch, earlier, row.modeEpoch, res, ⟨⟨row, found, rfl, mode⟩, phase, aligned⟩,
      ⟨row, found, rowKey.symm, current⟩, ⟨⟨row, found, rowKey, rfl⟩, held, belongs⟩, grant⟩
  · cases role.symm.trans worker

/-- When an old architect is still running under A1, the current legacy
ownership follows the last real installing edge and the original slot. -/
theorem runningLegacyArchitectHasInstallingSwitch (r : Runner Original) (b : Boundary) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey) (id : SessionId)
    (running : (world (r.state n)).currentArchitect key id) (current : (timed (r.state n)).current key)
    (legacy : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase = .active .a1) :
    ∃ m < n, ∃ installed res,
      Ownership.Conclusion (r.state m) (r.state (m + 1)) (r.owner m) (r.event m) key.issue installed .a1 ∧
      ∀ k, m < k → k ≤ n →
        ActiveIssueGenerationAt (r.state k) key.issue .a1 installed ∧ CutoverRunAt (r.state k) key installed res := by
  obtain ⟨launch, early, epoch, res, launched, firstCurrent, firstRun, paid⟩ :=
    runningArchitectHasNativeLaunch r b boot configured n key id running
  rcases activeIssueHasInstalledGeneration r configured launch n key.issue launched ⟨.a1, legacy⟩ with
    unchanged | ⟨m, fromLaunch, beforeNow, installed, mode, conclusion, era⟩
  · cases (unchanged n (Nat.le_of_lt early) (Nat.le_refl _)).2.1.symm.trans legacy
  · have atN := era n beforeNow (Nat.le_refl _)
    have modeEq := OpaqueModeDrain.Phase.active.inj (atN.2.1.symm.trans legacy)
    subst mode
    have exactCurrent := currentBetweenExactCuts r launch n key firstCurrent current
    have exactSlot := admittedReservationThroughCurrentInterval r boot launch n key res
      ⟨res, firstRun.2.1, firstRun.2.2, paid⟩ firstRun.2.1 firstRun.2.2 firstCurrent current
    refine ⟨m, beforeNow, installed, res, conclusion, ?_⟩
    intro k later upper
    have lower := Nat.le_trans fromLaunch (Nat.le_of_lt later)
    have atK := era k later upper
    have fields := atK
    obtain ⟨⟨row, found, stamp, _⟩, _⟩ := fields
    obtain ⟨actual, visible, actualKey, _⟩ := exactCurrent k lower upper
    have same := Option.some.inj (visible.symm.trans found)
    subst actual
    exact ⟨atK, ⟨row, found, actualKey.symm, stamp⟩, exactSlot k lower upper, firstRun.2.2⟩

#print axioms runningArchitectHasNativeLaunch
#print axioms runningLegacyArchitectHasInstallingSwitch

private theorem nativeOwnershipFromGeneration {s : RuleRunner.State} {key : EscalationKey} {epoch : Nat}
    (generation : ActiveIssueGenerationAt s key.issue .a2 epoch) (current : (timed s).current key) :
    RuleRunner.nativeDeciderOwns s.native.drain (timed s) key := by
  obtain ⟨⟨row, found, stamp, mode⟩, active, aligned⟩ := generation
  obtain ⟨known, visible, keyMatch, _⟩ := current
  have same := Option.some.inj (visible.symm.trans found)
  subst known
  have native : row.stepless = true := by
    cases h : row.stepless
    · simp [NativeDrain.issueMode, h] at mode
    · rfl
  exact ⟨row, found, keyMatch, native, active, aligned.trans stamp.symm⟩

/-- A current architect's delivery cut is already owned by A2, lies in
an exact ongoing drain on the launch reservation, or follows the actual
A1 installation on that same run and slot. -/
theorem runningArchitectEntryHasExactMode (r : Runner Original) (b : Boundary) (boot : Boots r) {limits : Limits}
    (configured : (r.state 0).native.limits = some limits) (n : Nat) (key : EscalationKey) (id : SessionId)
    (running : (world (r.state n)).currentArchitect key id) (current : (timed (r.state n)).current key) :
    RuleRunner.nativeDeciderOwns (r.state n).native.drain (timed (r.state n)) key ∨
      (∃ fence < n, ∃ epoch owner target res,
        IssueFenceAt r key.issue epoch fence owner target ∧ CutoverRunAt (r.state fence) key epoch res ∧
        ∀ k, fence < k → k ≤ n →
          CutoverRunAt (r.state k) key (epoch + 1) res ∧ IssueDrainPhase (r.state k) key.issue owner target ∧
          ((r.state k).native.drain.ledger (timed (r.state k)) key.issue).epoch = epoch + 1) ∨
      ∃ m < n, ∃ installed res,
        Ownership.Conclusion (r.state m) (r.state (m + 1)) (r.owner m) (r.event m) key.issue installed .a1 ∧
        ∀ k, m < k → k ≤ n →
          ActiveIssueGenerationAt (r.state k) key.issue .a1 installed ∧ CutoverRunAt (r.state k) key installed res := by
  cases phase : ((r.state n).native.drain.ledger (timed (r.state n)) key.issue).phase with
  | active owner =>
    cases owner with
    | a1 => exact Or.inr (Or.inr (runningLegacyArchitectHasInstallingSwitch r b boot configured n key id running current phase))
    | a2 =>
      obtain ⟨launch, early, epoch, _, launched, _, _, _⟩ :=
        runningArchitectHasNativeLaunch r b boot configured n key id running
      rcases activeIssueHasInstalledGeneration r configured launch n key.issue launched ⟨.a2, phase⟩ with
        unchanged | ⟨m, _, beforeNow, _, installed, _, era⟩
      · exact Or.inl (nativeOwnershipFromGeneration (unchanged n (Nat.le_of_lt early) (Nat.le_refl _)) current)
      · have actual := era n beforeNow (Nat.le_refl _)
        have same := OpaqueModeDrain.Phase.active.inj (actual.2.1.symm.trans phase)
        subst installed
        exact Or.inl (nativeOwnershipFromGeneration actual current)
  | draining owner target =>
    obtain ⟨fence, epoch, earlier, fenced, history⟩ :=
      initialDrainingCutHasExactFence r boot configured n key.issue owner target phase
    obtain ⟨launch, early, _, res, launched, initialCurrent, initialRun, paid⟩ :=
      runningArchitectHasNativeLaunch r b boot configured n key id running
    have beforeFence : launch ≤ fence := by
      apply Classical.byContradiction
      intro later
      have frozen := (history launch (by omega) (Nat.le_of_lt early)).1
      cases launched.2.1.symm.trans frozen
    have exactCurrent := currentBetweenExactCuts r launch n key initialCurrent current
    have held := admittedReservationThroughCurrentInterval r boot launch n key res
      ⟨res, initialRun.2.1, initialRun.2.2, paid⟩ initialRun.2.1 initialRun.2.2 initialCurrent current
    have runAt (k epoch : Nat) (later : launch ≤ k) (earlier : k ≤ n) (row : Issue)
        (found : (world (r.state k)).dispatch.issues key.issue = some row) (stamp : row.modeEpoch = epoch) :
        CutoverRunAt (r.state k) key epoch res := by
      obtain ⟨sameRow, visible, exactKey, _⟩ := exactCurrent k later earlier
      have exact := Option.some.inj (visible.symm.trans found)
      subst sameRow
      exact ⟨⟨row, found, exactKey.symm, stamp⟩, held k later earlier, initialRun.2.2⟩
    obtain ⟨row, found, stamp⟩ := fenceReadsAlignedRow r ((r.configurationIsImmutable fence).trans configured) fenced
    refine Or.inr (Or.inl ⟨fence, earlier, epoch, owner, target, res, fenced,
      runAt fence epoch beforeFence (Nat.le_of_lt earlier) row found stamp, ?_⟩)
    intro k lower upper
    obtain ⟨within, aligned⟩ := history k lower upper
    obtain ⟨rowAt, seenAt, stampAt⟩ := drainingUsesIssueEpoch r boot limits configured k key.issue owner target within
    exact ⟨runAt k (epoch + 1) (Nat.le_trans beforeFence (Nat.le_of_lt lower)) upper rowAt seenAt
      (stampAt.trans aligned), within, aligned⟩

#print axioms runningArchitectEntryHasExactMode

end Engine.V7.Contracts.Proofs.R9ADelivery
