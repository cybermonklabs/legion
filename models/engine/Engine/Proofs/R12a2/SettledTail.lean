import Engine.Proofs.R12b.Quiet

namespace Engine.V7.Contracts.Proofs.R12a2.SettledTail

open Engine.V6 TimedFleet
open Engine.V7.Proofs.R12b (atClock QuietAt daemonSelected dispatchSelected senderSelected
 scopedDispatchSelected settledClockStep temporalFromQuietTail)
open RuleRunner (SenderState RequestRef DurableReply SenderStep)

/-- A stopped or closed cut can keep its old rows, attempt history, and
answered requests. None of those durable records should be deleted to make
an idle continuation fair. -/
structure Calm (s : RuleRunner.State) (mail : SenderState) : Prop where
  unattached : s.modeIssue = none
  ungapped : s.gap = none
  untracked : s.request = none
  unbuffered : s.native.pendingInput = none
  unqueued : s.native.pendingRelease = none
  noReleaseActor : s.fleet.releaseActor = none
  noSavedReady : ∀ id, s.native.savedReady id = none
  ready : ∃ episode, (fleet s).release = .ready episode
  attemptsEnded : ∀ id a, (world s).daemon.attempts id = some a → a.phase = .ended
  noCandidates : ∀ i x route, ¬ (fleet s).admission.candidate i x route
  noEligibleAge : ∀ key, (fleet s).engine.eligibleSince key = none
  noRetry : ∀ key : ParentDutyKey, (fleet s).engine.retries key.child = none ∨ ¬ key.current (world s)
  noPersonWait : ∀ i, (world s).daemon.personWaits i = none
  noAskIntent : ∀ id, (world s).agents.personAskIntents id = none
  noReport : ∀ id, (world s).agents.reports id = none
  noWorkChoice : ∀ id, (world s).agents.decisions id = none
  noWorkRequests : ∀ id, (fleet s).workRequests id = none
  noParentPending : ∀ key, (fleet s).engine.pending key = none
  noParentOwed : ∀ key, (fleet s).engine.owed key = none
  noParentChoice : ∀ key, (fleet s).engine.parentChoices key = none
  noParentDecision : ∀ key, (fleet s).engine.decisions key = none
  noWorkerFailure : ∀ id, s.native.duties.failures id = none
  noWorkerDue : ∀ id since, s.native.workers.due (id, since) = none
  finalizationRecorded : ∀ key result, s.native.finalization.outcomes key = some result →
    s.native.finalization.recorded key ≠ none
  finalizationPublished : ∀ key result, s.native.finalization.recorded key = some result →
    s.native.finalization.published key ≠ none
  drainControlEmpty : ∀ i, s.native.drain.control i = none
  grantAnswered : ∀ id res, (fleet s).grants id = some res → res.route = .needsGrant → (fleet s).grantReplies id ≠ none
  terminalAnswered : ∀ id req, (fleet s).finalRequests id = some req → (fleet s).finalReplies id ≠ none
  mailReceived : ∀ req, DurableReply s req ≠ none → mail.reply req ≠ none
  mailNotOffered : ∀ req, mail.offered req = none
  mailNotExpired : ∀ req, mail.expired req = none

structure Settled (s : RuleRunner.State) (mail : SenderState) : Prop extends Calm s mail where
  noSlots : (fleet s).occupied = []

structure SlotGuards (s : RuleRunner.State) : Prop where
  noRelease : ∀ r ∈ (fleet s).occupied,
    ¬ ((∃ why, (fleet s).grantReplies r.id = some (.refused why)) ∨
      ∃ x, (world s).dispatch.issues r.key.issue = some x ∧
        (x.key r.key.issue ≠ r.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
          x.row.status = .icebox ∨ x.row.status = .triage))
  workerAbsent : ∀ k id next, ¬ Fleet.Step (fleet s) .daemon (.engine (.workerIntent k id)) next
  noChoice : ∀ n k since, s.native.choice.candidate k since → ¬ NativeChoice.idleScope (atClock s n).fleet k

private theorem emptySlotGuards {s : RuleRunner.State} {mail : SenderState} (closed : Settled s mail) :
    SlotGuards s := by
  have absent {key} : ¬ (fleet s).hasAdmittedSlot key := by
    rintro ⟨r, member, _⟩
    rw [closed.noSlots] at member
    cases member
  refine ⟨?_, ?_, ?_⟩
  · intro r member _
    rw [closed.noSlots] at member
    cases member
  · intro k id next move
    cases move
    exact absent (by assumption : (fleet s).startsOpen ∧ (fleet s).hasAdmittedSlot k).2
  · intro n k since _ scope
    exact absent scope.2.1

