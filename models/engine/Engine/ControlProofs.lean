import Engine.SharedControls

namespace Engine.V7.RuleRunner.ControlProofs

open Engine.V6

def merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
def mode := OpaqueModeDrain.initial .a2

def skippedStart (r : Rules) : Prop :=
  ∃ before good : State, before.fleet.fleet.admission.wanted ⟨0, 0⟩ ∧
    Path {} before good ∧ good.fleet.sent 8 = some () ∧ ∃ bad : Run r,
    bad.state 0 = before ∧ ∀ n, bad.event n = .fleet (.start ⟨0, 0⟩ 8) ∧
      (∀ id, (bad.state n).fleet.fleet.engine.world.daemon.attempts id = none) ∧
      (∀ id, (bad.state n).fleet.sent id = none)

theorem skippedStartCounterexample : skippedStart { fleet := .skipsArchitectRecovery } := by
  obtain ⟨before, good, _, wanted, correct, sent, bad, start, missed⟩ := TimedFleet.Audit.skipArchitectStartControl
  refine ⟨_, _, wanted, fleetTraceEmbeds (rules := {}) correct merge mode, sent,
    embedFleetRun bad merge mode, ?_, ?_⟩
  · exact congrArg (fun s : TimedFleet.State => (⟨s, merge, mode, none, none, none, {}⟩ : State)) start
  · intro n
    obtain ⟨event, attempts, noSend⟩ := missed n
    exact ⟨congrArg Event.fleet event, attempts, noSend⟩

def staleParent (r : Rules) : Prop :=
  ∃ start good bad : State, ∃ oldDuty newDuty : ParentDutyKey,
    Path {} start good ∧ Path r start bad ∧
    good.fleet.fleet.engine.cancelledChoices oldDuty = some .childMoved ∧
    (∃ notice, good.fleet.fleet.engine.owed newDuty = some notice) ∧
    bad.fleet.fleet.engine.decisions oldDuty = some .replanChild ∧ bad.fleet.fleet.engine.owed newDuty = none

theorem staleParentCounterexample : staleParent { fleet := .staleParentChoice } := by
  obtain ⟨good, cancelled, owed, _, bad, applied, missed, _⟩ :=
    TimedFleet.ParentControls.reparentedChildDispositionControl
  exact ⟨_, _, _, _, _, fleetTraceEmbeds (rules := {}) good merge mode,
    fleetTraceEmbeds (rules := { fleet := .staleParentChoice }) bad merge mode,
    cancelled, ⟨_, owed⟩, applied, missed⟩

def answeredWait (r : Rules) : Prop :=
  ∃ initial good : State, ∃ bad : Run r, Path {} initial good ∧ bad.state 0 = initial ∧
    good.fleet.fleet.admission.wanted ⟨0, 0⟩ ∧
    ∀ n, (bad.state n).fleet.fleet.engine.world.daemon.personWaits 0 = some 3

theorem answeredWaitCounterexample : answeredWait { fleet := .dropsWake } := answeredWaitRunnerControl

def forcedRefusal (r : Rules) : Prop :=
  ∃ good : Run {}, ∃ bad : Run r, ∃ req : TerminalRequest,
    good.state 0 = bad.state 0 ∧ req.ready (bad.state 0).fleet.fleet.engine.world ∧
    good.event 0 = bad.event 0 ∧ req.completed (good.state 1).fleet.fleet.engine.world ∧
    ∀ n, ¬ req.completed (bad.state n).fleet.fleet.engine.world

theorem forcedRefusalCounterexample : forcedRefusal { fleet := .refusesReadyClose } :=
  refusesAuthorizedCloseRunnerControl

def foreignRank (r : Rules) : Prop :=
  ∃ before good bad : State, Path {} before good ∧ Path r before bad ∧
    Step r before .daemon (.fleet (.base (.engine (.engine (.rankCommitted 0))))) bad ∧
    bad.fleet.read (.core .committedRank) ≠ before.fleet.read (.core .committedRank)

theorem foreignRankCounterexample : foreignRank { fleet := .writesForeignRank } := foreignRankRunnerControl

def staleBase (r : Rules) : Prop :=
  ∃ before good bad : State, ∃ reason : OpaqueMerge.Refusal, ∃ landing : OpaqueMerge.Landing,
    Path {} before good ∧ Path r before bad ∧
    good.merge.phase = .refused reason ∧ bad.merge.phase = .landed landing ∧ ¬ landing.safe

