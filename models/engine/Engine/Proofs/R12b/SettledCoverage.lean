import Engine.Proofs.R12b.SettledClock
import Engine.Proofs.R12b.RetryServices

namespace Engine.V7.Proofs.R12b.Settled

open Engine.V6 Contracts TimedFleet FairContinuation
open RuleRunner (DurableReply RequestRef SenderStep SenderState)

/-- A settled cut may retain completed attempts and durable replies. The
certificate rules out service from their actual handler premises, not by
erasing those records or narrowing the scheduler's notion of an offer. -/
structure CutQuiet (s : RuleRunner.State) (mail : SenderState) : Prop where
  unattached : s.modeIssue = none
  ungapped : s.gap = none
  unbuffered : s.native.pendingInput = none
  unqueued : s.native.pendingRelease = none
  ready : ∃ episode, (fleet s).release = .ready episode
  noReleaseActor : s.fleet.releaseActor = none
  ended : ∀ id a, (world s).daemon.attempts id = some a → a.phase = .ended
  noCandidate : ∀ i row route, ¬ (fleet s).admission.candidate i row route
  noAdmitted : ∀ key, ¬ (fleet s).hasAdmittedSlot key
  noAge : ∀ key, (fleet s).engine.eligibleSince key = none
  noRetry : ∀ key, (fleet s).engine.retries key = none
  noWake : ∀ i id, (world s).daemon.personWaits i = some id → (world s).dispatch.personAnswers id ≠ some ()
  askCommitted : ∀ id ask, (world s).agents.personAskIntents id = some ask → (world s).dispatch.personAsks id ≠ none
  reportClosed : ∀ id r, (world s).agents.reports id = some r → (world s).dispatch.recordedReports id ≠ none
  decisionClosed : ∀ id d, (world s).agents.decisions id = some d →
    (world s).dispatch.decided id ≠ none ∨ (world s).dispatch.workRejections id ≠ none
  workAnswered : ∀ id duty, (fleet s).workRequests id = some duty → (fleet s).workReplies id ≠ none
  noParentPending : ∀ key, (fleet s).engine.pending key = none
  noParentOwed : ∀ key, (fleet s).engine.owed key = none
  noParentChoice : ∀ key, (fleet s).engine.parentChoices key = none
  noParentDecision : ∀ key, (fleet s).engine.decisions key = none
  noFailure : ∀ id, s.native.duties.failures id = none
  noWorkerDue : ∀ id since, s.native.workers.due (id, since) = none
  noSavedReady : ∀ id, s.native.savedReady id = none
  noWorkerCancellation : ∀ id, s.native.drain.workerCancellations id = none
  outcomeRecorded : ∀ key result, s.native.finalization.outcomes key = some result →
    s.native.finalization.recorded key ≠ none
  recordPublished : ∀ key result, s.native.finalization.recorded key = some result →
    s.native.finalization.published key ≠ none
  ledgerActive : ∀ i, ∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode
  ledgerRunning : ∀ i, (s.native.drain.ledger s.fleet i).process = .running
  grantAnswered : ∀ id res, (fleet s).grants id = some res → (fleet s).grantReplies id ≠ none
  terminalAnswered : ∀ id req, (fleet s).finalRequests id = some req → (fleet s).finalReplies id ≠ none
  mailReceived : ∀ req, (∀ id, req ≠ .work id) → DurableReply s req ≠ none → mail.reply req ≠ none
  notOffered : ∀ req, mail.offered req = none
  notExpired : ∀ req, mail.expired req = none

private theorem impossible {α : Type} {value : Option α} {x : α} (empty : value = none) (found : value = some x) : False :=
  by cases empty.symm.trans found

private theorem noPending {s mail} (q : CutQuiet s mail) (id : SessionId) (ticket : StartClock) :
    ¬ s.fleet.pending id ticket := by
  intro pending
  cases q.ended id _ pending.2.2

private theorem noArchitect {s mail key id} (q : CutQuiet s mail) (live : (world s).currentArchitect key id) : False := by
  cases q.ended id _ live.2

theorem noAdmittedOfEmpty {s : RuleRunner.State} (empty : (fleet s).occupied = []) (key : EscalationKey) :
    ¬ (fleet s).hasAdmittedSlot key := by
  rintro ⟨_, member, _, _⟩
  rw [empty] at member
  cases member