variable {s : RuleRunner.State} {mail : SenderState}

private theorem impossibleValue {α : Type} {observed : Option α} {x : α}
    (empty : observed = none) (seen : observed = some x) : False := by
  rw [empty] at seen
  cases seen

private theorem noRunning (closed : Calm s mail) (n : Nat) (id : SessionId) (key : EscalationKey) (role : Role) :
    (world (atClock s n)).daemon.attempts id ≠ some ⟨key, role, .running⟩ := by
  intro found
  cases closed.attemptsEnded id _ found

private theorem noPending (closed : Calm s mail) (n : Nat) (id : SessionId) (ticket : StartClock) :
    ¬ (atClock s n).fleet.pending id ticket := by
  intro pending
  cases closed.attemptsEnded id _ pending.2.2

private theorem noWorkReady (closed : Calm s mail) (n : Nat) (duty : DispatchDuty) :
    ¬ duty.effect.ready (world (atClock s n)) := by
  cases duty with
  | deliver id =>
    rintro ⟨_, _, authored, _⟩
    exact impossibleValue (closed.noReport id) authored
  | commit obligation decision =>
    rintro ⟨_, _, _, _, _, _, present, _⟩
    exact impossibleValue (closed.noWorkChoice obligation) present

private theorem noDuty (closed : Calm s mail) (n : Nat) (duty : NativeDuties.Duty) (id : SessionId) (next f z) :
    ¬ NativeDuties.Step s.native.duties (atClock s n).fleet s.native.finalization .daemon (.delivery duty id) next f z := by
  intro move
  cases move
  have live : ∃ key, (world (atClock s n)).currentArchitect key id := ⟨_, by assumption⟩
  obtain ⟨key, _, attempt⟩ := live
  exact noRunning closed n id key .architect attempt

private def daemonTimed (e : TimedFleet.Event) : Prop :=
  DaemonHandler e ∨ (match e with | .start .. | .base (.work (.enqueue ..)) => True | _ => False)

private def dispatchTimed (e : TimedFleet.Event) : Prop :=
  DispatchHandler e ∨ (match e with | .base (.engine (.engine (.commitAsk _))) => True | _ => False)

attribute [local simp] daemonSelected dispatchSelected daemonTimed dispatchTimed DaemonHandler DispatchHandler
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] RuleRunner.EligibilityVerdict.event

private theorem daemonBase (closed : Calm s mail) (slots : SlotGuards s) {n : Nat} {action : Fleet.Action} {next : Fleet.State}
    (move : Fleet.Step (fleet (atClock s n)) .daemon action next) (guard : (atClock s n).fleet.baseGuard action)
    (selected : daemonTimed (.base action)) : False := by
  cases action <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    case reserve =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      exact closed.noCandidates _ _ _ (by assumption)
    case release =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      exact slots.noRelease _ (by assumption) (by assumption)
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _›
    exact noWorkReady closed n _ (by assumption)
  case engine action =>
    cases action <;> try simp at selected
    case enqueue =>
      cases move
      cases ‹V7.Step _ _ _ _›
      case overdueChild =>
        expose_names
        exact impossibleValue (closed.noEligibleAge _) queued
      case reportRepeatedFailure =>
        expose_names
        rcases closed.noRetry key with empty | unrelated
        · exact impossibleValue empty recorded
        · exact unrelated (by assumption)
    case engine event =>
      cases event <;> try simp at selected
      case wakePersonWait =>
        obtain ⟨_, _, _, wait, _, _, _, _⟩ := guard
        exact impossibleValue (closed.noPersonWait _) wait
      case nudgeArchitect =>
        cases move
        cases ‹V7.Step _ _ _ _›
        cases ‹Move _ _ _ _›
        expose_names
        exact noRunning closed n attemptId owed.key .architect live

