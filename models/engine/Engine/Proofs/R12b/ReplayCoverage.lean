import Engine.Proofs.R12b.ReplayClock

noncomputable section

namespace Engine.V7.Proofs.R12b.ReplayTrace

open Engine.V6 Contracts TimedFleet FairContinuation
open RuleRunner (DurableReply RequestRef SenderStep ReplyPayload)

private theorem noLive {merge n id attempt}
    (known : (world (settledAt merge n)).daemon.attempts id = some attempt) : attempt.phase = .ended :=
  settlementNoLiveAttempt merge id attempt known

private theorem noPending (merge : OpaqueMerge.State) (n : Nat) (id : SessionId) (ticket : StartClock) :
    ¬ (settledAt merge n).fleet.pending id ticket := by
  intro pending
  exact (show AttemptPhase.pending ≠ .ended by decide) (noLive pending.2.2)

private theorem noCandidate (merge : OpaqueMerge.State) (n : Nat) (i : IssueId) (row : Issue)
    (route : Admission.Route) : ¬ (fleet (settledAt merge n)).admission.candidate i row route := by
  intro candidate
  have found := candidate.1.1
  change (world (commonSettlement merge)).dispatch.issues i = some row at found
  rw [settledIssueTable] at found
  split at found
  · have same := Option.some.inj found
    subst row
    cases route with
    | needsGrant => cases candidate.2.1
    | alreadyWorking => rcases candidate.2.1 with o | o | o | o <;> cases o
  · cases found

private theorem noWorkReady (merge : OpaqueMerge.State) (n : Nat) (duty : DispatchDuty) :
    ¬ duty.effect.ready (world (settledAt merge n)) := by
  cases duty with
  | deliver id =>
    rintro ⟨_, _, authored, _⟩
    cases authored
  | commit i req =>
    rintro ⟨_, _, _, _, _, _, found, _⟩
    cases found

private theorem noWorkOutbox (merge : OpaqueMerge.State) (n : Nat) (id : Nat) (duty : DispatchDuty) :
    (fleet (settledAt merge n)).workRequests id ≠ some duty := by
  intro found
  change none = some duty at found
  cases found

