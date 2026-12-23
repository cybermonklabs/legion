import Engine.Proofs.R12b2.ClockPolicy

namespace Engine.V7.Contracts.Proofs.R12b2

set_option linter.unusedSimpArgs false

open Engine.V6 TimedFleet FairContinuation

def AttemptsEnded (f : TimedFleet.State) : Prop :=
  ∀ id attempt, f.fleet.engine.world.daemon.attempts id = some attempt → attempt.phase = .ended

structure FleetAttemptOffersClosed (f : TimedFleet.State) : Prop where
  noPending : ∀ id ticket, ¬ f.pending id ticket
  noNudge : ∀ id t, ¬ Move f.fleet.engine.world .daemon (.nudgeArchitect id) t

theorem AttemptsEnded.fleetOffers {f : TimedFleet.State} (ended : AttemptsEnded f) :
    FleetAttemptOffersClosed f := by
  constructor
  · intro id ticket present
    cases ended id _ present.2.2
  · intro id _ step
    cases step
    obtain ⟨attempt, key, running⟩ :
        ∃ id key, f.fleet.engine.world.daemon.attempts id = some ⟨key, .architect, .running⟩ :=
      ⟨_, _, by assumption⟩
    cases ended attempt _ running

def EmptyDialogue (f : TimedFleet.State) : Prop × Prop :=
  ((∀ issue, f.fleet.engine.world.daemon.personWaits issue = none),
   (∀ id, f.fleet.engine.world.agents.personAskIntents id = none))

structure FleetDialogueClosed (f : TimedFleet.State) : Prop where
  noWake : ∀ issue id, f.fleet.engine.world.daemon.personWaits issue = some id →
    f.fleet.engine.world.dispatch.personAnswers id = none
  noCommit : ∀ id ask, f.fleet.engine.world.agents.personAskIntents id = some ask →
    f.fleet.engine.world.dispatch.personAsks id ≠ none

/-- Stored receipts and ended attempts may remain after their handlers have
settled. Each field excludes an actual precondition of a queued service. -/
structure NoQueuedFleetWork (f : TimedFleet.State) (attemptFrame : Prop := AttemptsEnded f)
    (dialogue : Prop × Prop := EmptyDialogue f) where
  attemptsEnded : attemptFrame
  waiters : dialogue.1
  noWorkOffer : ∀ duty : DispatchDuty, ¬ duty.effect.ready f.fleet.engine.world
  askIntents : dialogue.2
  noCandidate : ∀ issue row route, ¬ f.fleet.admission.candidate issue row route
  noOverdue : ∀ (key : ParentDutyKey) since, f.fleet.engine.eligibleSince key.child = some since →
    ¬ key.current f.fleet.engine.world
  noFailedChild : ∀ (key : ParentDutyKey) retry, f.fleet.engine.retries key.child = some retry →
    ¬ key.current f.fleet.engine.world
  pendingSettled : ∀ key duty, f.fleet.engine.pending key = some duty →
    f.fleet.engine.refused key ≠ none ∧ ¬ key.current f.fleet.engine.world
  noOwed : ∀ key, f.fleet.engine.owed key = none
  noParentChoice : ∀ key, f.fleet.engine.parentChoices key = none
  noParentDecision : ∀ key, f.fleet.engine.decisions key = none
  noRelease : ∀ r : Admission.Reservation, r ∈ f.fleet.occupied →
    ¬ ((∃ why, f.fleet.grantReplies r.id = some (.refused why)) ∨
      ∃ x, f.fleet.engine.world.dispatch.issues r.key.issue = some x ∧
        (x.key r.key.issue ≠ r.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
          x.row.status = .icebox ∨ x.row.status = .triage))
  noReleaseActor : f.releaseActor = none
  grantsSettled : ∀ id res, f.fleet.grants id = some res → f.fleet.grantReplies id ≠ none
  workSettled : ∀ id req, f.fleet.workRequests id = some req → f.fleet.workReplies id ≠ none
  terminalSettled : ∀ id req, f.fleet.finalRequests id = some req → f.fleet.finalReplies id ≠ none

theorem NoQueuedFleetWork.emptyDialogueClosed {f : TimedFleet.State} {frame : Prop}
    (empty : NoQueuedFleetWork f frame) : FleetDialogueClosed f := by
  constructor
  · intro issue _ found
    rw [empty.waiters issue] at found
    cases found
  · intro id _ found
    rw [empty.askIntents id] at found
    cases found