theorem staleBaseCounterexample : staleBase { merge := .ignoresTestedBase } := by
  obtain ⟨start, good, bad, reason, landing, _, _, correct, mutant, refused, landed, unsafeLand⟩ :=
    (protectedMergeControls { fleet := { engine := { world := {} } } } mode).1
  exact ⟨start, good, bad, reason, landing, correct, mutant, refused, landed, unsafeLand⟩

abbrev undeliveredClose := WrongCloseRunnerControl
theorem undeliveredCloseCounterexample : undeliveredClose { fleet := .acceptsUndelivered } :=
  undeliveredCloseRunnerControl

abbrev olderCheck := WrongCloseRunnerControl
theorem olderCheckCounterexample : olderCheck { fleet := .creditsOldCheck } :=
  olderCheckRunnerControl

def staleRelease (r : Rules) : Prop :=
  ∃ before good bad : State, Path {} before good ∧ Path r before bad ∧
    good.fleet.fleet.release = .ready 2 ∧ bad.fleet.fleet.release = .ready 1

theorem staleReleaseCounterexample : staleRelease { fleet := .staleReleaseCompletion } := staleReleaseRunnerControl

def epochRetirement (r : Rules) : Prop :=
  ∃ start viewed ended premature : State,
    Path {} start viewed ∧ Step {} viewed .daemon (.gap (.endObsolete 5)) ended ∧
    (ended.fleet.fleet.engine.world.daemon.attempts 5).map (·.phase) = some .ended ∧
    Path r start premature ∧ Step r viewed .daemon (.gap (.fleet (.start ⟨0, 1⟩ 8))) premature ∧
    premature.fleet.fleet.engine.world.daemon.attempts 8 = some ⟨⟨0, 1⟩, .architect, .pending⟩ ∧
    ∃ cursor, viewed.gap = some cursor ∧ ¬ (cursor.withFleet viewed.fleet).beforeNewAct ⟨0, 1⟩

theorem epochRetirementCounterexample : epochRetirement { gap := .countsActBeforeRetirement } :=
  epochRetirementControl merge mode

def lastSlot (r : Rules) : Prop :=
  ∃ before good bad : State, Path {} before good ∧ Path r before bad ∧
    good.fleet.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩) ∧ good.fleet.fleet.occupied.length = 1 ∧
    bad.fleet.fleet.grantReplies 3 = some (.committed ⟨0, 2⟩) ∧
    bad.fleet.fleet.grantReplies 4 = some (.committed ⟨0, 2⟩) ∧
    bad.fleet.fleet.engine.capacity < bad.fleet.fleet.occupied.length

theorem lastSlotCounterexample : lastSlot { fleet := .oversubscribes } := lastSlotRunnerControl

def directWorking (r : Rules) : Prop :=
  ∃ start good bad : State, Path {} start good ∧ Path r start bad ∧
    (∃ reservation ∈ good.fleet.fleet.occupied, reservation.key = ⟨0, 0⟩) ∧
    good.fleet.results 8 = some (.running 0) ∧ bad.fleet.fleet.occupied = [] ∧
    bad.fleet.results 8 = some (.running 0)

theorem directWorkingCounterexample : directWorking { admission := .startsWithoutReservation } :=
  directWorkingControl merge mode

def unsolicitedWorker (r : Rules) : Prop :=
  ∃ first before bad : State, Path {} first before ∧ Path r first bad ∧
    (∀ req, before.fleet.fleet.engine.world.dispatch.work 0 req = none) ∧
    bad.fleet.fleet.engine.world.daemon.attempts 9 = some ⟨⟨0, 0⟩, .worker, .running⟩ ∧
    (∀ req, bad.fleet.fleet.engine.world.dispatch.work 0 req = none)

theorem unsolicitedWorkerCounterexample : unsolicitedWorker { fleet := .startsUnrequestedWorker } :=
  unsolicitedWorkerRunnerControl