private theorem grantAnswered (merge : OpaqueMerge.State) (n : Nat) (id : Nat) (res : Admission.Reservation)
    (recorded : (fleet (settledAt merge n)).grants id = some res) :
    (fleet (settledAt merge n)).grantReplies id ≠ none := by
  by_cases same : id = 3
  · subst id
    intro h
    cases h
  · change put (fun _ : Nat => none) 3
      (some (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = some res at recorded
    simp [put, same] at recorded

private theorem stopAnswered (merge : OpaqueMerge.State) (n : Nat) (id : Nat) (req : TerminalRequest)
    (recorded : (fleet (settledAt merge n)).finalRequests id = some req) :
    (fleet (settledAt merge n)).finalReplies id ≠ none := by
  by_cases same : id = 4
  · subst id
    intro h
    cases h
  · change put (fun _ : Nat => none) 4 (some (.stop key (.person 0) 0 3)) id = some req at recorded
    simp [put, same] at recorded

private def daemonTimed (e : TimedFleet.Event) : Prop :=
  DaemonHandler e ∨ (match e with | .start .. | .base (.work (.enqueue ..)) => True | _ => False)
private def dispatchTimed (e : TimedFleet.Event) : Prop :=
  DispatchHandler e ∨ (match e with | .base (.engine (.engine (.commitAsk _))) => True | _ => False)

attribute [local simp] daemonTimed dispatchTimed DaemonHandler DispatchHandler

private theorem noDaemonBase {merge n action next}
    (actual : Fleet.Step (fleet (settledAt merge n)) .daemon action next)
    (guard : (settledAt merge n).fleet.baseGuard action) (target : daemonTimed (.base action)) : False := by
  cases action <;> try simp at target
  case admission a =>
    cases a <;> try simp at target
    case reserve =>
      cases actual
      cases ‹Admission.Step _ _ _ _›
      exact noCandidate merge n _ _ _ (by assumption)
    case release =>
      cases actual
      cases ‹Admission.Step _ _ _ _›
      have member : ∃ res, res ∈ (fleet (settledAt merge n)).occupied := ⟨_, by assumption⟩
      obtain ⟨_, absent⟩ := member
      cases absent
  case work a =>
    cases a <;> try simp at target
    cases actual
    cases ‹WorkStep _ _ _ _›
    exact noWorkReady merge n _ (by assumption)
  case engine a =>
    cases a <;> try simp at target
    case enqueue =>
      cases actual
      cases ‹V7.Step _ _ _ _› <;> first
        | (have h : ∃ key time, (fleet (settledAt merge n)).engine.eligibleSince key = some time := ⟨_, _, by assumption⟩
           obtain ⟨_, _, absent⟩ := h
           cases absent)
        | (have h : ∃ key retry, (fleet (settledAt merge n)).engine.retries key = some retry := ⟨_, _, by assumption⟩
           obtain ⟨_, _, absent⟩ := h
           cases absent)
    case engine a =>
      cases a <;> try simp at target
      case wakePersonWait =>
        obtain ⟨_, _, _, absent, _⟩ := guard
        cases absent
      case nudgeArchitect =>
        cases actual
        cases ‹V7.Step _ _ _ _›
        cases ‹Move _ _ _ _›
        have h : ∃ id d, (world (settledAt merge n)).dispatch.obligations id = some d := ⟨_, _, by assumption⟩
        obtain ⟨_, d, noneHere⟩ := h
        change none = some d at noneHere
        cases noneHere

private theorem noDaemonTimed {merge n e t}
    (actual : TimedFleet.Step (settledAt merge n).fleet .daemon e t) (selected : daemonTimed e) : False := by
  cases actual
  case base => exact noDaemonBase (by assumption) (by assumption) selected
  case start =>
    have edge : ∃ key id next, Fleet.Step (fleet (settledAt merge n)) .daemon (.engine (.retryArchitect key id)) next :=
      ⟨_, _, _, by assumption⟩
    obtain ⟨key, _, _, ready⟩ := edge
    cases ready
    obtain ⟨_, _, held, _, _⟩ := (by assumption :
      (fleet (settledAt merge n)).startsOpen ∧ (fleet (settledAt merge n)).hasAdmittedSlot key)
    cases held
  case worker =>
    have edge : ∃ key id next, Fleet.Step (fleet (settledAt merge n)) .daemon (.engine (.workerIntent key id)) next :=
      ⟨_, _, _, by assumption⟩
    obtain ⟨key, _, _, ready⟩ := edge
    cases ready
    obtain ⟨_, _, held, _, _⟩ := (by assumption :
      (fleet (settledAt merge n)).startsOpen ∧ (fleet (settledAt merge n)).hasAdmittedSlot key)
    cases held
  case send => exact noPending merge n _ _ (by assumption)
  case timeout => exact noPending merge n _ _ (by assumption)
  case retire => exact noPending merge n _ _ (by assumption)
  case finishRelease =>
    have h : ∃ actor, (settledAt merge n).fleet.releaseActor = some actor := ⟨_, by assumption⟩
    obtain ⟨_, noneHere⟩ := h
    cases noneHere
  all_goals simp at selected

private theorem noDispatchBase {merge n action next}
    (actual : Fleet.Step (fleet (settledAt merge n)) .dispatch action next)
    (selected : dispatchTimed (.base action)) : False := by
  cases action <;> try simp at selected
  case admission a =>
    cases a <;> try simp at selected
    cases actual
    cases ‹Admission.Step _ _ _ _›
    exact grantAnswered merge n _ _ (by assumption) (by assumption)
  case work a =>
    cases a <;> try simp at selected
    cases actual
    cases ‹WorkStep _ _ _ _› <;> expose_names <;> exact noWorkOutbox merge n id duty sent
  case terminal a =>
    cases a <;> try simp at selected
    cases actual
    cases ‹TerminalStep _ _ _ _› <;> exact stopAnswered merge n _ _ (by assumption) (by assumption)
  case engine a =>
    cases a <;> try simp at selected
    case engine a =>
      cases a <;> try simp at selected
      cases actual
      cases ‹V7.Step _ _ _ _›
      cases ‹Move _ _ _ _›
      have h : ∃ id intent, (world (settledAt merge n)).agents.personAskIntents id = some intent := ⟨_, _, by assumption⟩
      obtain ⟨_, _, impossible⟩ := h
      cases impossible
    all_goals
      cases actual
      cases ‹V7.Step _ _ _ _› <;> first
        | (have h : ∃ key d, (fleet (settledAt merge n)).engine.pending key = some d := ⟨_, _, by assumption⟩
           obtain ⟨_, _, impossible⟩ := h
           cases impossible)
        | (have h : ∃ key choice, (fleet (settledAt merge n)).engine.parentChoices key = some choice := ⟨_, _, by assumption⟩
           obtain ⟨_, _, impossible⟩ := h
           cases impossible)
        | (have h : ∃ key choice, (fleet (settledAt merge n)).engine.decisions key = some choice := ⟨_, _, by assumption⟩
           obtain ⟨_, _, impossible⟩ := h
           cases impossible)
        | (have h : ∃ key, ((fleet (settledAt merge n)).engine.owed key).isSome := ⟨_, by assumption⟩
           obtain ⟨_, impossible⟩ := h
           cases impossible)

private theorem noDispatchTimed {merge n e t}
    (actual : TimedFleet.Step (settledAt merge n).fleet .dispatch e t) (selected : dispatchTimed e) : False := by
  cases actual
  exact noDispatchBase (by assumption) selected

private def wanted (part : Part) (e : TimedFleet.Event) : Prop :=
  match part with
  | .daemon => daemonTimed e
  | .dispatch => dispatchTimed e
  | _ => False

attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] RuleRunner.EligibilityVerdict.event

private theorem noTimedOffer {merge n rules p e event t}
    (move : RuleRunner.Step rules (settledAt merge n) p event t)
    (label : timedEvent event = some e) (selected : wanted p e) : False := by
  cases move
  all_goals
    try
      have missing : (settledAt merge n).gap = none := by assumption
      change some _ = none at missing
      cases missing
  all_goals try (simp at label)
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> try simp at label
    case native =>
      subst e
      cases p <;> first
        | exact noDaemonTimed (by assumption) selected
        | exact noDispatchTimed (by assumption) selected
        | exact selected.elim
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
  case gapDropChildFailureDuty =>
    subst e
    cases ‹GapControls.Step _ _ _ _ _›
    exact noDaemonTimed (by assumption) selected
  all_goals
    have missing : (settledAt merge n).gap = none := by assumption
    change some _ = none at missing
    cases missing

private theorem activeLedger (merge : OpaqueMerge.State) (n : Nat) (i : IssueId) :
    (∃ mode, ((settledAt merge n).native.drain.ledger (settledAt merge n).fleet i).phase = .active mode) ∧
    ((settledAt merge n).native.drain.ledger (settledAt merge n).fleet i).process = .running := by
  have noControl : (settledAt merge n).native.drain.control i = none := rfl
  have issue : (NativeDrain.world (settledAt merge n).fleet).dispatch.issues i =
      if i = 0 then some finalIssue else none := settledIssueTable merge i
  simp only [NativeDrain.State.ledger, noControl, issue, Option.getD_none]
  by_cases same : i = 0 <;> simp [same]

private theorem notDraining {merge n i} :
    ¬ NativeDrain.InDrain (settledAt merge n).native.drain (settledAt merge n).fleet i := by
  rintro ⟨_, old, target, phase⟩
  obtain ⟨⟨_, active⟩, _⟩ := activeLedger merge n i
  rw [active] at phase
  cases phase

private theorem noArchitect {merge n key id} : ¬ (world (settledAt merge n)).currentArchitect key id := by
  rintro ⟨_, observed⟩
  exact (show AttemptPhase.running ≠ .ended by decide) (noLive observed)

private theorem nativeQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat)
    {part selects} (need : NativeNeed part selects) :
    ¬ NativeOffer (gapRules (selectedGap faulty)) ⟨settledAt merge n, mailboxSettled⟩ part selects := by
  rintro ⟨event, t, selected, step, _⟩
  cases need
  case daemonTimed e known => exact noTimedOffer step selected (Or.inl known)
  case dispatchTimed e known => exact noTimedOffer step selected (Or.inl known)
  case start key =>
    obtain ⟨id, label⟩ := selected
    exact noTimedOffer step label (Or.inr trivial)
  case enqueue duty =>
    obtain ⟨id, label⟩ := selected
    exact noTimedOffer step label (Or.inr trivial)
  case commitAsk id => exact noTimedOffer step selected (Or.inr trivial)
  case endObsolete =>
    subst event
    cases step
    cases ‹GapControls.Step _ _ _ _ _›
    obtain ⟨attempt, _, _, found, _, running, _, _⟩ := (by assumption : GapControls.State.olderAttempt _ _ _)
    exact (show AttemptPhase.running ≠ .ended by decide) (running.symm.trans (noLive found))
  case reconnect =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    expose_names
    have exactCursor : ((commonSettlement merge).gap.getD (GapControls.initial (settledAt merge n).fleet).cursor) =
        cursor := Option.some.inj tracked
    subst cursor
    cases move <;> (rename_i impossible; rcases impossible with offline | behind)
    all_goals first | cases offline | exact (show ¬ 7 < 6 by decide) behind
  case retry | receive | publishReply =>
    subst event
    cases step
    have h : ∃ cursor, (settledAt merge n).request = some cursor := ⟨_, by assumption⟩
    obtain ⟨_, missing⟩ := h
    cases missing
  case expire =>
    subst event
    cases step
    exact noPending merge n _ _ (by assumption)
  case workerDue | workerExhaust =>
    subst event
    cases step
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;>
      (have h : ∃ key id, (world (settledAt merge n)).daemon.attempts id = some ⟨key, .worker, .running⟩ :=
          ⟨_, _, by assumption⟩
       obtain ⟨_, _, found⟩ := h
       exact (show AttemptPhase.running ≠ .ended by decide) (noLive found))
  case silent =>
    subst event
    cases step
    have h : ∃ id record, (world (settledAt merge n)).dispatch.obligations id = some record := ⟨_, _, by assumption⟩
    obtain ⟨_, _, absent⟩ := h
    cases absent
  case cancel | authorizeCancel =>
    subst event
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> exact notDraining (by assumption)
  case retire =>
    subst event
    cases step
    expose_names
    exact live (noLive found)
  case recoverReady | retireReady =>
    subst event
    cases step
    have h : ∃ id frame, (settledAt merge n).native.savedReady id = some frame := ⟨_, _, by assumption⟩
    obtain ⟨_, _, missing⟩ := h
    cases missing
  case session =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
    have h : ∃ id item, (settledAt merge n).native.duties.failures id = some item := ⟨_, _, by assumption⟩
    obtain ⟨_, _, missing⟩ := h
    cases missing
  case workerSource =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    have h : ∃ id seq key, (settledAt merge n).native.workers.due (id, seq) = some key := ⟨_, _, _, by assumption⟩
    obtain ⟨_, _, _, missing⟩ := h
    cases missing
  case finalized key outcome =>
    obtain ⟨owed, rfl⟩ := selected
    cases step with
    | duties _ move _ =>
      cases move
      have h : ∃ f z, NativeFinalization.Step (settledAt merge n).native.finalization
          (settledAt merge n).fleet .dispatch (.record key outcome) z f := ⟨_, _, by assumption⟩
      obtain ⟨_, _, finalized⟩ := h
      have missing := finalized.recordEffects.2.1
      cases missing
    | creditWrongDelivery =>
      expose_names
      simp [RuleRunner.Rules.creditsWrongDelivery, gapRules] at fault
    | dropFinalization => contradiction
  case publishFinal =>
    subst event
    cases step
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    have h : ∃ key result, (settledAt merge n).native.finalization.recorded key = some result := ⟨_, _, by assumption⟩
    obtain ⟨_, _, missing⟩ := h
    cases missing
  case drainBoot issue =>
    subst event
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    have crashed : ((settledAt merge n).native.drain.ledger (settledAt merge n).fleet issue).process = .crashed :=
      by assumption
    rw [(activeLedger merge n issue).2] at crashed
    cases crashed
  case attachedBoot =>
    subst event
    cases step
    have h : ∃ issue, (settledAt merge n).modeIssue = some issue := ⟨_, by assumption⟩
    obtain ⟨_, absent⟩ := h
    cases absent
  case choice key =>
    obtain ⟨_, rfl⟩ := selected
    cases step
    have idle : NativeChoice.idleScope (settledAt merge n).fleet key := by assumption
    obtain ⟨res, listed, _, _⟩ := idle.2.1
    cases listed
  case carriedWorkerNudge =>
    subst event
    cases step
    obtain ⟨id, owed, stamp, enabled⟩ : ∃ id owed stamp,
        (settledAt merge n).carriedWorkerNudgeEnabled id owed stamp := ⟨_, _, _, by assumption⟩
    obtain ⟨record, tracked, _⟩ := enabled
    change (none : Option NativeDrain.WorkerCancellation) = some record at tracked
    cases tracked

