import Engine.Proofs.R12b.GitShutdown
import Engine.Proofs.R12b.GitPolicy
import Engine.Proofs.R12b.Quiet

noncomputable section

namespace Engine.V7.Proofs.R12b.GitTrace

open Engine.V6 Contracts TimedFleet
open RuleRunner (RequestRef ReplyPayload DurableReply SenderStep)

private def idle (n : Nat) := atClock settled n

private theorem noPending (n : Nat) (id : SessionId) (ticket : StartClock) :
    ¬ (idle n).fleet.pending id ticket := by
  intro pending
  have found := pending.2.2
  change (world settled).daemon.attempts id = _ at found
  rw [settledAttempt] at found
  by_cases same : id = 3
  · rw [ite_eq_left same] at found
    have phase := congrArg Attempt.phase (Option.some.inj found)
    cases phase
  · rw [ite_eq_right same] at found
    cases found

private theorem noRunning (n : Nat) (id : SessionId) (key : EscalationKey) (role : Role) :
    (world (idle n)).daemon.attempts id ≠ some ⟨key, role, .running⟩ := by
  intro found
  change (world settled).daemon.attempts id = _ at found
  rw [settledAttempt] at found
  by_cases same : id = 3
  · rw [ite_eq_left same] at found
    have phase := congrArg Attempt.phase (Option.some.inj found)
    cases phase
  · rw [ite_eq_right same] at found
    cases found

private theorem noCandidate (n : Nat) (i : IssueId) (x : Issue) (route : Admission.Route) :
    ¬ (fleet (idle n)).admission.candidate i x route := by
  intro c
  have found := c.1.1
  change (world settled).dispatch.issues i = some x at found
  rw [settledIssue] at found
  by_cases same : i = 0
  · rw [ite_eq_left same] at found
    have equal := Option.some.inj found
    subst x
    cases route with
    | needsGrant => cases c.2.1
    | alreadyWorking => rcases c.2.1 with h | h | h | h <;> cases h
  · rw [ite_eq_right same] at found
    cases found

private theorem noWorkReady (n : Nat) (duty : DispatchDuty) : ¬ duty.effect.ready (world (idle n)) := by
  cases duty with
  | deliver id =>
    rintro ⟨_, _, authored, _⟩
    cases authored
  | commit i req =>
    rintro ⟨_, _, _, _, _, _, found, _⟩
    cases found

private theorem noDuty (n : Nat) (duty : NativeDuties.Duty) (id : SessionId) (next f z) :
    ¬ NativeDuties.Step (idle n).native.duties (idle n).fleet (idle n).native.finalization
      .daemon (.delivery duty id) next f z := by
  intro move
  cases move
  have live : ∃ key, (world (idle n)).currentArchitect key id := ⟨_, by assumption⟩
  obtain ⟨key, _, attempt⟩ := live
  exact noRunning n id key .architect attempt

private def daemonTimed (e : TimedFleet.Event) : Prop :=
  DaemonHandler e ∨ (match e with | .start .. | .base (.work (.enqueue ..)) => True | _ => False)

private def dispatchTimed (e : TimedFleet.Event) : Prop :=
  DispatchHandler e ∨ (match e with | .base (.engine (.engine (.commitAsk _))) => True | _ => False)

attribute [local simp] daemonSelected dispatchSelected daemonTimed dispatchTimed DaemonHandler DispatchHandler
attribute [local simp] timedEvent RuleRunner.Event.capturedFleet NativeDuties.Event.timedEvent
attribute [local simp] RuleRunner.EligibilityVerdict.event