private theorem noDaemonTimed (closed : Calm s mail) (slots : SlotGuards s) {n : Nat} {e : TimedFleet.Event}
    {t : TimedFleet.State}
    (notStart : ∀ key id, e = .start key id → ¬ (fleet s).hasAdmittedSlot key)
    (move : TimedFleet.Step (atClock s n).fleet .daemon e t) (selected : daemonTimed e) : False := by
  cases move
  case base => exact daemonBase closed slots (by assumption) (by assumption) selected
  case start =>
    cases ‹Fleet.Step (fleet (atClock s n)) .daemon (.engine (.retryArchitect _ _)) _›
    exact notStart _ _ rfl (by assumption : (fleet s).startsOpen ∧ (fleet s).hasAdmittedSlot _).2
  case worker => exact slots.workerAbsent _ _ _ (by assumption)
  case send => exact noPending closed n _ _ (by assumption)
  case timeout => exact noPending closed n _ _ (by assumption)
  case retire => exact noPending closed n _ _ (by assumption)
  case finishRelease =>
    obtain ⟨_, actor⟩ : ∃ a, s.fleet.releaseActor = some a := ⟨_, by assumption⟩
    rw [closed.noReleaseActor] at actor
    cases actor
  all_goals simp at selected

private theorem dispatchBase (closed : Calm s mail) {n : Nat} {action : Fleet.Action} {next : Fleet.State}
    (move : Fleet.Step (fleet (atClock s n)) .dispatch action next) (selected : dispatchTimed (.base action)) : False := by
  cases action <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    cases move
    cases ‹Admission.Step _ _ _ _›
    exact closed.grantAnswered _ _ (by assumption) (by assumption) (by assumption)
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _› <;> expose_names <;> exact impossibleValue (closed.noWorkRequests _) sent
  case terminal action =>
    cases action <;> try simp at selected
    cases move
    cases ‹TerminalStep _ _ _ _› <;> exact closed.terminalAnswered _ _ (by assumption) (by assumption)
  case engine action =>
    cases action <;> try simp at selected
    case engine event =>
      cases event <;> try simp at selected
      cases move
      cases ‹V7.Step _ _ _ _›
      cases ‹Move _ _ _ _›
      obtain ⟨id, _, present⟩ : ∃ id intent, (world s).agents.personAskIntents id = some intent := ⟨_, _, by assumption⟩
      rw [closed.noAskIntent id] at present
      cases present
    all_goals
      cases move
      cases ‹V7.Step _ _ _ _›
    case commitDuty =>
      expose_names
      exact impossibleValue (closed.noParentPending _) sent
    case refuseStaleDuty =>
      expose_names
      exact impossibleValue (closed.noParentPending _) sent
    case rearmDuty =>
      expose_names
      exact impossibleValue (closed.noParentPending _) sent
    case commitParentChoice =>
      expose_names
      exact impossibleValue (closed.noParentChoice _) sent
    case cancelParentChoice =>
      expose_names
      change ((fleet s).engine.owed key).isSome = true at received
      rw [closed.noParentOwed key] at received
      cases received
    case commitParentEffect =>
      expose_names
      exact impossibleValue (closed.noParentDecision _) decided
    case stopForChild =>
      expose_names
      exact impossibleValue (closed.noParentChoice _) sent

private theorem daemonFleetSelected {e : TimedFleet.Event} (selected : daemonSelected (.fleet e)) : daemonTimed e := by
  rcases selected with ⟨actual, taken, selected⟩ | ⟨key, id, taken⟩ | ⟨id, duty, taken⟩ | impossible
  · cases Option.some.inj taken
    exact Or.inl selected
  · cases Option.some.inj taken
    exact Or.inr trivial
  · cases Option.some.inj taken
    exact Or.inr trivial
  · exact impossible.elim

private theorem dispatchFleetSelected {e : TimedFleet.Event} (selected : dispatchSelected (.fleet e)) : dispatchTimed e := by
  rcases selected with ⟨actual, taken, selected⟩ | ⟨id, taken⟩ | impossible
  · cases Option.some.inj taken
    exact Or.inl selected
  · cases Option.some.inj taken
    exact Or.inr trivial
  · exact impossible.elim

private theorem closedSender {n p action next} (closed : Calm s mail)
    (move : SenderStep (atClock s n) mail p action next) : ¬ senderSelected action := by
  intro selected
  cases move <;> try cases selected
  case offer => exact closed.mailReceived _ (by assumption) (by assumption)
  case arrive =>
    obtain ⟨req, offered⟩ : ∃ req, mail.offered req = some () := ⟨_, by assumption⟩
    rw [closed.mailNotOffered req] at offered
    cases offered
  case receive =>
    obtain ⟨req, offered⟩ : ∃ req, mail.offered req = some () := ⟨_, by assumption⟩
    rw [closed.mailNotOffered req] at offered
    cases offered
  case retry =>
    obtain ⟨req, expired⟩ : ∃ req, mail.expired req = some () := ⟨_, by assumption⟩
    rw [closed.mailNotExpired req] at expired
    cases expired