private theorem slotImpossible {s mail} (q : CutQuiet s mail) (key : EscalationKey)
    (slot : (fleet s).hasAdmittedSlot key) : False := q.noAdmitted key slot

/-- Release quietness is about real configured offers. An empty slot table
is sufficient, but a single selected fault may remove one guarded offer. -/
def ReleaseQuiet (rules : Rules) (s : RuleRunner.State) : Prop :=
  ∀ res ∈ (fleet s).occupied, ∀ t, ¬ rules.permitsNativeFleet s (.base (.admission (.release res.id))) t

theorem emptyReleaseQuiet {s : RuleRunner.State} (empty : (fleet s).occupied = []) (rules : Rules) :
    ReleaseQuiet rules s := by
  intro res member
  rw [empty] at member
  cases member

private theorem noWorkReady {s mail} (q : CutQuiet s mail) (duty : DispatchDuty) : ¬ duty.effect.ready (world s) := by
  cases duty with
  | deliver id =>
    rintro ⟨_, _, found, _, _, unrecorded, _, _⟩
    exact q.reportClosed id _ found unrecorded
  | commit id _ =>
    rintro ⟨_, _, _, _, _, _, found, allowed, undecided, _⟩
    rcases q.decisionClosed id _ found with decided | refused
    · exact decided undecided
    · exact refused allowed.2.2.2.2.2.1

private def daemonTimed (e : TimedFleet.Event) : Prop :=
  DaemonHandler e ∨ (match e with | .start .. | .base (.work (.enqueue ..)) => True | _ => False)

private def dispatchTimed (e : TimedFleet.Event) : Prop :=
  DispatchHandler e ∨ (match e with | .base (.engine (.engine (.commitAsk _))) => True | _ => False)

attribute [local simp] daemonTimed dispatchTimed DaemonHandler DispatchHandler
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] RuleRunner.EligibilityVerdict.event

private theorem noDaemonBase {s mail action next} (q : CutQuiet s mail)
    (move : Fleet.Step (fleet s) .daemon action next) (guard : s.fleet.baseGuard action)
    (selected : daemonTimed (.base action))
    (blocked : ∀ res ∈ (fleet s).occupied, action = .admission (.release res.id) → False) : False := by
  cases action <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    case reserve =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      exact q.noCandidate _ _ _ (by assumption)
    case release =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      exact blocked _ (by assumption) rfl
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _›
    exact noWorkReady q _ (by assumption)
  case engine action =>
    cases action <;> try simp at selected
    case enqueue =>
      cases move
      cases ‹V7.Step _ _ _ _›
      case overdueChild => exact impossible (q.noAge _) (by assumption)
      case reportRepeatedFailure => exact impossible (q.noRetry _) (by assumption)
    case engine event =>
      cases event <;> try simp at selected
      case wakePersonWait =>
        obtain ⟨id, _, _, waiting, answered, _⟩ := guard
        exact q.noWake _ id waiting answered
      case nudgeArchitect =>
        cases move
        cases ‹V7.Step _ _ _ _›
        cases ‹Move _ _ _ _›
        expose_names
        cases q.ended _ _ live

private theorem noDaemonTimed {s mail e t} (q : CutQuiet s mail)
    (move : TimedFleet.Step s.fleet .daemon e t) (selected : daemonTimed e)
    {rules : Rules} (release : ReleaseQuiet rules s) (permitted : rules.permitsNativeFleet s e t) : False := by
  cases move
  case base =>
    expose_names
    refine noDaemonBase q (by assumption) (by assumption) selected ?_
    intro res held equal
    have allowed := permitted
    rw [equal] at allowed
    exact release res held (s.fleet.afterBase _ _) allowed
  case start =>
    obtain ⟨key, _, _, intent⟩ : ∃ key id t,
      Fleet.Step (fleet s) .daemon (.engine (.retryArchitect key id)) t := ⟨_, _, _, by assumption⟩
    cases intent
    exact slotImpossible q key (by assumption : (fleet s).startsOpen ∧ (fleet s).hasAdmittedSlot key).2
  case worker =>
    obtain ⟨key, _, _, intent⟩ : ∃ key id t,
      Fleet.Step (fleet s) .daemon (.engine (.workerIntent key id)) t := ⟨_, _, _, by assumption⟩
    cases intent
    exact slotImpossible q key (by assumption : (fleet s).startsOpen ∧ (fleet s).hasAdmittedSlot key).2
  case send => exact noPending q _ _ (by assumption)
  case timeout => exact noPending q _ _ (by assumption)
  case retire => exact noPending q _ _ (by assumption)
  case finishRelease =>
    obtain ⟨_, actor⟩ : ∃ who, s.fleet.releaseActor = some who := ⟨_, by assumption⟩
    exact impossible q.noReleaseActor actor
  all_goals simp at selected

