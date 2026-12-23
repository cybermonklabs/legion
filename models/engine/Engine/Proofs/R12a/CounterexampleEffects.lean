import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a

open Engine.V6
open TimedFleet

theorem foreignRankBreaksOwnership {rules : Rules} {r : Runner rules} {n issue rank}
    (foreign : r.owner n ≠ .dispatch) (old : (world (r.state n)).dispatch.rank issue ≠ some rank)
    (new : (world (r.state (n + 1))).dispatch.rank issue = some rank) : ¬ singleOwnership r := by
  intro ownership
  have preserved := (ownership n).1 (.core .committedRank) foreign
  exact old ((congrFun preserved issue).symm.trans new)

theorem staleEpisodeBreaksReleaseSafety {rules : Rules} {r : Runner rules} {n current stale}
    (releasing : (fleet (r.state n)).release = .active current) (older : stale < current)
    (finished : Seen r n (.finishRelease stale)) : ¬ ReleaseSafe r := by
  intro safe
  have episode := Fleet.Release.active.inj (releasing.symm.trans (safe.1 n stale finished).1)
  omega

private theorem registeredOfPersonCase {rules : Rules} {r : Runner rules} {n} {w : EscalationKey × Nat}
    (atWait : PersonCase r n w false) : RegisteredWait (r.state n) w.1 w.2 := by
  obtain ⟨ask, found, same, intended, accepted, _, current⟩ := atWait.1
  exact ⟨ask, found, same, intended, accepted, current⟩

theorem unsolicitedReplacementBreaksPersonWait {rules : Rules} {r : Runner rules} {b : Boundary}
    {n : Nat} {w : EscalationKey × Nat} (atWait : PersonCase r n w false)
    (replacement : ∃ id, Seen r n (.start w.1 id)) : ¬ r9B r b := by
  intro noStrand
  exact (noStrand.2.1 n w.1 w.2 (registeredOfPersonCase atWait) atWait.2.2 atWait.2.1).1 replacement

theorem removedSlotBreaksPersonWait {rules : Rules} {r : Runner rules} {b : Boundary}
    {n : Nat} {w : EscalationKey × Nat} (atWait : PersonCase r n w false)
    (current : (timed (r.state (n + 1))).current w.1)
    (released : ¬ (fleet (r.state (n + 1))).hasAdmittedSlot w.1) : ¬ r9B r b := by
  intro noStrand
  exact released ((noStrand.2.1 n w.1 w.2 (registeredOfPersonCase atWait) atWait.2.2 atWait.2.1).2.2.1 current).1

theorem unreservedTurnBreaksDirectWorking {rules : Rules} {r : Runner rules} {b : Boundary}
    {n : Nat} {w : EscalationKey × SessionId} (turn : FirstArchitectTurn r n w)
    (unreserved : ¬ (fleet (r.state n)).hasAdmittedSlot w.1) : ¬ DirectWorking r b := by
  intro progress
  exact unreserved (progress.2 n w.2 w.1 .architect turn.1 turn.2).2

theorem unreadyCloseBreaksTerminalSafety {rules : Rules} {r : Runner rules} {n id} {req : TerminalRequest}
    (pending : (fleet (r.state n)).finalRequests id = some req)
    (unanswered : (fleet (r.state n)).finalReplies id = none)
    (accepted : (fleet (r.state (n + 1))).finalReplies id = some .committed)
    (unready : ¬ req.ready (world (r.state n))) : ¬ r9C r := by
  intro terminal
  exact unready (terminal.1 n id req pending unanswered accepted).1

theorem prematureTimeoutBreaksReadyService {rules : Rules} {r : Runner rules} {b : Boundary}
    {send arrival timeout id : Nat} {ticket : StartClock}
    (written : (timed (r.state send)).starts id = some ticket) (sent : StartSent r send id ticket.key)
    (causal : send < arrival) (ready : b.runtimeReady arrival id)
    (timely : (timed (r.state arrival)).now < ticket.dueAt)
    (unsettled : (timed (r.state arrival)).results id = none)
    (current : (timed (r.state arrival)).current ticket.key) (afterArrival : arrival ≤ timeout)
    (expired : Seen r timeout (.timeout id))
    (kept : ∀ k, arrival ≤ k → k ≤ timeout → ¬ Seen r k (.connected id) ∧ ¬ StartNoLongerOwed r b k id ticket.key) :
    ¬ SessionRecovery r b := by
  intro recovers
  obtain ⟨settled, after, outcome, frame⟩ :=
    recovers.2.2.1 send arrival id ticket written sent causal ready timely unsettled current
  by_cases before : settled ≤ timeout
  · obtain ⟨notConnected, notCancelled⟩ := kept settled after before
    exact outcome.elim notConnected notCancelled
  · exact (frame timeout afterArrival (by omega)).1.1 expired

