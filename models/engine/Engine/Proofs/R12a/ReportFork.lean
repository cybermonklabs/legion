import Engine.Proofs.R12a.WorkerLaunch
import Engine.Proofs.FairContinuation.All
import Engine.Proofs.R12a.SenderReceipt
import Engine.Proofs.R12a.StopContinuation
import Engine.Proofs.R12a.StopClock
import Engine.Proofs.R12a.FiniteInputs

namespace Engine.V7.Contracts.Proofs.R12a.ReportFork

open Engine.V6 TimedFleet

def key : EscalationKey := ⟨0, 0⟩
def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def request : V3.RequestKey := ⟨0, 0⟩
private def work : V3.WorkRequest := ⟨0, 4⟩
private def processed (merge : OpaqueMerge.State) : RuleRunner.State := workerTapeState merge 13

private def capture (s : RuleRunner.State) (act : Fleet.Action) (f : Fleet.State) : RuleRunner.State :=
  let t := s.fleet.afterBase act f
  { s with fleet := t, native := s.native.captureFleet s.fleet (.base act) t }

private def workerClock : StartClock := ⟨key, .worker, 1⟩
private def pendingWorker : Attempt := ⟨key, .worker, .pending⟩

private def sample (s : RuleRunner.State) (e : TimedFleet.Event) (f : TimedFleet.State) : RuleRunner.State :=
  { s with fleet := f, native := s.native.captureFleet s.fleet e f }

private def workerPending (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := processed merge
  let f := fleet s
  let w := world s
  sample s (.worker key 4) { s.fleet with
    fleet := { f with engine := { f.engine with world := { w with daemon := { w.daemon with
      attempts := put w.daemon.attempts 4 (some pendingWorker)
      workerTickets := put w.daemon.workerTickets 4 (some ⟨key, request, work, 4, row.modeEpoch⟩) } } } }
    starts := put s.fleet.starts 4 (some workerClock) }

private def workerSent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerPending merge
  let f := fleet s
  let w := world s
  sample s (.send 4) { s.fleet with
    fleet := { f with engine := { f.engine with world := { w with daemon := { w.daemon with
      runtimeOutbox := put w.daemon.runtimeOutbox 4 (some key) } } } }
    sent := put s.fleet.sent 4 (some ()) }

private theorem workerIntentStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (processed merge) .daemon (.fleet (.worker key 4)) (workerPending merge) := by
  let s := processed merge
  let t := workerPending merge
  have slot : (fleet s).hasAdmittedSlot key := ⟨_, List.mem_cons_self .., rfl, Or.inr ⟨_, rfl⟩⟩
  have worker : TimedFleet.Step s.fleet .daemon (.worker key 4) t.fleet :=
    .worker _ _ _ _ (.engine _ _ _ _ (.workerIntent _ key 4 row request work rfl rfl (Or.inl rfl)
      (List.mem_cons_self ..) (configuredFirstWorkCommit merge).2 rfl rfl rfl) trivial ⟨⟨0, rfl⟩, slot⟩) rfl rfl
  have guard : Original.permitsDrainFleet s (.worker key 4) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.worker key 4) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      have authorized : (decide (4 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
          (t.fleet.starts id).any (fun ticket => decide (ticket.key = key))) = true := by
        change (if (decide (4 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
          (t.fleet.starts id).any (fun ticket => decide (ticket.key = key))) then _ else none) = some effect at queued
        split at queued
        · assumption
        · cases queued
      have numbered : 4 = id := by
        by_cases same : 4 = id
        · exact same
        · simp [same] at authorized
      have issue : 0 = i := by
        by_cases same : 0 = i
        · exact same
        · simp [same] at authorized
      subst id; subst i
      cases Option.some.inj queued
      exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native worker) (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, RuleRunner.Rules.permitsEpochZero _ _ _ rfl,
      Or.inl ⟨row, rfl, rfl, rfl, rfl, rfl⟩, Or.inl (workerTapeNativeAuthorization merge)⟩ guard

private theorem workerSendStep (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workerPending merge) .daemon (.fleet (.send 4)) (workerSent merge) := by
  let s := workerPending merge
  let t := workerSent merge
  have worker : TimedFleet.Step s.fleet .daemon (.send 4) t.fleet :=
    .send _ _ workerClock _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 4 pendingWorker row rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  have guard : Original.permitsDrainFleet s (.send 4) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.send 4) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      by_cases atId : id = 4
      · subst id
        by_cases atIssue : i = 0
        · subst i
          cases Option.some.inj queued
          exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
        · have prior : (NativeDrain.world s.fleet).daemon.attempts 4 = some pendingWorker := rfl
          cases saved : (s.native.drain.rows i).effects (.start, 4) with
          | none => simp [NativeDrain.captureQueue, prior, saved] at queued
          | some intent => simp [NativeDrain.captureQueue, prior, saved, pendingWorker, key, Ne.symm atIssue] at queued
      · simp [NativeDrain.captureQueue, atId] at queued
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have atId : id = 4 := by
        by_cases same : id = 4
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some key = some key) = true at taken
        exact (of_decide_eq_true taken).1.symm
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      cases Option.some.inj found
      exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  have native : Original.permitsNativeFleet s (.send 4) t.fleet := by
    refine ⟨trivial, trivial, fun attempt found => ?_⟩
    cases Option.some.inj found
    exact ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, RuleRunner.Rules.permitsEpochZero _ _ _ rfl⟩
  exact .fleet s (.native worker) (by intro _ impossible; cases impossible) rfl
    (RuleRunner.originalPermitsFleetEvent rfl s (.send 4)) (Or.inl rfl) native guard

theorem configuredFirstWorkerSend (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (processed merge) .daemon (.fleet (.worker key 4)) (workerPending merge) ∧
      RuleRunner.Step Original (workerPending merge) .daemon (.fleet (.send 4)) (workerSent merge) ∧
      (timed (workerSent merge)).sent 4 = some () ∧ (world (workerSent merge)).daemon.runtimeOutbox 4 = some key :=
  ⟨workerIntentStep merge, workerSendStep merge, rfl, rfl⟩

#print axioms configuredFirstWorkerSend

private def bufferedWorker (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerSent merge
  { s with native := s.native.ingest s.fleet.now (.ready 4) }

private def workerReadyWorld (s : RuleRunner.State) : World :=
  let w := world s
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 4 (some { pendingWorker with phase := .running })
    workerOutbox := w.daemon.emitWorkerTurn 4 .worker } }

private def runningWorker (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := bufferedWorker merge
  let f := NativeTiming.acceptReady s.fleet 4 workerClock (workerReadyWorld s)
  { s with fleet := f, native := { s.native.captureFleet s.fleet (.connected 4) f with pendingInput := none } }

theorem configuredFirstWorkerReady (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workerSent merge) .daemon (.ingress (.ready 4)) (bufferedWorker merge) ∧
      RuleRunner.Step Original (bufferedWorker merge) .daemon (.acceptReady 4) (runningWorker merge) ∧
      (world (runningWorker merge)).daemon.attempts 4 = some ⟨key, .worker, .running⟩ := by
  let s := bufferedWorker merge
  let t := runningWorker merge
  have runtime : Move (world s) .daemon (.receiveRunning 4) (workerReadyWorld s) :=
    .receiveRunning _ 4 pendingWorker row rfl rfl rfl rfl rfl
  have drain : Original.permitsDrainFleet s (.connected 4) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.connected 4) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have atId : id = 4 := by
        by_cases same : id = 4
        · exact same
        · simp [NativeDrain.captureCommit, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some ({ pendingWorker with phase := .running }) =
          some ({ pendingWorker with phase := .running })) = true at taken
        exact (of_decide_eq_true taken).1.symm
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect queued
      cases Option.some.inj queued
      exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
  refine ⟨.ingress _ _ rfl, ?_, rfl⟩
  exact .acceptReady s 4 workerClock (workerReadyWorld s) rfl ⟨rfl, rfl, rfl⟩ rfl
    ⟨Or.inl ⟨row, rfl, rfl, Or.inl rfl⟩, Or.inr (RuleRunner.Rules.permitsEpochZero _ _ _ rfl)⟩
    (by change 0 < 1; decide) runtime (by intro _ missing; cases missing) drain