def DaemonFleetNeed (e : TimedFleet.Event) : Prop :=
  DaemonHandler e ∨ match e with | .start .. | .base (.work (.enqueue ..)) => True | _ => False

def DispatchFleetNeed (e : TimedFleet.Event) : Prop :=
  DispatchHandler e ∨ match e with | .base (.engine (.engine (.commitAsk _))) => True | _ => False

def FleetLaunch : TimedFleet.Event → Prop
  | .start .. | .worker .. => True
  | _ => False

theorem noCandidateWithoutEligibility {f : TimedFleet.State} (empty : ∀ i, f.fleet.eligibility i = none)
    (i : IssueId) (row : Issue) (route : Admission.Route) : ¬ f.fleet.admission.candidate i row route := by
  intro h
  have seen : f.fleet.eligibility i = some ⟨row.row.basis, true⟩ := h.1.2.2
  rw [empty] at seen
  cases seen

theorem noWorkReadyWithoutSources (w : World) (noReport : ∀ id, w.agents.reports id = none)
    (noOwed : ∀ id, w.dispatch.obligations id = none) (duty : DispatchDuty) :
    ¬ duty.effect.ready w := by
  cases duty with
  | deliver id =>
    rintro ⟨_, _, wrote, _⟩
    rw [noReport] at wrote
    cases wrote
  | commit id decision =>
    rintro ⟨_, _, _, found, _⟩
    rw [noOwed] at found
    cases found

private theorem noDaemonBase {f : TimedFleet.State} {frame : Prop} {dialogue : Prop × Prop}
    (empty : NoQueuedFleetWork f frame dialogue) (attempts : FleetAttemptOffersClosed f)
    (dialog : FleetDialogueClosed f)
    {action : Fleet.Action} {next : Fleet.State}
    (move : Fleet.Step f.fleet .daemon action next) (guard : f.baseGuard action)
    (selected : DaemonFleetNeed (.base action)) : False := by
  cases action <;> try simp [DaemonFleetNeed, DaemonHandler] at selected
  case admission action =>
    cases action <;> try simp [DaemonFleetNeed, DaemonHandler] at selected
    case reserve =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      exact empty.noCandidate _ _ _ (by assumption)
    case release =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      exact empty.noRelease _ (by assumption) (by assumption)
  case work action =>
    cases action <;> try simp [DaemonFleetNeed, DaemonHandler] at selected
    cases move
    cases ‹WorkStep _ _ _ _›
    exact empty.noWorkOffer _ (by assumption)
  case engine action =>
    cases action <;> try simp [DaemonFleetNeed, DaemonHandler] at selected
    case enqueue =>
      cases move
      cases ‹V7.Step _ _ _ _› <;> expose_names
      · exact empty.noOverdue _ _ queued (by assumption)
      · exact empty.noFailedChild _ _ recorded (by assumption)
    case engine event =>
      cases event <;> try simp [DaemonFleetNeed, DaemonHandler] at selected
      case wakePersonWait =>
        obtain ⟨id, _, _, found, answered, _⟩ := guard
        rw [dialog.noWake _ id found] at answered
        cases answered
      case nudgeArchitect =>
        cases move
        cases ‹V7.Step _ _ _ _›
        exact attempts.noNudge _ _ (by assumption)

private theorem noNeededDaemonFleetStepWith {f t : TimedFleet.State} {frame : Prop} {dialogue : Prop × Prop}
    (empty : NoQueuedFleetWork f frame dialogue) (attempts : FleetAttemptOffersClosed f)
    (dialog : FleetDialogueClosed f)
    {e : TimedFleet.Event} (move : TimedFleet.Step f .daemon e t)
    (notLaunch : ¬ FleetLaunch e) : ¬ DaemonFleetNeed e := by
  intro selected
  cases move
  case base => exact noDaemonBase empty attempts dialog (by assumption) (by assumption) selected
  case start => exact notLaunch trivial
  case worker => exact notLaunch trivial
  case send => exact attempts.noPending _ _ (by assumption)
  case timeout => exact attempts.noPending _ _ (by assumption)
  case retire => exact attempts.noPending _ _ (by assumption)
  case finishRelease =>
    obtain ⟨_, found⟩ : ∃ actor, f.releaseActor = some actor := ⟨_, by assumption⟩
    rw [empty.noReleaseActor] at found
    cases found
  all_goals simp [DaemonFleetNeed, DaemonHandler] at selected

