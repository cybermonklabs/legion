import Engine.Contracts

namespace Engine.V7.Contracts.Proofs.R12a2

open Engine.V6 TimedFleet

/-- Only the committed reply matters: the unmodified close basis is tested at the same edge. -/
theorem unreadyCloseBreaksTerminalSafety {rules : Rules} {r : Runner rules} {n id} {req : TerminalRequest}
    (pending : (fleet (r.state n)).finalRequests id = some req)
    (unanswered : (fleet (r.state n)).finalReplies id = none)
    (accepted : (fleet (r.state (n + 1))).finalReplies id = some .committed)
    (unready : ¬ req.ready (world (r.state n))) : ¬ r9C r := by
  intro terminal
  exact unready (terminal.1 n id req pending unanswered accepted).1

theorem undeliveredCloseBreaksR9C {rules : Rules} {r : Runner rules} {n} {w : CloseProbe}
    {result : DeliveryResult} (undelivered : result ≠ .mergedIntoProtectedBase)
    (trigger : AtUndelivered r n result w)
    (accepted : (fleet (r.state (n + 1))).finalReplies w.request = some .committed) :
    ¬ r9C r := by
  obtain ⟨x, v, requests, pr, pending, unanswered, found, _, _, _, _, _, _, approved, delivery, member, _, observed, _⟩ :=
    trigger
  refine unreadyCloseBreaksTerminalSafety pending unanswered accepted ?_
  rintro ⟨y, read, _, _, _, evidence, _⟩
  have same := Option.some.inj (read.symm.trans found)
  subst y
  obtain ⟨_, got, verified, _, delivered, _, _⟩ := evidence
  have sameVerification := Option.some.inj (verified.symm.trans approved)
  subst got
  rw [delivery] at delivered
  exact undelivered (Option.some.inj (observed.symm.trans (delivered.2 pr member).1))

theorem oldCheckBreaksR9C {rules : Rules} {r : Runner rules} {n} {w : CloseProbe}
    (pending : (fleet (r.state n)).finalRequests w.request = some w.payload)
    (unanswered : (fleet (r.state n)).finalReplies w.request = none)
    (accepted : (fleet (r.state (n + 1))).finalReplies w.request = some .committed)
    {x : Issue} {v : ApprovedVerification} {required : CheckSubject}
    (found : (world (r.state n)).dispatch.issues w.key.issue = some x)
    (approved : x.closeBasis.verification = some v) (agreed : required ∈ v.agreed)
    (missing : x.closeBasis.results required ≠ some .holds) : ¬ r9C r := by
  refine unreadyCloseBreaksTerminalSafety pending unanswered accepted ?_
  rintro ⟨y, read, _, _, _, evidence, _⟩
  have same := Option.some.inj (read.symm.trans found)
  subst y
  obtain ⟨_, got, verified, holds, _⟩ := evidence
  have sameVerification := Option.some.inj (verified.symm.trans approved)
  subst got
  exact missing (holds required agreed)

theorem staleBasisBreaksGrantProgress {rules : Rules} {r : Runner rules} {b : Boundary}
    {n id : Nat} {g : V3.Grant} {reservation : Admission.Reservation} {issue : Issue}
    (booked : (fleet (r.state n)).grants id = some reservation)
    (found : (world (r.state n)).dispatch.issues reservation.key.issue = some issue)
    (stale : reservation.basis ≠ issue.row.basis)
    (unanswered : (fleet (r.state n)).grantReplies id = none)
    (accepted : (fleet (r.state (n + 1))).grantReplies id = some (.committed g)) : ¬ GrantProgress r b := by
  intro progress
  obtain ⟨res, x, recorded, _, _, _, _, basis, _, current, _⟩ := progress.2.2.2 n id g unanswered accepted
  have same := Option.some.inj (recorded.symm.trans booked)
  subst res
  have row := Option.some.inj (current.1.symm.trans found)
  subst x
  exact stale basis

theorem overspentSlotBreaksGrantProgress {rules : Rules} {r : Runner rules} {b : Boundary}
    {n : Nat} (one : (fleet (r.state n)).engine.capacity = 1) {a c : Admission.Reservation}
    (distinct : a ≠ c) (left : a ∈ (fleet (r.state n)).occupied) (right : c ∈ (fleet (r.state n)).occupied) :
    ¬ GrantProgress r b := by
  intro progress
  have cap := progress.2.2.1 n
  rw [one] at cap
  cases shape : (fleet (r.state n)).occupied with
  | nil => rw [shape] at left; cases left
  | cons first rest =>
    cases rest with
    | nil =>
      rw [shape, List.mem_singleton] at left right
      exact distinct (left.trans right.symm)
    | cons later rest =>
      rw [shape] at cap
      simp only [List.length_cons] at cap
      omega

theorem unreservedTurnBreaksDirectWorking {rules : Rules} {r : Runner rules} {b : Boundary}
    {n : Nat} {w : EscalationKey × SessionId} (turn : FirstArchitectTurn r n w)
    (unreserved : ¬ (fleet (r.state n)).hasAdmittedSlot w.1) : ¬ DirectWorking r b := by
  intro progress
  exact unreserved (progress.2 n w.2 w.1 .architect turn.1 turn.2).2