private theorem noDispatchBase {s mail action next} (q : CutQuiet s mail)
    (move : Fleet.Step (fleet s) .dispatch action next) (selected : dispatchTimed (.base action)) : False := by
  cases action <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    cases move
    cases ‹Admission.Step _ _ _ _›
    exact q.grantAnswered _ _ (by assumption) (by assumption)
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _› <;> exact q.workAnswered _ _ (by assumption) (by assumption)
  case terminal action =>
    cases action <;> try simp at selected
    cases move
    cases ‹TerminalStep _ _ _ _› <;> exact q.terminalAnswered _ _ (by assumption) (by assumption)
  case engine action =>
    cases action <;> try simp at selected
    case engine event =>
      cases event <;> try simp at selected
      cases move
      cases ‹V7.Step _ _ _ _›
      cases ‹Move _ _ _ _›
      exact q.askCommitted _ _ (by assumption) (by assumption)
    all_goals
      cases move
      cases ‹V7.Step _ _ _ _› <;> first
        | exact impossible (q.noParentPending _) (by assumption)
        | exact impossible (q.noParentChoice _) (by assumption)
        | exact impossible (q.noParentDecision _) (by assumption)
        | (obtain ⟨key, owed⟩ : ∃ key, ((fleet s).engine.owed key).isSome = true := ⟨_, by assumption⟩
           rw [q.noParentOwed key] at owed; cases owed)

private theorem noDispatchTimed {s mail e t} (q : CutQuiet s mail)
    (move : TimedFleet.Step s.fleet .dispatch e t) (selected : dispatchTimed e) : False := by
  cases move
  exact noDispatchBase q (by assumption) selected

private def wanted (p : Part) (e : TimedFleet.Event) : Prop :=
  match p with | .daemon => daemonTimed e | .dispatch => dispatchTimed e | _ => False

private theorem noNativeTimed {s mail p e t rules} (q : CutQuiet s mail)
    (native : TimedFleet.Step s.fleet p e t) (selected : wanted p e)
    (release : ReleaseQuiet rules s) (permitted : rules.permitsNativeFleet s e t) : False := by
  cases p
  case daemon => exact noDaemonTimed q native selected release permitted
  case dispatch => exact noDispatchTimed q native selected
  all_goals exact selected

/-- The settled arms share service coverage. The selected fault changes
only the admissibility of its own service, not the clock schedule. -/
inductive Profile where
  | original | staleBlocker | unsolicited | lostSlot | stopRace | protectedVerdict | preGrant | prematureRelease
  | missingRetry | wrongRetry | orphanReport

def Profile.rules : Profile → Rules
  | .original => Original
  | .staleBlocker => { admission := .usesStaleBlockerVerdict }
  | .unsolicited => { fleet := .startsUnrequestedWorker }
  | .lostSlot => { admission := .dropsStoppedSlotRelease }
  | .stopRace => { admission := .commitsStoppedGrant }
  | .protectedVerdict => { admission := .missesProtectedVerdict }
  | .preGrant => { fleet := .startsBeforeGrant }
  | .prematureRelease => { fleet := .releasesSlotOnRegisteredWait }
  | .missingRetry => { request := .dropsTimedOutRetry }
  | .wrongRetry => { request := .removesRetryContract }
  | .orphanReport => { fleet := .dropsReportObligation }

