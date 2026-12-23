import Engine.Proofs.R12a.WorkerLaunch
import Engine.Proofs.FairContinuation.All

namespace Engine.V7.Contracts.Proofs.R12a.ReportFork

open Engine.V6 TimedFleet

private def key : EscalationKey := ⟨0, 0⟩
private def row : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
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

private def workerReport : AuthoredReport := ⟨key, 4, 7, .workReady, 0, request, 1⟩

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

#print axioms reportFaultPrefix

#print axioms configuredLateReportFork

#print axioms configuredFirstWorkerReady
#print axioms workerReportAuthored

end Engine.V7.Contracts.Proofs.R12a.ReportFork
