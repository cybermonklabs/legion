import Engine.Proofs.R12a.CloseTimedService

namespace Engine.V7.Contracts.Proofs.R12a.ReadyClose

open Engine.V6 TimedFleet

private theorem closeLedger {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} (i : IssueId) :
    ∃ mode, ((closeQuiet merge bad clock).native.drain.ledger (closeQuiet merge bad clock).fleet i).phase = .active mode := by
  let s := closeQuiet merge bad clock
  have untouched : s.native.drain.control i = none := by cases bad <;> rfl
  let defaultControl := (((world s).dispatch.issues i).map fun x =>
    ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}
  change ∃ mode, ((s.native.drain.control i).getD defaultControl).phase = .active mode
  rw [untouched]
  unfold defaultControl
  cases (world s).dispatch.issues i <;> exact ⟨_, rfl⟩

private theorem closeLedgerRunning {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} (i : IssueId) :
    ((closeQuiet merge bad clock).native.drain.ledger (closeQuiet merge bad clock).fleet i).process = .running := by
  let s := closeQuiet merge bad clock
  have untouched : s.native.drain.control i = none := by cases bad <;> rfl
  let defaultControl := (((world s).dispatch.issues i).map fun x =>
    ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}
  change ((s.native.drain.control i).getD defaultControl).process = .running
  rw [untouched]
  unfold defaultControl
  cases (world s).dispatch.issues i <;> rfl