private theorem scopedQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) {selects}
    (need : ScopedNeed selects) :
    ¬ ∃ e t, selects (settledAt merge n) e ∧
      RuleRunner.Step (gapRules (selectedGap faulty)) (settledAt merge n) .dispatch e t ∧
      RuleRunner.NativeUrgency.permits (gapRules (selectedGap faulty)) (settledAt merge n) e := by
  rintro ⟨e, t, selected, step, _⟩
  cases need
  case conclusion issue epoch =>
    rcases selected with ⟨target, rfl⟩ | rfl | ⟨attached, _⟩
    · cases step
      cases ‹NativeDrain.Step _ _ _ _ _ _›
      obtain ⟨⟨mode, active⟩, _⟩ := activeLedger merge n issue
      have h : ∃ old next, ((settledAt merge n).native.drain.ledger (settledAt merge n).fleet issue).phase =
        .draining old next := ⟨_, _, by assumption⟩
      obtain ⟨_, _, draining⟩ := h
      rw [active] at draining
      cases draining
    · cases step
      cases ‹NativeDrain.Step _ _ _ _ _ _›
      obtain ⟨⟨mode, active⟩, _⟩ := activeLedger merge n issue
      have h : ∃ old next, ((settledAt merge n).native.drain.ledger (settledAt merge n).fleet issue).phase =
        .draining old next := ⟨_, _, by assumption⟩
      obtain ⟨_, _, draining⟩ := h
      rw [active] at draining
      cases draining
    · cases attached
  case nativeDisposition issue epoch address source =>
    obtain ⟨⟨_, _, draining⟩, _⟩ := selected
    obtain ⟨⟨_, active⟩, _⟩ := activeLedger merge n issue
    rw [active] at draining
    cases draining
  case attachedDisposition issue epoch source =>
    have impossible : (none : Option IssueId) = some issue := selected.1
    cases impossible
  case dutyDisposition issue epoch duty =>
    obtain ⟨_, _, allowed⟩ := selected
    obtain ⟨_, _, _, _, _, draining, _⟩ := allowed
    obtain ⟨⟨_, active⟩, _⟩ := activeLedger merge n issue
    rw [active] at draining
    cases draining
  case rejectDecision obligation decision =>
    have absent : (none : Option AuthoredDecision) = some decision := selected.1.2.1
    cases absent
  case preTicketCancellation issue attempt source =>
    obtain ⟨_, _, enabled⟩ := selected
    obtain ⟨_, _, _, draining⟩ := enabled.1
    obtain ⟨⟨_, active⟩, _⟩ := activeLedger merge n issue
    rw [active] at draining
    cases draining