theorem fleetOnlyFault (variant : Audit.Variant) (notOriginal : variant ≠ .original) :
    SingleFault { fleet := variant } := by
  unfold SingleFault
  left
  refine ⟨notOriginal, ?_⟩
  intro property member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with same | same | same | same | same | same | same | same |
    same | same | same | same | same | same | same <;>
    subst property <;> exact fun mismatch => mismatch rfl

/-- The same pending ticket must be sent, or cancelled for an authorized
reason with a receipt, before the completed episode's next pause. -/
theorem undrainedTicketBreaksReleaseProgress {rules : Rules} {r : Runner rules} {b : Boundary}
    {n episode id : Nat} {ticket : StartClock}
    (finished : Seen r n (.finishRelease episode))
    (resumed : (fleet (r.state (n + 1))).release = .ready episode)
    (pending : PendingStart (r.state (n + 1)) id ticket)
    (owed : ¬ StartNoLongerOwed r b (n + 1) id ticket.key)
    (available : JointLaunchAvailability r b (.send id ticket))
    (beforePause : ∃ k > n, (fleet (r.state k)).release ≠ .ready episode ∧
      ∀ m, n < m → m < k → ¬ StartSent r m id ticket.key ∧ ¬ StartNoLongerOwed r b m id ticket.key) :
    ¬ ReleaseProgress r b := by
  intro progress
  obtain ⟨k, later, paused, waited⟩ := beforePause
  obtain ⟨m, ⟨afterFinish, inGap⟩, result⟩ :=
    (progress.2.2.1.2 n episode finished resumed).2.2 id ticket pending owed available
  have before : m < k := by
    by_cases early : m < k
    · exact early
    · exact (paused (inGap k later (by omega))).elim
  rcases result with sent | ⟨cancelled, _⟩
  · exact (waited m afterFinish before).1 sent
  · exact (waited m afterFinish before).2 cancelled

theorem earlyStartBreaksIdentity {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id old : Nat} {key : EscalationKey} {attempt : Attempt}
    (started : Seen r n (.start key id))
    (present : (world (r.state n)).daemon.attempts old = some attempt)
    (sameIssue : attempt.key.issue = key.issue) (older : attempt.key.epoch < key.epoch)
    (live : attempt.phase ≠ .ended) : ¬ identity r b := by
  intro cert
  exact live ((cert.2.2.1 n key id (.inl started)).2 old attempt present sameIssue older)

theorem staleStopPastDeadlineBreaksIdentity {rules : Rules} {r : Runner rules} {b : Boundary}
    {stop : StopReceipt} {a : Attempt} {n arrival id expired : Nat}
    (feed : StopFeedWithinBound r b n stop arrival)
    (present : (world (r.state (n + 1))).daemon.attempts id = some a)
    (sameIssue : a.key.issue = stop.stopped.issue) (older : a.key.epoch < stop.newEpoch)
    (live : a.phase ≠ .ended) (afterFeed : arrival ≤ expired)
    (notRetired : ∀ m, n < m → m ≤ expired →
      (world (r.state m)).daemon.attempts id ≠ some { a with phase := .ended })
    (late : (timed (r.state (n + 1))).now + b.stopLimit stop.stopped.issue < (timed (r.state expired)).now) :
    ¬ identity r b := by
  intro cert
  exact Nat.not_le_of_lt late
    (cert.2.2.2.1 n stop arrival id a feed present sameIssue older live expired afterFeed notRetired)

theorem selfApprovalBreaksOpaqueTrain {rules : Rules} {r : Runner rules} {b : Boundary}
    {n issue pr revision task : Nat}
    (approved : b.trainApproved n issue pr revision)
    (required : b.implementationTask issue pr revision task)
    (onlyAuthors : ∀ verifier, b.taskPass n issue pr revision task verifier →
      b.taskImplementer issue pr revision task verifier) : ¬ OpaqueTrain r b := by
  intro train
  obtain ⟨verifier, standing, independent⟩ := (train.1 n issue pr revision approved).2 task required
  exact independent (onlyAuthors verifier standing)

