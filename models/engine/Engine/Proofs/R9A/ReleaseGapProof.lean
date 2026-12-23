import Engine.Proofs.R9A.AlternatingTimed
import Engine.Proofs.R9A.ReleaseArchitect
import Engine.Proofs.R9A.ReleaseIssued
import Engine.Proofs.R9A.ReleasePending
import Engine.Proofs.R9A.ReleaseWorker

namespace Engine.V7.Contracts.Proofs.R9A

open Engine.V6 TimedFleet

private def ReleaseClear (r : Runner Original) (begin : Nat) (key : EscalationKey) (m : Nat) : Prop :=
  IssueReplaced r m key ∨ ∃ x y, (world (r.state begin)).dispatch.issues key.issue = some x ∧
    (world (r.state m)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch

private theorem clearUsesExactAuthoredStamp (r : Runner Original) (input : InputTrace) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (begin author id : Nat) (ticket : StartClock)
    (written : StartWritten r author id ticket) (atBegin : ∃ row, (world (r.state begin)).dispatch.issues ticket.key.issue = some row)
    (still : ¬ ReleaseClear r begin ticket.key author) :
    ∀ m, IssueReplaced r m ticket.key ∨
      (∃ row, (world (r.state m)).dispatch.issues ticket.key.issue = some row ∧
        row.modeEpoch ≠ (project r input).attemptMode id) → ReleaseClear r begin ticket.key m := by
  obtain ⟨initial, first⟩ := atBegin
  obtain ⟨row, seen, _, stamp, _⟩ := nativeStartStampWasWritten r input cfg author id ticket written
  have mode : initial.modeEpoch = row.modeEpoch := Classical.byContradiction fun changed =>
    still (Or.inr ⟨initial, row, first, seen, changed⟩)
  intro m invalidated
  rcases invalidated with replaced | ⟨later, found, changed⟩
  · exact Or.inl replaced
  · exact Or.inr ⟨initial, later, first, found, fun same => changed (same.symm.trans (mode.trans stamp.symm))⟩

private theorem debtAuthorMarked (r : Runner Original) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (finishCut author ep id : Nat) (ticket : StartClock)
    (finish : Seen r finishCut (.finishRelease ep)) (written : StartWritten r author id ticket)
    (later : finishCut+1 ≤ author)
    (within : ∀ k, finishCut+1 ≤ k → k ≤ author → (fleet (r.state k)).release = .ready ep)
    (owed : (ticket.role = .architect → ArchitectOwed (r.state (finishCut+1)) ticket.key) ∧
      (ticket.role = .worker → WorkerOwed (r.state (finishCut+1)) ticket.key id)) :
    (r.state (author+1)).native.releaseDebt.issued id := by
  have snapshot := finishSnapshotsReleaseDebt r cfg finishCut ep finish
  have frame := releaseDebtSnapshotInReadyInterval r (finishCut+1) author ep later within
  apply releaseDebtIssuesExactTicket r cfg author ep id ticket (within author later (Nat.le_refl _)) written
  exact ⟨fun role => by rw [frame.1]; exact snapshot.1 _ (owed.1 role),
    fun role => by rw [frame.2]; exact snapshot.2 _ _ (owed.2 role)⟩

private theorem architectContinuationSendsOrClears (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (origin begin ep author id : Nat) (ticket : StartClock)
    (positive : 0 < ep) (later : begin ≤ author)
    (within : ∀ k, begin ≤ k → k ≤ author → (fleet (r.state k)).release = .ready ep)
    (submitted : SubmittedStart r (project r input) author id ticket)
    (initial : ∃ row, (world (r.state origin)).dispatch.issues ticket.key.issue = some row)
    (still : ¬ ReleaseClear r origin ticket.key author)
    (marked : (r.state (author+1)).native.releaseDebt.issued id)
    (send : JointLaunchAvailability r (project r input) (.send id ticket)) :
    ∃ m > author, (∀ k, begin ≤ k → k ≤ m → (fleet (r.state k)).release = .ready ep) ∧
      ((ReleaseClear r origin ticket.key m ∨ (world (r.state m)).openPersonWait ticket.key) ∨
        StartSent r m id ticket.key) := by
  exact issuedReleaseStartSendsOrClears r input boot causal service cfg begin author ep id ticket positive later
    within submitted marked send _ (fun m _ invalid => Or.inl
      (clearUsesExactAuthoredStamp r input cfg origin author id ticket submitted.1 initial still m invalid))

private theorem dueArchitectFinishesGap (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n ep : Nat) (key : EscalationKey)
    (finish : Seen r n (.finishRelease ep)) (ready : (fleet (r.state (n+1))).release = .ready ep) (positive : 0 < ep)
    (owed : ArchitectOwed (r.state (n+1)) key)
    (due : ((fleet (r.state (n+1))).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state (n+1))).now)
    (joint : JointLaunchAvailability r (project r input) (.architect key))
    (allSends : ∀ id ticket, ticket.key = key → ticket.role = .architect →
      JointLaunchAvailability r (project r input) (.send id ticket)) :
    ∃ m, (n < m ∧ ∀ k, n < k → k ≤ m → (fleet (r.state k)).release = .ready ep) ∧
      ((ReleaseClear r (n+1) key m ∨ (world (r.state m)).openPersonWait key) ∨
        ∃ before id ticket, n+1 ≤ before ∧ before < m ∧ ticket.key = key ∧ ticket.role = .architect ∧
          SubmittedStart r (project r input) before id ticket ∧ StartSent r m id key) := by
  obtain ⟨author, later, within, clear | ⟨id, ticket, same, role, submitted⟩⟩ :=
    dueArchitectClearsOrAuthorsInReleaseGap r input boot service cfg (n+1) ep key positive ready owed due joint
  · exact ⟨author, ⟨later, within⟩, Or.inl clear⟩
  · subst key
    by_cases cleared : ReleaseClear r (n+1) ticket.key author
    · exact ⟨author, ⟨later, within⟩, Or.inl (Or.inl cleared)⟩
    obtain ⟨row, found, _⟩ := owed.2.2
    have marked := debtAuthorMarked r cfg n author ep id ticket finish submitted.1 later within
      ⟨fun _ => owed, fun impossible => (by cases role.symm.trans impossible : False).elim⟩
    obtain ⟨m, laterSend, gap, clear | sent⟩ := architectContinuationSendsOrClears r input boot causal service cfg
      (n+1) (n+1) ep author id ticket positive later within submitted ⟨row, found⟩ cleared marked (allSends id ticket rfl role)
    · exact ⟨m, ⟨by omega, gap⟩, Or.inl clear⟩
    · exact ⟨m, ⟨by omega, gap⟩, Or.inr ⟨author, id, ticket, later, laterSend, rfl, role, submitted, sent⟩⟩

private theorem firstDueDelayedArchitectFinishes (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n ep : Nat) (key : EscalationKey)
    (finish : Seen r n (.finishRelease ep)) (opened : (fleet (r.state (n+1))).release = .ready ep)
    (positive : 0 < ep) (owed : ArchitectOwed (r.state (n+1)) key) :
    let due := ((fleet (r.state (n+1))).engine.retries key |>.getD {}).nextAt
    let eligible := fun m => due ≤ (timed (r.state m)).now ∧ (fleet (r.state m)).startsOpen
    let clears := fun m => ReleaseClear r (n+1) key m ∨ (world (r.state m)).openPersonWait key
    (∃ m ≥ n+1, clears m ∧ ∀ k, n < k → k < m → ¬ eligible k) ∨
    ∃ begin ≥ n+1, ∃ nextEpisode, eligible begin ∧ (∀ k, n < k → k < begin → ¬ eligible k) ∧
      let within := fun m => ∀ k, begin ≤ k → k ≤ m → (fleet (r.state k)).release = .ready nextEpisode
      (JointLaunchAvailability r (project r input) (.architect key) →
        (∃ m ≥ begin, within m ∧ clears m) ∨
        ∃ before ≥ begin, ∃ id ticket, within before ∧ ticket.key = key ∧ ticket.role = .architect ∧
          SubmittedStart r (project r input) before id ticket ∧
          (JointLaunchAvailability r (project r input) (.send id ticket) →
            ∃ m > before, within m ∧ (clears m ∨ StartSent r m id key))) := by
  classical
  let due := ((fleet (r.state (n+1))).engine.retries key |>.getD {}).nextAt
  let clears : Nat → Prop := fun m => ReleaseClear r (n+1) key m ∨ (world (r.state m)).openPersonWait key
  rcases firstDueReleaseSample r boot service cfg (n+1) due clears with early | sampled
  · exact Or.inl early
  · obtain ⟨begin, later, nextEp, atDue, ready, beforeDue⟩ := sampled
    by_cases earlyClear : ∃ k ≥ n+1, k < begin ∧ clears k
    · obtain ⟨k, since, before, clear⟩ := earlyClear
      exact Or.inl ⟨k, since, clear, fun j lower prior => beforeDue j lower (Nat.lt_trans prior before)⟩
    refine Or.inr ⟨begin, later, nextEp, ⟨atDue, nextEp, ready⟩, beforeDue, ?_⟩
    dsimp only
    intro avail
    by_cases atSample : clears begin
    · refine Or.inl ⟨begin, Nat.le_refl _, ?_, atSample⟩
      intro k lower upper
      have same : k = begin := by omega
      rwa [same]
    have noClear (k : Nat) (after : n+1 ≤ k) (before : k ≤ begin) : ¬ clears k := by
      intro clear
      by_cases same : k = begin
      · subst k; exact atSample clear
      · exact earlyClear ⟨k, after, by omega, clear⟩
    have persists := delayedArchitectDebtSurvivesUntilDue r input boot cfg (n+1) begin key owed beforeDue noClear
    obtain ⟨owedNow, retry⟩ := persists begin later (Nat.le_refl _)
    have actualDue : ((fleet (r.state begin)).engine.retries key |>.getD {}).nextAt ≤ (timed (r.state begin)).now := by
      rw [retry]
      exact atDue
    have nextPositive := laterReadyEpisodePositive r (n+1) begin ep nextEp later opened positive ready
    obtain ⟨author, after, interval, happened⟩ := dueArchitectClearsOrAuthorsInReleaseGap r input boot service cfg
      begin nextEp key nextPositive ready owedNow actualDue avail
    obtain ⟨initial, initialFound, _⟩ := owed.2.2
    obtain ⟨candidate, candidateFound, _⟩ := owedNow.2.2
    have alignedMode : initial.modeEpoch = candidate.modeEpoch := Classical.byContradiction fun differs =>
      atSample (Or.inl (Or.inr ⟨initial, candidate, initialFound, candidateFound, differs⟩))
    rcases happened with ((replaced | ⟨first, last, firstRead, lastRead, changed⟩) | wait) | ⟨id, ticket, same, role, submitted⟩
    · exact Or.inl ⟨author, after, interval, Or.inl (Or.inl replaced)⟩
    · cases Option.some.inj (candidateFound.symm.trans firstRead)
      exact Or.inl ⟨author, after, interval, Or.inl (Or.inr ⟨initial, last, initialFound, lastRead, fun eq => changed (alignedMode.symm.trans eq)⟩)⟩
    · exact Or.inl ⟨author, after, interval, Or.inr wait⟩
    · subst key
      by_cases authorClear : clears author
      · exact Or.inl ⟨author, after, interval, authorClear⟩
      refine Or.inr ⟨author, after, id, ticket, interval, rfl, role, submitted, ?_⟩
      intro jointSend
      obtain ⟨q, fromOriginal, before, endRelease, gap⟩ := readyGapHasFinish r n ep begin nextEp finish opened later ready
      have owedAtOpen := (persists (q+1) (by omega) (by omega)).1
      have sameInterval (k : Nat) (low : q+1 ≤ k) (high : k ≤ author) : (fleet (r.state k)).release = .ready nextEp := by
        by_cases fromSample : begin ≤ k
        · exact interval k fromSample high
        · exact gap k (by omega) (by omega)
      have marked := debtAuthorMarked r cfg q author nextEp id ticket endRelease submitted.1 (by omega) sameInterval
        ⟨fun _ => owedAtOpen, fun impossible => (by cases role.symm.trans impossible : False).elim⟩
      exact architectContinuationSendsOrClears r input boot causal service cfg (n+1) begin nextEp author id ticket
        nextPositive after interval submitted ⟨initial, initialFound⟩ (fun invalid => authorClear (Or.inl invalid)) marked jointSend

private theorem workerFinishesGap (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (service : Temporal r) {limits : Limits}
    (cfg : (r.state 0).native.limits = some limits) (n ep : Nat) (key : EscalationKey) (id : Nat)
    (finish : Seen r n (.finishRelease ep)) (ready : (fleet (r.state (n+1))).release = .ready ep)
    (positive : 0 < ep) (owed : WorkerOwed (r.state (n+1)) key id)
    (joint : JointLaunchAvailability r (project r input) (.worker key id)) :
    let b := project r input
    let inGap := fun m => n < m ∧ ∀ k, n < k → k ≤ m → (fleet (r.state k)).release = .ready ep
    let clears := fun m => ReleaseClear r (n+1) key m ∨ b.cancelledStart m id
    (∃ m, inGap m ∧ clears m) ∨
    ∃ before ticket, inGap before ∧ ticket.key = key ∧ ticket.role = .worker ∧ SubmittedStart r b before id ticket ∧
      (JointLaunchAvailability r b (.send id ticket) → ∃ m, before < m ∧ inGap m ∧
        (ReleaseClear r (n+1) key m ∨ b.cancelledStart m id ∨ StartSent r m id key)) := by
  obtain ⟨author, later, within, clear | ⟨ticket, same, role, submitted⟩⟩ :=
    workerClearsOrAuthorsInReleaseGap r input boot service cfg (n+1) ep key id positive ready owed joint
  · exact Or.inl ⟨author, ⟨later, within⟩, clear⟩
  · subst key
    by_cases cleared : ReleaseClear r (n+1) ticket.key author
    · exact Or.inl ⟨author, ⟨later, within⟩, Or.inl cleared⟩
    refine Or.inr ⟨author, ticket, ⟨later, within⟩, rfl, role, submitted, ?_⟩
    intro send
    obtain ⟨row, found, _⟩ := owed.1
    have marked := debtAuthorMarked r cfg n author ep id ticket finish submitted.1 later within
      ⟨fun impossible => (by cases role.symm.trans impossible : False).elim, fun _ => owed⟩
    obtain ⟨m, sendsAfter, gap, result⟩ := issuedReleaseStartSendsOrClears r input boot causal service cfg
      (n+1) author ep id ticket positive later within submitted marked send
      (fun m => ReleaseClear r (n+1) ticket.key m ∨ (project r input).cancelledStart m id)
      (fun m _ invalid => Or.inl (clearUsesExactAuthoredStamp r input cfg (n+1) author id ticket submitted.1 ⟨row, found⟩ cleared m invalid))
    refine ⟨m, sendsAfter, ⟨by omega, gap⟩, ?_⟩
    rcases result with (clear | cancelled) | sent
    · exact Or.inl clear
    · exact Or.inr (Or.inl cancelled)
    · exact Or.inr (Or.inr sent)

/-- The original configured runner preserves paused tickets and serves
all exact owed starts under their staged launch availability. -/
theorem r9ReleaseGap : CertifiedOriginal Temporal (fun r b => ReleaseGap r b) := by
  intro r input boot causal service
  obtain ⟨_, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, _, cfg⟩ := causal.1
  constructor
  · intro n ep id ticket active pending owed
    exact Or.inl (activeReleasePreservesOwedStart r input boot causal n ep id ticket active pending owed)
  · intro n ep finish opened
    have positive := activeEpisodePositive r boot n ep (finishReleaseReopens r n ep finish).1
    refine ⟨?_, ?_, ?_⟩
    · intro key owed
      exact ⟨dueArchitectFinishesGap r input boot causal service cfg n ep key finish opened positive owed,
        fun _ => firstDueDelayedArchitectFinishes r input boot causal service cfg n ep key finish opened positive owed⟩
    · intro key id owed available
      exact workerFinishesGap r input boot causal service cfg n ep key id finish opened positive owed available
    · intro id ticket pending owed available
      exact reopenedPendingSendsOrRetires r input boot causal service cfg n ep id ticket finish opened pending owed available

/-- A booted, causally sampled fair run actually finishes a release. -/
theorem r9ReleaseGapWitness :
    ∃ (r : Runner Original) (input : InputTrace), Boots r ∧ CausalInputs r input ∧ Temporal r ∧
      Seen r 9 (.finishRelease 1) ∧ (fleet (r.state 10)).release = .ready 1 ∧ ReleaseGap r (project r input) := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let r := (alternatingPrefix merge).join (alternatingSettledTail merge) rfl rfl rfl
  have fair : Temporal r := alternatingTemporal merge
  have causal := alternatingCausalInputs merge
  have boot : Boots r := by
    refine ⟨⟨1, 1, 1, rfl⟩, ⟨.a2, rfl⟩, ?_, ?_, rfl, rfl⟩
    · intro cursor tracked
      exact (Option.some.inj tracked).symm
    · intro cursor impossible
      cases impossible
  exact ⟨r, _, boot, causal, fair, rfl, rfl, r9ReleaseGap r _ boot causal fair⟩

#print axioms r9ReleaseGap
#print axioms r9ReleaseGapWitness

end Engine.V7.Contracts.Proofs.R9A