private theorem daemonBase {n : Nat} {action : Fleet.Action} {next : Fleet.State}
    (move : Fleet.Step (fleet (idle n)) .daemon action next) (guard : (idle n).fleet.baseGuard action)
    (selected : daemonTimed (.base action)) : False := by
  cases action <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    case reserve =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      exact noCandidate n _ _ _ (by assumption)
    case release =>
      cases move
      cases ‹Admission.Step _ _ _ _›
      have member : ∃ res, res ∈ (fleet (idle n)).occupied := ⟨_, by assumption⟩
      obtain ⟨_, listed⟩ := member
      cases listed
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _›
    exact noWorkReady n _ (by assumption)
  case engine action =>
    cases action <;> try simp at selected
    case enqueue =>
      cases move
      cases ‹V7.Step _ _ _ _› <;> (first
        | have h : ∃ key time, (fleet (idle n)).engine.eligibleSince key = some time := ⟨_, _, by assumption⟩
          obtain ⟨_, _, absent⟩ := h
          cases absent
        | have h : ∃ key retry, (fleet (idle n)).engine.retries key = some retry := ⟨_, _, by assumption⟩
          obtain ⟨_, _, absent⟩ := h
          cases absent)
    case engine event =>
      cases event <;> try simp at selected
      case wakePersonWait =>
        obtain ⟨_, _, _, missing, _⟩ := guard
        cases missing
      case nudgeArchitect =>
        cases move
        cases ‹V7.Step _ _ _ _›
        cases ‹Move _ _ _ _›
        have h : ∃ id d, (world (idle n)).dispatch.obligations id = some d := ⟨_, _, by assumption⟩
        obtain ⟨_, _, absent⟩ := h
        cases absent

private theorem noDaemonTimed {n : Nat} {e : TimedFleet.Event} {t : TimedFleet.State}
    (move : TimedFleet.Step (idle n).fleet .daemon e t) (selected : daemonTimed e) : False := by
  cases move
  case base => exact daemonBase (by assumption) (by assumption) selected
  case start =>
    have step : ∃ key id next,
        Fleet.Step (fleet (idle n)) .daemon (.engine (.retryArchitect key id)) next := ⟨_, _, _, by assumption⟩
    obtain ⟨key, _, _, step⟩ := step
    cases step
    obtain ⟨_, _, held, _, _⟩ := (by assumption :
      (fleet (idle n)).startsOpen ∧ (fleet (idle n)).hasAdmittedSlot key)
    cases held
  case worker =>
    have step : ∃ key id next,
        Fleet.Step (fleet (idle n)) .daemon (.engine (.workerIntent key id)) next := ⟨_, _, _, by assumption⟩
    obtain ⟨key, _, _, step⟩ := step
    cases step
    obtain ⟨_, _, held, _, _⟩ := (by assumption :
      (fleet (idle n)).startsOpen ∧ (fleet (idle n)).hasAdmittedSlot key)
    cases held
  case send => exact noPending n _ _ (by assumption)
  case timeout => exact noPending n _ _ (by assumption)
  case retire => exact noPending n _ _ (by assumption)
  case finishRelease =>
    have h : ∃ actor, (idle n).fleet.releaseActor = some actor := ⟨_, by assumption⟩
    obtain ⟨_, impossible⟩ := h
    cases impossible
  all_goals simp at selected

private theorem grantAlreadyAnswered (n : Nat) (id : Nat) (res : Admission.Reservation)
    (recorded : (fleet (idle n)).grants id = some res) : (fleet (idle n)).grantReplies id ≠ none := by
  by_cases same : id = 3
  · subst id
    intro h
    cases h
  · change put (fun _ : Nat => none) 3
      (some (⟨3, startKey, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation)) id = some res at recorded
    simp [put, same] at recorded

private theorem terminalAlreadyAnswered (n : Nat) (id : Nat) (req : TerminalRequest)
    (recorded : (fleet (idle n)).finalRequests id = some req) : (fleet (idle n)).finalReplies id ≠ none := by
  by_cases same : id = 4
  · subst id
    intro h
    cases h
  · change put (fun _ : Nat => none) 4 (some stopRequest) id = some req at recorded
    simp [put, same] at recorded