private theorem noTimedOffer {s mail p e event t} {profile : Profile} (q : CutQuiet s mail)
    (move : RuleRunner.Step profile.rules s p event t) (label : timedEvent event = some e)
    (selected : wanted p e) (release : ReleaseQuiet profile.rules s) : False := by
  cases move <;> try simp at label
  case fleet =>
    subst e
    cases ‹Audit.MoveWith _ _ _ _ _›
    case startsBeforeGrant =>
      obtain ⟨res, _, _, _, asked, waiting, _⟩ := ‹s.fleet.grantInFlight _›
      exact q.grantAnswered res.id res asked waiting
    case releasesSlotOnRegisteredWait =>
      exact q.noAdmitted _ ⟨_, (by assumption), rfl, (by assumption)⟩
    case dropsReportObligation =>
      exact noDispatchTimed q (by assumption) selected
    all_goals first
      | exact noNativeTimed q (by assumption) selected release (by assumption)
      | exact slotImpossible q _ (by assumption)
      | cases profile <;> contradiction
  case admission =>
    subst e
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact noNativeTimed q (by assumption) selected release (by assumption)
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp [wanted] at selected)
      | exact q.grantAnswered _ _ (by assumption) (by assumption)
      | cases profile <;> contradiction
  case parent =>
    subst e
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact noNativeTimed q (by assumption) selected release (by assumption)
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> simp [wanted] at selected)
      | cases profile <;> contradiction
  case gap =>
    have tracked : ∃ cursor, s.gap = some cursor := ⟨_, by assumption⟩
    obtain ⟨_, tracked⟩ := tracked
    exact impossible q.ungapped tracked
  case dropChildFailureDuty =>
    have fault := (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases profile <;> cases fault
  case gapDropChildFailureDuty => exact impossible q.ungapped (by assumption)
  case acceptReady => subst e; simp [wanted] at selected
  case recoverReady => subst e; simp [wanted] at selected
  case eligibility => subst e; simp [wanted] at selected
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> try simp at label
    subst e
    cases p <;> simp [wanted] at selected
  case duties =>
    cases ‹NativeDuties.Event› <;> try simp at label
    all_goals try (cases ‹NativeDuties.Duty› <;> try simp at label)
    all_goals subst e
    all_goals cases p <;> simp [wanted] at selected

private theorem noDraining {s mail i old target} (q : CutQuiet s mail)
    (draining : (s.native.drain.ledger s.fleet i).phase = .draining old target) : False := by
  obtain ⟨_, active⟩ := q.ledgerActive i
  cases active.symm.trans draining

private theorem noCrashed {s mail i} (q : CutQuiet s mail)
    (crashed : (s.native.drain.ledger s.fleet i).process = .crashed) : False := by
  cases (q.ledgerRunning i).symm.trans crashed

private theorem noInDrain {s mail i} (q : CutQuiet s mail)
    (window : NativeDrain.InDrain s.native.drain s.fleet i) : False := by
  obtain ⟨_, _, _, draining⟩ := window
  exact noDraining q draining

private theorem nativeQuiet {s mail} {profile : Profile} (q : CutQuiet s mail)
    (release : ReleaseQuiet profile.rules s)
    (publish : ∀ id t, ¬ RuleRunner.Step profile.rules s .dispatch (.request (.publish id)) t)
    (receive : ∀ id t, ¬ RuleRunner.Step profile.rules s .daemon (.request (.receive id)) t)
    {p selects} (need : NativeNeed p selects)
    (retry : ∀ id t, selects (.request (.retry id)) → ¬ RuleRunner.Step profile.rules s .daemon (.request (.retry id)) t) :
    ¬ NativeOffer profile.rules ⟨s, mail⟩ p selects := by
  rintro ⟨e, t, selected, step, _⟩
  cases need
  case daemonTimed actual known => exact noTimedOffer q step selected (Or.inl known) release
  case dispatchTimed actual known => exact noTimedOffer q step selected (Or.inl known) release
  case start => obtain ⟨_, label⟩ := selected; exact noTimedOffer q step label (Or.inr trivial) release
  case enqueue => obtain ⟨_, label⟩ := selected; exact noTimedOffer q step label (Or.inr trivial) release
  case commitAsk => exact noTimedOffer q step selected (Or.inr trivial) release
  case endObsolete =>
    subst e
    cases step
    obtain ⟨_, tracked⟩ : ∃ cursor, s.gap = some cursor := ⟨_, by assumption⟩
    exact impossible q.ungapped tracked
  case reconnect =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    obtain ⟨_, tracked⟩ : ∃ cursor, s.gap = some cursor := ⟨_, by assumption⟩
    exact impossible q.ungapped tracked
  case retry => subst e; exact retry _ _ rfl step
  case receive => subst e; exact receive _ _ step
  case publishReply => subst e; exact publish _ _ step
  case expire => subst e; cases step; exact noPending q _ _ (by assumption)
  case workerDue | workerExhaust =>
    subst e
    cases step
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    have running : ∃ id key, (world s).daemon.attempts id = some ⟨key, .worker, .running⟩ := ⟨_, _, by assumption⟩
    obtain ⟨_, _, run⟩ := running
    cases q.ended _ _ run
  case silent => subst e; cases step; exact noArchitect q (by assumption)
  case cancel | authorizeCancel => subst e; cases step; cases ‹NativeDrain.Step _ _ _ _ _ _›; exact noInDrain q (by assumption)
  case retire =>
    subst e; cases step
    expose_names
    exact live (q.ended _ _ found)
  case recoverReady | retireReady => subst e; cases step; exact impossible (q.noSavedReady _) (by assumption)
  case session =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    exact impossible (q.noFailure _) (by assumption)
  case workerSource =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact impossible (q.noWorkerDue _ _) (by assumption)
  case finalized =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      exact q.outcomeRecorded _ _ (by assumption) (by assumption)
    · expose_names
      cases profile <;> simp [Profile.rules, RuleRunner.Rules.creditsWrongDelivery] at fault
    · cases profile <;> contradiction
  case publishFinal =>
    subst e; cases step; cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    exact q.recordPublished _ _ (by assumption) (by assumption)
  case drainBoot => subst e; cases step; cases ‹NativeDrain.Step _ _ _ _ _ _›; exact noCrashed q (by assumption)
  case attachedBoot =>
    subst e; cases step
    obtain ⟨_, attached⟩ : ∃ issue, s.modeIssue = some issue := ⟨_, by assumption⟩
    exact impossible q.unattached attached
  case choice key =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    have idle := ‹NativeChoice.idleScope s.fleet key›
    exact slotImpossible q key idle.2.1
  case carriedWorkerNudge =>
    subst e
    cases step
    obtain ⟨attempt, owed, stamp, enabled⟩ : ∃ attempt owed stamp,
        s.carriedWorkerNudgeEnabled attempt owed stamp := ⟨_, _, _, by assumption⟩
    obtain ⟨_, tracked, _⟩ := enabled
    exact impossible (q.noWorkerCancellation attempt) tracked

private theorem scopedQuiet {s mail} {profile : Profile} (q : CutQuiet s mail) {selects} (need : ScopedNeed selects) :
    ¬ ∃ e t, selects s e ∧ RuleRunner.Step profile.rules s .dispatch e t ∧ RuleRunner.NativeUrgency.permits profile.rules s e := by
  rintro ⟨e, t, selected, step, _⟩
  cases need
  case conclusion =>
    rcases selected with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
    · cases step; cases ‹NativeDrain.Step _ _ _ _ _ _›; exact noDraining q (by assumption)
    · cases step; cases ‹NativeDrain.Step _ _ _ _ _ _›; exact noDraining q (by assumption)
    · exact impossible q.unattached attached
  case nativeDisposition =>
    obtain ⟨⟨_, _, draining⟩, _⟩ := selected
    exact noDraining q draining
  case attachedDisposition => exact impossible q.unattached selected.1
  case dutyDisposition =>
    obtain ⟨_, _, allowed⟩ := selected
    obtain ⟨_, _, _, _, _, draining, _⟩ := allowed
    exact noDraining q draining
  case rejectDecision =>
    rcases q.decisionClosed _ _ selected.1.2.1 with decided | refused
    · exact decided selected.1.2.2.1
    · exact refused selected.1.2.2.2.1
  case preTicketCancellation =>
    obtain ⟨_, _, enabled⟩ := selected
    exact noInDrain q enabled.1

private theorem senderQuiet {s mail p action} {profile : Profile} (q : CutQuiet s mail) (need : SenderNeed p action) :
    ¬ SenderOffer profile.rules ⟨s, mail⟩ p action := by
  rintro ⟨next, edge, _⟩
  have handled : match action with
      | .offer _ | .arrive _ | .receive _ | .retry _ => True
      | _ => False := by cases need <;> trivial
  cases edge <;> try cases handled
  all_goals first
    | exact q.mailReceived _ (by assumption) (by assumption) (by assumption)
    | exact impossible (q.notOffered _) (by assumption)
    | exact impossible (q.notExpired _) (by assumption)

private theorem dutyQuiet {s mail} {profile : Profile} (q : CutQuiet s mail) (duty attempt) :
    ¬ DutyOffer profile.rules ⟨s, mail⟩ duty attempt := by
  rintro ⟨⟨_, _, _, read, _⟩, _⟩
  cases read
  exact noArchitect q (by assumption)

private theorem quietAtClock {s mail} (q : CutQuiet s mail) (n : Nat) : CutQuiet (atClock s n) mail :=
  { unattached := q.unattached, ungapped := q.ungapped,
    unbuffered := q.unbuffered, unqueued := q.unqueued, ready := q.ready, noReleaseActor := q.noReleaseActor,
    ended := q.ended, noCandidate := q.noCandidate, noAdmitted := q.noAdmitted, noAge := q.noAge,
    noRetry := q.noRetry, noWake := q.noWake, askCommitted := q.askCommitted, reportClosed := q.reportClosed,
    decisionClosed := q.decisionClosed, workAnswered := q.workAnswered, noParentPending := q.noParentPending,
    noParentOwed := q.noParentOwed, noParentChoice := q.noParentChoice, noParentDecision := q.noParentDecision,
    noFailure := q.noFailure, noWorkerDue := q.noWorkerDue, noSavedReady := q.noSavedReady,
    noWorkerCancellation := q.noWorkerCancellation,
    outcomeRecorded := q.outcomeRecorded, recordPublished := q.recordPublished, ledgerActive := q.ledgerActive,
    ledgerRunning := q.ledgerRunning, grantAnswered := q.grantAnswered, terminalAnswered := q.terminalAnswered,
    mailReceived := q.mailReceived, notOffered := q.notOffered, notExpired := q.notExpired }

/-- A concrete, lawful clock run over a settled state has no non-clock
service offers. Apply the same guard checks as the settled scheduler. -/
theorem temporalAtSettledClock {s mail} {profile : Profile} (q : CutQuiet s mail)
    (r : Runner profile.rules) (clockAt : ∀ n, r.state n = atClock s (s.fleet.now + n))
    (mailAt : ∀ n, r.sender n = mail) (policyAt : ∀ n, r.policy n = profile.rules)
    (release : ∀ n, ReleaseQuiet profile.rules (atClock s n))
    (transport : ∀ n, RetryTrace.NoAutomaticRequest profile.rules (atClock s n)) :
    Temporal r := by
  apply temporalOfServices
  · intro p selects need n recurring
    obtain ⟨m, _, event, next, selected, offered, urgent⟩ := recurring n (Nat.le_refl _)
    rw [clockAt, policyAt] at offered urgent
    have automatic := transport (s.fleet.now + m)
    exact (nativeQuiet (quietAtClock q _) (release _) automatic.1 automatic.2.1 need
      (fun id t _ => automatic.2.2 id t) ⟨event, next, selected, offered, urgent⟩).elim
  · intro selects need n recurring
    obtain ⟨m, _, event, next, selected, offered, urgent⟩ := recurring n (Nat.le_refl _)
    rw [clockAt] at selected
    rw [clockAt, policyAt] at offered urgent
    exact (scopedQuiet (quietAtClock q _) need ⟨event, next, selected, offered, urgent⟩).elim
  · intro p action need n recurring
    obtain ⟨m, _, next, offered, urgent⟩ := recurring n (Nat.le_refl _)
    rw [clockAt, mailAt] at offered
    rw [clockAt, policyAt] at urgent
    exact (senderQuiet (quietAtClock q _) need ⟨next, offered, urgent⟩).elim
  · intro d attempt n recurring
    obtain ⟨m, _, offered⟩ := recurring n (Nat.le_refl _)
    unfold DutyDeliveryEnabled at offered
    rw [clockAt, policyAt] at offered
    exact (dutyQuiet (quietAtClock q _) d attempt offered).elim
  · intro n; rw [clockAt n, clockAt 0]; rfl
  · intro n deadline
    refine ⟨n + deadline, by omega, ?_⟩
    rw [clockAt]
    change deadline ≤ s.fleet.now + (n + deadline)
    omega
  · intro n episode active
    rw [clockAt] at active
    obtain ⟨last, ready⟩ := q.ready
    change (fleet s).release = .active episode at active
    cases ready.symm.trans active

#print axioms temporalAtSettledClock

private def schedule : Schedule Nat Unit where
  legal := fun n _ m => m = n + 1
  serves := fun id n _ m => id = 0 ∧ m = n + 1
  next := fun n => ⟨(), n + 1, rfl⟩

/-- The fixed clock schedule is shared by every verified settled arm, with
complete coverage for the handler and scoped-disposition families. -/
def policyWithRelease {s mail} (q : CutQuiet s mail) (profile : Profile)
    (release : ∀ n, ReleaseQuiet profile.rules (atClock s n))
    (transport : ∀ n, RetryTrace.NoAutomaticRequest profile.rules (atClock s n)) :
    Policy profile.rules Nat Unit where
  view := fun n => ⟨atClock s (s.fleet.now + n), mail⟩
  choice := fun _ => { owner := .daemon, event := .fleet .tick, senderEvent := none }
  scheduler := schedule
  sound n _ m legal := by
    change m = n + 1 at legal
    subst m
    refine ⟨?_, rfl, ?_⟩
    · exact nextClock s profile.rules (s.fleet.now + n) q.unattached q.ungapped q.unbuffered q.unqueued q.ended
    · cases profile <;> exact Or.inr (Or.inl (by simp only [RuleRunner.Rules.allowsNormal, atClock, q.unbuffered]))
  native need := ⟨1, fun n offer => by
    have offered := transport (s.fleet.now + n)
    exact (nativeQuiet (quietAtClock q _) (release (s.fleet.now + n)) offered.1 offered.2.1
      need (fun id t _ => offered.2.2 id t) offer).elim,
    fun _ _ _ served => by cases served.1⟩
  stateService need := ⟨1, fun _ offer => (scopedQuiet (quietAtClock q _) need offer).elim, fun _ _ _ served => by cases served.1⟩
  sender need := ⟨1, fun _ offer => (senderQuiet (quietAtClock q _) need offer).elim, fun _ _ _ served => by cases served.1⟩
  duty duty attempt := ⟨1, fun _ offer => (dutyQuiet (quietAtClock q _) duty attempt offer).elim,
    fun _ _ _ served => by cases served.1⟩
  clock := by
    refine ⟨0, ?_, ?_⟩
    · intro states actions legal n
      exact ⟨n, Nat.le_refl _, actions n, states (n + 1), legal n, rfl, legal n⟩
    · intro n _ m served
      change s.fleet.now + n < s.fleet.now + m
      rw [served.2]
      omega
  clockFrame n _ m legal := by
    change m = n + 1 at legal
    change s.fleet.now + n ≤ s.fleet.now + m
    omega
  release episode := by
    refine ⟨1, ?_, ?_⟩
    · intro _ active _
      obtain ⟨last, ready⟩ := q.ready
      change (fleet s).release = .active episode at active
      cases ready.symm.trans active
    · intro _ _ _ served
      cases served.1
  carryRelease := by
    intro episode _ _ _ _ active _ _
    obtain ⟨last, ready⟩ := q.ready
    change (fleet s).release = .active episode at active
    cases ready.symm.trans active

theorem untrackedTransport (rules : Rules) {s : RuleRunner.State} (untracked : s.request = none) :
    RetryTrace.NoAutomaticRequest rules s := by
  refine ⟨?_, ?_, ?_⟩ <;> intro _ _ step <;> cases step <;>
    exact impossible untracked (by assumption)

def policy {s mail} (q : CutQuiet s mail) (profile : Profile) (empty : (fleet s).occupied = [])
    (untracked : s.request = none) : Policy profile.rules Nat Unit :=
  policyWithRelease q profile (fun _ => emptyReleaseQuiet empty profile.rules)
    (fun _ => untrackedTransport _ untracked)

theorem sameClockSchedule {s t mail otherMail} (a : CutQuiet s mail) (b : CutQuiet t otherMail)
    (left right : Profile) (aEmpty : (fleet s).occupied = []) (bEmpty : (fleet t).occupied = [])
    (aUntracked : s.request = none) (bUntracked : t.request = none) :
    (policy b right bEmpty bUntracked).scheduler = (policy a left aEmpty aUntracked).scheduler := rfl

#print axioms sameClockSchedule

#print axioms policyWithRelease
#print axioms policy

end Engine.V7.Proofs.R12b.Settled

namespace Engine.V7.Proofs.R12b.Settled

open Engine.V6 Contracts FairContinuation

private def retrySchedule : Schedule Nat Bool where
  legal n extra m := m = if extra then n else n + 1
  serves id n extra m :=
    (m = if extra then n else n + 1) ∧ id = if extra then 1 else 0
  next n := ⟨false, n + 1, rfl⟩

private theorem retryOfferIsDaemon {p selects} (need : NativeNeed p selects) {id : Nat}
    (selected : selects (.request (.retry id))) : p = .daemon := by
  cases need <;> first | rfl | simp [timedEvent, RuleRunner.Event.capturedFleet] at selected

/-- At a settled cut every offered transport retry selects the one real
repeatable step. Other handler families keep the same exact quiet proof. -/
def policyWithRetryPulse {s mail} (q : CutQuiet s mail) (profile : Profile)
    (release : ∀ n, ReleaseQuiet profile.rules (atClock s n)) (pulse : RuleRunner.Event)
    (pulseStep : ∀ n, RuleRunner.Step profile.rules (atClock s n) .daemon pulse (atClock s n))
    (publish : ∀ n id t, ¬ RuleRunner.Step profile.rules (atClock s n) .dispatch (.request (.publish id)) t)
    (receive : ∀ n id t, ¬ RuleRunner.Step profile.rules (atClock s n) .daemon (.request (.receive id)) t)
    (retry : ∀ n id t, RuleRunner.Step profile.rules (atClock s n) .daemon (.request (.retry id)) t →
      pulse = .request (.retry id)) : Policy profile.rules Nat Bool where
  view n := ⟨atClock s (s.fleet.now + n), mail⟩
  choice extra := { owner := .daemon, event := if extra then pulse else .fleet .tick, senderEvent := none }
  scheduler := retrySchedule
  sound n extra m legal := by
    cases extra
    · change m = n + 1 at legal
      subst m
      exact ⟨nextClock s profile.rules (s.fleet.now + n) q.unattached q.ungapped q.unbuffered q.unqueued q.ended,
        rfl, by cases profile <;> exact Or.inr (Or.inl (by simp only [RuleRunner.Rules.allowsNormal, atClock, q.unbuffered]))⟩
    · change m = n at legal
      subst m
      refine ⟨pulseStep _, rfl, ?_⟩
      have normal : profile.rules.allowsNormal (atClock s (s.fleet.now + n)).native := by
        simp only [RuleRunner.Rules.allowsNormal, atClock, q.unbuffered]
      cases profile <;> exact Or.inr (Or.inl normal)
  native := by
    intro part selects need
    classical
    by_cases served : part = Part.daemon ∧ selects pulse
    · refine ⟨1, fun n _ => ⟨true, n, rfl, ⟨rfl, rfl⟩⟩, ?_⟩
      intro n extra m moved
      cases extra
      · cases moved.2
      · exact ⟨served.1.symm, served.2⟩
    · refine ⟨2, ?_, ?_⟩
      · intro n offer
        apply (nativeQuiet (quietAtClock q _) (release _) (publish _) (receive _) need ?_ offer).elim
        intro id t selected edge
        exact served ⟨retryOfferIsDaemon need selected, (retry _ id t edge).symm ▸ selected⟩
      · intro n extra m moved
        cases extra <;> cases moved.2
  stateService need := ⟨2, fun _ offer => (scopedQuiet (quietAtClock q _) need offer).elim,
    fun _ extra _ served => by cases extra <;> cases served.2⟩
  sender need := ⟨2, fun _ offer => (senderQuiet (quietAtClock q _) need offer).elim,
    fun _ extra _ served => by cases extra <;> cases served.2⟩
  duty duty attempt := ⟨2, fun _ offer => (dutyQuiet (quietAtClock q _) duty attempt offer).elim,
    fun _ extra _ served => by cases extra <;> cases served.2⟩
  clock := by
    refine ⟨0, ?_, ?_⟩
    · intro states actions _ n
      exact ⟨n, Nat.le_refl _, false, states n + 1, rfl, rfl, rfl⟩
    · intro n extra m served
      cases extra
      · have advances : m = n + 1 := served.1
        change s.fleet.now + n < s.fleet.now + m
        omega
      · cases served.2
  clockFrame n extra m legal := by
    change s.fleet.now + n ≤ s.fleet.now + m
    cases extra
    · change m = n + 1 at legal; omega
    · change m = n at legal; omega
  release _ := ⟨2, fun _ active _ => by
      obtain ⟨_, ready⟩ := q.ready
      exact (by cases ready.symm.trans active),
    fun _ extra _ served => by cases extra <;> cases served.2⟩
  carryRelease episode _ _ _ _ active _ _ := by
    obtain ⟨_, ready⟩ := q.ready
    cases ready.symm.trans active

#print axioms policyWithRetryPulse

end Engine.V7.Proofs.R12b.Settled