inductive Profile where
  | original | undelivered | olderCheck | undrainedRelease | readyPriority | unreservedTurn | staleRelease
  | oversubscribed | staleGrant | exhaustedArchitect

def Profile.rules (profile : Profile) : Rules :=
  { fleet := match profile with
    | .original | .unreservedTurn | .staleGrant => .original
    | .undelivered => .acceptsUndelivered
    | .olderCheck => .creditsOldCheck
    | .undrainedRelease => .skipsReleaseDrain
    | .readyPriority => .ignoresReadyPriority
    | .staleRelease => .staleReleaseCompletion
    | .oversubscribed => .oversubscribes
    | .exhaustedArchitect => .skipsArchitectRecovery
    admission := match profile with
      | .unreservedTurn => .startsWithoutReservation
      | .staleGrant => .ignoresGrantRevision
      | _ => .original }

def UnreservedClosed (profile : Profile) (s : RuleRunner.State) : Prop :=
  profile = .unreservedTurn → ∀ i row, (world s).dispatch.issues i = some row → ¬ row.active

private theorem defaultLedgerIsLive {sc : RuleRunner.State} {i : IssueId}
    (empty : sc.native.drain.control i = none) :
    let l := sc.native.drain.ledger sc.fleet i
    l.process ≠ .crashed ∧ ∀ old target, l.phase ≠ .draining old target := by
  unfold NativeDrain.State.ledger
  rw [empty]
  cases (NativeDrain.world sc.fleet).dispatch.issues i <;>
    exact ⟨(by intro impossible; cases impossible), (by intro _ _ impossible; cases impossible)⟩

private theorem observedIsTimed {s t : TimedFleet.State} {e}
    (observed : AdmissionControls.DispatchObservation s e t) :
    TimedFleet.Step s .dispatch e t ∨ e = .base (.admission .external) := by
  cases observed
  · exact Or.inr rfl
  · exact Or.inl (.base _ _ _ _ (.admission _ _ _ _ (.eligibility _ _ _ true (by assumption))
      trivial trivial) trivial trivial)

private theorem auditIsTimed (closed : Calm s mail) {profile : Profile} {n p e t}
    (move : Audit.MoveWith profile.rules.fleet (atClock s n).fleet p e t) :
    (∃ actual, TimedFleet.Step (atClock s n).fleet p e actual) ∨ (∃ episode, e = .beginRelease episode) := by
  cases move with
  | native actual => exact .inl ⟨_, actual⟩
  | acceptsWrongCloseEvidence =>
    exact (closed.terminalAnswered _ _ (by assumption) (by assumption)).elim
  | skipsReleaseDrain => exact .inr ⟨_, rfl⟩
  | staleReleaseCompletion =>
    expose_names
    obtain ⟨last, ready⟩ := closed.ready
    change (fleet s).release = .active current at release
    rw [ready] at release
    cases release
  | oversubscribes =>
    exact (closed.noCandidates _ _ _ (by assumption)).elim
  | skipsArchitectRecovery => exact .inl ⟨_, by assumption⟩
  | _ => cases profile <;> contradiction