private theorem closeNoDrainPhase {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {i old target}
    (draining : ((closeQuiet merge bad clock).native.drain.ledger (closeQuiet merge bad clock).fleet i).phase =
      .draining old target) : False := by
  obtain ⟨_, active⟩ := closeLedger (merge := merge) (bad := bad) (clock := clock) i
  rw [active] at draining
  cases draining

private theorem closeNoWorker {merge : OpaqueMerge.State} {bad : Bool} {clock id : Nat} {key phase}
    (running : (world (closeQuiet merge bad clock)).daemon.attempts id = some ⟨key, .worker, phase⟩) :
    False := by
  rw [closeAttempts] at running
  split at running
  · have role := congrArg Attempt.role (Option.some.inj running)
    cases role
  · cases running

private theorem closeNoChoice {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {key since}
    (candidate : (closeQuiet merge bad clock).native.choice.candidate key since) : False := by
  cases bad
  · have idle : NativeChoice.idleScope (closeRelease merge).fleet key := by
      change (NativeChoice.State.capture (answered merge false).native.choice (answered merge false).fleet
        (closeRelease merge).fleet).candidate key since at candidate
      rcases candidate with ⟨_, idle⟩ | ⟨ready, _, _, _⟩
      · exact idle
      · exact ready.1
    obtain ⟨_, absent, _⟩ := idle.2.1
    exact List.not_mem_nil absent
  · have idle : NativeChoice.idleScope (answered merge true).fleet key := by
      change (NativeChoice.State.capture (readyCloseRequested merge).native.choice (readyCloseRequested merge).fleet
        (answered merge true).fleet).candidate key since at candidate
      rcases candidate with ⟨_, idle⟩ | ⟨ready, _, _, _⟩
      · exact idle
      · exact ready.1
    have same : key = root := closeSlotKey (merge := merge) (bad := true) (clock := 0) idle.2.1
    subst key
    exact idle.2.2.2.2 (.refusal (.terminal 2)) ⟨_, rfl, rfl, rfl⟩

def CloseNativeNeed : RuleRunner.Event → Prop
  | .gap (.endObsolete _) | .gap (.reconnect _)
  | .request (.retry _) | .request (.receive _) | .request (.publish _)
  | .queueExpired _ | .replaceSilent .. | .workerClock (.due ..) | .workerClock (.exhaust _)
  | .duties (.session ..) | .duties (.finalized ..)
  | .workerDueSource (.commit ..) | .finalization (.publish ..) | .drain (.boot _) | .mode .boot
  | .openChoice .. | .retireOlder _ | .recoverReady _ | .retireReady _
  | .applyCarriedWorkerNudge ..
  | .drain (.cancelStart ..) | .drain (.authorizeStartCancellation ..)
  | .drain (.finishSwitch ..) | .drain (.abortSwitch ..)
  | .mode (.finishSwitch ..) | .mode (.abortSwitch _) => True
  | _ => False

private theorem closeNoRetirement {merge : OpaqueMerge.State} {bad : Bool} {clock id : Nat} {attempt : Attempt} {row : Issue}
    (found : (world (closeQuiet merge bad clock)).daemon.attempts id = some attempt)
    (current : (world (closeQuiet merge bad clock)).dispatch.issues attempt.key.issue = some row)
    (older : attempt.key.epoch < row.row.basis.epoch ∨
      (closeQuiet merge bad clock).staleNativeIncumbent id attempt)
    (live : attempt.phase ≠ .ended) : False := by
  rw [closeAttempts] at found
  split at found
  · cases Option.some.inj found
    cases bad
    · exact live rfl
    · rcases older with older | ⟨_, _, _, _, stamp, _, _, _, _, stale⟩
      · have same : verifiedRow = row := Option.some.inj current
        subst row
        exact (Nat.lt_irrefl 0) older
      · change stamp < 0 at stale
        exact (Nat.not_lt_zero _) stale
  · cases found

private theorem closeNoNativeNeed {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {part e next}
    (step : RuleRunner.Step (rules bad) (closeQuiet merge bad clock) part e next)
    (demanded : CloseNativeNeed e) : False := by
  cases step <;> try exact demanded
  case mode => cases bad <;> contradiction
  case recoverReady => cases bad <;> contradiction
  case retireReady => cases bad <;> contradiction
  case openChoice => exact closeNoChoice (by assumption)
  case retireOlder => exact closeNoRetirement (by assumption) (by assumption) (by assumption) (by assumption)
  case gap => cases bad <;> contradiction
  case request => cases bad <;> contradiction
  case replaceSilent => cases bad <;> contradiction
  case expireQueue => exact closeNoPending (by assumption)
  case applyCarriedWorkerNudge =>
    obtain ⟨_, absent, _⟩ := ‹RuleRunner.State.carriedWorkerNudgeEnabled _ _ _ _›
    cases bad <;> cases absent
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first | exact demanded | exact closeNoWorker (by assumption)
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact closeNoWorker (by assumption)
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact demanded
    case authorizeStartCancellation => exact closeNoPending (by assumption)
    case cancelStart => exact closeNoPending (by assumption)
    case finishSwitch => exact closeNoDrainPhase (by assumption)
    case abortSwitch => exact closeNoDrainPhase (by assumption)
    case boot =>
      have down := ‹((closeQuiet merge bad clock).native.drain.ledger (closeQuiet merge bad clock).fleet _).process =
        .crashed›
      rw [closeLedgerRunning] at down
      cases down
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact demanded
    case session => cases bad <;> contradiction
    case finalized =>
      cases ‹NativeFinalization.Step _ _ _ _ _ _›
      cases bad <;> contradiction
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> try exact demanded
    cases bad <;> contradiction
  case dropFinalization => cases bad <;> contradiction
  case creditWrongDelivery =>
    have invalid := ‹RuleRunner.Rules.creditsWrongDelivery (rules bad) (closeQuiet merge bad clock) _ _›
    cases bad <;> simp [RuleRunner.Rules.creditsWrongDelivery, rules, LaunchProfile.rules, LaunchProfile.fleet] at invalid

open FairContinuation in
theorem closeNoNativeOffer (merge : OpaqueMerge.State) (bad : Bool) (clock : Nat) {p selects}
    (need : NativeNeed p selects)
    (offer : NativeOffer (rules bad) ⟨closeQuiet merge bad clock, settledSender bad 21⟩ p selects) : False := by
  obtain ⟨e, next, selected, step, _⟩ := offer
  cases need
  case daemonTimed label handler => exact closeNoObservedNeed step selected (closeHandler (Or.inl handler))
  case dispatchTimed label handler => exact closeNoObservedNeed step selected (closeHandler (Or.inr handler))
  case start =>
    obtain ⟨id, seen⟩ := selected
    exact closeNoObservedNeed step seen trivial
  case enqueue =>
    obtain ⟨id, seen⟩ := selected
    exact closeNoObservedNeed step seen trivial
  case commitAsk => exact closeNoObservedNeed step selected trivial
  case reconnect =>
    obtain ⟨mark, rfl⟩ := selected
    exact closeNoNativeNeed step trivial
  case session =>
    obtain ⟨id, rfl⟩ := selected
    exact closeNoNativeNeed step trivial
  case workerSource =>
    obtain ⟨id, rfl⟩ := selected
    exact closeNoNativeNeed step trivial
  case finalized =>
    obtain ⟨id, rfl⟩ := selected
    exact closeNoNativeNeed step trivial
  case choice =>
    obtain ⟨id, rfl⟩ := selected
    exact closeNoNativeNeed step trivial
  all_goals cases selected; exact closeNoNativeNeed step trivial

open FairContinuation in
theorem closeNoScope (merge : OpaqueMerge.State) (bad : Bool) (clock : Nat) {selects}
    (need : ScopedNeed selects) {e next}
    (selected : selects (closeQuiet merge bad clock) e)
    (step : RuleRunner.Step (rules bad) (closeQuiet merge bad clock) .dispatch e next) : False := by
  cases need
  case conclusion =>
    rcases selected with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
    · exact closeNoNativeNeed step trivial
    · exact closeNoNativeNeed step trivial
    · cases bad <;> cases attached
  case nativeDisposition =>
    obtain ⟨⟨_, _, phase⟩, _⟩ := selected
    exact closeNoDrainPhase phase
  case attachedDisposition =>
    cases bad <;> cases selected.1
  case dutyDisposition =>
    obtain ⟨_, _, allowed⟩ := selected
    obtain ⟨_, phase, _⟩ := allowed.2.2.2.2
    exact closeNoDrainPhase phase
  case rejectDecision => cases bad <;> cases selected.1.2.1
  case preTicketCancellation =>
    obtain ⟨_, _, enabled⟩ := selected
    obtain ⟨_, _, _, phase⟩ := enabled.1
    exact closeNoDrainPhase phase

private theorem closeSenderSettled {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat}
    {req : RuleRunner.RequestRef} (known : RuleRunner.RequestRecorded (closeQuiet merge bad clock) req) :
    (settledSender bad 21).reply req ≠ none := by
  cases req with
  | work id => cases bad <;> exact (known rfl).elim
  | parent id => cases bad <;> exact (known rfl).elim
  | grant id =>
    have same : id = 3 := by
      cases saved : (fleet (closeQuiet merge bad clock)).grants id with
      | none => exact (known saved).elim
      | some row => exact closeReservedId saved
    subst id
    cases bad <;> intro absent <;> cases absent
  | terminal id =>
    have same : id = 2 := by
      cases saved : (fleet (closeQuiet merge bad clock)).finalRequests id with
      | none => exact (known saved).elim
      | some req => exact closeTerminalId saved
    subst id
    cases bad <;> intro absent <;> cases absent

theorem closeNoSender {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {p act next}
    (move : RuleRunner.SenderStep (closeQuiet merge bad clock) (settledSender bad 21) p act next) : False := by
  cases move <;> first
  | exact closeSenderSettled (by assumption) (by assumption)
  | (have shown := ‹(settledSender bad 21).offered _ = some ()›;
     simp [settledSender, replySettled, replyArrived, replyOffered, grantSettled, put] at shown)

private theorem closeRefusalId {merge : OpaqueMerge.State} {clock : Nat}
    {req : TimedFleet.RefusalAddress} {receipt : TimedFleet.RefusalDuty}
    (found : (closeQuiet merge true clock).fleet.refusalDuties req = some receipt) :
    req = .terminal 2 := by
  change (if req = .terminal 2 then some (⟨root, 1⟩ : TimedFleet.RefusalDuty) else none) = some receipt at found
  split at found
  · assumption
  · cases found

theorem closeNoDuty {merge : OpaqueMerge.State} {bad : Bool} {clock : Nat} {duty attempt next f train}
    (move : NativeDuties.Step (closeQuiet merge bad clock).native.duties (closeQuiet merge bad clock).fleet
      (closeQuiet merge bad clock).native.finalization .daemon (.delivery duty attempt) next f train) : False := by
  obtain ⟨_, _, key, owed, _, live, fresh, _, rfl, _⟩ := move.deliveryExactly
  cases duty
  case work =>
    obtain ⟨_, impossible, _⟩ := owed
    cases bad <;> cases impossible
  case parent =>
    have pairing := owed.2.1.1
    rw [closeNoParent] at pairing
    cases pairing
  case refusal =>
    cases bad
    · obtain ⟨_, absent, _⟩ := owed
      cases absent
    · obtain ⟨receipt, found, _, _⟩ := owed
      cases closeRefusalId found
      have atAttempt := live.2
      change (world (closeQuiet merge true clock)).daemon.attempts attempt = _ at atAttempt
      rw [closeAttempts] at atAttempt
      split at atAttempt
      · rename_i same
        subst attempt
        have read := fresh.1
        cases read
      · cases atAttempt

end Engine.V7.Contracts.Proofs.R12a.ReadyClose
