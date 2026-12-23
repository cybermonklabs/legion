import Engine.Proofs.R9A.StartProgressWorker
import Engine.Proofs.R9ARecovery.PreTicketWindow
import Engine.Proofs.R9ARecovery.ReleaseExit
import Engine.Proofs.R9ARecovery.StartDrainResult
import Engine.Proofs.R9ARecovery.WorkerCommit
import Engine.Proofs.R9ARecovery.WorkerPendingExit
import Engine.Proofs.R9ARecovery.WorkerSettlement

namespace Engine.V7.Contracts.Proofs.R9ARecovery

open Engine.V6 TimedFleet

private theorem workerCancellationDisposition (r : Runner Original) (input : InputTrace) (origin n issue : Nat)
    (request : V3.RequestKey) (work : V3.WorkRequest)
    (stored : (world (r.state origin)).dispatch.work issue request = some work)
    (cancel : (project r input).cancelledStart n work.worker) :
    DispositionAt r (project r input) origin n issue (.worker request) .cancelled :=
  Or.inl ⟨request, work, rfl, stored, cancel⟩

private theorem workerWithoutFence (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (n issue epoch : Nat) (request : V3.RequestKey)
    (work : V3.WorkRequest) (known : (world (r.state (n+1))).dispatch.work issue request = some work)
    (owed : WorkerOwed (r.state (n+1)) ⟨issue, request.runEpoch⟩ work.worker)
    (fresh : (timed (r.state (n+1))).starts work.worker = none)
    (active : ∀ m ≥ n+1, ActiveStampWindow (r.state m) issue epoch .a2)
    (available : RecoveryActionLaunchAvailable r (project r input) (n+1) issue (.worker request)) :
    ∃ m ≥ n, ∃ result, DispositionAt r (project r input) (n+1) m issue (.worker request) result := by
  let key : EscalationKey := ⟨issue, request.runEpoch⟩
  have fixedEpoch (m : Nat) (later : n+1 ≤ m) (row : Issue)
      (found : (world (r.state m)).dispatch.issues issue = some row) : row.modeEpoch = epoch := by
    obtain ⟨_, _, x, shown, stamp, _⟩ := active m later
    exact (Option.some.inj (shown.symm.trans found)) ▸ stamp
  obtain ⟨m, after, submitted | replaced | cancelled | paused | changed⟩ :=
    R9A.workerOwedProgressOrPause r input boot temporal configured (n+1) key work.worker owed (available work known).1
  · obtain ⟨ticket, scope, _, launched⟩ := submitted
    obtain ⟨cut, past, finished | ⟨_, _, _, invalid⟩⟩ := issuedWorkerRecordsOutcomeOrExactInvalidation
      r input boot causal temporal limits configured (n+1) m issue request work ticket known fresh launched available
    · exact ⟨cut, by omega, finished⟩
    · rw [scope] at invalid
      rcases workerInvalidationHasDispositionOrModeChanged r (project r input) (n+1) cut issue work.worker
        request work (by omega) owed.1 known rfl invalid with done | ⟨row, visible, differs⟩
      · exact ⟨cut, by omega, done⟩
      · obtain ⟨source, stored, _, stamp, _⟩ := R9A.nativeStartStampWasWritten r input configured m work.worker ticket launched.1
        have launchEpoch := fixedEpoch m after source (by simpa only [scope] using stored)
        exact (differs ((fixedEpoch cut (by omega) row visible).trans (stamp.trans launchEpoch).symm)).elim
  · exact ⟨m, by omega, .obsolete, key, rfl, replaced⟩
  · exact ⟨m, by omega, .cancelled, workerCancellationDisposition r input (n+1) m issue request work known cancelled⟩
  · exact (originalCannotStayPaused r boot temporal limits configured m _ paused).elim
  · obtain ⟨before, afterRow, stored, shown, different⟩ := changed
    exact (different ((fixedEpoch (n+1) (Nat.le_refl _) before stored).trans (fixedEpoch m after afterRow shown).symm)).elim

private theorem issuedWorkerBeforeFenceRecordsOutcome (r : Runner Original) (input : InputTrace)
    (boot : Boots r) (causal : CausalInputs r input) (limits : Limits) (configured : (r.state 0).native.limits = some limits)
    (n fence install issue epoch : Nat) (request : V3.RequestKey) (work : V3.WorkRequest) (ticket : StartClock)
    (target : OpaqueModeDrain.Mode) (abort : Bool) (_later : n+1 ≤ fence) (afterFence : fence+1 ≤ install)
    (claim : (world (r.state (n+1))).dispatch.work issue request = some work)
    (fresh : (timed (r.state (n+1))).starts work.worker = none)
    (present : (timed (r.state fence)).starts work.worker = some ticket)
    (fenced : StartsExactFence r fence issue epoch .a2 target)
    (active : ∀ m, n+1 ≤ m → m ≤ fence → ActiveStampWindow (r.state m) issue epoch .a2)
    (concluded : CutoverConclusion r install issue (epoch+1) .a2 target abort)
    (first : ∀ m, fence+1 ≤ m → m < install → ¬ Outbox.DrainExitLabel (r.state m) (r.event m) issue)
    (survives : ∀ m ≥ n+1, (timed (r.state m)).current ⟨issue, request.runEpoch⟩) :
    ∃ m ≥ n, ∃ result, DispositionAt r (project r input) (n+1) m issue (.worker request) result := by
  let key : EscalationKey := ⟨issue, request.runEpoch⟩
  let id := work.worker
  by_cases cancelled : ∃ m ≥ n+1, (project r input).cancelledStart m id
  · obtain ⟨m, after, observed⟩ := cancelled
    exact ⟨m, by omega, .cancelled, workerCancellationDisposition r input (n+1) m issue request work claim observed⟩
  obtain ⟨launch, after, beforeFence, scope, role, _, submitted, row, turn, known⟩ :=
    claimedWorkerTicketHasExactAllocation r input boot limits configured (n+1) fence issue request work ticket claim fresh present
  obtain ⟨actual, seen, _, projected, saved⟩ := R9A.nativeStartStampWasWritten r input configured launch id ticket submitted.1
  have exactRow : actual = row := Option.some.inj ((by simpa only [scope] using seen :
    (world (r.state launch)).dispatch.issues issue = some actual).symm.trans known)
  subst actual
  obtain ⟨_, _, activeRow, shown, stamp, _⟩ := active launch after (by omega)
  have same := Option.some.inj (shown.symm.trans known)
  subst activeRow
  let stamp : OpaqueModeDrain.Effect := ⟨id, .start, .a2, epoch⟩
  have freshStart := R9A.writtenIsPendingUnsent r boot launch id ticket submitted.1
  have openStart := R9A.unsentHasOpenStampAtCut r input boot configured launch id ticket submitted.1
    (launch+1) (by omega) (by
      intro j lower upper
      have same : j = launch+1 := by omega
      exact same.symm ▸ freshStart)
  have writeStamp : ((r.state (launch+1)).native.drain.rows issue).effects (.start, id) = some stamp := by
    simpa only [scope, ‹row.modeEpoch = epoch›] using saved
  have blank : ((r.state (launch+1)).native.drain.rows issue).dispositions (.start, id) = none := by
    simpa only [scope] using openStart.1.2.2.1
  obtain ⟨write, result, atWrite, _, recorded, _⟩ := firstFenceConclusionSettlesExactAddress r boot limits configured
    (launch+1) fence install key stamp target abort (by omega) afterFence writeStamp blank
    (by intro gen impossible; cases impossible) (by
      intro m after _ label
      exact cancelled ⟨m, by omega, issue, label⟩)
    (fun j lower upper => active j (by omega) upper) fenced concluded first (fun j lower => survives j (by omega))
  rcases startDrainResultClearsExactPending r write key stamp ticket scope rfl result recorded with cancel | gone
  · exact (cancelled ⟨write, by omega, cancel⟩).elim
  · obtain ⟨cut, afterLaunch, _, settled⟩ := firstPendingExitRecordsWorkerOutcome r input boot causal limits configured
      (n+1) launch write issue request work ticket claim (survives (n+1) (Nat.le_refl _)) after atWrite
      scope role row.modeEpoch submitted.1 turn gone
    exact ⟨cut, by omega, settled⟩

/-- An exact accepted worker intent follows its reserved attempt, not
another work row or a mode-only invalidation. -/
theorem workerIntentRecordsOutcome (r : Runner Original) (input : InputTrace) (boot : Boots r)
    (causal : CausalInputs r input) (temporal : Temporal r) (limits : Limits)
    (configured : (r.state 0).native.limits = some limits) (covers : AdmittedFenceCoverage r)
    (n issue : Nat) (request : V3.RequestKey) (intent : (project r input).actionIntent n issue (.worker request))
    (available : RecoveryActionLaunchAvailable r (project r input) (n+1) issue (.worker request)) :
    ∃ m ≥ n, ∃ result, DispositionAt r (project r input) (n+1) m issue (.worker request) result := by
  obtain ⟨source, sameKey, _, claim, captured, unclaimed, start, fresh, owed⟩ :=
    workerIntentOpensExactOwedRun r input boot limits configured n issue request intent
  let key : EscalationKey := ⟨issue, request.runEpoch⟩
  by_cases replaced : ∃ m ≥ n+1, IssueReplaced r m key
  · obtain ⟨m, later, actual⟩ := replaced
    exact ⟨m, by omega, .obsolete, key, rfl, actual⟩
  have survives := noLateReplacementKeepsSourceRun r (n+1) (n+1) key owed.1 (fun m later actual => replaced ⟨m, later, actual⟩)
  rcases activeWindowPersistsOrFirstFence r limits configured (n+1) issue source.decision.modeEpoch .a2 start with
    stays | ⟨fence, later, target, fenced, active⟩
  · exact workerWithoutFence r input boot causal temporal limits configured n issue source.decision.modeEpoch request
      source.decision.work claim owed fresh stays available
  · obtain ⟨install, afterFence, ⟨abort, concluded⟩, first⟩ := coveredAdmittedFenceReachesExactConclusion r boot temporal.2.1
      limits configured covers fence source.decision.modeEpoch key .a2 target (active fence later (Nat.le_refl _)) fenced (by
        intro j since
        have after := Nat.le_trans later since
        exact ⟨survives j after, survivingRunRetainsAdmittedSlot r boot (n+1) j key after owed.2.1 (fun m past _ => survives m past)⟩)
    cases present : (timed (r.state fence)).starts source.decision.work.worker with
    | none =>
      obtain ⟨write, after, disposition⟩ := firstFenceSettlesUnallocatedWorker r input boot limits configured n fence install
        issue request source target abort later afterFence sameKey unclaimed claim captured (active fence later (Nat.le_refl _)) fenced
        (by simpa only [sameKey] using survives fence later) present concluded first
      exact ⟨write, by omega, .cancelled, disposition⟩
    | some ticket =>
      exact issuedWorkerBeforeFenceRecordsOutcome r input boot causal limits configured n fence install issue
        source.decision.modeEpoch request source.decision.work ticket target abort later afterFence claim fresh present fenced active
        concluded first survives

#print axioms workerIntentRecordsOutcome

end Engine.V7.Contracts.Proofs.R9ARecovery