private theorem noWorkOutbox (n : Nat) (id : Nat) (duty : DispatchDuty) :
    (fleet (idle n)).workRequests id ≠ some duty := by
  intro found
  change none = some duty at found
  cases found

private theorem dispatchBase {n : Nat} {action : Fleet.Action} {next : Fleet.State}
    (move : Fleet.Step (fleet (idle n)) .dispatch action next) (selected : dispatchTimed (.base action)) : False := by
  cases action <;> try simp at selected
  case admission action =>
    cases action <;> try simp at selected
    cases move
    cases ‹Admission.Step _ _ _ _›
    exact grantAlreadyAnswered n _ _ (by assumption) (by assumption)
  case work action =>
    cases action <;> try simp at selected
    cases move
    cases ‹WorkStep _ _ _ _› <;> expose_names <;> exact noWorkOutbox n id duty sent
  case terminal action =>
    cases action <;> try simp at selected
    cases move
    cases ‹TerminalStep _ _ _ _› <;> exact terminalAlreadyAnswered n _ _ (by assumption) (by assumption)
  case engine action =>
    cases action <;> try simp at selected
    case engine event =>
      cases event <;> try simp at selected
      cases move
      cases ‹V7.Step _ _ _ _›
      cases ‹Move _ _ _ _›
      have h : ∃ id intent, (world (idle n)).agents.personAskIntents id = some intent := ⟨_, _, by assumption⟩
      obtain ⟨_, _, impossible⟩ := h
      cases impossible
    all_goals
      cases move
      cases ‹V7.Step _ _ _ _› <;> first
        | (have h : ∃ key d, (fleet (idle n)).engine.pending key = some d := ⟨_, _, by assumption⟩
           obtain ⟨_, _, absent⟩ := h
           cases absent)
        | (have h : ∃ key choice, (fleet (idle n)).engine.parentChoices key = some choice := ⟨_, _, by assumption⟩
           obtain ⟨_, _, absent⟩ := h
           cases absent)
        | (have h : ∃ key choice, (fleet (idle n)).engine.decisions key = some choice := ⟨_, _, by assumption⟩
           obtain ⟨_, _, absent⟩ := h
           cases absent)
        | (have h : ∃ key, ((fleet (idle n)).engine.owed key).isSome := ⟨_, by assumption⟩
           obtain ⟨_, absent⟩ := h
           cases absent)

private theorem noDispatchTimed {n : Nat} {e : TimedFleet.Event} {t : TimedFleet.State}
    (move : TimedFleet.Step (idle n).fleet .dispatch e t) (selected : dispatchTimed e) : False := by
  cases move
  exact dispatchBase (by assumption) selected

private theorem observedIsTimed {s t : TimedFleet.State} {e}
    (observed : AdmissionControls.DispatchObservation s e t) :
    TimedFleet.Step s .dispatch e t ∨ e = .base (.admission .external) := by
  cases observed
  · exact Or.inr rfl
  · exact Or.inl (.base _ _ _ _ (.admission _ _ _ _ (.eligibility _ _ _ true (by assumption))
      trivial trivial) trivial trivial)

private theorem nativeFleetTrace {s t : RuleRunner.State} {p e}
    (move : RuleRunner.Step Original s p (.fleet e) t) :
    TimedFleet.Step s.fleet p e t.fleet ∨ e = .base (.admission .external) := by
  cases move with
  | fleet move _ _ _ _ _ _ => exact Or.inl (Audit.originalStep move)
  | admission move _ _ _ _ _ _ =>
    cases move with
    | native step => exact Or.inl step
    | observed step => exact observedIsTimed step
    | missesProtectedVerdict => contradiction
    | ignoresGrantRevision => contradiction
    | startsWithoutReservation => contradiction
    | commitsStoppedGrant => contradiction
  | parent move _ _ _ _ _ =>
    cases move with
    | native step _ => exact Or.inl step
    | observed step => exact observedIsTimed step
    | dropsOverdueChildDuty => contradiction
  | dropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault

private theorem daemonFleetSelected {e : TimedFleet.Event} (selected : daemonSelected (.fleet e)) :
    daemonTimed e := by
  rcases selected with ⟨actual, taken, selected⟩ | ⟨key, id, taken⟩ | ⟨id, duty, taken⟩ | impossible
  · cases Option.some.inj taken
    exact Or.inl selected
  · cases Option.some.inj taken
    exact Or.inr trivial
  · cases Option.some.inj taken
    exact Or.inr trivial
  · exact impossible.elim

private theorem dispatchFleetSelected {e : TimedFleet.Event} (selected : dispatchSelected (.fleet e)) :
    dispatchTimed e := by
  rcases selected with ⟨actual, taken, selected⟩ | ⟨id, taken⟩ | impossible
  · cases Option.some.inj taken
    exact Or.inl selected
  · cases Option.some.inj taken
    exact Or.inr trivial
  · exact impossible.elim

private theorem rawDaemonQuiet {n : Nat} {e t}
    (move : RuleRunner.Step Original (idle n) .daemon e t) :
    ¬ daemonSelected e := by
  intro selected
  by_cases raw : ∃ timed, e = .fleet timed
  · obtain ⟨timed, rfl⟩ := raw
    rcases nativeFleetTrace move with timedMove | rfl
    · exact noDaemonTimed timedMove (daemonFleetSelected selected)
    · exact (daemonFleetSelected selected).elim (fun broken => broken.elim) (fun broken => broken.elim)
  cases move
  all_goals try (exact raw ⟨_, rfl⟩)
  all_goals try (simp at selected)
  case gap =>
    have h : ∃ cursor, (idle n).gap = some cursor := ⟨_, by assumption⟩
    obtain ⟨_, absent⟩ := h
    cases absent
  case gapDropChildFailureDuty => cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case request =>
    have h : ∃ cursor, (idle n).request = some cursor := ⟨_, by assumption⟩
    obtain ⟨_, absent⟩ := h
    cases absent
  case expireQueue => exact noPending n _ _ (by assumption)
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ .daemon _ _ _› <;> exact noRunning n _ _ .worker (by assumption)
  case replaceSilent =>
    have h : ∃ id d, (world (idle n)).dispatch.obligations id = some d := ⟨_, _, by assumption⟩
    obtain ⟨_, d, absent⟩ := h
    change none = some d at absent
    cases absent
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> simp at selected
  case duties =>
    cases ‹NativeDuties.Step _ _ _ .daemon _ _ _ _›
    assumption
  case retireOlder =>
    expose_names
    change (world settled).daemon.attempts id = some attempt at found
    rw [settledAttempt] at found
    split at found
    · have same := Option.some.inj found
      cases same
      exact live rfl
    · cases found
  case recoverReady | retireReady =>
    have saved : ∃ id frame, (idle n).native.savedReady id = some frame := ⟨_, _, by assumption⟩
    obtain ⟨_, _, absent⟩ := saved
    cases absent
  case applyCarriedWorkerNudge =>
    obtain ⟨id, owed, stamp, enabled⟩ : ∃ id owed stamp,
        (GitTrace.idle n).carriedWorkerNudgeEnabled id owed stamp := ⟨_, _, _, by assumption⟩
    obtain ⟨record, tracked, _⟩ := enabled
    change (none : Option NativeDrain.WorkerCancellation) = some record at tracked
    cases tracked
  case drain =>
    cases ‹NativeDrain.Event› <;> try simp at selected
    cases ‹NativeDrain.Step _ _ .daemon (.cancelStart _ _) _ _›
    exact noPending n _ _ (by assumption)

private theorem noDrain (n : Nat) (issue : IssueId) {old target}
    (draining : ((idle n).native.drain.ledger (idle n).fleet issue).phase = .draining old target) : False := by
  have active : ∃ mode, ((idle n).native.drain.ledger (idle n).fleet issue).phase = .active mode := by
    have noControl : (idle n).native.drain.control issue = none := rfl
    unfold NativeDrain.State.ledger
    rw [noControl]
    cases (NativeDrain.world (idle n).fleet).dispatch.issues issue <;> exact ⟨_, rfl⟩
  obtain ⟨_, exactMode⟩ := active
  cases exactMode.symm.trans draining