def request (r : Rules) : Prop :=
  let ready := attachRequest RequestTransport.accepted merge mode
  let refused := attachRequest RequestTransport.refused merge mode
  let pending := RequestTransport.pending
  let lost := RequestTransport.lost
  let refusedSeen := RequestTransport.seen .preconditionFailed
  (Path {} (ready pending) (ready (RequestTransport.seen .committed)) ∧
    Path r (ready pending) (ready lost) ∧
    Step r (ready lost) .daemon (.request (.retry 6)) (ready RequestTransport.retried) ∧ ¬ lost.retryValid 6) ∧
  (Path {} (refused pending) (refused refusedSeen) ∧
    Path r (refused pending) (refused refusedSeen) ∧
    Step r (refused refusedSeen) .daemon (.request (.retry 5)) (refused refusedSeen) ∧
    ¬ refusedSeen.retryValid 5)

theorem requestCounterexample : request { request := .removesRetryContract } := requestControl merge mode

def wronglyRanked (r : Rules) : Prop :=
  ∃ start good bad : State, Path {} start good ∧ Path r start bad ∧
    good.fleet.fleet.engine.world.daemon.slots = [0] ∧ bad.fleet.fleet.engine.world.daemon.slots = [1]

theorem wronglyRankedCounterexample : wronglyRanked { admission := .missesProtectedVerdict } :=
  protectedDeliveryControl merge mode

def staleGap (r : Rules) : Prop :=
  ∃ start stopped : State, Path {} start stopped ∧
    (stopped.fleet.fleet.engine.world.daemon.attempts 5).map (·.phase) = some .ended ∧
    ∃ bad : Run r, Path r start (bad.state 0) ∧ ∀ n,
      (TimedFleet.GapControls.Snapshot.read (bad.state n).fleet).issues 0 = some (.todo, 1) ∧
      ((bad.state n).gap.map fun c => c.observed.issues 0) = some (some (.in_progress, 0)) ∧
      ∃ attempt, (bad.state n).fleet.fleet.engine.world.daemon.attempts 5 = some attempt ∧
        attempt.phase = .running ∧ attempt.key.epoch = 0

theorem staleGapCounterexample : staleGap { gap := .losesGapSnapshot } := stopResumeGapControl merge mode

def misroutedNotice (r : Rules) : Prop :=
  ∃ start good bad : State, ∃ duty : ParentDutyKey,
    Path {} start good ∧ Path r start bad ∧
    (∃ notice, good.fleet.fleet.engine.owed duty = some notice) ∧
    bad.fleet.fleet.engine.owed duty = none ∧ bad.fleet.fleet.engine.world.daemon.exhausted = [duty.child]

theorem misroutedNoticeCounterexample : misroutedNotice { fleet := .sendsIssueNoticeToController } := by
  obtain ⟨good, owed, _, bad, mutant, route, _, missed⟩ := TimedFleet.ParentControls.wrongIssueNoticeRecipientControl
  exact ⟨_, _, _, _, fleetTraceEmbeds (rules := {}) good merge mode,
    fleetTraceEmbeds (rules := { fleet := .sendsIssueNoticeToController }) mutant merge mode,
    ⟨_, owed⟩, missed, route⟩

def gitRead (r : Rules) : Prop :=
  ∃ before after : State, ∃ id,
    Step {} before .daemon (.fleet (.send id)) after ∧
    Step r before .daemon (.fleet (.send id)) after ∧
    ∃ other : OpaqueMerge.State, Path {} before { after with merge := other } ∧
      Path r before { before with merge := other } ∧
      (∀ t, ¬ Step r { before with merge := other } .daemon (.fleet (.send id)) t)

theorem gitReadCounterexample : gitRead { readsGitBeforeSend := true } := daemonGitReadControl mode

def missingCascade (r : Rules) : Prop :=
  ∃ start ended missed : State,
    Path {} start ended ∧ (ended.fleet.fleet.engine.world.dispatch.issues 1).map (·.row.basis.epoch) = some 1 ∧
    (ended.fleet.fleet.engine.world.daemon.attempts 6).map (·.phase) = some .ended ∧
    Path r start missed ∧ (missed.fleet.fleet.engine.world.dispatch.issues 1).map (·.row.basis.epoch) = some 0 ∧
    (missed.fleet.fleet.engine.world.daemon.attempts 6).map (·.phase) = some .running

theorem missingCascadeCounterexample : missingCascade { fleet := .stopsParentOnly } := parentStopCascadeControl merge mode