private theorem senderTables (req : RequestRef) :
    mailboxSettled.offered req = none ∧ mailboxSettled.expired req = none := by
  by_cases g : req = .grant 3
  · subst req
    exact ⟨rfl, rfl⟩
  · by_cases t : req = .terminal 4
    · subst req
      exact ⟨rfl, rfl⟩
    · change put (put (put (put (fun _ : RequestRef => none) (.grant 3) (some ()))
        (.grant 3) none) (.terminal 4) (some ())) (.terminal 4) none req = none ∧
        put (put (fun _ : RequestRef => none) (.grant 3) none) (.terminal 4) none req = none
      simp [put, g, t]

private theorem recordedReplyAlreadyRead {merge n req}
    (durable : DurableReply (settledAt merge n) req ≠ none) : mailboxSettled.reply req ≠ none := by
  cases req with
  | grant id =>
    by_cases correct : id = 3
    · subst id
      intro h
      cases h
    · have noneHere : DurableReply (settledAt merge n) (.grant id) = none := by
        change (put (fun _ : Nat => none) 3 (some (.committed ⟨0, 2⟩ : Admission.Reply)) id).map
          ReplyPayload.grant = none
        simp [put, correct]
      exact (durable noneHere).elim
  | terminal id =>
    by_cases correct : id = 4
    · subst id
      intro h
      cases h
    · have noneHere : DurableReply (settledAt merge n) (.terminal id) = none := by
        change (put (fun _ : Nat => none) 4 (some (.committed : TerminalReply)) id).map
          ReplyPayload.terminal = none
        simp [put, correct]
      exact (durable noneHere).elim
  | work id => exact (durable rfl).elim
  | parent key => exact (durable rfl).elim

