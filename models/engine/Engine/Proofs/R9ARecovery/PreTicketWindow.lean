import Engine.Proofs.R9BSilent.WorkerCutHistory
import Engine.Proofs.R9ARecovery.FenceSettlement
import Engine.Proofs.R9ARecovery.FrozenWorkerHistory
import Engine.Proofs.R9ARecovery.WorkerTicketHistory

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

/-- A recorded cancellation speaks for the reservation committed by this
request, not for another request with the same issue or report number. Its
handler cannot predate the worker's first exclusive claim. -/
theorem recordedWorkerCancellationDisposesClaim (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (limits : Limits) (configured : (r.state 0).native.limits = some limits) (n observed issue : Nat)
    (request : V3.RequestKey) (work : V3.WorkRequest) (record : NativeDrain.WorkerCancellation)
    (unclaimed : (world (r.state n)).workerIdUnclaimed work.worker)
    (claimed : (world (r.state (n+1))).dispatch.work issue request = some work)
    (saved : (r.state observed).native.drain.workerCancellations work.worker = some record) :
    ∃ write ≥ n+1, write < observed ∧ DispositionAt r (project r input) (n+1) write issue (.worker request) .cancelled := by
  obtain ⟨write, earlier, label, _, allowed⟩ := workerCancellationHasActualWriter r boot configured observed work.worker record saved
  obtain ⟨_, _, _, attempt, _, _, _, _, _, _, claim, _⟩ := allowed
  have later : n+1 ≤ write := Classical.byContradiction fun tooEarly => by
    have atBirth := R9A.committedWorkerClaimPersists r write record.source.decision.key.issue
      record.source.decision.request record.source.decision.work claim n (by omega)
    exact unclaimed _ _ _ atBirth attempt
  have original := R9A.committedWorkerClaimPersists r (n+1) issue request work claimed write later
  obtain ⟨sameIssue, sameRequest⟩ := R9A.acceptedWorkerClaimUnique r boot write
    record.source.decision.key.issue record.source.decision.request record.source.decision.work issue request work claim original attempt
  have exactWork : record.source.decision.work = work := by
    rw [sameIssue, sameRequest] at claim
    exact Option.some.inj (claim.symm.trans original)
  exact ⟨write, later, earlier, preTicketCancellationDisposesExactWorker r input (n+1) write issue request record.source
    record.successor later sameRequest (by simpa only [exactWork] using claimed)
    (by simpa only [sameIssue, attempt] using label) ((r.configurationIsImmutable write).trans configured)⟩

private theorem nativeFreezeCuts {s t : NativeDrain.State} {f g : TimedFleet.State} {p issue target epoch}
    (move : NativeDrain.Step s f p (.fence issue target) t g) (before : (s.ledger f issue).epoch = epoch) :
    t.workerCuts = (s.freezeWorkers f issue (epoch+1)).workerCuts := by
  cases move
  expose_names
  have same : x.modeEpoch = epoch := epoch_1.symm.trans before
  rw [← same]
  rfl

private theorem attachedFreezeCuts {s t : RuleRunner.State} {p target issue epoch limits}
    (move : RuleRunner.Step Original s p (.mode (.fence target)) t)
    (configured : s.native.limits = some limits) (bound : s.modeIssue = some issue)
    (before : (s.native.drain.ledger s.fleet issue).epoch = epoch) :
    t.native.drain.workerCuts = (s.native.drain.freezeWorkers s.fleet issue (epoch+1)).workerCuts := by
  have priorEpoch := (move.attachedControlAgreesAtPhaseEdge configured bound rfl).2.1.symm.trans before
  cases move
  expose_names
  have same : issue = issue_1 := Option.some.inj (bound.symm.trans bound_1)
  subst issue_1
  cases move
  simp only [RuleRunner.NativeState.afterAttachedMode, configured, NativeDrain.State.followAttached,
    NativeDrain.mirrorsControl, NativeDrain.State.switchAttachedGrants, OpaqueModeDrain.State.fence, priorEpoch]
  rfl

private theorem fenceWritesExactWorkerCut (r : Runner Original) (n issue epoch : Nat) (old target : OpaqueModeDrain.Mode)
    {limits : Limits} (configured : (r.state n).native.limits = some limits)
    (before : ActiveStampWindow (r.state n) issue epoch old) (fenced : StartsExactFence r n issue epoch old target) :
    (r.state (n+1)).native.drain.workerCuts = ((r.state n).native.drain.freezeWorkers (timed (r.state n)) issue (epoch+1)).workerCuts := by
  have policy : r.policy n = Original := by simp [Runner.policy]
  rcases fenced.1 with native | ⟨bound, attached⟩
  · exact nativeFreezeCuts (r.nativeStepAt n _ native (by intro _ impossible; cases impossible)).drainEffect before.2.1
  · have move := r.nativeStepAt n _ attached (by intro _ impossible; cases impossible)
    rw [policy] at move
    exact attachedFreezeCuts move configured bound before.2.1

private theorem freezeIncludesPendingReservation (d : NativeDrain.State) (f : TimedFleet.State) (issue epoch : Nat)
    (worker : NativeDrain.CommittedWorker) (source : worker ∈ d.committedWorkers)
    (scope : worker.decision.key.issue = issue) (sameEpoch : worker.decision.modeEpoch = epoch)
    (current : f.current worker.decision.key) (unissued : f.starts worker.decision.work.worker = none)
    (vacant : (NativeDrain.world f).daemon.attempts worker.decision.work.worker = none)
    (undisposed : d.workerCancellations worker.decision.work.worker = none) :
    worker ∈ ((d.freezeWorkers f issue (epoch+1)).workerCuts (issue, epoch+1)).getD [] := by
  obtain ⟨row, read, sameKey, _⟩ := current
  have found : (NativeDrain.world f).dispatch.issues issue = some row := scope ▸ read
  have named : row.key issue = worker.decision.key := by simpa only [scope] using sameKey.symm
  let pool := d.committedWorkers.filter fun w =>
    let decision := w.decision
    decide (decision.key.issue = issue ∧ decision.modeEpoch + 1 = epoch+1) &&
    ((NativeDrain.world f).dispatch.issues issue).any (fun x => decide (x.key issue = decision.key)) &&
    (f.starts decision.work.worker).isNone && ((NativeDrain.world f).daemon.attempts decision.work.worker).isNone &&
    (d.workerCancellations decision.work.worker).isNone
  have picked : worker ∈ pool := by
    apply List.mem_filter.mpr
    exact ⟨source, by simp [scope, sameEpoch, found, named, unissued, vacant, undisposed]⟩
  change worker ∈ ((if pool.isEmpty then d.workerCuts else put d.workerCuts (issue, epoch+1) (some pool)) (issue, epoch+1)).getD []
  cases splitPool : pool with
  | nil => rw [splitPool] at picked; cases picked
  | cons first tail => simpa [splitPool, put] using picked

/-- When the first fence finds this exact worker still reserved without
an attempt, it freezes that worker. The actual first conclusion therefore
requires its own authoritative cancellation row. -/
theorem firstFenceSettlesUnallocatedWorker (r : Runner Original) (input : InputTrace) (boot : Boots r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n fence install issue : Nat)
    (request : V3.RequestKey) (source : NativeDrain.CommittedWorker) (target : OpaqueModeDrain.Mode) (abort : Bool)
    (later : n+1 ≤ fence) (afterFence : fence+1 ≤ install)
    (key : source.decision.key = ⟨issue, request.runEpoch⟩)
    (unclaimed : (world (r.state n)).workerIdUnclaimed source.decision.work.worker)
    (claimed : (world (r.state (n+1))).dispatch.work issue request = some source.decision.work)
    (captured : source ∈ (r.state (n+1)).native.drain.committedWorkers)
    (before : ActiveStampWindow (r.state fence) issue source.decision.modeEpoch .a2)
    (fenced : StartsExactFence r fence issue source.decision.modeEpoch .a2 target)
    (current : (timed (r.state fence)).current source.decision.key)
    (unissued : (timed (r.state fence)).starts source.decision.work.worker = none)
    (concluded : CutoverConclusion r install issue (source.decision.modeEpoch+1) .a2 target abort)
    (first : ∀ j, fence+1 ≤ j → j < install → ¬ Outbox.DrainExitLabel (r.state j) (r.event j) issue) :
    ∃ write ≥ n+1, DispositionAt r (project r input) (n+1) write issue (.worker request) .cancelled := by
  let id := source.decision.work.worker
  let epoch := source.decision.modeEpoch
  obtain ⟨scope, _, _, _, _⟩ : source.decision.key.issue = issue ∧ True ∧ True ∧ True ∧ True :=
    ⟨congrArg EscalationKey.issue key, trivial, trivial, trivial, trivial⟩
  cases already : (r.state fence).native.drain.workerCancellations id with
  | some record =>
    obtain ⟨write, past, _, result⟩ := recordedWorkerCancellationDisposesClaim r input boot limits configured
      n fence issue request source.decision.work record unclaimed claimed already
    exact ⟨write, past, result⟩
  | none =>
    have vacant : (world (r.state fence)).daemon.attempts id = none := by
      cases allocated : (world (r.state fence)).daemon.attempts id with
      | none => rfl
      | some attempt =>
        obtain ⟨ticket, found, _⟩ := R9A.attemptTicketMatches r boot fence id attempt allocated
        rw [unissued] at found
        cases found
    have kept := committedWorkerSourcePersists r configured (n+1) fence later source captured
    have frozen := freezeIncludesPendingReservation (r.state fence).native.drain (timed (r.state fence)) issue epoch source
      kept scope rfl current unissued vacant already
    have cut := fenceWritesExactWorkerCut r fence issue epoch .a2 target ((r.configurationIsImmutable fence).trans configured) before fenced
    have retained := R9BSilent.workerCutStaysAtSameEpoch r limits (fun j => (r.configurationIsImmutable j).trans configured)
      (fence+1) install issue (epoch+1) afterFence (by
        intro j after earlier
        exact drainingRowKeepsFenceBeforeExit r limits configured (fence+1) j issue (epoch+1) .a2 target after
          fenced.2.2.2 fenced.2.1 fenced.2.2.1 (fun k later prior => first k later (by omega)))
    have member : source ∈ ((r.state install).native.drain.workerCuts (issue, epoch+1)).getD [] := by
      rw [retained, cut]
      exact frozen
    obtain ⟨_, _, _, actualEpoch, coverage, _⟩ := concluded
    have hasCancellation := coverage.2.2 source (by simpa only [actualEpoch] using member)
    obtain ⟨successor, record⟩ := hasCancellation
    obtain ⟨write, past, _, result⟩ := recordedWorkerCancellationDisposesClaim r input boot limits configured
      n install issue request source.decision.work ⟨source, _, successor⟩ unclaimed claimed record
    exact ⟨write, past, result⟩

#print axioms recordedWorkerCancellationDisposesClaim
#print axioms firstFenceSettlesUnallocatedWorker

end Engine.V7.Contracts.Proofs.R9ARecovery
