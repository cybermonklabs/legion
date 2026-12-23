import Engine.Proofs.R12b.RetryHistory
import Engine.Proofs.R12b.ReportFork
import Engine.Proofs.R12b.PrefixSplice

namespace Engine.V7.Proofs.R12b.ReportTrace

open Engine.V6 Contracts TimedFleet RetryTrace

private def key : EscalationKey := ⟨0, 0⟩
private def issue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def request : V3.RequestKey := ⟨0, 1⟩
private def work : V3.WorkRequest := ⟨1, 9⟩
private def attempt : Attempt := ⟨key, .worker, .pending⟩
private def ticket : StartClock := ⟨key, .worker, 1⟩
private def startEvent : TimedFleet.Event := .worker key 9
private def reservation : Admission.Reservation := ⟨3, key, ⟨1, 0⟩, .needsGrant⟩

private def workerWorld (merge : OpaqueMerge.State) : World :=
  let w := world (recovered merge)
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 9 (some attempt)
    workerTickets := put w.daemon.workerTickets 9 (some ⟨key, request, work, 9, 0⟩) } }

private def workerFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := (recovered merge).fleet
  { s with
    starts := put s.starts 9 (some ticket)
    fleet := { s.fleet with engine := { s.fleet.engine with world := workerWorld merge } } }