theorem noNeededDaemonFleetStep {f t : TimedFleet.State} (empty : NoQueuedFleetWork f)
    {e : TimedFleet.Event} (move : TimedFleet.Step f .daemon e t)
    (notLaunch : ¬ FleetLaunch e) : ¬ DaemonFleetNeed e :=
  noNeededDaemonFleetStepWith empty empty.attemptsEnded.fleetOffers empty.emptyDialogueClosed move notLaunch

private theorem noDispatchBase {f : TimedFleet.State} {frame : Prop} {dialogue : Prop × Prop}
    (empty : NoQueuedFleetWork f frame dialogue) (dialog : FleetDialogueClosed f)
    {action : Fleet.Action} {next : Fleet.State}
    (move : Fleet.Step f.fleet .dispatch action next) (selected : DispatchFleetNeed (.base action)) : False := by
  cases action <;> try simp [DispatchFleetNeed, DispatchHandler] at selected
  case admission action =>
    cases action <;> try simp [DispatchFleetNeed, DispatchHandler] at selected
    cases move
    cases ‹Admission.Step _ _ _ _›
    exact empty.grantsSettled _ _ (by assumption) (by assumption)
  case work action =>
    cases action <;> try simp [DispatchFleetNeed, DispatchHandler] at selected
    cases move
    cases ‹WorkStep _ _ _ _› <;> expose_names <;> exact empty.workSettled id _ sent pending
  case terminal action =>
    cases action <;> try simp [DispatchFleetNeed, DispatchHandler] at selected
    cases move
    cases ‹TerminalStep _ _ _ _› <;> expose_names <;> exact empty.terminalSettled _ _ sent pending
  case engine action =>
    cases action <;> try simp [DispatchFleetNeed, DispatchHandler] at selected
    case engine event =>
      cases event <;> try simp [DispatchFleetNeed, DispatchHandler] at selected
      cases move
      cases ‹V7.Step _ _ _ _›
      cases ‹Move _ _ _ _›
      obtain ⟨_, _, found⟩ : ∃ id ask, f.fleet.engine.world.agents.personAskIntents id = some ask :=
        ⟨_, _, by assumption⟩
      exact dialog.noCommit _ _ found (by assumption)
    all_goals
      cases move
      cases ‹V7.Step _ _ _ _› <;> expose_names <;> first
        | exact (empty.pendingSettled _ _ (by assumption : f.fleet.engine.pending _ = some _)).1 (by assumption)
        | exact (empty.pendingSettled _ _ (by assumption : f.fleet.engine.pending _ = some _)).2 (by assumption)
        | (rw [empty.noParentChoice] at sent; cases sent)
        | (rw [empty.noParentDecision] at decided; cases decided)
        | (rw [empty.noOwed] at received; cases received)

private theorem noNeededDispatchFleetStepWith {f t : TimedFleet.State} {frame : Prop} {dialogue : Prop × Prop}
    (empty : NoQueuedFleetWork f frame dialogue) (dialog : FleetDialogueClosed f)
    {e : TimedFleet.Event} (move : TimedFleet.Step f .dispatch e t) : ¬ DispatchFleetNeed e := by
  intro selected
  cases move
  exact noDispatchBase empty dialog (by assumption) selected

theorem noNeededDispatchFleetStep {f t : TimedFleet.State} {frame : Prop} (empty : NoQueuedFleetWork f frame)
    {e : TimedFleet.Event} (move : TimedFleet.Step f .dispatch e t) : ¬ DispatchFleetNeed e :=
  noNeededDispatchFleetStepWith empty empty.emptyDialogueClosed move

#print axioms noNeededDaemonFleetStep
#print axioms noNeededDispatchFleetStep