def modeSwitch (r : Rules) : Prop :=
  ∃ start before after : State, ∃ owner event,
    Path {} start before ∧ Path r start after ∧ Step r before owner (.mode event) after ∧
    ¬ OpaqueModeDrain.OneDeciderStep before.mode event after.mode

theorem modeSwitchCounterexample : modeSwitch { mode := .uncheckedEpoch } := by
  obtain ⟨start, before, after, owner, event, _, good, bad, _, _, moved, wrong⟩ := (opaqueModeControls merge).1
  exact ⟨start, before, after, owner, event, good, bad, moved, wrong⟩

def stoppedRetry (r : Rules) : Prop :=
  ∃ first due replaced : State, Path {} first due ∧ Path {} first replaced ∧
    due.fleet.fleet.engine.failures 8 = some .firstTurnTimedOut ∧
    LiveOrReplacing replaced.fleet.fleet.engine.world ⟨0, 0⟩ ∧
    ∃ bad : Run r, Path r first (bad.state 0) ∧
      ∀ n, bad.event n = .fleet (.start ⟨0, 0⟩ 9) ∧
        ¬ LiveOrReplacing (bad.state n).fleet.fleet.engine.world ⟨0, 0⟩

theorem stoppedRetryCounterexample : stoppedRetry { fleet := .skipsArchitectRecovery } := by
  obtain ⟨first, _, _, _, due, replaced, _, start, advance, timeout, recorded, _, later, retry, _, _⟩ :=
    TimedFleet.timeoutAndUniqueReplacementTrace
  let stopped : TimedFleet.Audit.Run .skipsArchitectRecovery := {
    state _ := due
    owner _ := .daemon
    event _ := .start ⟨0, 0⟩ 9
    valid _ := .skipsArchitectRecovery _ _ _ _ rfl retry }
  have steps (v : TimedFleet.Audit.Variant) : Fleet.Path (TimedFleet.Audit.MoveWith v) first due :=
    .next (.next (.next (.next .initial (.native start)) (.native advance)) (.native timeout)) (.native later)
  have original := fleetTraceEmbeds (rules := {}) (steps _) merge mode
  have replacement : LiveOrReplacing replaced.fleet.engine.world ⟨0, 0⟩ := by
    cases retry
    cases ‹Fleet.Step _ _ _ _›
    cases ‹V7.Step _ _ _ _›
    exact ⟨9, ⟨⟨0, 0⟩, .architect, .pending⟩, rfl, rfl, rfl, Or.inr rfl⟩
  have empty : ¬ LiveOrReplacing due.fleet.engine.world ⟨0, 0⟩ := by
    cases retry
    assumption
  have persisted : due.fleet.engine.failures 8 = some .firstTurnTimedOut := by
    cases later
    exact recorded
  exact ⟨_, _, _, original, fleetTraceEmbeds (rules := {}) (.next (steps _) (.native retry)) merge mode,
    persisted, replacement, embedFleetRun stopped merge mode,
    fleetTraceEmbeds (rules := { fleet := .skipsArchitectRecovery }) (steps _) merge mode, fun _ => ⟨rfl, empty⟩⟩

def missingReportDuty (r : Rules) : Prop :=
  ∃ start good bad : State, ∃ report : AuthoredReport,
    Path {} start good ∧ Path r start bad ∧
    good.fleet.fleet.engine.world.dispatch.recordedReports 4 = some report ∧
    bad.fleet.fleet.engine.world.dispatch.recordedReports 4 = some report ∧
    good.fleet.fleet.engine.world.dispatch.obligations 3 = some ⟨⟨0, 0⟩, 0, 1⟩ ∧
    bad.fleet.fleet.engine.world.dispatch.obligations 3 = none

theorem missingReportDutyCounterexample : missingReportDuty { fleet := .dropsReportObligation } := by
  obtain ⟨_, _, _, good, bad, ghi, bhi, owed, missed⟩ := RequestTransport.reportObligationControl
  exact ⟨_, _, _, _, fleetTraceEmbeds (rules := {}) good merge mode,
    fleetTraceEmbeds (rules := { fleet := .dropsReportObligation }) bad merge mode, ghi, bhi, owed, missed⟩