private theorem nativeFleetTrace (closed : Calm s mail) {profile : Profile} {n p e t}
    (unreserved : UnreservedClosed profile s)
    (move : RuleRunner.Step profile.rules (atClock s n) p (.fleet e) t) :
    (∃ actual, TimedFleet.Step (atClock s n).fleet p e actual) ∨ e = .base (.admission .external) ∨
      (∃ episode, e = .beginRelease episode) := by
  cases move with
  | fleet move _ _ _ _ _ _ =>
    rcases auditIsTimed closed move with actual | pause
    · exact .inl actual
    · exact .inr (.inr pause)
  | admission move _ _ _ _ _ _ =>
    cases move with
    | native step => exact Or.inl ⟨_, step⟩
    | observed step =>
      rcases observedIsTimed step with actual | external
      · exact .inl ⟨_, actual⟩
      · exact .inr (.inl external)
    | startsWithoutReservation =>
      have fault : profile.rules.admission = .startsWithoutReservation := by assumption
      have atFault : profile = .unreservedTurn := by cases profile <;> first | rfl | contradiction
      exact (unreserved atFault _ _ (by assumption) (by assumption)).elim
    | ignoresGrantRevision =>
      exact (closed.grantAnswered _ _ (by assumption) (by assumption) (by assumption)).elim
    | _ => cases profile <;> contradiction
  | parent move _ _ _ _ _ =>
    cases move with
    | native step _ => exact Or.inl ⟨_, step⟩
    | observed step =>
      rcases observedIsTimed step with actual | external
      · exact .inl ⟨_, actual⟩
      · exact .inr (.inl external)
    | dropsOverdueChildDuty => contradiction
  | dropChildFailureDuty =>
    have fault := (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases profile <;> cases fault

private theorem daemonQuiet (closed : Calm s mail) (slots : SlotGuards s) {profile : Profile} {n : Nat} {e t}
    (unreserved : UnreservedClosed profile s)
    (notStart : ∀ key id, timedEvent e = some (.start key id) → ¬ (fleet s).hasAdmittedSlot key)
    (move : RuleRunner.Step profile.rules (atClock s n) .daemon e t) : ¬ daemonSelected e := by
  intro selected
  by_cases raw : ∃ timed, e = .fleet timed
  · obtain ⟨timed, rfl⟩ := raw
    rcases nativeFleetTrace closed unreserved move with ⟨_, timedMove⟩ | rfl | ⟨_, rfl⟩
    · exact noDaemonTimed closed slots (fun key id eq => notStart key id (congrArg some eq)) timedMove
        (daemonFleetSelected selected)
    · exact (daemonFleetSelected selected).elim (fun broken => broken.elim) (fun broken => broken.elim)
    · exact (daemonFleetSelected selected).elim (fun broken => broken.elim) (fun broken => broken.elim)
  cases move
  all_goals try (exact raw ⟨_, rfl⟩)
  all_goals try (simp at selected)
  case gap =>
    obtain ⟨_, found⟩ : ∃ cursor, s.gap = some cursor := ⟨_, by assumption⟩
    rw [closed.ungapped] at found
    cases found
  case gapDropChildFailureDuty =>
    expose_names
    have impossible : s.gap = some cursor := tracked
    rw [closed.ungapped] at impossible
    cases impossible
  case request =>
    obtain ⟨_, found⟩ : ∃ cursor, s.request = some cursor := ⟨_, by assumption⟩
    rw [closed.untracked] at found
    cases found
  case expireQueue => exact noPending closed n _ _ (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ .daemon _ _ _› <;>
      exact noRunning closed n _ _ .worker (by assumption)
  case replaceSilent =>
    obtain ⟨key, id, _, found⟩ : ∃ key id, (world (atClock s n)).currentArchitect key id := ⟨_, _, by assumption⟩
    exact noRunning closed n id key .architect found
  case dutyInput => cases ‹NativeDuties.Duty› <;> simp at selected
  case duties =>
    cases ‹NativeDuties.Step _ _ _ .daemon _ _ _ _›
    assumption
  case recoverReady =>
    expose_names
    exact impossibleValue (closed.noSavedReady id) saved
  case retireReady =>
    expose_names
    exact impossibleValue (closed.noSavedReady id) saved
  case retireOlder =>
    expose_names
    exact live (closed.attemptsEnded id attempt found)
  case drain =>
    cases ‹NativeDrain.Event› <;> try simp at selected
    cases ‹NativeDrain.Step _ _ .daemon (.cancelStart _ _) _ _›
    exact noPending closed n _ _ (by assumption)

private theorem noDispatchTimed (closed : Calm s mail) {n : Nat} {e : TimedFleet.Event}
    {t : TimedFleet.State} (move : TimedFleet.Step (atClock s n).fleet .dispatch e t)
    (selected : dispatchTimed e) : False := by
  cases move
  exact dispatchBase closed (by assumption) selected

private theorem dispatchQuiet (closed : Calm s mail) (slots : SlotGuards s) {profile : Profile} {n : Nat} {e t}
    (unreserved : UnreservedClosed profile s)
    (move : RuleRunner.Step profile.rules (atClock s n) .dispatch e t) : ¬ dispatchSelected e := by
  intro selected
  by_cases raw : ∃ timed, e = .fleet timed
  · obtain ⟨timed, rfl⟩ := raw
    rcases nativeFleetTrace closed unreserved move with ⟨_, timedMove⟩ | rfl | ⟨_, rfl⟩
    · exact noDispatchTimed closed timedMove (dispatchFleetSelected selected)
    · exact (dispatchFleetSelected selected).elim (fun broken => broken.elim) (fun broken => broken.elim)
    · exact (dispatchFleetSelected selected).elim (fun broken => broken.elim) (fun broken => broken.elim)
  cases move
  all_goals try (exact raw ⟨_, rfl⟩)
  all_goals try (simp at selected)
  case gap =>
    obtain ⟨_, found⟩ : ∃ cursor, s.gap = some cursor := ⟨_, by assumption⟩
    rw [closed.ungapped] at found
    cases found
  case request =>
    obtain ⟨_, found⟩ : ∃ cursor, s.request = some cursor := ⟨_, by assumption⟩
    rw [closed.untracked] at found
    cases found
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ .dispatch _ _ _›
    obtain ⟨id, since, _, found⟩ : ∃ id since key, s.native.workers.due (id, since) = some key :=
      ⟨_, _, _, by assumption⟩
    rw [closed.noWorkerDue id since] at found
    cases found
  case dutyInput => cases ‹NativeDuties.Duty› <;> simp at selected
  case duties =>
    cases ‹NativeDuties.Step _ _ _ .dispatch _ _ _ _› <;> try simp at selected
    case finalized =>
      obtain ⟨key, result, _, _, actual⟩ : ∃ key result f z, NativeFinalization.Step s.native.finalization
          (atClock s n).fleet .dispatch (.record key result) z f := ⟨_, _, _, _, by assumption⟩
      cases actual
      exact closed.finalizationRecorded key result (by assumption) (by assumption)
    case session =>
      obtain ⟨id, _, found⟩ : ∃ id entry, s.native.duties.failures id = some entry :=
        ⟨_, _, by assumption⟩
      rw [closed.noWorkerFailure id] at found
      cases found
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ .dispatch _ _ _› <;> try simp at selected
    exact closed.finalizationPublished _ _ (by assumption) (by assumption)
  case drain =>
    cases ‹NativeDrain.Event› <;> try simp at selected
    case boot =>
      obtain ⟨issue, _, _, actual⟩ : ∃ issue next f, NativeDrain.Step s.native.drain (atClock s n).fleet
          .dispatch (.boot issue) next f := ⟨_, _, _, by assumption⟩
      cases actual
      exact (defaultLedgerIsLive (sc := atClock s n) (closed.drainControlEmpty issue)).1 (by assumption)
    case authorizeStartCancellation =>
      cases ‹NativeDrain.Step _ _ .dispatch (.authorizeStartCancellation _ _) _ _›
      exact noPending closed n _ _ (by assumption)
    case finishSwitch =>
      cases ‹NativeDrain.Step _ _ .dispatch (.finishSwitch _ _ _) _ _›
      exact (defaultLedgerIsLive (sc := atClock s n) (closed.drainControlEmpty _)).2 _ _ (by assumption)
    case abortSwitch =>
      cases ‹NativeDrain.Step _ _ .dispatch (.abortSwitch _ _) _ _›
      exact (defaultLedgerIsLive (sc := atClock s n) (closed.drainControlEmpty _)).2 _ _ (by assumption)
  case openChoice =>
    exact slots.noChoice _ _ _ (by assumption) (by assumption)
  case creditWrongDelivery =>
    expose_names
    cases profile <;> simp [Profile.rules, RuleRunner.Rules.creditsWrongDelivery] at fault
  case dropFinalization => cases profile <;> contradiction

private theorem noScopedDispatch (closed : Calm s mail) (n : Nat) (e : RuleRunner.Event) :
    ¬ scopedDispatchSelected (atClock s n) e := by
  rintro (⟨i, _, _, _, ⟨old, target, phase⟩, _⟩ |
    ⟨i, _, _, attached, _⟩ | ⟨i, _, _, _, _, due⟩ | ⟨obligation, _, guard, _⟩)
  · exact (defaultLedgerIsLive (sc := atClock s n) (closed.drainControlEmpty i)).2 old target phase
  · change s.modeIssue = some i at attached
    rw [closed.unattached] at attached
    cases attached
  · obtain ⟨_, _, _, _, target, phase, _⟩ := due
    exact (defaultLedgerIsLive (sc := atClock s n) (closed.drainControlEmpty i)).2 .a2 target phase
  · exact impossibleValue (closed.noWorkChoice obligation) guard.2.1

theorem quietAt (closed : Settled s mail) (profile : Profile) (n : Nat)
    (unreserved : UnreservedClosed profile s := by intro impossible; cases impossible) :
    QuietAt profile.rules (atClock s n) mail := by
  have slots := emptySlotGuards closed
  refine ⟨fun _ _ step => daemonQuiet closed.toCalm slots unreserved ?_ step,
    fun _ _ step => dispatchQuiet closed.toCalm slots unreserved step,
    fun _ _ _ step => closedSender closed.toCalm step, noDuty closed.toCalm n,
    fun e _ _ => noScopedDispatch closed.toCalm n e⟩
  intro key id seen
  rintro ⟨r, member, _⟩
  rw [closed.noSlots] at member
  cases member

def quietRun (closed : Settled s mail) (profile : Profile) : Runner profile.rules where
  state n := atClock s (s.fleet.now + n)
  owner _ := .daemon
  event _ := .fleet .tick
  sender _ := mail
  senderEvent _ := none
  valid n := by
    simp only [Nat.not_lt_zero, ite_false]
    refine ⟨?_, rfl, ?_⟩
    · simpa only [Nat.add_assoc] using settledClockStep (rules := profile.rules) s (s.fleet.now + n)
        closed.unattached closed.ungapped closed.unbuffered closed.unqueued
        (fun id key => noRunning closed.toCalm _ id key .worker)
    · unfold RuleRunner.NativeUrgency.permits
      split <;> exact .inr (.inl (by simp [atClock, RuleRunner.Rules.allowsNormal, closed.unbuffered]))

theorem quietRunTemporal (closed : Settled s mail) (profile : Profile)
    (unreserved : UnreservedClosed profile s := by intro impossible; cases impossible) :
    Temporal (quietRun closed profile) := by
  refine temporalFromQuietTail (finish := 0) (fun n _ => quietAt closed profile (s.fleet.now + n) unreserved)
    ?_ ?_ closed.unattached
  · intro n deadline
    exact ⟨max n deadline, Nat.le_max_left .., by change deadline ≤ s.fleet.now + max n deadline; omega⟩
  · intro n episode active _
    obtain ⟨last, ready⟩ := closed.ready
    change (fleet s).release = .active episode at active
    rw [ready] at active
    cases active

/-- A retained sole slot may still owe a retry. All other handler
families are checked against the exact retained state, not a slotless copy. -/
theorem temporalWithOneStart (closed : Calm s mail) (slots : SlotGuards s)
    (profile : Profile) (unreserved : UnreservedClosed profile s) (key : EscalationKey)
    (sole : ∀ other, (fleet s).hasAdmittedSlot other → other = key)
    (r : Runner profile.rules) (uniform : r.originalUntil = 0)
    (states : ∀ n, ∃ time, r.state n = atClock s time)
    (sender : ∀ n, r.sender n = mail)
    (starts : Services r .daemon (fun event => ∃ id, timedEvent event = some (.start key id)))
    (clock : ClockRuns r) : Temporal r := by
  have policy (n : Nat) : r.policy n = profile.rules := by simp [Runner.policy, uniform]
  have detached (n : Nat) : (r.state n).modeIssue = none := by
    obtain ⟨time, state⟩ := states n
    rw [state]
    exact closed.unattached
  have daemon {selects : RuleRunner.Event → Prop}
      (chosen : ∀ e, selects e → daemonSelected e)
      (other : ∀ e id, selects e → timedEvent e ≠ some (.start key id)) : Services r .daemon selects := by
    intro n recurs
    obtain ⟨m, _, e, t, hit, move, _⟩ := recurs n (Nat.le_refl _)
    obtain ⟨time, state⟩ := states m
    rw [state, policy] at move
    apply (daemonQuiet closed slots unreserved ?_ move (chosen e hit)).elim
    intro subject id seen held
    rw [sole subject held] at seen
    exact other e id hit seen
  have dispatch {selects : RuleRunner.Event → Prop}
      (chosen : ∀ e, selects e → dispatchSelected e) : Services r .dispatch selects := by
    intro n recurs
    obtain ⟨m, _, e, t, hit, move, _⟩ := recurs n (Nat.le_refl _)
    obtain ⟨time, state⟩ := states m
    rw [state, policy] at move
    exact (dispatchQuiet closed slots unreserved move (chosen e hit)).elim
  have scopedService {selects : RuleRunner.State → RuleRunner.Event → Prop}
      (chosen : ∀ s e, selects s e → scopedDispatchSelected s e) : ServicesAt r .dispatch selects := by
    intro n recurs
    obtain ⟨m, _, e, _, hit, _, _⟩ := recurs n (Nat.le_refl _)
    obtain ⟨time, state⟩ := states m
    rw [state] at hit
    exact (noScopedDispatch closed time e (chosen _ _ hit)).elim
  have transport (part) (action : RuleRunner.SenderAction) (chosen : senderSelected action) :
      SenderService r part action := by
    intro n recurs
    obtain ⟨m, _, next, move, _⟩ := recurs n (Nat.le_refl _)
    obtain ⟨time, state⟩ := states m
    rw [state, sender] at move
    exact (closedSender closed move chosen).elim
  have duty (kind : NativeDuties.Duty) (attempt : SessionId) : DutyService r kind attempt := by
    intro n recurs
    obtain ⟨m, _, ⟨⟨next, fleet, finalization, read, _⟩, _⟩⟩ := recurs n (Nat.le_refl _)
    obtain ⟨time, state⟩ := states m
    rw [state] at read
    exact (noDuty closed time kind attempt next fleet finalization read).elim
  refine ⟨?_, ?_, ?_, clock, ?_⟩
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro event handler
      apply daemon (fun _ hit => Or.inl ⟨event, hit, handler⟩)
      intro e id got other
      have same := Option.some.inj (got.symm.trans other)
      subst event
      cases handler
    · intro subject
      by_cases same : subject = key
      · subst subject; exact starts
      · apply daemon (fun _ ⟨id, hit⟩ => Or.inr (Or.inl ⟨subject, id, hit⟩))
        intro e id ⟨j, hit⟩ other
        have eq := Option.some.inj (hit.symm.trans other)
        cases eq
        contradiction
    · intro id
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
    · intro id
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
    · intro req; exact transport _ (.retry req) trivial
    · intro id
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
    · intro id since
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
    · intro id
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
    · intro owed attempt
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
    · intro id attempt; exact duty (.work id) attempt
    · intro id attempt; exact duty (.refusal id) attempt
    · intro work
      apply daemon (fun _ ⟨id, hit⟩ => Or.inr (Or.inr (Or.inl ⟨id, work, hit⟩)))
      rintro _ _ ⟨_, hit⟩ other
      cases Option.some.inj (hit.symm.trans other)
    · intro key attempt; exact duty (.parent key) attempt
    · intro issue attempt
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
    · intro attempt
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
    · intro attempt
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
    · intro attempt
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
  · refine ⟨?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_, ?_⟩
    · intro event handler; exact dispatch (fun _ hit => Or.inl ⟨event, hit, handler⟩)
    · intro id; exact dispatch (fun _ hit => Or.inr (Or.inl ⟨id, hit⟩))
    · intro attempt sequence; exact dispatch (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro attempt since; exact dispatch (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro key outcome; exact dispatch (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro key outcome; exact dispatch (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro issue; exact dispatch (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro _ attached; rw [detached] at attached; cases attached
    · intro key; exact dispatch (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro issue attempt; exact dispatch (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
    · intro issue epoch
      apply dispatch
      intro _ choice
      rcases choice with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
      · exact Or.inr (Or.inr trivial)
      · exact Or.inr (Or.inr trivial)
      · rw [detached] at attached; cases attached
    · refine ⟨?_, ?_, ?_⟩
      · intro issue epoch address source
        exact scopedService (fun _ _ h => Or.inl ⟨issue, epoch, address, source, h⟩)
      · intro issue epoch source
        exact scopedService (fun _ _ h => Or.inr (Or.inl ⟨issue, epoch, source, h⟩))
      · intro issue epoch kind
        exact scopedService (fun _ _ h => Or.inr (Or.inr (Or.inl ⟨issue, epoch, kind, h⟩)))
    · intro obligation decision
      exact scopedService (fun _ _ h => Or.inr (Or.inr (Or.inr ⟨obligation, decision, h⟩)))
  · refine ⟨?_, ?_, ?_, ?_⟩
    · intro id
      exact daemon (fun _ hit => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial))) (by rintro _ _ rfl h; cases h)
    · intro id; exact dispatch (fun _ hit => hit.symm ▸ Or.inr (Or.inr trivial))
    · exact daemon (fun _ ⟨_, hit⟩ => hit.symm ▸ Or.inr (Or.inr (Or.inr trivial)))
        (by rintro _ _ ⟨_, rfl⟩ h; cases h)
    · intro req
      exact ⟨transport _ (.offer req) trivial, transport _ (.arrive req) trivial, transport _ (.receive req) trivial⟩
  · intro n episode active _
    obtain ⟨time, state⟩ := states n
    rw [state] at active
    obtain ⟨last, ready⟩ := closed.ready
    change (fleet s).release = .active episode at active
    rw [ready] at active
    cases active

#print axioms Calm
#print axioms SlotGuards
#print axioms temporalWithOneStart

#print axioms quietAt
#print axioms quietRun
#print axioms quietRunTemporal

#print axioms Settled

end Engine.V7.Contracts.Proofs.R12a2.SettledTail