def stagedWorker (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := recovered merge
  let next := workerFleet merge
  { s with fleet := next, native := s.native.captureFleet s.fleet startEvent next }

private theorem queueCaptured (merge : OpaqueMerge.State) :
    Original.permitsDrainFleet (recovered merge) startEvent (workerFleet merge) := by
  let s := recovered merge
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect captured
    cases kind <;> try cases captured
    change (if decide (9 = id ∧ 0 = i ∧ s.fleet.starts id = none) &&
      ((workerFleet merge).starts id).any (fun ticket => decide (ticket.key = key)) then
      _ else none) = some effect at captured
    by_cases atId : id = 9
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exactEffect : (⟨9, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj captured
        subst effect
        exact ⟨rfl, rfl, issue, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
      · simp [Ne.symm atIssue] at captured
    · simp [Ne.symm atId] at captured
  · rintro _ ⟨kind, _⟩ captured; cases kind <;> cases captured

/-- The report worker has a real authored and committed work request from the
configured retry history, with the exact captured decision receipt. -/
theorem stageAuthorizedWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (recovered merge) .daemon (.fleet startEvent) (stagedWorker merge) := by
  let s := recovered merge
  let t := workerFleet merge
  have legal : TimedFleet.Step s.fleet .daemon startEvent t :=
    .worker _ key 9 _ (.engine _ _ _ _ (.workerIntent _ key 9 issue request work
      rfl rfl (Or.inl rfl) (List.mem_cons_self ..) rfl rfl rfl rfl) trivial
      ⟨⟨0, rfl⟩, ⟨reservation, List.mem_cons_self .., rfl, Or.inr ⟨⟨0, 2⟩, rfl⟩⟩⟩) rfl rfl
  exact .fleet _ (.native legal) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial, Original.permitsEpochZero _ _ rfl,
      Or.inl ⟨issue, rfl, rfl, rfl, rfl, rfl⟩, Or.inl (recoveredWorkerAuthorization merge)⟩
    (queueCaptured merge)

#print axioms stageAuthorizedWorker

private def sentWorld (merge : OpaqueMerge.State) : World :=
  let w := world (stagedWorker merge)
  { w with daemon := { w.daemon with runtimeOutbox := put w.daemon.runtimeOutbox 9 (some key) } }

private def sentFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  let s := (stagedWorker merge).fleet
  { s with sent := put s.sent 9 (some ())
           fleet := { s.fleet with engine := { s.fleet.engine with world := sentWorld merge } } }

private def sent (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := stagedWorker merge
  let t := sentFleet merge
  { s with fleet := t, native := s.native.captureFleet s.fleet (.send 9) t }

private theorem sendCapture (merge : OpaqueMerge.State) :
    Original.permitsDrainFleet (stagedWorker merge) (.send 9) (sentFleet merge) := by
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect queued
    cases kind <;> try cases queued
    by_cases atId : id = 9
    · subst id
      by_cases atIssue : i = 0
      · subst i
        have exactEffect : (⟨9, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
          Option.some.inj queued
        subst effect
        exact ⟨rfl, rfl, issue, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
      · have pending : (NativeDrain.world (stagedWorker merge).fleet).daemon.attempts 9 = some attempt := rfl
        simp only [NativeDrain.captureQueue, pending] at queued
        cases old : ((stagedWorker merge).native.drain.rows i).effects (.start, 9) <;>
          simp [old, key, attempt, Ne.symm atIssue] at queued
    · simp [NativeDrain.captureQueue, atId] at queued
  · rintro i ⟨kind, id⟩ wrote
    cases kind <;> try cases wrote
    by_cases atId : id = 9
    · subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some key = some key) = true at wrote
        simpa [eq_comm] using wrote
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have exactEffect : (⟨9, .start, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
      subst effect
      exact ⟨issue, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
    · simp [NativeDrain.captureCommit, Ne.symm atId] at wrote

private theorem sendsWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (stagedWorker merge) .daemon (.fleet (.send 9)) (sent merge) := by
  have actual : TimedFleet.Step (stagedWorker merge).fleet .daemon (.send 9) (sentFleet merge) :=
    .send _ _ ticket _ ⟨rfl, rfl, rfl⟩ (.engine _ _ _ _ (.engine _ _ _ _
      (.sendStart _ 9 attempt issue rfl rfl rfl rfl) rfl) trivial ⟨0, rfl⟩)
  refine .fleet _ (.native actual) (by intro _ h; cases h) rfl (Or.inl rfl) (Or.inl rfl)
    ⟨trivial, trivial, ?_⟩ (sendCapture merge)
  intro a found
  have same : attempt = a := Option.some.inj found
  subst a
  exact ⟨Or.inl ⟨issue, rfl, rfl, Or.inl rfl⟩, Original.permitsEpochZero _ _ rfl⟩

private def buffered (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := sent merge
  { s with native := s.native.ingest s.fleet.now (.ready 9) }

private def runningWorld (merge : OpaqueMerge.State) : World :=
  let w := world (buffered merge)
  { w with daemon := { w.daemon with
    attempts := put w.daemon.attempts 9 (some ⟨key, .worker, .running⟩)
    workerOutbox := w.daemon.emitWorkerTurn 9 .worker } }

private def readyFleet (merge : OpaqueMerge.State) : TimedFleet.State :=
  NativeTiming.acceptReady (buffered merge).fleet 9 ticket (runningWorld merge)

private theorem readyCapture (merge : OpaqueMerge.State) :
    Original.permitsDrainFleet (buffered merge) (.connected 9) (readyFleet merge) := by
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ queued; cases kind <;> cases queued
  · rintro i ⟨kind, id⟩ wrote
    cases kind <;> try cases wrote
    by_cases atId : id = 9
    · subst id
      have atIssue : i = 0 := by
        change decide (0 = i ∧ some (⟨key, .worker, .running⟩ : Attempt) =
          some ⟨key, .worker, .running⟩) = true at wrote
        simpa [eq_comm] using wrote
      subst i
      refine ⟨?_, fun _ => rfl⟩
      intro effect found
      have exactEffect : (⟨9, .executionGrant, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect :=
        Option.some.inj found
      subst effect
      exact ⟨issue, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, rfl⟩
    · simp [NativeDrain.captureCommit, Ne.symm atId] at wrote

def runningWorker (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := buffered merge
  let t := readyFleet merge
  { s with fleet := t, native := { s.native.captureFleet s.fleet (.connected 9) t with pendingInput := none } }

private theorem acceptsWorker (merge : OpaqueMerge.State) :
    RuleRunner.Step Original (buffered merge) .daemon (.acceptReady 9) (runningWorker merge) := by
  have allowed : Original.authorizesReady (buffered merge) ticket :=
    ⟨Or.inl ⟨issue, rfl, rfl, Or.inl rfl⟩, Or.inr (Original.permitsEpochZero _ _ rfl)⟩
  have actual : Move (sentWorld merge) .daemon (.receiveRunning 9) (runningWorld merge) :=
    .receiveRunning _ _ attempt issue rfl rfl rfl rfl rfl
  exact .acceptReady _ _ _ _ rfl ⟨rfl, rfl, rfl⟩ rfl allowed (by change 0 < 1; decide)
    actual (by intro _ h; cases h) (readyCapture merge)

theorem authorizedWorkerFromCommittedWork (merge : OpaqueMerge.State) :
    RuleRunner.Path Original (recovered merge) (runningWorker merge) ∧
      (world (runningWorker merge)).daemon.attempts 9 = some ⟨key, .worker, .running⟩ ∧
      (world (runningWorker merge)).dispatch.work 0 request = some work := by
  exact ⟨.next (.next (.next (.next .initial (stageAuthorizedWorker merge))
    (sendsWorker merge)) (.ingress _ _ rfl)) (acceptsWorker merge), rfl, rfl⟩

#print axioms authorizedWorkerFromCommittedWork

def reportProbe : ReportProbe := ⟨6, 7, ⟨key, 9, 8, .workReady, 0, request, 9⟩⟩

private def reportLabel : TimedFleet.Event := .base (.engine (.engine (.reportAuthored 7)))
private def enqueueLabel : TimedFleet.Event := .base (.work (.enqueue 6 (.deliver 7)))
private def rebootLabel : TimedFleet.Event := .base (.engine (.engine .reboot))

private def reportCapture (s : RuleRunner.State) (e : TimedFleet.Event) (t : TimedFleet.State) :
    RuleRunner.State := { s with fleet := t, native := s.native.captureFleet s.fleet e t }

private def authored (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := runningWorker merge
  let w := { (world s) with agents := { (world s).agents with
    reports := put (world s).agents.reports 7 (some reportProbe.report) } }
  reportCapture s reportLabel { s.fleet with fleet := { (fleet s) with engine := {
    (fleet s).engine with world := w } } }

private def queued (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := authored merge
  reportCapture s enqueueLabel { s.fleet with fleet := { (fleet s) with
    workRequests := put (fleet s).workRequests 6 (some (.deliver 7)) } }

def afterReboot (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := queued merge
  reportCapture s rebootLabel s.fleet

private def rules (faulty : Bool) : Rules := if faulty then orphanReportRules else Original

private theorem authoredDrain (merge : OpaqueMerge.State) :
    Original.permitsDrainFleet (runningWorker merge) reportLabel (authored merge).fleet := by
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro i ⟨kind, id⟩ effect wrote
    cases kind <;> try cases wrote
    change (if decide (7 = id ∧ (none : Option AuthoredReport) = none) &&
      ((put (fun _ : Nat => (none : Option AuthoredReport)) 7 (some reportProbe.report) id).any
        (fun r => decide (r.key.issue = i))) then _ else none) = some effect at wrote
    by_cases exactId : id = 7
    · subst id
      by_cases exactIssue : i = 0
      · subst i
        have same : (⟨7, .reportAcceptance, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj wrote
        subst effect
        exact ⟨rfl, rfl, issue, rfl, (by intro h; cases h), rfl, rfl, rfl, rfl⟩
      · simp [put, reportProbe, key, Ne.symm exactIssue] at wrote
    · simp [Ne.symm exactId] at wrote
  · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote

private theorem writesReport (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (runningWorker merge) .agent (.fleet reportLabel) (authored merge) := by
  have actual : TimedFleet.Step (runningWorker merge).fleet .agent reportLabel (authored merge).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.authorReport _ 7 reportProbe.report ⟨⟨key, .worker, .running⟩, rfl, rfl, rfl⟩ issue rfl rfl rfl rfl rfl)
      rfl) trivial trivial) trivial trivial
  cases faulty <;> exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ (authoredDrain merge)

private theorem readyReport (merge : OpaqueMerge.State) :
    (world (authored merge)).reportMayCommit 7 reportProbe.report issue :=
  ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩

private theorem queuesReport (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (authored merge) .daemon (.fleet enqueueLabel) (queued merge) := by
  have ready : (DispatchDuty.deliver 7).effect.ready (world (authored merge)) :=
    ⟨reportProbe.report, issue, rfl, rfl, rfl, rfl, rfl, readyReport merge⟩
  have actual : TimedFleet.Step (authored merge).fleet .daemon enqueueLabel (queued merge).fleet :=
    .base _ _ _ _ (.work (fleet (authored merge)) .daemon (.enqueue 6 (.deliver 7)) _
      (.enqueue (fleet (authored merge)).work 6 (.deliver 7) ready rfl rfl trivial) trivial) trivial trivial
  have drain : Original.permitsDrainFleet (authored merge) enqueueLabel (queued merge).fleet := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  cases faulty <;> exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain

private theorem rebootsWithReport (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (queued merge) .daemon (.fleet rebootLabel) (afterReboot merge) := by
  have actual : TimedFleet.Step (queued merge).fleet .daemon rebootLabel (queued merge).fleet :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _ (.reboot _) rfl) trivial trivial) trivial trivial
  have drain : Original.permitsDrainFleet (queued merge) rebootLabel (queued merge).fleet := by
    refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
    · rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote
  cases faulty <;> exact .fleet _ (.native actual) (by intro _ h; cases h) rfl trivial (Or.inl rfl)
    ⟨trivial, trivial⟩ drain

/-- The real worker report remains in the durable outbox across the same
reboot under either rule. -/
theorem configuredReportSurvivesReboot (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Path (rules faulty) (runningWorker merge) (queued merge) ∧
    RuleRunner.Step (rules faulty) (queued merge) .daemon (.fleet rebootLabel) (afterReboot merge) ∧
    (fleet (afterReboot merge)).workRequests reportProbe.request = some (.deliver reportProbe.id) ∧
    (fleet (afterReboot merge)).workReplies reportProbe.request = none ∧
    (world (afterReboot merge)).agents.reports reportProbe.id = some reportProbe.report ∧
    (world (afterReboot merge)).dispatch.recordedReports reportProbe.id = none := by
  exact ⟨.next (.next .initial (writesReport merge faulty)) (queuesReport merge faulty),
    rebootsWithReport merge faulty, rfl, rfl, rfl, rfl⟩

#print axioms configuredReportSurvivesReboot

private theorem commitCaptured (merge : OpaqueMerge.State) :
    Original.permitsDrainFleet (afterReboot merge) (.base (.work (.answer 6)))
      (reportAnswerFleet (afterReboot merge) reportProbe 1) := by
  let s := afterReboot merge
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
  · rintro i ⟨kind, id⟩ wrote
    cases kind <;> try cases wrote
    by_cases atId : id = 7
    · subst id
      have atIssue : i = 0 := by
        change decide (0 = i) = true at wrote
        exact (of_decide_eq_true wrote).symm
      subst i
      refine ⟨?_, fun h => by cases h⟩
      intro effect found
      have same : (⟨7, .reportAcceptance, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
      subst effect
      exact ⟨issue, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    · have queuedRequest : (afterReboot merge).fleet.fleet.workRequests 6 = some (.deliver 7) := rfl
      have unequal : decide (7 = id) = false := decide_eq_false (Ne.symm atId)
      simp only [NativeDrain.captureCommit, queuedRequest, unequal, Bool.false_and] at wrote
      cases wrote

def recordedReport (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  let s := afterReboot merge
  let t := reportAnswerFleet s reportProbe 1
  reportAnswerState s 6 (if faulty then Audit.restoreObligations s.fleet t else t)

theorem configuredReportAnswerSteps (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (afterReboot merge) .dispatch (.fleet (.base (.work (.answer 6))))
      (recordedReport merge faulty) := by
  let s := afterReboot merge
  obtain ⟨actual, _, wrote, _⟩ :=
    reportAnswerRecordsExactObligation s reportProbe 1 issue rfl rfl rfl rfl rfl (readyReport merge) rfl rfl
  obtain ⟨original, mutant⟩ :=
    nativeReportAnswerSteps reportProbe rfl rfl rfl rfl rfl wrote actual (commitCaptured merge)
  cases faulty
  · exact original
  · exact mutant

#print axioms configuredReportAnswerSteps

theorem configuredReportObligationFork (merge : OpaqueMerge.State) :
    ∃ good bad,
      RuleRunner.Step Original (afterReboot merge) .dispatch (.fleet (.base (.work (.answer 6)))) good ∧
      RuleRunner.Step orphanReportRules (afterReboot merge) .dispatch (.fleet (.base (.work (.answer 6)))) bad ∧
      (world good).dispatch.recordedReports 7 = some reportProbe.report ∧
      (∃ owed, (world good).dispatch.obligations 8 = some owed ∧ owed.key = key) ∧
      (world (afterReboot merge)).dispatch.recordedReports 7 = none ∧
      (world bad).dispatch.recordedReports 7 = some reportProbe.report ∧
      (world bad).dispatch.obligations 8 = none ∧ (afterReboot merge).native.limits.isSome = true := by
  let s := afterReboot merge
  obtain ⟨actual, _, wrote, duty⟩ :=
    reportAnswerRecordsExactObligation s reportProbe 1 issue rfl rfl rfl rfl rfl (readyReport merge) rfl rfl
  exact nativeReportObligationFork reportProbe rfl rfl rfl rfl rfl rfl rfl wrote ⟨_, duty, rfl⟩ actual
    (commitCaptured merge)

#print axioms configuredReportObligationFork

private theorem keepsReportSourceFleet {s t : RuleRunner.State} {p e}
    (source : RuleRunner.Step Original s p (.fleet e) t)
    (permitted : orphanReportRules.permitsNativeFleet s e t.fleet) :
    RuleRunner.Step orphanReportRules s p (.fleet e) t := by
  cases source with
  | fleet move mode gap allow parent _ drain =>
    exact .fleet _ (.native (Audit.originalStep move)) mode gap allow parent permitted drain
  | admission move mode gap allow parent _ drain =>
    exact .admission _ move mode gap allow parent permitted drain
  | parent move mode gap allow _ drain =>
    exact .parent _ move mode gap allow permitted drain
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem keepsReportSourceReady {s t : RuleRunner.State} {p id}
    (source : RuleRunner.Step Original s p (.acceptReady id) t) :
    RuleRunner.Step orphanReportRules s p (.acceptReady id) t := by
  cases source
  expose_names
  have legal := ‹Original.authorizesReady _ _›
  have kept : orphanReportRules.authorizesReady s ticket :=
    ⟨Or.inl (legal.1.resolve_right (by intro fault; cases fault.1)), legal.2⟩
  exact .acceptReady _ _ _ _ (by assumption) (by assumption) (by assumption) kept
    (by assumption) (by assumption) (by assumption) (by assumption)

private def reportState (merge : OpaqueMerge.State) (faulty : Bool) : Nat → RuleRunner.State
  | 0 => recovered merge
  | 1 => stagedWorker merge
  | 2 => sent merge
  | 3 => buffered merge
  | 4 => runningWorker merge
  | 5 => authored merge
  | 6 => queued merge
  | 7 => afterReboot merge
  | _ => recordedReport merge faulty

private def reportOwner : Nat → Part
  | 4 => .agent
  | 7 => .dispatch
  | _ => .daemon

private def reportEvent : Nat → RuleRunner.Event
  | 0 => .fleet startEvent
  | 1 => .fleet (.send 9)
  | 2 => .ingress (.ready 9)
  | 3 => .acceptReady 9
  | 4 => .fleet reportLabel
  | 5 => .fleet enqueueLabel
  | 6 => .fleet rebootLabel
  | 7 => .fleet (.base (.work (.answer 6)))
  | _ => .fleet .tick

private theorem sourceActual (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (h : n < 8) :
    RuleRunner.Step (rules faulty) (reportState merge faulty n) (reportOwner n) (reportEvent n)
      (reportState merge faulty (n + 1)) := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | later
  · cases faulty
    · exact stageAuthorizedWorker merge
    · apply keepsReportSourceFleet (stageAuthorizedWorker merge)
      exact ⟨trivial, trivial, orphanReportRules.permitsEpochZero _ _ rfl,
        Or.inl ⟨issue, rfl, rfl, rfl, rfl, rfl⟩, Or.inl (recoveredWorkerAuthorization merge)⟩
  · cases faulty
    · exact sendsWorker merge
    · apply keepsReportSourceFleet (sendsWorker merge)
      refine ⟨trivial, trivial, ?_⟩
      intro a found
      have same : attempt = a := Option.some.inj found
      subst a
      exact ⟨Or.inl ⟨issue, rfl, rfl, Or.inl rfl⟩, orphanReportRules.permitsEpochZero _ _ rfl⟩
  · cases faulty <;> exact .ingress _ _ rfl
  · cases faulty
    · exact acceptsWorker merge
    · exact keepsReportSourceReady (acceptsWorker merge)
  · exact writesReport merge faulty
  · exact queuesReport merge faulty
  · exact rebootsWithReport merge faulty
  · exact configuredReportAnswerSteps merge faulty
  · omega

/-- Both arms use the identical committed work and real worker launch, author
the report and ride through a reboot before the report answer fork. -/
def reportSourcePrefix (merge : OpaqueMerge.State) (faulty : Bool) :
    FairContinuation.Prefix (rules faulty) 8 :=
  { state := reportState merge faulty
    sender := fun _ => {}
    owner := reportOwner
    event := reportEvent
    senderEvent := fun _ => none
    valid := fun n h => ⟨sourceActual merge faulty n h, rfl, by
      cases faulty <;> rcases n with _ | _ | _ | _ | _ | _ | _ | _ | later <;>
        first | exact Or.inr (Or.inl trivial) | exact Or.inr (Or.inr ⟨.ready 9, rfl, Or.inl rfl⟩) | omega⟩ }

theorem reportSourcePrefixSame (merge : OpaqueMerge.State) (n : Nat) (before : n ≤ 7) :
    (reportSourcePrefix merge false).state n = (reportSourcePrefix merge true).state n := by
  rcases n with _ | _ | _ | _ | _ | _ | _ | _ | later <;> first | rfl | omega

#print axioms reportSourcePrefix
#print axioms reportSourcePrefixSame

def configuredReportPrefix (merge : OpaqueMerge.State) (faulty : Bool) :
    FairContinuation.Prefix (rules faulty) 28 :=
  appendPrefix (reportWorkPrefix merge faulty) (reportSourcePrefix merge faulty)
    (reportWorkPrefixEnds merge faulty).symm (by cases faulty <;> rfl)

theorem configuredReportPrefixEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (configuredReportPrefix merge faulty).state 28 = recordedReport merge faulty :=
  (appendPrefixEnd (reportWorkPrefix merge faulty) (reportSourcePrefix merge faulty) _ _).1

#print axioms configuredReportPrefix
#print axioms configuredReportPrefixEnds

private def architectEndLabel : TimedFleet.Event := .base (.engine (.engine (.attemptEnded 3)))

/-- The architect ends without changing the issue epoch or the separate
worker attempt. The queued report and its author are still intact. -/
def reportAfterArchitectEnd (merge : OpaqueMerge.State) : RuleRunner.State :=
  let s := afterReboot merge
  let w := world s
  let next := { s.fleet with fleet := { (fleet s) with engine := { (fleet s).engine with
    world := { w with daemon := { w.daemon with
      attempts := put w.daemon.attempts 3 (some ⟨key, .architect, .ended⟩) } } } } }
  reportCapture s architectEndLabel next

theorem architectEndsWithQueuedReport (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (afterReboot merge) .daemon (.fleet architectEndLabel)
      (reportAfterArchitectEnd merge) := by
  let s := afterReboot merge
  let next := (reportAfterArchitectEnd merge).fleet
  have edge : TimedFleet.Step s.fleet .daemon architectEndLabel next :=
    .base _ _ _ _ (.engine _ _ _ _ (.engine _ _ _ _
      (.endAttempt _ 3 ⟨key, .architect, .running⟩ rfl (by decide)) rfl)
      trivial trivial) trivial ⟨_, rfl, rfl⟩
  have drain : (rules faulty).permitsDrainFleet s architectEndLabel next := by
    cases faulty <;> refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
    all_goals first
      | (rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote)
      | (rintro _ ⟨kind, _⟩ wrote; cases kind <;> cases wrote)
  cases faulty <;> exact .fleet _ (.native edge) (by intro _ impossible; cases impossible)
    rfl trivial (Or.inl rfl) ⟨trivial, trivial⟩ drain

theorem queuedAfterArchitectEnd (merge : OpaqueMerge.State) :
    ¬ LiveOrReplacing (world (reportAfterArchitectEnd merge)) key ∧
    (fleet (reportAfterArchitectEnd merge)).workRequests 6 = some (.deliver 7) ∧
    (fleet (reportAfterArchitectEnd merge)).workReplies 6 = none ∧
    (world (reportAfterArchitectEnd merge)).agents.reports 7 = some reportProbe.report ∧
    (world (reportAfterArchitectEnd merge)).dispatch.recordedReports 7 = none := by
  refine ⟨?_, rfl, rfl, rfl, rfl⟩
  rintro ⟨id, a, found, _, architect, live⟩
  change put (put (put (fun _ : SessionId => (none : Option Attempt)) 3
    (some ⟨key, .architect, .running⟩)) 9 (some ⟨key, .worker, .running⟩))
    3 (some ⟨key, .architect, .ended⟩) id = some a at found
  by_cases h3 : id = 3
  · subst id
    have shape : (⟨key, .architect, .ended⟩ : Attempt) = a := Option.some.inj found
    subst a
    rcases live with running | pending
    · cases running
    · cases pending
  by_cases h9 : id = 9
  · subst id
    have shape : (⟨key, .worker, .running⟩ : Attempt) = a := Option.some.inj found
    subst a
    cases architect
  simp [put, h3, h9] at found

private theorem endedCommitCaptured (merge : OpaqueMerge.State) :
    Original.permitsDrainFleet (reportAfterArchitectEnd merge) (.base (.work (.answer 6)))
      (reportAnswerFleet (reportAfterArchitectEnd merge) reportProbe 1) := by
  let s := reportAfterArchitectEnd merge
  refine ⟨fun _ row found => ⟨row, found, rfl, rfl⟩, ?_, ?_⟩
  · rintro _ ⟨kind, _⟩ _ wrote; cases kind <;> cases wrote
  · rintro i ⟨kind, id⟩ wrote
    cases kind <;> try cases wrote
    by_cases atId : id = 7
    · subst id
      have atIssue : i = 0 := by
        change decide (0 = i) = true at wrote
        exact (of_decide_eq_true wrote).symm
      subst i
      refine ⟨?_, fun h => by cases h⟩
      intro effect found
      have same : (⟨7, .reportAcceptance, .a2, 0⟩ : OpaqueModeDrain.Effect) = effect := Option.some.inj found
      subst effect
      exact ⟨issue, rfl, Or.inl ⟨(by intro h; cases h), rfl, rfl, rfl, rfl⟩, rfl, rfl, trivial⟩
    · have queuedRequest : s.fleet.fleet.workRequests 6 = some (.deliver 7) := rfl
      have unequal : decide (7 = id) = false := decide_eq_false (Ne.symm atId)
      simp only [NativeDrain.captureCommit, queuedRequest, unequal, Bool.false_and] at wrote
      cases wrote

def recordedAfterArchitectEnd (merge : OpaqueMerge.State) (faulty : Bool) : RuleRunner.State :=
  let s := reportAfterArchitectEnd merge
  let t := reportAnswerFleet s reportProbe 1
  reportAnswerState s 6 (if faulty then Audit.restoreObligations s.fleet t else t)

theorem answersReportAfterArchitectEnd (merge : OpaqueMerge.State) (faulty : Bool) :
    RuleRunner.Step (rules faulty) (reportAfterArchitectEnd merge) .dispatch (.fleet (.base (.work (.answer 6))))
      (recordedAfterArchitectEnd merge faulty) := by
  let s := reportAfterArchitectEnd merge
  have admissible : (world s).reportMayCommit 7 reportProbe.report issue :=
    ⟨rfl, rfl, rfl, rfl, Or.inl rfl⟩
  obtain ⟨actual, _, wrote, _⟩ :=
    reportAnswerRecordsExactObligation s reportProbe 1 issue rfl rfl rfl rfl rfl admissible rfl rfl
  obtain ⟨good, bad⟩ :=
    nativeReportAnswerSteps reportProbe rfl rfl rfl rfl rfl wrote actual (endedCommitCaptured merge)
  cases faulty
  · exact good
  · exact bad

private def authorEndSuffix (merge : OpaqueMerge.State) (faulty : Bool) : FairContinuation.Prefix (rules faulty) 2 where
  state
    | 0 => afterReboot merge
    | 1 => reportAfterArchitectEnd merge
    | _ => recordedAfterArchitectEnd merge faulty
  owner
    | 0 => .daemon
    | _ => .dispatch
  event
    | 0 => .fleet architectEndLabel
    | _ => .fleet (.base (.work (.answer 6)))
  sender _ := {}
  senderEvent _ := none
  valid n prior := by
    rcases n with _ | _ | later
    · exact ⟨architectEndsWithQueuedReport merge faulty, rfl,
        by cases faulty <;> exact Or.inr (Or.inl trivial)⟩
    · exact ⟨answersReportAfterArchitectEnd merge faulty, rfl,
        by cases faulty <;> exact Or.inr (Or.inl trivial)⟩
    · omega

private def throughReboot (merge : OpaqueMerge.State) (faulty : Bool) : FairContinuation.Prefix (rules faulty) 7 :=
  let p := reportSourcePrefix merge faulty
  { state := p.state, owner := p.owner, event := p.event, sender := p.sender, senderEvent := p.senderEvent
    valid := fun n prior => p.valid n (by omega) }

private def endAndAnswer (merge : OpaqueMerge.State) (faulty : Bool) : FairContinuation.Prefix (rules faulty) 9 :=
  appendPrefix (throughReboot merge faulty) (authorEndSuffix merge faulty) rfl rfl

def reportAfterEndPrefix (merge : OpaqueMerge.State) (faulty : Bool) : FairContinuation.Prefix (rules faulty) 29 :=
  appendPrefix (reportWorkPrefix merge faulty) (endAndAnswer merge faulty)
    (reportWorkPrefixEnds merge faulty).symm (by cases faulty <;> rfl)

theorem reportAfterEndPrefixEnds (merge : OpaqueMerge.State) (faulty : Bool) :
    (reportAfterEndPrefix merge faulty).state 29 = recordedAfterArchitectEnd merge faulty :=
  (appendPrefixEnd (reportWorkPrefix merge faulty) (endAndAnswer merge faulty) _ _).1.trans
    (appendPrefixEnd (throughReboot merge faulty) (authorEndSuffix merge faulty) rfl rfl).1

#print axioms reportAfterEndPrefix
#print axioms reportAfterEndPrefixEnds

#print axioms recordedAfterArchitectEnd
#print axioms answersReportAfterArchitectEnd
#print axioms reportAfterArchitectEnd
#print axioms architectEndsWithQueuedReport
#print axioms queuedAfterArchitectEnd

end Engine.V7.Proofs.R12b.ReportTrace