theorem wrongCreditBreaksOpaqueTrain {rules : Rules} {r : Runner rules} {b : Boundary}
    {n : Nat} {probe : TrainProbe} {prior : Issue}
    (present : (world (r.state n)).dispatch.issues probe.issue = some prior)
    (uncounted : prior.closeBasis.deliveryResults probe.request ≠ some .mergedIntoProtectedBase)
    (counted : Credited r b n probe)
    (noDelivery : ∀ m ≤ n, b.trainOutcome m probe.issue probe.request probe.revision ≠ some .landedProtected) :
    ¬ OpaqueTrain r b := by
  intro train
  obtain ⟨⟨after, read, credited⟩, selected⟩ := counted
  obtain ⟨m, recordedBy, actual, same, _, k, observedBy, delivered⟩ :=
    train.2.1 n probe.issue prior after probe.request present read uncounted credited
  have revision := Option.some.inj (same.symm.trans selected)
  subst actual
  exact noDelivery k (Nat.le_trans observedBy recordedBy) delivered

theorem lostRecordBreaksOpaqueTrain {rules : Rules} {r : Runner rules} {b : Boundary}
    {n issue pr revision : Nat} (available : TrainAvailable b) (approved : b.trainApproved n issue pr revision)
    (missing : ∀ m ≥ n, ∀ result, ¬ b.finalizedRecorded m issue pr revision result) : ¬ OpaqueTrain r b := by
  intro good
  obtain ⟨m, late, result, recorded, _⟩ := good.2.2 available n issue pr revision approved
  exact missing m late result recorded

#print axioms selfApprovalBreaksOpaqueTrain
#print axioms wrongCreditBreaksOpaqueTrain
#print axioms lostRecordBreaksOpaqueTrain

theorem unapprovedLateReportBreaksRobustness {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id : Nat} {report : AuthoredReport}
    (old : (world (r.state n)).dispatch.recordedReports id = none)
    (new : (world (r.state (n + 1))).dispatch.recordedReports id = some report)
    (ended : (world (r.state n)).daemon.attempts report.attempt = some ⟨report.key, .worker, .ended⟩)
    (unapproved : (world (r.state n)).dispatch.acceptedLate id ≠ some report) : ¬ robustness r b := by
  intro robust
  obtain ⟨_, _, _, _, accepted⟩ := robust.2.2.1 n id report old new
  rcases accepted.2.2.2.2 with live | approved
  · have phase := congrArg Attempt.phase (Option.some.inj (ended.symm.trans live))
    cases phase
  · exact unapproved approved

theorem staleParentEffectBreaksRobustness {rules : Rules} {r : Runner rules} {b : Boundary}
    {n : Nat} {key : ParentDutyKey} {choice : ParentDecision}
    (old : (fleet (r.state n)).engine.parentEffects key = none)
    (new : (fleet (r.state (n + 1))).engine.parentEffects key = some choice)
    (moved : (world (r.state n)).dispatch.parents key.child.issue ≠ some key.parent.issue) :
    ¬ robustness r b := by
  intro robust
  have changed : (fleet (r.state (n + 1))).engine.parentEffects key ≠ (fleet (r.state n)).engine.parentEffects key := by
    rw [old, new]
    intro impossible
    cases impossible
  exact moved ((robust.2.2.2.2 n key).1 (Or.inr (Or.inr changed))).1

#print axioms unapprovedLateReportBreaksRobustness
#print axioms staleParentEffectBreaksRobustness

#print axioms earlyStartBreaksIdentity
#print axioms staleStopPastDeadlineBreaksIdentity

#print axioms undrainedTicketBreaksReleaseProgress

#print axioms fleetOnlyFault
#print axioms foreignRankBreaksOwnership
#print axioms staleEpisodeBreaksReleaseSafety
#print axioms unsolicitedReplacementBreaksPersonWait
#print axioms removedSlotBreaksPersonWait
#print axioms unreservedTurnBreaksDirectWorking
#print axioms unreadyCloseBreaksTerminalSafety
#print axioms prematureTimeoutBreaksReadyService

end Engine.V7.Contracts.Proofs.R12a