def unapprovedLateReport (r : Rules) : Prop :=
  ∃ start good bad : State, ∃ report : AuthoredReport, ∃ issue : Issue,
    Path {} start good ∧ Path r start bad ∧
    good.fleet.fleet.workReplies 5 = some .preconditionFailed ∧
    bad.fleet.fleet.engine.world.dispatch.recordedReports 4 = some report ∧
    ¬ bad.fleet.fleet.engine.world.reportMayCommit 4 report issue

theorem unapprovedLateReportCounterexample : unapprovedLateReport { fleet := .acceptsUnapprovedLateReport } := by
  obtain ⟨_, _, _, good, bad, _, denied, credited, unapproved⟩ := RequestTransport.lateReportControl
  exact ⟨_, _, _, _, _, fleetTraceEmbeds (rules := {}) good merge mode,
    fleetTraceEmbeds (rules := { fleet := .acceptsUnapprovedLateReport }) bad merge mode,
    denied, credited, unapproved⟩

def deadlineReset (r : Rules) : Prop :=
  ∃ first original mutant : State,
    Path {} first original ∧ Path r first mutant ∧ original.fleet.now = mutant.fleet.now ∧
    (original.fleet.fleet.engine.world.dispatch.obligations 3).map (·.deadline) = some original.fleet.now ∧
    (mutant.fleet.fleet.engine.world.dispatch.obligations 3).map (·.deadline) = some (mutant.fleet.now + 1)

theorem deadlineResetCounterexample : deadlineReset { fleet := .restartsDeadlineOnActivity } := by
  obtain ⟨_, _, _, good, bad, same, due, changed⟩ := RequestTransport.unrelatedActivityDeadlineControl
  exact ⟨_, _, _, fleetTraceEmbeds (rules := {}) good merge mode,
    fleetTraceEmbeds (rules := { fleet := .restartsDeadlineOnActivity }) bad merge mode, same, due, changed⟩

def overdueParent (r : Rules) : Prop :=
  ¬ TimedFleet.ParentCapacityControls.OwesUnderFairness r.parent ∧
  ∃ start due owing : State, ∃ duty : ParentDutyKey, ∃ limit,
    Path {} start due ∧ Path {} due owing ∧
    (∃ notice, owing.fleet.fleet.engine.owed duty = some notice) ∧
    Path r start due ∧ ∃ bad : Run r, bad.state 0 = due ∧ ∀ n,
      TimedFleet.ParentCapacityControls.overdueAt (bad.state n).fleet duty limit ∧
      (bad.state n).fleet.fleet.occupied = due.fleet.fleet.occupied ∧
      (bad.state n).fleet.fleet.engine.owed duty = none

theorem liftOverdueParent {init due : TimedFleet.State} {duty : ParentDutyKey} {limit : Nat}
    (control : TimedFleet.ParentCapacityControls.Control init due duty limit) :
    overdueParent { parent := .dropsOverdueChildDuty } := by
  obtain ⟨owing, delivered, recorded, _⟩ := control.durable
  obtain ⟨bad, same, _, _, stuck⟩ := control.stuck
  exact ⟨control.breaksFairOwing, _, _, _, duty, limit,
    parentCapacityTraceEmbeds (rules := {}) control.original merge mode,
    parentCapacityTraceEmbeds (rules := {}) delivered merge mode, recorded,
    parentCapacityTraceEmbeds (rules := { parent := .dropsOverdueChildDuty }) control.mutant merge mode,
    embedParentCapacityRun bad merge mode,
    congrArg (fun s : TimedFleet.State => (⟨s, merge, mode, none, none, none, {}⟩ : State)) same,
    fun n => ⟨(stuck n).1, (stuck n).2.1, (stuck n).2.2.2⟩⟩

theorem overdueParentCounterexample : overdueParent { parent := .dropsOverdueChildDuty } :=
  liftOverdueParent TimedFleet.ParentCapacityControls.OneSlot.control

theorem wakingParentCounterexample : overdueParent { parent := .dropsOverdueChildDuty } :=
  liftOverdueParent TimedFleet.ParentCapacityControls.WakingParents.control

theorem productiveHolderCounterexample : overdueParent { parent := .dropsOverdueChildDuty } :=
  liftOverdueParent TimedFleet.ParentCapacityControls.ProductiveHolder.control

end Engine.V7.RuleRunner.ControlProofs