private theorem rawDispatchQuiet {n : Nat} {e t}
    (move : RuleRunner.Step Original (idle n) .dispatch e t) :
    ¬ dispatchSelected e := by
  intro selected
  by_cases raw : ∃ timed, e = .fleet timed
  · obtain ⟨timed, rfl⟩ := raw
    rcases nativeFleetTrace move with timedMove | rfl
    · exact noDispatchTimed timedMove (dispatchFleetSelected selected)
    · exact (dispatchFleetSelected selected).elim (fun broken => broken.elim) (fun broken => broken.elim)
  cases move
  all_goals try (exact raw ⟨_, rfl⟩)
  all_goals try (simp at selected)
  case gap =>
    have h : ∃ cursor, (idle n).gap = some cursor := ⟨_, by assumption⟩
    obtain ⟨_, absent⟩ := h
    cases absent
  case request =>
    have h : ∃ cursor, (idle n).request = some cursor := ⟨_, by assumption⟩
    obtain ⟨_, absent⟩ := h
    cases absent
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ .dispatch _ _ _›
    have h : ∃ attempt since key, (idle n).native.workers.due (attempt, since) = some key :=
      ⟨_, _, _, by assumption⟩
    obtain ⟨_, _, _, absent⟩ := h
    cases absent
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> simp at selected
  case duties =>
    cases ‹NativeDuties.Step _ _ _ .dispatch _ _ _ _› <;> try simp at selected
    case finalized =>
      have h : ∃ key result, (idle n).native.finalization.outcomes key = some result := by
        have step : ∃ key result f z, NativeFinalization.Step (idle n).native.finalization
            (idle n).fleet .dispatch (.record key result) z f := ⟨_, _, _, _, by assumption⟩
        obtain ⟨key, result, _, _, step⟩ := step
        exact ⟨key, result, step.recordEffects.2.1⟩
      obtain ⟨_, _, absent⟩ := h
      cases absent
    case session =>
      have h : ∃ id entry, (idle n).native.duties.failures id = some entry := ⟨_, _, by assumption⟩
      obtain ⟨_, _, absent⟩ := h
      cases absent
  case finalization =>
    cases ‹NativeFinalization.Step _ _ .dispatch _ _ _› <;> try simp at selected
    have h : ∃ key result, (idle n).native.finalization.recorded key = some result := ⟨_, _, by assumption⟩
    obtain ⟨_, _, absent⟩ := h
    cases absent
  case drain =>
    cases ‹NativeDrain.Event› <;> try simp at selected
    case boot =>
      have boot : ∃ issue next f, NativeDrain.Step (idle n).native.drain (idle n).fleet
          .dispatch (.boot issue) next f := ⟨_, _, _, by assumption⟩
      obtain ⟨issue, _, _, step⟩ := boot
      cases step
      have crashed : (settled.native.drain.ledger settled.fleet issue).process = .crashed := by assumption
      rw [settledDrainRunning issue] at crashed
      cases crashed
    case authorizeStartCancellation =>
      cases ‹NativeDrain.Step _ _ .dispatch (.authorizeStartCancellation _ _) _ _›
      exact noPending n _ _ (by assumption)
    case finishSwitch | abortSwitch =>
      cases ‹NativeDrain.Step _ _ _ _ _ _›
      exact noDrain n _ (by assumption)
  case openChoice =>
    expose_names
    obtain ⟨_, held, _, _⟩ := idle.2.1
    cases held
  case creditWrongDelivery =>
    expose_names
    simp [RuleRunner.Rules.creditsWrongDelivery] at fault
  case dropFinalization => contradiction