private def offeredAction : RuleRunner.SenderAction → Prop
  | .offer _ | .arrive _ | .receive _ | .retry _ => True
  | _ => False

private theorem senderQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) {part action}
    (need : SenderNeed part action) :
    ¬ SenderOffer (gapRules (selectedGap faulty)) ⟨settledAt merge n, mailboxSettled⟩ part action := by
  rintro ⟨next, edge, _⟩
  have noService {part : Part} {action : RuleRunner.SenderAction} {next : RuleRunner.SenderState}
      (edge : SenderStep (settledAt merge n) mailboxSettled part action next) :
      ¬ offeredAction action := by
    intro selected
    cases edge <;> try cases selected
    case offer => exact recordedReplyAlreadyRead (by assumption) (by assumption)
    case arrive =>
      expose_names
      rw [(senderTables req).1] at offered
      cases offered
    case receive =>
      expose_names
      rw [(senderTables req).1] at offered
      cases offered
    case retry =>
      expose_names
      rw [(senderTables req).2] at expired
      cases expired
  exact noService edge (by cases need <;> trivial)

private theorem dutyQuiet (merge : OpaqueMerge.State) (faulty : Bool) (n : Nat) (duty attempt) :
    ¬ DutyOffer (gapRules (selectedGap faulty)) ⟨settledAt merge n, mailboxSettled⟩ duty attempt := by
  rintro ⟨⟨_, _, _, actual, _⟩, _⟩
  cases actual
  exact noArchitect (by assumption)

