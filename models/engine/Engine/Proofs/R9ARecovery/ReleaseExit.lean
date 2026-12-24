import Engine.Proofs.R9A.ReleaseService
import Engine.Proofs.R9A.LaunchFrame
import Engine.Proofs.R9A.StartOrigin
import Engine.Proofs.R9A.WorkerClaimFrame
import Engine.Proofs.R9ARecovery.WorkerOutcome

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- A release is not a terminal outcome for an already recorded worker
request. Its authoritative finish takes the fleet out of that paused episode. -/
theorem originalCannotStayPaused (r : Runner Original) (boot : Boots r)
    (temporal : Temporal r) (limits : Limits) (configuration : (r.state 0).native.limits = some limits)
    (n : Nat) (kept : RuleRunner.State → Prop) : ¬ PausedFrom r n kept := by
  rintro ⟨episode, paused⟩
  obtain ⟨m, after, finished⟩ := R9A.activeReleaseEventuallyFinishes r boot temporal limits configuration
    n episode (paused n (Nat.le_refl n)).1
  have reopened := (Ownership.releaseSafe r).1 m episode finished
  have still := (paused (m+1) (Nat.le_succ_of_le after)).1
  rw [reopened.2.2] at still
  cases still

#print axioms originalCannotStayPaused

/-- A pause cannot discharge either of the two exact worker launch stages.
Eliminate that alternative without changing the worker's availability
premise or treating a mode change as a completed action. -/
theorem availableWorkerReachesTicketOrClearance (r : Runner Original) (b : Boundary)
    (boot : Boots r) (temporal : Temporal r) (limits : Limits)
    (configuration : (r.state 0).native.limits = some limits) (progress : StartProgress r b)
    (n : Nat) (key : EscalationKey) (id : SessionId)
    (owed : WorkerOwed (r.state n) key id) (released : (fleet (r.state n)).startsOpen)
    (available : JointLaunchAvailability r b (.worker key id)) :
    ∃ m ≥ n, (∃ ticket, ticket.key = key ∧ ticket.role = .worker ∧ SubmittedStart r b m id ticket) ∨
      IssueReplaced r m key ∨ b.cancelledStart m id ∨
      ∃ x y, (world (r.state n)).dispatch.issues key.issue = some x ∧
        (world (r.state m)).dispatch.issues key.issue = some y ∧ x.modeEpoch ≠ y.modeEpoch := by
  obtain ⟨m, after, launched | replaced | cancelled | paused | fence⟩ :=
    progress.2.1 n key id owed released available
  · exact ⟨m, after, Or.inl launched⟩
  · exact ⟨m, after, Or.inr (Or.inl replaced)⟩
  · exact ⟨m, after, Or.inr (Or.inr (Or.inl cancelled))⟩
  · exact (originalCannotStayPaused r boot temporal limits configuration m (WorkerOwed · key id) paused).elim
  · exact ⟨m, after, Or.inr (Or.inr (Or.inr fence))⟩

theorem availableSubmittedTicketReachesSettlement (r : Runner Original) (b : Boundary)
    (boot : Boots r) (temporal : Temporal r) (limits : Limits)
    (configuration : (r.state 0).native.limits = some limits) (progress : StartProgress r b)
    (n id : Nat) (ticket : StartClock) (submitted : SubmittedStart r b n id ticket)
    (available : JointLaunchAvailability r b (.send id ticket)) :
    ∃ m > n, StartSettled r b m id ticket := by
  rcases (progress.2.2.1 n id ticket submitted available).2 with settled | ⟨m, _, paused⟩
  · exact settled
  · exact (originalCannotStayPaused r boot temporal limits configuration m (PendingStart · id ticket) paused).elim

#print axioms availableWorkerReachesTicketOrClearance
#print axioms availableSubmittedTicketReachesSettlement

/-- The send premise belongs to the exact worker that the request reserved.
A different request in the same run cannot provide the stored WorkerTurn. -/
theorem exactSubmittedWorkerReachesSettlement (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (temporal : Temporal r) (limits : Limits)
    (configuration : (r.state 0).native.limits = some limits)
    (progress : StartProgress r (project r input)) (origin launch issue : Nat)
    (req : V3.RequestKey) (work : V3.WorkRequest) (ticket : StartClock)
    (later : origin ≤ launch) (registered : (world (r.state origin)).dispatch.work issue req = some work)
    (scope : ticket.key = ⟨issue, req.runEpoch⟩) (role : ticket.role = .worker)
    (submitted : SubmittedStart r (project r input) launch work.worker ticket)
    (available : RecoveryActionLaunchAvailable r (project r input) origin issue (.worker req)) :
    (Seen r launch (.worker ⟨issue, req.runEpoch⟩ work.worker) ∧
      ∃ mode, (world (r.state (launch+1))).daemon.workerTickets work.worker =
        some ⟨⟨issue, req.runEpoch⟩, req, work, work.worker, mode⟩) ∧
    ∃ m > launch, StartSettled r (project r input) m work.worker ticket := by
  have seen : Seen r launch (.worker ⟨issue, req.runEpoch⟩ work.worker) := by
    rcases R9A.startWrittenHasLabel r launch work.worker ticket submitted.1 with architect | worker
    · have other := R9A.architectLabelWritesExactTicket r launch work.worker ticket.key architect
      have impossible := Option.some.inj (submitted.1.2.1.symm.trans other.2.1)
      have notWorker := congrArg StartClock.role impossible
      rw [role] at notWorker
      cases notWorker
    · simpa only [scope] using worker
  obtain ⟨row, request, actual, _, stored, _, sameWorker, turn⟩ :=
    workerAllocationWritesExactTurn r launch work.worker ⟨issue, req.runEpoch⟩ seen
  have claimed := R9A.committedWorkerClaimPersists r origin issue req work registered launch later
  have sameRequest := (R9A.acceptedWorkerClaimUnique r boot launch issue req work issue request actual
    claimed stored sameWorker.symm).2
  subst request
  have payload := Option.some.inj (claimed.symm.trans stored)
  subst actual
  refine ⟨⟨seen, row.modeEpoch, turn⟩, ?_⟩
  have sendAvailable := (available work registered).2 launch later ticket scope role seen ⟨row.modeEpoch, turn⟩ submitted
  exact availableSubmittedTicketReachesSettlement r (project r input) boot temporal limits configuration
    progress launch work.worker ticket submitted sendAvailable

#print axioms exactSubmittedWorkerReachesSettlement

end Engine.V7.Contracts.Proofs.R9ARecovery