theorem missedStartBreaksSessionRecovery {rules : Rules} {r : Runner rules} {b : Boundary} {n key}
    (missed : MissedOwedStart r b n key)
    (available : JointLaunchAvailability r b (.architect key))
    (noOpenWait : ∀ m ≥ n, ¬ (world (r.state m)).openPersonWait key) : ¬ SessionRecovery r b := by
  intro recovery
  obtain ⟨m, after, outcome⟩ := recovery.1.1 n key missed.1 available
  have frame := missed.2 m after
  rcases outcome with started | replaced | wait | paused | switched
  · exact frame.2.2.2.2 started
  · exact frame.2.1 replaced
  · exact noOpenWait m after wait
  · obtain ⟨episode, frozen⟩ := paused
    obtain ⟨last, ready⟩ := frame.1
    exact Fleet.Release.noConfusion (ready.symm.trans (frozen m (Nat.le_refl _)).1)
  · obtain ⟨x, y, found, now, changed⟩ := switched
    exact changed (frame.2.2.2.1 x y found now)

theorem absentParentEscalationBreaksSessionRecovery {rules : Rules} {r : Runner rules} {b : Boundary}
    {n : Nat} {key : ParentDutyKey} (due : ParentDue (r.state n) b key)
    (absent : ∀ m ≥ n, key.current (world (r.state m)) ∧ (fleet (r.state m)).engine.owed key = none) :
    ¬ SessionRecovery r b := by
  intro recovery
  obtain ⟨m, le, recorded | stale⟩ := recovery.2.2.2.1 n key due (absent n (Nat.le_refl _)).2
  · obtain ⟨duty, found⟩ := recorded
    rw [(absent (m + 1) (by omega)).2] at found
    cases found
  · exact stale (absent m le).1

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
  obtain ⟨settled, later, outcome, untilSettled⟩ :=
    recovers.2.2.1 send arrival id ticket written sent causal ready timely unsettled current
  have beforeSettlement : timeout < settled := by
    by_cases early : settled ≤ timeout
    · have impossible := kept settled later early
      exact (outcome.elim impossible.1 impossible.2).elim
    · exact Nat.lt_of_not_ge early
  exact (untilSettled timeout afterArrival beforeSettlement).1.1 expired

/-- A completed release owes the exact pending ticket until it is sent or lawfully cancelled. -/
theorem undrainedTicketBreaksReleaseProgress {rules : Rules} {r : Runner rules} {b : Boundary}
    {n episode id : Nat} {ticket : StartClock}
    (finished : Seen r n (.finishRelease episode))
    (resumed : (fleet (r.state (n + 1))).release = .ready episode)
    (pending : PendingStart (r.state (n + 1)) id ticket)
    (owed : ¬ StartNoLongerOwed r b (n + 1) id ticket.key)
    (available : JointLaunchAvailability r b (.send id ticket))
    (beforePause : ∃ k > n, (fleet (r.state k)).release ≠ .ready episode ∧
      ∀ m, n < m → m < k → ¬ StartSent r m id ticket.key ∧
        ¬ StartNoLongerOwed r b (m + 1) id ticket.key ∧ r.event m ≠ .drain (.cancelStart ticket.key.issue id)) :
    ¬ ReleaseProgress r b := by
  intro progress
  obtain ⟨k, later, paused, waited⟩ := beforePause
  have proof := (progress.2.2.1.2 n episode finished resumed).2.2 id ticket pending owed available
  have beforePauseAt (m : Nat)
      (inGap : ∀ j, n < j → j ≤ m → (fleet (r.state j)).release = .ready episode) : m < k := by
    by_cases early : m < k
    · exact early
    · exact (paused (inGap k later (by omega))).elim
  rcases proof with ⟨m, ⟨afterFinish, inGap⟩, sent⟩ |
    ⟨m, ⟨afterFinish, inGap⟩, _, invalidated, _⟩
  · exact (waited m afterFinish (beforePauseAt m inGap)).1 sent
  · obtain ⟨_, stillOwed, noCancel⟩ := waited m afterFinish (beforePauseAt m inGap)
    rcases invalidated with ⟨_, obsolete | changed⟩ | cancel
    · exact stillOwed (.inl obsolete)
    · exact stillOwed (.inr (.inl changed))
    · exact noCancel cancel

#print axioms unreadyCloseBreaksTerminalSafety
#print axioms undeliveredCloseBreaksR9C
#print axioms oldCheckBreaksR9C
#print axioms staleBasisBreaksGrantProgress
#print axioms overspentSlotBreaksGrantProgress
#print axioms unreservedTurnBreaksDirectWorking
#print axioms missedStartBreaksSessionRecovery
#print axioms absentParentEscalationBreaksSessionRecovery
#print axioms prematureTimeoutBreaksReadyService
#print axioms undrainedTicketBreaksReleaseProgress

end Engine.V7.Contracts.Proofs.R12a2