def workerReport : AuthoredReport := ⟨key, 4, 7, .workReady, 0, request, 1⟩

private def reportAuthored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := runningWorker merge
  let f := fleet s
  let w := world s
  capture s (.engine (.engine (.reportAuthored 0))) { f with engine := { f.engine with world := { w with
    agents := { w.agents with reports := put w.agents.reports 0 (some workerReport) } } } }

private def reportQueued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reportAuthored merge
  let f := fleet s
  capture s (.work (.enqueue 8 (.deliver 0))) (f.applyWork
    { f.work with requests := put f.work.requests 8 (some (.deliver 0)) })

def workerReportFork (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := reportQueued merge
  let f := fleet s
  let w := world s
  capture s (.engine (.engine (.attemptEnded 4))) { f with engine := { f.engine with world := { w with
    daemon := { w.daemon with attempts := put w.daemon.attempts 4 (some ⟨key, .worker, .ended⟩) } } } }

private theorem workerReportAuthored (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (runningWorker merge) .agent (.fleet (.base (.engine (.engine (.reportAuthored 0)))))
      (reportAuthored merge) := by
  let s := runningWorker merge
  let t := reportAuthored merge
  let action : Fleet.Action := .engine (.engine (.reportAuthored 0))
  have step : Fleet.Step s.fleet.fleet .agent action t.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ (.authorReport _ 0 workerReport ⟨_, rfl, rfl, rfl⟩ row
      rfl rfl rfl rfl rfl) rfl) trivial trivial
  have drain : Original.permitsDrainFleet s (.base action) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base action) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro i ⟨kind, id⟩ effect queued
      cases kind <;> try cases queued
      have guard : (decide (0 = id ∧ (world s).agents.reports id = none) &&
          ((world t).agents.reports id).any (fun report => decide (report.key.issue = i))) = true := by
        change (if (decide (0 = id ∧ (world s).agents.reports id = none) &&
          ((world t).agents.reports id).any (fun report => decide (report.key.issue = i))) then _ else none) =
          some effect at queued
        split at queued
        · assumption
        · cases queued
      have idIsZero : 0 = id := by
        by_cases same : 0 = id
        · exact same
        · simp [same] at guard
      subst id
      have issueIsZero : i = 0 := by
        change decide (0 = i) = true at guard
        exact (of_decide_eq_true guard).symm
      subst i
      cases Option.some.inj queued
      exact ⟨rfl, rfl, row, rfl, ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩⟩
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ step trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem workerReportEnqueued (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (reportAuthored merge) .daemon
      (.fleet (.base (.work (.enqueue 8 (.deliver 0))))) (reportQueued merge) := by
  let s := reportAuthored merge
  let t := reportQueued merge
  let action : Fleet.Action := .work (.enqueue 8 (.deliver 0))
  have ready : (EngineDuty.deliverReport 0).ready (world s) :=
    ⟨workerReport, row, rfl, rfl, rfl, rfl, rfl, ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩⟩
  have step : Fleet.Step s.fleet.fleet .daemon action t.fleet.fleet :=
    .work _ _ _ _ (.enqueue _ 8 (.deliver 0) ready rfl) trivial
  have drain : Original.permitsDrainFleet s (.base action) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base action) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  exact .fleet s (.native (.base _ _ _ _ step trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

theorem configuredLateReportCut (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (runningWorker merge) .agent (.fleet (.base (.engine (.engine (.reportAuthored 0)))))
      (reportAuthored merge) ∧
    RuleRunner.Step Original (reportAuthored merge) .daemon (.fleet (.base (.work (.enqueue 8 (.deliver 0)))))
      (reportQueued merge) ∧
    RuleRunner.Step Original (reportQueued merge) .daemon (.fleet (.base (.engine (.engine (.attemptEnded 4)))))
      (workerReportFork merge) ∧
    (world (workerReportFork merge)).agents.reports 0 = some workerReport ∧
    (world (workerReportFork merge)).daemon.attempts 4 = some ⟨key, .worker, .ended⟩ := by
  let s := reportQueued merge
  let t := workerReportFork merge
  let action : Fleet.Action := .engine (.engine (.attemptEnded 4))
  let live : Attempt := ⟨key, .worker, .running⟩
  have step : Fleet.Step s.fleet.fleet .daemon action t.fleet.fleet :=
    .engine _ _ _ _ (.engine _ _ _ _ (.endAttempt _ 4 live rfl (by intro impossible; cases impossible)) rfl)
      trivial trivial
  have drain : Original.permitsDrainFleet s (.base action) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base action) t.fleet .original
    refine ⟨fun _ x found => ⟨x, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  refine ⟨workerReportAuthored merge, workerReportEnqueued merge, ?_, rfl, rfl⟩
  exact .fleet s (.native (.base _ _ _ _ step trivial ⟨live, rfl, rfl⟩))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

#print axioms configuredLateReportCut

private def reportAnswer : Fleet.Action := .work (.answer 8)

private def reportRefused (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerReportFork merge
  let f := fleet s
  capture s reportAnswer (f.applyWork { f.work with replies := put f.work.replies 8 (some .preconditionFailed) })

private def reportAcceptedWithoutApproval (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := workerReportFork merge
  let f := fleet s
  let w := world s
  let received := { w with dispatch := { w.dispatch with
    recordedReports := put w.dispatch.recordedReports 0 (some workerReport)
    obligations := put w.dispatch.obligations workerReport.obligation (some ⟨key, 0, 1⟩) } }
  capture s reportAnswer (f.applyWork { f.work with
    engine := { f.engine with world := received }
    replies := put f.work.replies 8 (some .committed) })

private theorem rejectLateReport (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (workerReportFork merge) .dispatch (.fleet (.base reportAnswer))
      (reportRefused merge) := by
  let s := workerReportFork merge
  let t := reportRefused merge
  have notReady : ¬ (EngineDuty.deliverReport 0).ready (world s) := by
    rintro ⟨r, x, found, hx, _, _, _, _, _, _, _, allowed⟩
    have named : workerReport = r := Option.some.inj found
    subst r
    rcases allowed with running | approved
    · cases running
    · cases approved
  have notCommitted : ¬ (EngineDuty.deliverReport 0).completed (world s) := by
    rintro ⟨_, _, absent, _⟩
    cases absent
  have step : Fleet.Step s.fleet.fleet .dispatch reportAnswer t.fleet.fleet :=
    .work _ _ _ _ (.refuse _ 8 (.deliver 0) rfl rfl notReady notCommitted) trivial
  have drain : Original.permitsDrainFleet s (.base reportAnswer) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base reportAnswer) t.fleet .original
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ impossible
      cases kind <;> try cases impossible
      have absent : (NativeDrain.world t.fleet).dispatch.recordedReports id = none := rfl
      simp [NativeDrain.captureCommit, reportAnswer, absent] at impossible
  exact .fleet s (.native (.base _ _ _ _ step trivial trivial))
    (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

private theorem acceptUnauthorizedReport (merge : OpaqueMerge.State) :
    RuleRunner.Step { fleet := .acceptsUnapprovedLateReport } (workerReportFork merge) .dispatch
      (.fleet (.base reportAnswer)) (reportAcceptedWithoutApproval merge) := by
  let s := workerReportFork merge
  let t := reportAcceptedWithoutApproval merge
  let approvals := put (world s).dispatch.acceptedLate 0 (some workerReport)
  let a := Audit.withLateApproval s.fleet approvals
  let b := Audit.withLateApproval t.fleet approvals
  have core : Move (NativeDrain.world a) .dispatch (.reportRecorded 0) (NativeDrain.world b) :=
    .recordReport _ 0 0 1 workerReport row rfl rfl rfl rfl rfl ⟨rfl, rfl, rfl, rfl, Or.inr rfl⟩
  have workStep : Fleet.Step a.fleet .dispatch reportAnswer b.fleet :=
    .work a.fleet _ _ _ (.execute a.fleet.work 8 (.deliver 0) (NativeDrain.world b) rfl rfl core) trivial
  have actual : TimedFleet.Step a .dispatch (.base reportAnswer) b :=
    .base a _ _ _ workStep trivial trivial
  have faulty : Audit.MoveWith .acceptsUnapprovedLateReport s.fleet .dispatch (.base reportAnswer) t.fleet :=
    .acceptsUnapprovedLateReport s.fleet b 8 0 workerReport rfl rfl rfl rfl actual
  have drain : ({ fleet := .acceptsUnapprovedLateReport } : Rules).permitsDrainFleet s (.base reportAnswer) t.fleet := by
    change s.native.drain.permitsFleet s.fleet (.base reportAnswer) t.fleet .original
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro i ⟨kind, id⟩ taken
      cases kind <;> try cases taken
      have atId : id = 0 := by
        by_cases same : id = 0
        · exact same
        · have requestFound : s.fleet.fleet.workRequests 8 = some (.deliver 0) := rfl
          simp [reportAnswer, NativeDrain.captureCommit, requestFound, Ne.symm same] at taken
      subst id
      have atIssue : i = 0 := by
        change decide (0 = i) = true at taken
        exact (of_decide_eq_true taken).symm
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect queued
      cases Option.some.inj queued
      exact ⟨row, rfl, Or.inl ⟨(by intro impossible; cases impossible), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
  exact .fleet s faulty (by intro _ impossible; cases impossible) rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

/-- The same request is queued while its author can still report. The
author ends before Dispatch selects the answer, and no approval is recorded. -/
theorem configuredLateReportFork (merge : OpaqueMerge.State) :
    (world (workerReportFork merge)).dispatch.acceptedLate 0 = none ∧
    RuleRunner.Step Original (workerReportFork merge) .dispatch (.fleet (.base reportAnswer))
      (reportRefused merge) ∧
    (world (reportRefused merge)).dispatch.recordedReports 0 = none ∧
    RuleRunner.Step { fleet := .acceptsUnapprovedLateReport } (workerReportFork merge) .dispatch
      (.fleet (.base reportAnswer)) (reportAcceptedWithoutApproval merge) ∧
    (world (reportAcceptedWithoutApproval merge)).dispatch.recordedReports 0 = some workerReport :=
  ⟨rfl, rejectLateReport merge, rfl, acceptUnauthorizedReport merge, rfl⟩

def reportPrefixState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 13 then workerTapeState merge n else
  match n with
  | 14 => workerPending merge
  | 15 => workerSent merge
  | 16 => bufferedWorker merge
  | 17 => runningWorker merge
  | 18 => reportAuthored merge
  | 19 => reportQueued merge
  | 20 => workerReportFork merge
  | _ => reportRefused merge

def reportPrefixEvent (n : Nat) : RuleRunner.Event :=
  if n < 13 then workerTapeEvent n else
  match n with
  | 13 => .fleet (.worker key 4)
  | 14 => .fleet (.send 4)
  | 15 => .ingress (.ready 4)
  | 16 => .acceptReady 4
  | 17 => .fleet (.base (.engine (.engine (.reportAuthored 0))))
  | 18 => .fleet (.base (.work (.enqueue 8 (.deliver 0))))
  | 19 => .fleet (.base (.engine (.engine (.attemptEnded 4))))
  | _ => .fleet (.base reportAnswer)

def reportPrefixOwner (n : Nat) : Part :=
  if n < 13 then workerTapeOwner n else
  match n with
  | 17 => .agent
  | 20 => .dispatch
  | _ => .daemon

theorem reportOriginalPrefixStep (merge : OpaqueMerge.State) (n : Nat) (before : n < 21) :
    ComposedStep Original (reportPrefixState merge n) {} (reportPrefixOwner n) (reportPrefixEvent n) none
      (reportPrefixState merge (n + 1)) {} := by
  by_cases early : n < 13
  · have source : n ≤ 13 := by omega
    have target : n + 1 ≤ 13 := by omega
    simpa only [reportPrefixState, reportPrefixOwner, reportPrefixEvent, source, target, early, ite_true]
      using workerTapeStep merge n early
  · have sample : n = 13 ∨ n = 14 ∨ n = 15 ∨ n = 16 ∨ n = 17 ∨ n = 18 ∨ n = 19 ∨ n = 20 := by omega
    rcases sample with i | i | i | i | i | i | i | i <;> subst n
    · exact ⟨workerIntentStep merge, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨workerSendStep merge, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨(configuredFirstWorkerReady merge).1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨(configuredFirstWorkerReady merge).2.1, rfl, Or.inr (Or.inr ⟨.ready 4, rfl, Or.inl rfl⟩)⟩
    · exact ⟨workerReportAuthored merge, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨workerReportEnqueued merge, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨(configuredLateReportCut merge).2.2.1, rfl, Or.inr (Or.inl trivial)⟩
    · exact ⟨rejectLateReport merge, rfl, Or.inr (Or.inl trivial)⟩

def reportOriginalPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix Original 21 where
  state := reportPrefixState merge
  sender _ := {}
  owner := reportPrefixOwner
  event := reportPrefixEvent
  senderEvent _ := none
  valid := reportOriginalPrefixStep merge

#print axioms reportOriginalPrefix

def reportPrefixScript : Nat → Option Input
  | 0 => some (.dispatch (.base (.engine (.engine (.create 0)))))
  | 1 => some (.eligibility RuleRunner.grantLaunchVerdict)
  | 6 => some (.ready 3)
  | 9 => some (.dutyTaken (.work 4) 3)
  | 10 => some (.agent (.base (.engine (.engine (.workDecided 4)))))
  | 15 => some (.ready 4)
  | 17 => some (.agent (.base (.engine (.engine (.reportAuthored 0)))))
  | _ => none

theorem noLateApprovalAtFork (merge : OpaqueMerge.State) :
    (world (reportPrefixState merge 20)).agents.reports 0 = some workerReport ∧
    (world (reportPrefixState merge 20)).daemon.attempts 4 = some ⟨key, .worker, .ended⟩ ∧
    (world (reportPrefixState merge 20)).dispatch.acceptedLate 0 = none ∧
    (world (reportPrefixState merge 20)).dispatch.recordedReports 0 = none :=
  ⟨rfl, rfl, rfl, rfl⟩

#print axioms noLateApprovalAtFork

private def reportFault : Rules := { fleet := .acceptsUnapprovedLateReport }

private theorem reportStartAuthority {s : TimedFleet.State} {key : EscalationKey} {role : Role}
    (allowed : Original.authorizesStartAction s key role) :
    reportFault.authorizesStartAction s key role :=
  Or.inl (allowed.resolve_right fun h => by cases h.1)

private theorem reportNativeGate {s : RuleRunner.State} {f : TimedFleet.State} {e : TimedFleet.Event}
    (empty : s.native.pendingInput = none) (allowed : Original.permitsNativeFleet s e f) :
    reportFault.permitsNativeFleet s e f := by
  cases limits : s.native.limits with
  | none => simp [RuleRunner.Rules.permitsNativeFleet, limits, reportFault]
  | some limits =>
    simp only [RuleRunner.Rules.permitsNativeFleet, limits] at allowed ⊢
    refine ⟨by simp [RuleRunner.Rules.allowsNormal, empty], ?_⟩
    cases e <;> try exact allowed.2
    case worker =>
      exact ⟨allowed.2.1, allowed.2.2.1,
        Or.inl (allowed.2.2.2.1.resolve_right (by decide)), Or.inl (allowed.2.2.2.2.resolve_right (by decide))⟩
    case send =>
      exact ⟨allowed.2.1, fun a known => ⟨reportStartAuthority (allowed.2.2 a known).1, (allowed.2.2 a known).2⟩⟩
    case beginRelease =>
      rcases allowed.2 with ⟨pending, _⟩ | queued
      · exact Or.inl ⟨pending, Or.inl (by decide)⟩
      · exact Or.inr queued
    case base action =>
      cases action <;> try exact allowed.2
      case admission action => cases action <;> exact allowed.2
      case work action => cases action <;> exact allowed.2
      case engine action =>
        cases action <;> try exact allowed.2
        case engine action => cases action <;> exact allowed.2

private def ReportReplayLabel : RuleRunner.Event → Prop
  | .fleet _ | .eligibility _ | .ingress _ | .acceptReady _ | .dutyInput .. | .openChoice .. => True
  | _ => False

private theorem retagReportReplay {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p e t) (label : ReportReplayLabel e)
    (empty : (∃ id, e = .acceptReady id) ∨ s.native.pendingInput = none) :
    RuleRunner.Step reportFault s p e t := by
  cases move <;> try exact label.elim
  case fleet =>
    exact .fleet _ (.native (Audit.originalStep (by assumption))) (by assumption) (by assumption)
      (RuleRunner.originalPermitsFleetEvent rfl _ _) (by assumption)
      (reportNativeGate (empty.resolve_left (by rintro ⟨_, contra⟩; cases contra)) (by assumption)) (by assumption)
  case admission =>
    exact .admission _ (by assumption) (by assumption) (by assumption)
      (RuleRunner.originalPermitsFleetEvent rfl _ _) (by assumption)
      (reportNativeGate (empty.resolve_left (by rintro ⟨_, contra⟩; cases contra)) (by assumption)) (by assumption)
  case parent =>
    exact .parent _ (by assumption) (by assumption) (by assumption)
      (RuleRunner.originalPermitsFleetEvent rfl _ _)
      (reportNativeGate (empty.resolve_left (by rintro ⟨_, contra⟩; cases contra)) (by assumption)) (by assumption)
  case dropChildFailureDuty =>
    cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case eligibility =>
    exact .eligibility _ _ (by assumption) (.native (Audit.originalStep (by assumption))) (by assumption)
      (by assumption) (by assumption) (by assumption)
  case ingress => exact .ingress _ _ (by assumption)
  case acceptReady id ticket next buffered pending sent current timely receives mode drain =>
    exact .acceptReady _ id ticket next buffered pending sent ⟨reportStartAuthority current.1, current.2⟩
      timely receives mode drain
  case dutyInput => exact .dutyInput _ (by assumption) (by assumption) (by assumption)
  case openChoice =>
    exact .openChoice _ _ _ _ _ (by assumption) (by assumption) (by assumption)
      (by assumption) (by assumption)

private theorem reportReplayLabel (n : Nat) (before : n < 20) : ReportReplayLabel (reportPrefixEvent n) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals first | trivial | omega

private theorem reportReplayBuffer (merge : OpaqueMerge.State) (n : Nat) (before : n < 20) :
    (∃ id, reportPrefixEvent n = .acceptReady id) ∨ (reportPrefixState merge n).native.pendingInput = none := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals first | exact Or.inr rfl | exact Or.inl ⟨3, rfl⟩ | exact Or.inl ⟨4, rfl⟩ | omega

def reportFaultState (merge : OpaqueMerge.State) (n : Nat) : RuleRunner.State :=
  if n ≤ 20 then reportPrefixState merge n else reportAcceptedWithoutApproval merge

private theorem reportPriority (s : RuleRunner.State) (e : RuleRunner.Event) :
    RuleRunner.NativeUrgency.permits Original s e → RuleRunner.NativeUrgency.permits reportFault s e := by
  cases buffered : s.native.pendingInput with
  | none => simp [RuleRunner.NativeUrgency.permits, RuleRunner.Rules.allowsNormal, reportFault, buffered]
  | some entry =>
    cases entry <;>
      simp [RuleRunner.NativeUrgency.permits, RuleRunner.Rules.allowsNormal, reportFault, buffered]

theorem reportFaultPrefixStep (merge : OpaqueMerge.State) (n : Nat) (before : n < 21) :
    ComposedStep reportFault (reportFaultState merge n) {} (reportPrefixOwner n) (reportPrefixEvent n) none
      (reportFaultState merge (n + 1)) {} := by
  by_cases replay : n < 20
  · have source : n ≤ 20 := by omega
    have target : n + 1 ≤ 20 := by omega
    simp only [reportFaultState, source, target, ite_true]
    obtain ⟨move, frames, urgent⟩ := reportOriginalPrefixStep merge n (by omega)
    exact ⟨retagReportReplay move (reportReplayLabel n replay) (reportReplayBuffer merge n replay), frames,
      reportPriority _ _ urgent⟩
  · have sample : n = 20 := by omega
    subst n
    exact ⟨acceptUnauthorizedReport merge, rfl, Or.inr (Or.inl trivial)⟩

def reportFaultPrefix (merge : OpaqueMerge.State) : FairContinuation.Prefix reportFault 21 where
  state := reportFaultState merge
  sender _ := {}
  owner := reportPrefixOwner
  event := reportPrefixEvent
  senderEvent _ := none
  valid := reportFaultPrefixStep merge

def reportRules (bad : Bool) : Rules := if bad then reportFault else Original

private def reportAnswered (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  if bad then reportAcceptedWithoutApproval merge else reportRefused merge

private def reportStopRequest : TerminalRequest := .stop key (.person 0) 0 3
private def reportStopReceipt : StopReceipt := ⟨key, .person 0, 1⟩

private def reportStopSubmitted (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopContinuation.submit (reportAnswered merge bad) 2 reportStopRequest

private noncomputable def reportStopCommitted (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  StopContinuation.commit (reportStopSubmitted merge bad) 2 key row (.person 0)

private theorem reportStopSteps (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (reportRules bad) (reportAnswered merge bad) .agent
      (.fleet (.base (.terminal (.submit 2)))) (reportStopSubmitted merge bad) ∧
    RuleRunner.Step (reportRules bad) (reportStopSubmitted merge bad) .dispatch
      (.fleet (.base (.terminal (.answer 2)))) (reportStopCommitted merge bad) := by
  let s := reportAnswered merge bad
  have phase : StopContinuation.phaseRow s 2 key 0 := by
    cases bad <;> exact ⟨rfl, rfl, rfl, rfl, row, rfl, rfl, rfl⟩
  have actual := StopContinuation.terminalStopEdges (reportRules bad) s 2 key row (.person 0) 3 {}
    (by cases bad <;> rfl) rfl (Or.inl rfl) rfl
    (by intro _ impossible; cases impossible) (by cases bad <;> rfl) (by cases bad <;> rfl) phase
    (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl)
    (by cases bad <;> rfl) (by cases bad <;> trivial)
  exact ⟨actual.1, actual.2.1⟩

private noncomputable def reportStopBuffered (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := reportStopCommitted merge bad
  { s with native := s.native.ingest s.fleet.now (.stopFeed reportStopReceipt) }

private noncomputable def reportStopApplied (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  let s := reportStopBuffered merge bad
  { s with fleet := NativeTiming.applyStop s.fleet ((reportRules bad).stopFromView s reportStopReceipt)
           gap := (reportRules bad).stopGap s
           native := { s.native with pendingInput := none } }

private theorem reportStopTaken (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (reportRules bad) (reportStopCommitted merge bad) .daemon
      (.ingress (.stopFeed reportStopReceipt)) (reportStopBuffered merge bad) ∧
    RuleRunner.Step (reportRules bad) (reportStopBuffered merge bad) .daemon
      (.applyStop reportStopReceipt) (reportStopApplied merge bad) := by
  exact ⟨.ingress _ _ (by cases bad <;> rfl), .applyStop _ _ rfl⟩

private def reportRetireSlot (s : RuleRunner.State) : Fleet.State :=
  let a := (fleet s).admission
  (fleet s).applyAdmission { a with
    world := { a.world with daemon := { a.world.daemon with slots := a.world.daemon.slots.filter (· != 0) } }
    occupied := a.occupied.filter (fun reservation => reservation.key.issue != 0) }

noncomputable def reportStopped (merge : OpaqueMerge.State) (bad : Bool) : RuleRunner.State :=
  capture (reportStopApplied merge bad) (.admission (.release 3)) (reportRetireSlot (reportStopApplied merge bad))

theorem reportStopRelease (merge : OpaqueMerge.State) (bad : Bool) :
    RuleRunner.Step (reportRules bad) (reportStopApplied merge bad) .daemon
      (.fleet (.base (.admission (.release 3)))) (reportStopped merge bad) ∧
    (fleet (reportStopped merge bad)).occupied = [] := by
  let s := reportStopApplied merge bad
  let t := reportStopped merge bad
  let slot : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩
  let e : TimedFleet.Event := .base (.admission (.release 3))
  have found : (world s).dispatch.issues 0 = some (row.withStop key (.person 0)) := by
    cases bad <;> rfl
  have held : slot ∈ (fleet s).admission.occupied := by cases bad <;> exact List.mem_cons_self ..
  have released : Fleet.Step (fleet s) .daemon (.admission (.release 3)) (reportRetireSlot s) :=
    .admission _ _ _ _ (.release _ slot held (Or.inr ⟨_, found, Or.inl (by decide)⟩)) trivial trivial
  have drain : (reportRules bad).permitsDrainFleet s e t.fleet := by
    have configured : s.native.limits = some {} := by cases bad <;> rfl
    have mode : (reportRules bad).mode = .original := by cases bad <;> rfl
    simp only [RuleRunner.Rules.permitsDrainFleet, configured, mode]
    refine ⟨fun _ x known => ⟨x, known, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ impossible
      cases kind <;> cases impossible
    · rintro _ ⟨kind, _⟩ impossible
      cases kind <;> cases impossible
  refine ⟨?_, by cases bad <;> rfl⟩
  exact .fleet s (.native (.base _ _ _ _ released trivial trivial))
    (by intro _ attached; cases bad <;> cases attached) (by cases bad <;> rfl) trivial
    (Or.inl (by cases bad <;> rfl)) (by cases bad <;> exact ⟨trivial, trivial⟩) drain

#print axioms reportStopRelease

private def grantReply : RuleRunner.ReplyPayload := .grant (.committed ⟨0, 2⟩)
private def stopReply : RuleRunner.ReplyPayload := .terminal .committed
private def settledGrant : RuleRunner.SenderState := replySettled {} (.grant 3) grantReply
theorem reportStoppedRows (merge : OpaqueMerge.State) (bad : Bool) (i : IssueId) :
    (world (reportStopped merge bad)).dispatch.issues i =
      if i = 0 then some (row.withStop key (.person 0)) else none := by
  let w := world (reportStopSubmitted merge bad)
  have parent (j : IssueId) : w.dispatch.parents j = none := by
    cases bad <;> change put (fun _ => none) 0 (none : Option IssueId) j = none
    all_goals simp [put]
  have other (offRoot : i ≠ 0) : w.dispatch.issues i = none := by
    cases bad <;> change put (put (fun _ => none) 0 _) 0 _ i = none
    all_goals simp [put, offRoot]
  have independent : w.stopDescendant 0 i = false := by simp [World.stopDescendant, parent]
  change (w.stopFamily key row (.person 0)).dispatch.issues i = _
  by_cases root : i = 0
  · simp [World.stopFamily, key, put, root]
  · simp [World.stopFamily, key, put, root, independent, other root]

def settledStop : RuleRunner.SenderState := replySettled settledGrant (.terminal 2) stopReply

theorem settledStopClear (req : RuleRunner.RequestRef) :
    settledStop.offered req = none ∧ settledStop.arrived req = none ∧ settledStop.expired req = none := by
  by_cases stop : req = .terminal 2 <;> by_cases grant : req = .grant 3 <;>
    simp [settledStop, settledGrant, replySettled, replyArrived, replyOffered, put, stop, grant]

theorem settledStopReplies :
    settledStop.reply (.grant 3) ≠ none ∧ settledStop.reply (.terminal 2) ≠ none := by
  constructor <;> intro absent <;> cases absent

theorem reportNoChoiceAfterStop (merge : OpaqueMerge.State) (bad : Bool) (scope : EscalationKey) (since : Nat) :
    ¬ (reportStopped merge bad).native.choice.candidate scope since := by
  intro candidate
  have idle : NativeChoice.idleScope (reportStopped merge bad).fleet scope := by
    cases bad
    all_goals
      change (NativeChoice.State.capture (reportStopApplied merge _).native.choice
        (reportStopApplied merge _).fleet (reportStopped merge _).fleet).candidate scope since at candidate
      rcases candidate with ⟨_, idle⟩ | ⟨ready, _, _, _⟩
      · exact idle
      · exact ready.1
  obtain ⟨_, member, _⟩ := idle.2.1
  change _ ∈ (fleet (reportStopped merge bad)).occupied at member
  rw [(reportStopRelease merge bad).2] at member
  exact List.not_mem_nil member

private def reportSender : Nat → RuleRunner.SenderState
  | 27 => replyOffered {} (.grant 3)
  | 28 => replyArrived {} (.grant 3)
  | 29 => settledGrant
  | 30 => replyOffered settledGrant (.terminal 2)
  | 31 => replyArrived settledGrant (.terminal 2)
  | n => if n ≤ 26 then {} else settledStop

private def reportSenderEvent : Nat → Option RuleRunner.SenderAction
  | 26 => some (.offer (.grant 3))
  | 27 => some (.arrive (.grant 3))
  | 28 => some (.receive (.grant 3))
  | 29 => some (.offer (.terminal 2))
  | 30 => some (.arrive (.terminal 2))
  | 31 => some (.receive (.terminal 2))
  | _ => none

private def reportServiceEvent (n : Nat) : RuleRunner.Event :=
  if n < 21 then reportPrefixEvent n else
  match n with
  | 21 => .fleet (.base (.terminal (.submit 2)))
  | 22 => .fleet (.base (.terminal (.answer 2)))
  | 23 => .ingress (.stopFeed reportStopReceipt)
  | 24 => .applyStop reportStopReceipt
  | 25 => .fleet (.base (.admission (.release 3)))
  | _ => (reportSenderEvent n).elim (.fleet .tick) .sender

private def reportServiceOwner (n : Nat) : Part :=
  if n < 21 then reportPrefixOwner n else
  match n with
  | 21 => .agent
  | 22 | 26 | 29 => .dispatch
  | _ =>
    match reportSenderEvent n with
    | some (.arrive req) | some (.receive req) => RuleRunner.SenderOwner req
    | _ => .daemon

private noncomputable def reportServiceState (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) : RuleRunner.State :=
  if n ≤ 21 then
    if bad then reportFaultState merge n else reportPrefixState merge n
  else
  match n with
  | 22 => reportStopSubmitted merge bad
  | 23 => reportStopCommitted merge bad
  | 24 => reportStopBuffered merge bad
  | 25 => reportStopApplied merge bad
  | _ => reportStopped merge bad

private theorem reportReplySteps (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (later : 26 ≤ n)
    (within : n < 32) :
    ComposedStep (reportRules bad) (reportStopped merge bad) (reportSender n) (reportServiceOwner n)
      (reportServiceEvent n) (reportSenderEvent n) (reportStopped merge bad) (reportSender (n + 1)) := by
  let s := reportStopped merge bad
  have unbuffered : s.native.pendingInput = none := by cases bad <;> rfl
  have recordedGrant : RuleRunner.RequestRecorded s (.grant 3) := by cases bad <;> intro absent <;> cases absent
  have recordedStop : RuleRunner.RequestRecorded s (.terminal 2) := by cases bad <;> intro absent <;> cases absent
  have grant : RuleRunner.DurableReply s (.grant 3) = some grantReply := by cases bad <;> rfl
  have stop : RuleRunner.DurableReply s (.terminal 2) = some stopReply := by cases bad <;> rfl
  obtain ⟨offerGrant, arriveGrant, receiveGrant⟩ :=
    settleNativeReplyEdges (reportRules bad) s {} (.grant 3) grantReply unbuffered
      (by intro _ h; cases h) recordedGrant grant rfl rfl rfl
  obtain ⟨offerStop, arriveStop, receiveStop⟩ :=
    settleNativeReplyEdges (reportRules bad) s settledGrant (.terminal 2) stopReply unbuffered
      (by intro _ h; cases h) recordedStop stop rfl rfl rfl
  have samples : n = 26 ∨ n = 27 ∨ n = 28 ∨ n = 29 ∨ n = 30 ∨ n = 31 := by omega
  rcases samples with atN | atN | atN | atN | atN | atN <;> subst n
  · exact offerGrant
  · exact arriveGrant
  · exact receiveGrant
  · exact offerStop
  · exact arriveStop
  · exact receiveStop

private theorem reportUnbuffered (bad : Bool) {s : RuleRunner.State} {e : RuleRunner.Event}
    (clear : s.native.pendingInput = none) : RuleRunner.NativeUrgency.permits (reportRules bad) s e := by
  cases bad <;> exact Or.inr (Or.inl (by simp [RuleRunner.Rules.allowsNormal, clear]))

private theorem reportServicePrefixStep (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (within : n < 32) :
    ComposedStep (reportRules bad) (reportServiceState merge bad n) (reportSender n) (reportServiceOwner n)
      (reportServiceEvent n) (reportSenderEvent n) (reportServiceState merge bad (n + 1)) (reportSender (n + 1)) := by
  by_cases before : n < 21
  · have senderFrames (m : Nat) (bound : m ≤ 21) : reportSender m = {} := by
      unfold reportSender
      split <;> first | omega | exact ite_eq_left (by omega)
    have quiet : reportSenderEvent n = none := by unfold reportSenderEvent; split <;> first | omega | rfl
    have source : n ≤ 21 := by omega
    have target : n + 1 ≤ 21 := by omega
    rw [senderFrames n source, senderFrames (n + 1) target, quiet]
    cases bad
    · simpa only [reportRules, reportServiceState, reportServiceOwner, reportServiceEvent, source, target, before,
        ite_true, Bool.false_eq_true, ite_false] using reportOriginalPrefixStep merge n before
    · simpa only [reportRules, reportServiceState, reportServiceOwner, reportServiceEvent, source, target, before,
        ite_true] using reportFaultPrefixStep merge n before
  · by_cases sender : 26 ≤ n
    · have frame (m : Nat) (later : 26 ≤ m) : reportServiceState merge bad m = reportStopped merge bad := by
        unfold reportServiceState
        rw [ite_eq_right (by omega)]
        split <;> first | rfl | omega
      rw [frame n sender, frame (n + 1) (by omega)]
      exact reportReplySteps merge bad n sender within
    · have samples : n = 21 ∨ n = 22 ∨ n = 23 ∨ n = 24 ∨ n = 25 := by omega
      rcases samples with atN | atN | atN | atN | atN <;> subst n
      · refine ⟨(reportStopSteps merge bad).1, rfl, reportUnbuffered bad ?_⟩
        cases bad <;> rfl
      · refine ⟨(reportStopSteps merge bad).2, rfl, reportUnbuffered bad ?_⟩
        cases bad <;> rfl
      · refine ⟨(reportStopTaken merge bad).1, rfl, reportUnbuffered bad ?_⟩
        cases bad <;> rfl
      · cases bad <;> exact ⟨(reportStopTaken merge _).2, rfl, Or.inr (Or.inr ⟨.stopFeed reportStopReceipt, rfl, rfl⟩)⟩
      · exact ⟨(reportStopRelease merge bad).1, rfl, reportUnbuffered bad rfl⟩

noncomputable def reportServicePrefix (merge : OpaqueMerge.State) (bad : Bool) :
    FairContinuation.Prefix (reportRules bad) 32 where
  state := reportServiceState merge bad
  sender := reportSender
  owner := reportServiceOwner
  event := reportServiceEvent
  senderEvent := reportSenderEvent
  valid := reportServicePrefixStep merge bad

def reportServiceScript : Nat → Option Input
  | 21 => some (.agent (.base (.terminal (.submit 2))))
  | 23 => some (.stopFeed reportStopReceipt)
  | 27 => some (.senderAccepted (.grant 3))
  | 30 => some (.senderAccepted (.terminal 2))
  | n => reportPrefixScript n

#print axioms reportServicePrefix

theorem reportStoppedAttempts (merge : OpaqueMerge.State) (bad : Bool) (id : SessionId) :
    (world (reportStopped merge bad)).daemon.attempts id =
    if id = 4 then some ⟨key, .worker, .ended⟩ else if id = 3 then some ⟨key, .architect, .ended⟩ else none := by
  have initial : (world (reportStopCommitted merge bad)).daemon.attempts id =
      if id = 4 then some ⟨key, .worker, .ended⟩ else if id = 3 then some ⟨key, .architect, .running⟩ else none := by
    cases bad
    all_goals
      change (if id = 4 then some (⟨key, .worker, .ended⟩ : Attempt) else
        if id = 4 then some (⟨key, .worker, .running⟩ : Attempt) else
        if id = 4 then some (⟨key, .worker, .pending⟩ : Attempt) else
        if id = 3 then some (⟨key, .architect, .running⟩ : Attempt) else
        if id = 3 then some (⟨key, .architect, .pending⟩ : Attempt) else none) = _
      by_cases workerId : id = 4 <;> by_cases architectId : id = 3 <;> simp [workerId, architectId]
  have stopView : (reportRules bad).stopFromView (reportStopBuffered merge bad) reportStopReceipt = reportStopReceipt := by
    cases bad <;> rfl
  change (NativeTiming.applyStop (reportStopCommitted merge bad).fleet
    ((reportRules bad).stopFromView (reportStopBuffered merge bad) reportStopReceipt)).fleet.engine.world.daemon.attempts id = _
  rw [stopView]
  change ((world (reportStopCommitted merge bad)).daemon.attempts id).map (fun a =>
    if NativeTiming.retires reportStopReceipt a then { a with phase := .ended } else a) = _
  rw [initial]
  by_cases workerId : id = 4 <;> by_cases architectId : id = 3 <;>
    simp [workerId, architectId, NativeTiming.retires, reportStopReceipt, key]

noncomputable def reportTail (merge : OpaqueMerge.State) (bad : Bool) : Runner (reportRules bad) where
  state := StopContinuation.clockSample (reportStopped merge bad)
  sender _ := settledStop
  owner _ := .daemon
  event _ := .fleet .tick
  senderEvent _ := none
  valid n := by
    have noWorker {id a} (present : (world (reportStopped merge bad)).daemon.attempts id = some a)
        (worker : a.role = .worker) (running : a.phase = .running) : False := by
      rw [reportStoppedAttempts] at present
      split at present
      · exact (by cases (congrArg Attempt.phase (Option.some.inj present)).trans running)
      · split at present
        · exact (by cases (congrArg Attempt.role (Option.some.inj present)).trans worker)
        · cases present
    simpa only [Nat.not_lt_zero, ite_false] using StopContinuation.unstampedClockTick (reportRules bad)
      (reportStopped merge bad) n (by cases bad <;> rfl) (by cases bad <;> rfl) (by cases bad <;> rfl)
      {} (by cases bad <;> rfl) rfl (by cases bad <;> rfl) (fun _ _ => noWorker) settledStop

noncomputable def reportRun (merge : OpaqueMerge.State) (bad : Bool) : Runner (reportRules bad) :=
  (reportServicePrefix merge bad).join (reportTail merge bad) rfl (by cases bad <;> rfl) rfl

#print axioms reportRun

private def ReportPoint (n : Nat) : Prop :=
  FiniteInputs.WirePoint reportServiceScript n (reportServiceOwner n)
    (reportServiceEvent n) (reportSenderEvent n)

local macro "normalize_report_wire" : tactic =>
  `(tactic| simp [ReportPoint, reportServiceOwner, reportServiceEvent, reportSenderEvent, reportPrefixOwner,
    reportPrefixEvent, reportServiceScript, reportPrefixScript, workerTapeOwner, workerTapeEvent,
    architectTapeOwner, architectTapeEvent, RuleRunner.grantLaunchOwner, FiniteInputs.launchEventEq, reportAnswer])

local macro "check_report_fields" : tactic =>
  `(tactic| simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent,
    FiniteInputs.launchVerdictLabel, nativeInputAt, Input.isNativeIntake, DispatchCommand, reportServiceScript,
    reportPrefixScript])

local macro "solve_report_wire" : tactic =>
  `(tactic| (normalize_report_wire; constructor <;> check_report_fields))

set_option linter.unusedSimpArgs false in
set_option maxHeartbeats 450000 in
private theorem reportWireLaunch (n : Nat) (early : n < 8) : ReportPoint n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals solve_report_wire
  all_goals first | exact ⟨6, by decide, rfl⟩ | (rintro entry typed rfl; exact typed)

set_option linter.unusedSimpArgs false in
set_option maxHeartbeats 450000 in
private theorem reportWireWorker (n : Nat) (early : n < 8) : ReportPoint (n + 8) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals solve_report_wire
  all_goals rintro entry typed rfl; exact typed

set_option linter.unusedSimpArgs false in
set_option maxHeartbeats 450000 in
private theorem reportWireDelivery (n : Nat) (early : n < 8) : ReportPoint (n + 16) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals solve_report_wire
  all_goals first | exact ⟨15, by decide, rfl⟩ | (rintro entry typed rfl; exact typed)

set_option linter.unusedSimpArgs false in
set_option maxHeartbeats 450000 in
private theorem reportWireSettlement (n : Nat) (early : n < 8) : ReportPoint (n + 24) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n
  all_goals try omega
  all_goals solve_report_wire
  all_goals rintro entry typed rfl; exact typed

private theorem reportWirePrefix (n : Nat) (early : n < 32) : ReportPoint n := by
  if one : n < 8 then exact reportWireLaunch n one
  else if two : n < 16 then
    have same : n - 8 + 8 = n := by omega
    rw [← same]
    exact reportWireWorker (n - 8) (by omega)
  else if three : n < 24 then
    have same : n - 16 + 16 = n := by omega
    rw [← same]
    exact reportWireDelivery (n - 16) (by omega)
  else
    have same : n - 24 + 24 = n := by omega
    rw [← same]
    exact reportWireSettlement (n - 24) (by omega)

private theorem reportWireRun (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 32) :
    (reportRun merge bad).owner n = reportServiceOwner n ∧
    (reportRun merge bad).event n = reportServiceEvent n ∧
    (reportRun merge bad).senderEvent n = reportSenderEvent n :=
  ((reportServicePrefix merge bad).joinBefore (reportTail merge bad) rfl (by cases bad <;> rfl) rfl).2 n early

private theorem reportWireTail (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (after : 32 ≤ n) :
    (reportRun merge bad).owner n = .daemon ∧ (reportRun merge bad).event n = .fleet .tick ∧
    (reportRun merge bad).senderEvent n = none := by
  have same : n = 32 + (n - 32) := by omega
  rw [same]
  simp [reportRun, reportTail]

private theorem reportQuietScript (n : Nat) (after : 32 ≤ n) : reportServiceScript n = none := by
  have same : n = (n - 32) + 32 := by omega
  rw [same]
  rfl

def reportInput : InputTrace := FiniteInputs.input reportServiceScript {}

private theorem reportFits (merge : OpaqueMerge.State) (bad : Bool) : FitsInputs (reportRun merge bad) reportInput := by
  apply FiniteInputs.wireFits _ _ _ (by cases bad <;> rfl)
  intro n
  by_cases early : n < 32
  · obtain ⟨part, label, sender⟩ := reportWireRun merge bad n early
    rw [part, label, sender]
    exact reportWirePrefix n early
  · obtain ⟨part, label, sender⟩ := reportWireTail merge bad n (by omega)
    rw [part, label, sender]
    exact FiniteInputs.tickPoint _ (reportQuietScript n (by omega))

theorem reportBoots (merge : OpaqueMerge.State) (bad : Bool) : Boots (reportRun merge bad) := by
  refine ⟨⟨1, 1, _, by cases bad <;> rfl⟩, ⟨.a2, by cases bad <;> rfl⟩, ?_, ?_,
    by cases bad <;> rfl, by cases bad <;> rfl⟩
  · intro _ impossible; cases bad <;> cases impossible
  · intro _ impossible; cases bad <;> cases impossible

private theorem reportArchitectSent (merge : OpaqueMerge.State) (bad : Bool) : StartSent (reportRun merge bad) 5 3 key := by
  cases bad <;> exact ⟨rfl, rfl, rfl⟩

private theorem reportWorkerSent (merge : OpaqueMerge.State) (bad : Bool) : StartSent (reportRun merge bad) 14 4 key := by
  cases bad <;> exact ⟨rfl, rfl, rfl⟩

private theorem reportNewStop (merge : OpaqueMerge.State) (bad : Bool) :
    NewStop (reportRun merge bad) 22 reportStopReceipt := by
  cases bad <;> exact ⟨rfl, row, row.withStop key (.person 0), rfl, rfl, rfl,
    (by intro contra; cases contra), rfl, rfl⟩

private theorem reportReadyCut {n id : Nat} (ready : reportServiceEvent n = .ingress (.ready id)) :
    (n = 6 ∧ id = 3) ∨ (n = 15 ∧ id = 4) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    cases ready <;> first | exact Or.inl ⟨rfl, rfl⟩ | exact Or.inr ⟨rfl, rfl⟩

private theorem reportStopCut {n : Nat} {stop : StopReceipt}
    (arrived : reportServiceEvent n = .ingress (.stopFeed stop)) : n = 23 ∧ stop = reportStopReceipt := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    cases arrived <;> exact ⟨rfl, rfl⟩

private theorem reportReplyCut {n : Nat} {req : RuleRunner.RequestRef}
    (arrived : reportServiceScript n = some (.senderAccepted req)) :
    (n = 27 ∧ req = .grant 3) ∨ (n = 30 ∧ req = .terminal 2) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | n <;>
    cases arrived <;> first | exact Or.inl ⟨rfl, rfl⟩ | exact Or.inr ⟨rfl, rfl⟩

theorem reportCausal (merge : OpaqueMerge.State) (bad : Bool) : CausalInputs (reportRun merge bad) reportInput := by
  refine ⟨reportFits merge bad, ?_, ?_, ?_⟩
  · intro n id arrived
    by_cases early : n < 32
    · rw [(reportWireRun merge bad n early).2.1] at arrived
      rcases reportReadyCut arrived with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
      · exact ⟨5, by decide, key, reportArchitectSent merge bad⟩
      · exact ⟨14, by decide, key, reportWorkerSent merge bad⟩
    · rw [(reportWireTail merge bad n (by omega)).2.1] at arrived
      cases arrived
  · intro n stop arrived
    by_cases early : n < 32
    · rw [(reportWireRun merge bad n early).2.1] at arrived
      obtain ⟨rfl, rfl⟩ := reportStopCut arrived
      exact ⟨22, by decide, reportNewStop merge bad⟩
    · rw [(reportWireTail merge bad n (by omega)).2.1] at arrived
      cases arrived
  · intro n req arrived
    change (FiniteInputs.input reportServiceScript {}).at n = _ at arrived
    rw [FiniteInputs.atInput] at arrived
    rcases reportReplyCut arrived with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · exact ⟨4, by decide, by cases bad <;> intro absent <;> cases absent⟩
    · exact ⟨23, by decide, by cases bad <;> intro absent <;> cases absent⟩

#print axioms reportCausal

theorem matchedReportPrefix (merge : OpaqueMerge.State) :
    (∀ n ≤ 20, (reportRun merge false).state n = (reportRun merge true).state n ∧
      (reportRun merge false).sender n = (reportRun merge true).sender n) ∧
    (∀ n < 20, (reportRun merge false).owner n = (reportRun merge true).owner n ∧
      (reportRun merge false).event n = (reportRun merge true).event n ∧
      (reportRun merge false).senderEvent n = (reportRun merge true).senderEvent n) := by
  have left := (reportServicePrefix merge false).joinBefore (reportTail merge false) rfl rfl rfl
  have right := (reportServicePrefix merge true).joinBefore (reportTail merge true) rfl rfl rfl
  constructor
  · intro n cut
    obtain ⟨a₁, a₂⟩ := left.1 n (by omega)
    obtain ⟨b₁, b₂⟩ := right.1 n (by omega)
    have early : n ≤ 21 := by omega
    have states : (reportServicePrefix merge false).state n = (reportServicePrefix merge true).state n := by
      simp only [reportServicePrefix, reportServiceState, reportFaultState, early, cut, ite_true,
        Bool.false_eq_true, ite_false]
    exact ⟨a₁.trans (states.trans b₁.symm), a₂.trans b₂.symm⟩
  · intro n cut
    obtain ⟨a₁, a₂, a₃⟩ := left.2 n (by omega)
    obtain ⟨b₁, b₂, b₃⟩ := right.2 n (by omega)
    exact ⟨a₁.trans b₁.symm, a₂.trans b₂.symm, a₃.trans b₃.symm⟩

private theorem reportLaunchRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 8) :
    (fleet (reportServiceState merge bad n)).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | (cases bad <;> rfl) | omega

private theorem reportWorkerRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 8) :
    (fleet (reportServiceState merge bad (n + 8))).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | (cases bad <;> rfl) | omega

private theorem reportDeliveryRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 8) :
    (fleet (reportServiceState merge bad (n + 16))).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | (cases bad <;> rfl) | omega

private theorem reportSettlementRelease (merge : OpaqueMerge.State) (bad : Bool) (n : Nat) (early : n < 8) :
    (fleet (reportServiceState merge bad (n + 24))).release = .ready 0 := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | n <;> first | (cases bad <;> rfl) | omega

theorem reportCarry (merge : OpaqueMerge.State) (bad : Bool) : (reportServicePrefix merge bad).ReleaseCarry := by
  intro n before episode active _
  have unpaused : (fleet (reportServiceState merge bad n)).release = .ready 0 := by
    if one : n < 8 then exact reportLaunchRelease merge bad n one
    else if two : n < 16 then
      have same : n - 8 + 8 = n := by omega
      rw [← same]
      exact reportWorkerRelease merge bad (n - 8) (by omega)
    else if three : n < 24 then
      have same : n - 16 + 16 = n := by omega
      rw [← same]
      exact reportDeliveryRelease merge bad (n - 16) (by omega)
    else
      have same : n - 24 + 24 = n := by omega
      rw [← same]
      exact reportSettlementRelease merge bad (n - 24) (by omega)
  change (fleet (reportServiceState merge bad n)).release = .active episode at active
  rw [unpaused] at active
  cases active

#print axioms matchedReportPrefix
#print axioms reportCarry

#print axioms reportFaultPrefix

#print axioms configuredLateReportFork

#print axioms configuredFirstWorkerReady
#print axioms workerReportAuthored

end Engine.V7.Contracts.Proofs.R12a.ReportFork