structure NoQueuedNativeWork (s : RuleRunner.State) (attemptFrame : Prop := AttemptsEnded s.fleet)
    (dialogue : Prop × Prop := EmptyDialogue s.fleet)
    extends NoQueuedFleetWork s.fleet attemptFrame dialogue where
  noGap : s.gap = none
  noRequest : s.request = none
  noReady : ∀ id, s.native.savedReady id = none
  noFailure : ∀ attempt, s.native.duties.failures attempt = none
  noOutcome : ∀ key, s.native.finalization.outcomes key = none
  noRecord : ∀ key, s.native.finalization.recorded key = none
  noChoice : ∀ key since, ¬ s.native.choice.candidate key since
  nativeProcess : ∀ issue, (s.native.drain.ledger s.fleet issue).process ≠ .crashed
  attachedProcess : s.mode.process ≠ .crashed

private def SettledFleetVariant (v : Audit.Variant) : Prop :=
  v = .original ∨ v = .redeliversWorkerFirstTurn ∨ v = .acceptsUnapprovedLateReport ∨
    v = .delaysStopIntake ∨ v = .sendsIssueNoticeToController ∨ v = .restartsWorkerProgressOnHeartbeat ∨
    v = .stopsParentOnly ∨ v = .restartsDeadlineOnActivity ∨ v = .renudgesAfterRetention ∨
    v = .ignoresSpentWorkerBudget ∨ v = .dropsSilentReplacement

structure SettledProfile (rules : Rules) : Prop where
  fleet : SettledFleetVariant rules.fleet
  admission : rules.admission = .original
  parent : rules.parent = .original

private theorem settledFleetMove {v s t p e}
    (profile : SettledFleetVariant v)
    (settled : NoQueuedFleetWork s) (move : Audit.MoveWith v s p e t) :
    TimedFleet.Step s p e t ∨ ∃ i, e = .base (.admission (.eligibility i)) := by
  rcases profile with rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl | rfl
  · exact Or.inl (Audit.originalStep move)
  · cases move <;> first | exact Or.inl (by assumption) | contradiction | cases ‹Audit.CloseEvidenceWith .redeliversWorkerFirstTurn _ _›
  · cases move <;> try (first | exact Or.inl (by assumption) | contradiction | cases ‹Audit.CloseEvidenceWith .acceptsUnapprovedLateReport _ _›)
    case acceptsUnapprovedLateReport =>
      cases ‹TimedFleet.Step _ _ _ _›
      cases ‹Fleet.Step _ _ _ _›
      cases ‹WorkStep _ _ _ _› <;> expose_names <;>
        exact False.elim (settled.workSettled _ _ sent pending)
  · cases move <;> first | exact Or.inl (by assumption) | contradiction | cases ‹Audit.CloseEvidenceWith .delaysStopIntake _ _›
  · cases move <;> try (first | exact Or.inl (by assumption) | contradiction | cases ‹Audit.CloseEvidenceWith .sendsIssueNoticeToController _ _›)
    case sendsIssueNoticeToController =>
      cases ‹TimedFleet.Step _ _ _ _›
      cases ‹Fleet.Step _ _ _ _›
      cases ‹V7.Step _ _ _ _› <;> expose_names <;>
        first | exact False.elim (settled.noOverdue _ _ queued (by assumption))
              | exact False.elim (settled.noFailedChild _ _ recorded (by assumption))
  · cases move <;> first | exact Or.inl (by assumption) | contradiction | cases ‹Audit.CloseEvidenceWith .restartsWorkerProgressOnHeartbeat _ _›
  · cases move <;> try (first | exact Or.inl (by assumption) | contradiction | cases ‹Audit.CloseEvidenceWith .stopsParentOnly _ _›)
    case stopsParentOnly =>
      exact False.elim (settled.terminalSettled _ _ (by assumption) (by assumption))
  · cases move <;> first
    | exact Or.inl (by assumption)
    | contradiction
    | cases ‹Audit.CloseEvidenceWith .restartsDeadlineOnActivity _ _›
    | exact Or.inr ⟨_, rfl⟩
  · cases move <;> try (first | exact Or.inl (by assumption) | contradiction | cases ‹Audit.CloseEvidenceWith .renudgesAfterRetention _ _›)
    case renudgesAfterRetention =>
      cases ‹TimedFleet.Step _ _ _ _›
      cases ‹Fleet.Step _ _ _ _›
      cases ‹V7.Step _ _ _ _›
      cases ‹Move _ _ _ _›
      obtain ⟨attempt, key, running⟩ :
          ∃ id key, s.fleet.engine.world.daemon.attempts id = some ⟨key, .architect, .running⟩ :=
        ⟨_, _, by assumption⟩
      cases settled.attemptsEnded attempt _ running
  · cases move <;> first | exact Or.inl (by assumption) | contradiction | cases ‹Audit.CloseEvidenceWith .ignoresSpentWorkerBudget _ _›
  · cases move <;> first | exact Or.inl (by assumption) | contradiction | cases ‹Audit.CloseEvidenceWith .dropsSilentReplacement _ _›