private theorem offerAlreadyReceived {n : Nat} {req : RequestRef}
    (durable : DurableReply (idle n) req ≠ none) : settledSender.reply req ≠ none := by
  cases req with
  | grant id =>
    by_cases same : id = 3
    · subst id
      intro h
      cases h
    · have unpublished : DurableReply (idle n) (.grant id) = none := by
        change (put (fun _ : Nat => none) 3 (some (.committed ⟨0, 2⟩ : Admission.Reply)) id).map
          ReplyPayload.grant = none
        simp [put, same]
      exact (durable unpublished).elim
  | terminal id =>
    by_cases same : id = 4
    · subst id
      intro h
      cases h
    · have unpublished : DurableReply (idle n) (.terminal id) = none := by
        change (put (fun _ : Nat => none) 4 (some (.committed : TerminalReply)) id).map
          ReplyPayload.terminal = none
        simp [put, same]
      exact (durable unpublished).elim
  | work id => exact (durable rfl).elim
  | parent key => exact (durable rfl).elim

private theorem senderTableEmpty (req : RequestRef) :
    settledSender.offered req = none ∧ settledSender.expired req = none := by
  by_cases grant : req = .grant 3
  · subst req
    exact ⟨rfl, rfl⟩
  · by_cases term : req = .terminal 4
    · subst req
      exact ⟨rfl, rfl⟩
    · change put (put (put (put (fun _ : RequestRef => none) (.grant 3) (some ()))
        (.grant 3) none) (.terminal 4) (some ())) (.terminal 4) none req = none ∧
        put (put (fun _ : RequestRef => none) (.grant 3) none) (.terminal 4) none req = none
      simp [put, grant, term]

private theorem transportQuiet {n : Nat} {p e next}
    (move : SenderStep (idle n) settledSender p e next) : ¬ senderSelected e := by
  intro selected
  cases move <;> try cases selected
  case offer =>
    exact offerAlreadyReceived (by assumption) (by assumption)
  case arrive =>
    have h : ∃ req, settledSender.offered req = some () := ⟨_, by assumption⟩
    obtain ⟨req, present⟩ := h
    rw [(senderTableEmpty req).1] at present
    cases present
  case receive =>
    have h : ∃ req, settledSender.offered req = some () := ⟨_, by assumption⟩
    obtain ⟨req, present⟩ := h
    rw [(senderTableEmpty req).1] at present
    cases present
  case retry =>
    have h : ∃ req, settledSender.expired req = some () := ⟨_, by assumption⟩
    obtain ⟨req, present⟩ := h
    rw [(senderTableEmpty req).2] at present
    cases present

private theorem scopedQuiet (n : Nat) (event : RuleRunner.Event) :
    ¬ scopedDispatchSelected (idle n) event := by
  rintro (⟨issue, _, _, _, ⟨_, _, draining⟩, _⟩ | ⟨_, _, _, attached, _⟩ |
    ⟨issue, _, _, _, _, allowed⟩ | ⟨_, decision, rejected, _⟩ | ⟨issue, _, _, _, _, cancel⟩)
  · exact noDrain n issue draining
  · cases attached
  · obtain ⟨_, _, _, _, _, draining, _⟩ := allowed
    exact noDrain n issue draining
  · have absent : (none : Option AuthoredDecision) = some decision := rejected.2.1
    cases absent
  · obtain ⟨_, _, _, draining⟩ := cancel.1
    exact noDrain n issue draining

theorem stoppedTailQuiet (reads : Bool) (n : Nat) : QuietAt (gitRules reads) (idle n) settledSender :=
  ⟨fun _ _ step => rawDaemonQuiet (gitPolicySubset step),
    fun _ _ step => rawDispatchQuiet (gitPolicySubset step),
    fun _ _ _ step => transportQuiet step, noDuty n, fun event _ _ => scopedQuiet n event⟩

#print axioms stoppedTailQuiet
end Engine.V7.Proofs.R12b.GitTrace