private def tickSchedule : Schedule Nat Unit where
  legal := fun n _ m => m = n + 1
  serves := fun id n _ m => id = 0 ∧ m = n + 1
  next := fun n => ⟨(), n + 1, rfl⟩

/-- The same legal clock schedule covers both settled projections. The
service coverage fields use actual transition impossibility at this cut. -/
def settledPolicy (merge : OpaqueMerge.State) (faulty : Bool) :
    Policy (gapRules (selectedGap faulty)) Nat Unit where
  view := fun n => ⟨settledAt merge n, mailboxSettled⟩
  choice := fun _ => { owner := .daemon, event := .gap (.fleet .tick), senderEvent := none }
  scheduler := tickSchedule
  sound n _ m legal := by
    change m = n + 1 at legal
    subst m
    exact settledClockEdge merge faulty n
  native need := ⟨1, fun n offer => (nativeQuiet merge faulty n need offer).elim,
    fun _ _ _ impossible => by cases impossible.1⟩
  stateService need := ⟨1, fun n offer => (scopedQuiet merge faulty n need offer).elim,
    fun _ _ _ impossible => by cases impossible.1⟩
  sender need := ⟨1, fun n offer => (senderQuiet merge faulty n need offer).elim,
    fun _ _ _ impossible => by cases impossible.1⟩
  duty kind attempt := ⟨1, fun n offer => (dutyQuiet merge faulty n kind attempt offer).elim,
    fun _ _ _ impossible => by cases impossible.1⟩
  clock := by
    refine ⟨0, ?_, ?_⟩
    · intro states actions legal n
      exact ⟨n, Nat.le_refl _, actions n, states (n + 1), legal n, rfl, legal n⟩
    · intro n _ m served
      change n < m
      rw [served.2]
      exact Nat.lt_succ_self _
  clockFrame n _ m legal := by
    change m = n + 1 at legal
    change n ≤ m
    omega
  release episode := by
    refine ⟨1, ?_, ?_⟩
    · intro n active _
      change Fleet.Release.ready 0 = .active episode at active
      cases active
    · intro _ _ _ impossible
      cases impossible.1
  carryRelease := fun _ _ _ _ _ active _ _ => by cases active

#print axioms nativeQuiet

end Engine.V7.Proofs.R12b.ReplayTrace