theorem bareFleetProjection {rules s t p e}
    (admission : rules.admission = .original) (parent : rules.parent = .original)
    (native : ∀ {a label f}, Audit.MoveWith rules.fleet s.fleet a label f →
      TimedFleet.Step s.fleet a label f ∨ ∃ i, label = .base (.admission (.eligibility i)))
    (move : RuleRunner.Step rules s p (.fleet e) t) :
    TimedFleet.Step s.fleet p e t.fleet ∨ e = .base (.admission .external) ∨
      ∃ issue, e = .base (.admission (.eligibility issue)) := by
  have observed {f g event} (read : AdmissionControls.DispatchObservation f event g) :
      event = .base (.admission .external) ∨ ∃ issue, event = .base (.admission (.eligibility issue)) := by
    cases read
    · exact Or.inl rfl
    · exact Or.inr ⟨_, rfl⟩
  cases move with
  | fleet actual _ _ _ _ _ _ =>
    rcases native actual with step | read
    · exact Or.inl step
    · exact Or.inr (Or.inr read)
  | admission actual _ _ _ _ _ _ =>
    rw [admission] at actual
    cases actual <;> first | exact Or.inl (by assumption) | exact Or.inr (observed (by assumption)) | contradiction
  | parent actual _ _ _ _ _ =>
    rw [parent] at actual
    cases actual <;> first | exact Or.inl (by assumption) | exact Or.inr (observed (by assumption)) | contradiction
  | dropChildFailureDuty =>
    have impossible := parent.symm.trans (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases impossible

private theorem noLaunchOnEmptySlots {s : RuleRunner.State} {e}
    (empty : s.fleet.fleet.occupied = []) (launch : FleetLaunch e)
    (projection : (∃ f, TimedFleet.Step s.fleet .daemon e f) ∨ e = .base (.admission .external) ∨
      ∃ i, e = .base (.admission (.eligibility i))) : False := by
  rcases projection with ⟨_, actual⟩ | rfl | ⟨_, rfl⟩
  ·
    cases e <;> try exact (show False from launch)
    all_goals
      cases actual
      cases ‹Fleet.Step _ _ _ _›
      obtain ⟨_, _, held, _, _⟩ := (by assumption : s.fleet.fleet.startsOpen ∧ s.fleet.fleet.hasAdmittedSlot _)
      rw [empty] at held
      cases held
  · exact launch
  · exact launch

theorem noLaunchWithNoSlot {v s t e} (empty : s.fleet.fleet.occupied = [])
    (move : RuleRunner.Step { mode := v } s .daemon (.fleet e) t) (launch : FleetLaunch e) : False := by
  rcases bareFleetProjection rfl rfl (fun h => Or.inl (Audit.originalStep h)) move with actual | observed
  · exact noLaunchOnEmptySlots empty launch (Or.inl ⟨_, actual⟩)
  · exact noLaunchOnEmptySlots empty launch (Or.inr observed)

theorem noSettledLaunchWithNoSlot {rules s t e} (profile : SettledProfile rules)
    (settled : NoQueuedFleetWork s.fleet) (empty : s.fleet.fleet.occupied = [])
    (move : RuleRunner.Step rules s .daemon (.fleet e) t) (launch : FleetLaunch e) : False := by
  rcases bareFleetProjection profile.admission profile.parent (settledFleetMove profile.fleet settled) move with actual | observed
  · exact noLaunchOnEmptySlots empty launch (Or.inl ⟨_, actual⟩)
  · exact noLaunchOnEmptySlots empty launch (Or.inr observed)

private theorem noSelectedTimed {rules s t e event p} {frame : Prop} {dialogue : Prop × Prop}
    (profile : SettledProfile rules) (empty : NoQueuedNativeWork s frame dialogue)
    (attempts : FleetAttemptOffersClosed s.fleet) (dialog : FleetDialogueClosed s.fleet)
    (projectFleet : ∀ {a label f}, Audit.MoveWith rules.fleet s.fleet a label f →
      TimedFleet.Step s.fleet a label f ∨ ∃ i, label = .base (.admission (.eligibility i)))
    (noLaunch : ∀ {e t}, RuleRunner.Step rules s .daemon (.fleet e) t → FleetLaunch e → False)
    (move : RuleRunner.Step rules s p e t) (label : timedEvent e = some event)
    (handler : (p = .daemon ∧ DaemonFleetNeed event) ∨ (p = .dispatch ∧ DispatchFleetNeed event)) : False := by
  by_cases raw : ∃ timed, e = .fleet timed
  · obtain ⟨timed, rfl⟩ := raw
    have same : timed = event := Option.some.inj label
    subst event
    rcases bareFleetProjection profile.admission profile.parent projectFleet move with actual | rfl | ⟨_, rfl⟩
    · rcases handler with ⟨rfl, wanted⟩ | ⟨rfl, wanted⟩
      · exact noNeededDaemonFleetStepWith empty.toNoQueuedFleetWork attempts dialog actual (noLaunch move) wanted
      · exact noNeededDispatchFleetStepWith empty.toNoQueuedFleetWork dialog actual wanted
    all_goals rcases handler with ⟨_, impossible⟩ | ⟨_, impossible⟩ <;>
      change False ∨ False at impossible <;> exact impossible.elim id id
  cases move
  all_goals try exact raw ⟨_, rfl⟩
  all_goals try (change (none : Option TimedFleet.Event) = some event at label; cases label)
  case gap => expose_names; rw [empty.noGap] at tracked; cases tracked
  case gapDropChildFailureDuty => expose_names; rw [empty.noGap] at tracked; cases tracked
  case acceptReady =>
    cases Option.some.inj label
    rcases handler with ⟨_, no⟩ | ⟨_, no⟩ <;>
      change False ∨ False at no <;> exact no.elim id id
  case recoverReady =>
    cases Option.some.inj label
    rcases handler with ⟨_, no⟩ | ⟨_, no⟩ <;>
      change False ∨ False at no <;> exact no.elim id id
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> try (change (none : Option TimedFleet.Event) = some event at label; cases label)
    cases Option.some.inj label
    rcases handler with ⟨_, no⟩ | ⟨_, no⟩ <;>
      change False ∨ False at no <;> exact no.elim id id
  case duties =>
    cases ‹NativeDuties.Event›
    all_goals try (cases ‹NativeDuties.Duty›)
    all_goals try (change (none : Option TimedFleet.Event) = some event at label; cases label)
    all_goals cases Option.some.inj label
    all_goals rcases handler with ⟨_, no⟩ | ⟨_, no⟩ <;>
      change False ∨ False at no <;> exact no.elim id id
  case eligibility =>
    cases Option.some.inj label
    rcases handler with ⟨_, no⟩ | ⟨_, no⟩ <;>
      change False ∨ False at no <;> exact no.elim id id

structure NativeAttemptOffersClosed (rules : Rules) (s : RuleRunner.State) extends FleetAttemptOffersClosed s.fleet where
  noDue : ∀ attempt since t, ¬ RuleRunner.Step rules s .daemon (.workerClock (.due attempt since)) t
  noExhaust : ∀ attempt t, ¬ RuleRunner.Step rules s .daemon (.workerClock (.exhaust attempt)) t
  noSilent : ∀ owed attempt t, ¬ RuleRunner.Step rules s .daemon (.replaceSilent owed attempt) t
  noRetire : ∀ attempt t, ¬ RuleRunner.Step rules s .daemon (.retireOlder attempt) t
  noSource : ∀ attempt since owed t, ¬ RuleRunner.Step rules s .dispatch (.workerDueSource (.commit attempt since owed)) t

theorem noNeededNativeWithOfferFrame {rules} {frame : Prop} {dialogue : Prop × Prop}
    (profile : SettledProfile rules) (s : RuleRunner.State) (empty : NoQueuedNativeWork s frame dialogue)
    (attempts : NativeAttemptOffersClosed rules s) (dialog : FleetDialogueClosed s.fleet)
    (projectFleet : ∀ {a label f}, Audit.MoveWith rules.fleet s.fleet a label f →
      TimedFleet.Step s.fleet a label f ∨ ∃ i, label = .base (.admission (.eligibility i)))
    (noLaunch : ∀ {e t}, RuleRunner.Step rules s .daemon (.fleet e) t → FleetLaunch e → False)
    (noCarry : ∀ attempt, s.native.drain.workerCancellations attempt = none)
    {part selects} (need : NativeNeed part selects) (sender : RuleRunner.SenderState) :
    ¬ NativeOffer rules ⟨s, sender⟩ part selects := by
  rintro ⟨e, t, selected, move, _⟩
  cases need with
  | daemonTimed event handler =>
    exact noSelectedTimed profile empty attempts.toFleetAttemptOffersClosed dialog projectFleet noLaunch move selected
      (Or.inl ⟨rfl, Or.inl handler⟩)
  | dispatchTimed event handler =>
    exact noSelectedTimed profile empty attempts.toFleetAttemptOffersClosed dialog projectFleet noLaunch move selected
      (Or.inr ⟨rfl, Or.inl handler⟩)
  | start key =>
    obtain ⟨id, label⟩ := selected
    exact noSelectedTimed profile empty attempts.toFleetAttemptOffersClosed dialog projectFleet noLaunch move label
      (Or.inl ⟨rfl, Or.inr trivial⟩)
  | enqueue duty =>
    obtain ⟨id, label⟩ := selected
    exact noSelectedTimed profile empty attempts.toFleetAttemptOffersClosed dialog projectFleet noLaunch move label
      (Or.inl ⟨rfl, Or.inr trivial⟩)
  | commitAsk id =>
    exact noSelectedTimed profile empty attempts.toFleetAttemptOffersClosed dialog projectFleet noLaunch move selected
      (Or.inr ⟨rfl, Or.inr trivial⟩)
  | endObsolete id =>
    subst e; cases move; expose_names
    rw [empty.noGap] at tracked
    cases tracked
  | reconnect =>
    obtain ⟨mark, rfl⟩ := selected
    cases move; expose_names
    rw [empty.noGap] at tracked
    cases tracked
  | retry id | receive id | publishReply id =>
    subst e; cases move; expose_names
    rw [empty.noRequest] at tracked
    cases tracked
  | expire id =>
    subst e; cases move
    exact attempts.noPending id _ (by assumption)
  | workerDue id since => subst e; exact attempts.noDue id since _ move
  | workerExhaust id => subst e; exact attempts.noExhaust id _ move
  | silent id attempt => subst e; exact attempts.noSilent id attempt _ move
  | cancel issue attempt | authorizeCancel issue attempt =>
    subst e; cases move; cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact attempts.noPending attempt _ (by assumption)
  | retire id => subst e; exact attempts.noRetire id _ move
  | recoverReady id | retireReady id =>
    subst e; cases move; expose_names
    rw [empty.noReady] at saved
    cases saved
  | carriedWorkerNudge attempt owed =>
    subst e
    cases move
    expose_names
    obtain ⟨record, found, _⟩ := allowed
    rw [noCarry] at found
    cases found
  | session attempt seq =>
    obtain ⟨_, rfl⟩ := selected
    cases move; cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›; expose_names
    rw [empty.noFailure] at failure
    cases failure
  | workerSource attempt since =>
    obtain ⟨owed, rfl⟩ := selected
    exact attempts.noSource attempt since owed _ move
  | finalized key result =>
    obtain ⟨_, rfl⟩ := selected
    cases move
    case duties =>
      cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›; expose_names
      have impossible : (none : Option _) = some result :=
        (empty.noOutcome key).symm.trans recorded.recordEffects.2.1
      cases impossible
    case dropFinalization =>
      expose_names
      rcases profile.fleet with known | known | known | known | known | known | known | known | known | known | known <;>
        rw [known] at fault <;> cases fault
    case creditWrongDelivery =>
      expose_names
      rcases profile.fleet with known | known | known | known | known | known | known | known | known | known | known <;>
        simp [RuleRunner.Rules.creditsWrongDelivery, known] at fault
  | publishFinal key result =>
    subst e; cases move; cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›; expose_names
    rw [empty.noRecord] at recorded
    cases recorded
  | drainBoot issue =>
    subst e; cases move; cases ‹NativeDrain.Step _ _ _ _ _ _›
    exact empty.nativeProcess issue (by assumption)
  | attachedBoot =>
    subst e; cases move
    have mid : ∃ p next, OpaqueModeDrain.Step rules.mode s.mode p .boot next := ⟨_, _, by assumption⟩
    obtain ⟨_, _, boot⟩ := mid
    cases boot
    exact empty.attachedProcess (by assumption)
  | choice key =>
    obtain ⟨_, rfl⟩ := selected
    cases move
    exact empty.noChoice key _ (by assumption)

theorem endedNativeOffersClosed {rules s} (ended : AttemptsEnded s.fleet) :
    NativeAttemptOffersClosed rules s := by
  refine ⟨ended.fleetOffers, ?_, ?_, ?_, ?_, ?_⟩
  · intro id _ _ step
    cases step; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    obtain ⟨key, running⟩ : ∃ key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ :=
      ⟨_, by assumption⟩
    cases ended id _ running
  · intro id _ step
    cases step; cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    obtain ⟨key, running⟩ : ∃ key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ :=
      ⟨_, by assumption⟩
    cases ended id _ running
  · intro _ attempt _ step
    cases step; expose_names
    cases ended attempt _ architect.2
  · intro attempt _ step
    cases step; expose_names
    exact live (ended attempt _ found)
  · intro attempt _ _ _ step
    cases step; cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; expose_names
    cases ended attempt _ running

theorem noNeededNativeWithAttemptFrame {rules} {frame : Prop}
    (profile : SettledProfile rules) (s : RuleRunner.State) (empty : NoQueuedNativeWork s frame)
    (attempts : NativeAttemptOffersClosed rules s)
    (projectFleet : ∀ {a label f}, Audit.MoveWith rules.fleet s.fleet a label f →
      TimedFleet.Step s.fleet a label f ∨ ∃ i, label = .base (.admission (.eligibility i)))
    (noLaunch : ∀ {e t}, RuleRunner.Step rules s .daemon (.fleet e) t → FleetLaunch e → False)
    (noCarry : ∀ attempt, s.native.drain.workerCancellations attempt = none)
    {part selects} (need : NativeNeed part selects) (sender : RuleRunner.SenderState) :
    ¬ NativeOffer rules ⟨s, sender⟩ part selects :=
  noNeededNativeWithOfferFrame profile s empty attempts empty.toNoQueuedFleetWork.emptyDialogueClosed
    projectFleet noLaunch noCarry need sender

theorem noNeededNativeWithProfile {rules} (profile : SettledProfile rules) (s : RuleRunner.State)
    (empty : NoQueuedNativeWork s)
    (noLaunch : ∀ {e t}, RuleRunner.Step rules s .daemon (.fleet e) t → FleetLaunch e → False)
    (noCarry : ∀ attempt, s.native.drain.workerCancellations attempt = none)
    {part selects} (need : NativeNeed part selects) (sender : RuleRunner.SenderState) :
    ¬ NativeOffer rules ⟨s, sender⟩ part selects :=
  noNeededNativeWithAttemptFrame profile s empty (endedNativeOffersClosed empty.attemptsEnded)
    (settledFleetMove profile.fleet empty.toNoQueuedFleetWork) noLaunch noCarry need sender

theorem noNeededNativeStep {v} (s : RuleRunner.State) (empty : NoQueuedNativeWork s)
    (noLaunch : ∀ {e t}, RuleRunner.Step { mode := v } s .daemon (.fleet e) t → FleetLaunch e → False)
    (noCarry : ∀ attempt, s.native.drain.workerCancellations attempt = none)
    {part selects} (need : NativeNeed part selects) (sender : RuleRunner.SenderState) :
    ¬ NativeOffer { mode := v } ⟨s, sender⟩ part selects :=
  noNeededNativeWithProfile ⟨Or.inl rfl, rfl, rfl⟩ s empty noLaunch noCarry need sender

#print axioms noSettledLaunchWithNoSlot
#print axioms noNeededNativeWithProfile
#print axioms noCandidateWithoutEligibility
#print axioms noWorkReadyWithoutSources
#print axioms noLaunchWithNoSlot
#print axioms noNeededNativeStep

end Engine.V7.Contracts.Proofs.R12b2
