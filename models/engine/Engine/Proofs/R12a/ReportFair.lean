import Engine.Proofs.R12a.ReportFork
import Engine.Proofs.R12a.CloseTimedService
import Engine.Proofs.R12a.CloseNativeService
import Engine.Proofs.R9.AttachedBoot

namespace Engine.V7.Contracts.Proofs.R12a.ReportFork

open Engine.V6 TimedFleet ReadyClose FairContinuation

noncomputable abbrev quiet (merge : OpaqueMerge.State) (bad : Bool) (clock : Nat) :=
  StopContinuation.clockSample (reportStopped merge bad) clock

private theorem noSlot {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {key : EscalationKey}
    (held : (fleet (quiet m bad n)).hasAdmittedSlot key) : False := by
  obtain ⟨_, member, _⟩ := held
  change _ ∈ (fleet (reportStopped m bad)).occupied at member
  rw [(reportStopRelease m bad).2] at member
  exact List.not_mem_nil member

private theorem attemptsEnded {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {a : Attempt}
    (found : (world (quiet m bad n)).daemon.attempts id = some a) : a.phase = .ended := by
  change (world (reportStopped m bad)).daemon.attempts id = some a at found
  rw [reportStoppedAttempts] at found
  split at found
  · cases Option.some.inj found; rfl
  · split at found
    · cases Option.some.inj found; rfl
    · cases found

private theorem noPending {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {ticket : StartClock}
    (pending : (quiet m bad n).fleet.pending id ticket) : False := by
  have ended := attemptsEnded (m := m) (bad := bad) (n := n) pending.2.2
  cases ended

private theorem noParent {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {duty : ParentDutyKey}
    (current : duty.current (world (quiet m bad n))) : False := by
  have found := current.1
  cases bad <;> change put (fun _ => none) 0 (none : Option IssueId) duty.child.issue = _ at found
  all_goals by_cases root : duty.child.issue = 0 <;> simp [put, root] at found

private theorem noCandidate {m : OpaqueMerge.State} {bad : Bool} {n i : Nat} {x : Issue} {route : Admission.Route}
    (candidate : (fleet (quiet m bad n)).admission.candidate i x route) : False := by
  obtain ⟨⟨found, _, _⟩, allowed, _⟩ := candidate
  change (world (reportStopped m bad)).dispatch.issues i = some x at found
  rw [reportStoppedRows] at found
  split at found
  · cases Option.some.inj found
    cases route
    · cases allowed
    · rcases allowed with h | h | h | h <;> cases h
  · cases found

private theorem grantAnswered {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {r : Admission.Reservation}
    (found : (fleet (quiet m bad n)).grants id = some r)
    (unanswered : (fleet (quiet m bad n)).grantReplies id = none) : False := by
  cases bad <;> change (if id = 3 then some (⟨3, key, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation) else none) = some r at found
  all_goals
    split at found
    · rename_i same; subst id; cases unanswered
    · cases found

private theorem terminalAnswered {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {req : TerminalRequest}
    (found : (fleet (quiet m bad n)).finalRequests id = some req)
    (unanswered : (fleet (quiet m bad n)).finalReplies id = none) : False := by
  cases bad <;> change (if id = 2 then some (TerminalRequest.stop key (.person 0) 0 3) else none) = some req at found
  all_goals
    split at found
    · rename_i same; subst id; cases unanswered
    · cases found

private theorem workAnswered {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {duty : DispatchDuty}
    (found : (fleet (quiet m bad n)).workRequests id = some duty)
    (unanswered : (fleet (quiet m bad n)).workReplies id = none) : False := by
  cases bad <;> change (if id = 8 then some (DispatchDuty.deliver 0) else
    if id = 6 then some (DispatchDuty.commit 4 ⟨0, 3, key, 0, ⟨0, 0⟩, ⟨0, 4⟩⟩) else none) = some duty at found
  all_goals
    split at found
    · rename_i same; subst id; cases unanswered
    · split at found
      · rename_i same; subst id; cases unanswered
      · cases found

private theorem noUndecided {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {d : AuthoredDecision}
    (authored : (world (quiet m bad n)).agents.decisions id = some d)
    (undecided : (world (quiet m bad n)).dispatch.decided id = none) : False := by
  have decision : id = 4 := by
    cases bad <;> change (if id = 4 then _ else none) = some d at authored
    all_goals split at authored <;> first | assumption | cases authored
  subst id
  cases bad <;> cases undecided

private theorem noWorkReady {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {duty : DispatchDuty}
    (ready : duty.effect.ready (world (quiet m bad n))) : False := by
  cases duty
  case deliver id =>
    obtain ⟨r, row', authored, found, current, _, _, _⟩ := ready
    have exactReport : r = workerReport := by
      cases bad <;> change (if id = 0 then some workerReport else none) = some r at authored
      all_goals split at authored <;> first | exact (Option.some.inj authored).symm | cases authored
    subst r
    change (world (reportStopped m bad)).dispatch.issues 0 = some row' at found
    rw [reportStoppedRows] at found
    cases Option.some.inj found
    cases current
  case commit i req =>
    obtain ⟨_, _, _, _, _, _, authored, _, undecided, _⟩ := ready
    exact noUndecided (m := m) (bad := bad) (n := n) authored undecided

private theorem noBase {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : Fleet.Step (fleet (quiet m bad n)) p e t) (required : CloseBaseNeed e) : False := by
  cases move
  case engine =>
    cases ‹Engine.V7.Step _ _ _ _› <;> try exact required
    all_goals first
    | exact noParent (by assumption)
    | (cases bad <;> contradiction)
    | (cases ‹Move _ _ _ _› <;> first | exact required | (cases bad <;> contradiction) |
       (have ended := attemptsEnded (m := m) (bad := bad) (n := n) (by assumption)
        change AttemptPhase.running = .ended at ended
        cases ended))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact required
    case reserve => exact noCandidate (by assumption)
    case release =>
      obtain ⟨r, held⟩ : ∃ r, r ∈ (fleet (reportStopped m bad)).occupied := ⟨_, by assumption⟩
      rw [(reportStopRelease m bad).2] at held
      exact List.not_mem_nil held
    case answer => exact grantAnswered (m := m) (bad := bad) (n := n) (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact required
    case enqueue => exact noWorkReady (m := m) (bad := bad) (n := n) (by assumption)
    all_goals exact workAnswered (m := m) (bad := bad) (n := n) (by assumption) (by assumption)
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact required
    | exact terminalAnswered (m := m) (bad := bad) (n := n) (by assumption) (by assumption)
  all_goals exact required

private theorem noTimed {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : TimedFleet.Step (quiet m bad n).fleet p e t) (required : CloseTimedNeed e) : False := by
  cases move <;> try exact required
  case base => exact noBase (by assumption) required
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    exact noSlot (‹Fleet.State.engineGate _ (.retryArchitect _ _)›).2
  case worker =>
    cases ‹Fleet.Step _ _ _ _›
    exact noSlot (‹Fleet.State.engineGate _ (.workerIntent _ _)›).2
  case send => exact noPending (by assumption)
  case timeout => exact noPending (by assumption)
  case retire => exact noPending (by assumption)
  case finishRelease => cases ‹Fleet.Step _ _ _ _›; cases bad <;> contradiction

private theorem noAudit {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : Audit.MoveWith (reportRules bad).fleet (quiet m bad n).fleet p e t)
    (required : CloseTimedNeed e) : False := by
  cases bad <;> cases move <;> first
  | exact noTimed (by assumption) required
  | contradiction
  | skip
  all_goals
    cases ‹TimedFleet.Step _ .dispatch (.base (.work (.answer _))) _›
    cases ‹Fleet.Step _ _ _ _›
    cases ‹WorkStep _ _ _ _› <;> exact workAnswered (m := m) (bad := true) (n := n) (by assumption) (by assumption)


private theorem noObserved {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t label}
    (step : RuleRunner.Step (reportRules bad) (quiet m bad n) p e t)
    (seen : timedEvent e = some label) (required : CloseTimedNeed label) : False := by
  cases step <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at seen
  case fleet => subst label; exact noAudit (by assumption) required
  case admission =>
    subst label
    cases bad <;> cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact noTimed (by assumption) required
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact required
  case gap => cases bad <;> contradiction
  case parent =>
    subst label
    cases bad <;> rcases ParentCapacityControls.originalMoves (by assumption) with move | ⟨_, observed⟩
    all_goals first | exact noTimed move required | (cases observed <;> exact required)
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    have disabled := (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases bad <;> cases disabled
  case acceptReady => subst label; exact required
  case recoverReady => subst label; exact required
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> try simp at seen
    subst label
    exact required
  case duties =>
    cases ‹NativeDuties.Event› <;> first
    | assumption
    | (try simp at seen) <;> subst label <;> exact required
  case eligibility => subst label; exact required

private theorem quietLedger {m : OpaqueMerge.State} {bad : Bool} {n : Nat} (i : IssueId) :
    ∃ mode, ((quiet m bad n).native.drain.ledger (quiet m bad n).fleet i).phase = .active mode := by
  let s := quiet m bad n
  have blank : s.native.drain.control i = none := by cases bad <;> rfl
  let fallback := ((NativeDrain.world s.fleet).dispatch.issues i).map fun x =>
    ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)
  change ∃ mode, ((s.native.drain.control i).getD (fallback.getD {})).phase = .active mode
  rw [blank]
  unfold fallback
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> exact ⟨_, rfl⟩

private theorem noDrain {m : OpaqueMerge.State} {bad : Bool} {n i : Nat} {old target}
    (draining : ((quiet m bad n).native.drain.ledger (quiet m bad n).fleet i).phase = .draining old target) :
    False := by
  obtain ⟨_, active⟩ := quietLedger (m := m) (bad := bad) (n := n) i
  rw [active] at draining
  cases draining

private theorem notCrashed {m : OpaqueMerge.State} {bad : Bool} {n i : Nat} :
    ((quiet m bad n).native.drain.ledger (quiet m bad n).fleet i).process ≠ .crashed := by
  let s := quiet m bad n
  have blank : s.native.drain.control i = none := by cases bad <;> rfl
  let fallback := ((NativeDrain.world s.fleet).dispatch.issues i).map fun x =>
    ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)
  change ((s.native.drain.control i).getD (fallback.getD {})).process ≠ .crashed
  rw [blank]
  unfold fallback
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> intro crashed <;> cases crashed

private theorem noRunningWorker {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {key : EscalationKey}
    (found : (world (quiet m bad n)).daemon.attempts id = some ⟨key, .worker, .running⟩) : False := by
  cases attemptsEnded found

private theorem noNativeEdge {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : RuleRunner.Step (reportRules bad) (quiet m bad n) p e t) (required : CloseNativeNeed e) : False := by
  cases move <;> try exact required
  case mode => cases bad <;> contradiction
  case recoverReady => cases bad <;> contradiction
  case retireReady => cases bad <;> contradiction
  case openChoice => exact reportNoChoiceAfterStop m bad _ _ (by assumption)
  case retireOlder => exact ‹_ ≠ AttemptPhase.ended› (attemptsEnded (by assumption))
  case gap => cases bad <;> contradiction
  case request => cases bad <;> contradiction
  case replaceSilent =>
    have live := ‹World.currentArchitect _ _ _›
    cases attemptsEnded (m := m) (bad := bad) (n := n) live.2
  case expireQueue => exact noPending (by assumption)
  case applyCarriedWorkerNudge =>
    obtain ⟨_, absent, _⟩ := ‹RuleRunner.State.carriedWorkerNudgeEnabled _ _ _ _›
    cases bad <;> cases absent
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first
    | exact required
    | exact noRunningWorker (by assumption)
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact noRunningWorker (by assumption)
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact required
    case authorizeStartCancellation => exact noPending (by assumption)
    case cancelStart => exact noPending (by assumption)
    case finishSwitch => exact noDrain (by assumption)
    case abortSwitch => exact noDrain (by assumption)
    case boot => exact notCrashed (by assumption)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact required
    case session => cases bad <;> contradiction
    case finalized => cases ‹NativeFinalization.Step _ _ _ _ _ _›; cases bad <;> contradiction
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> try exact required
    cases bad <;> contradiction
  case dropFinalization => cases bad <;> contradiction
  case creditWrongDelivery => cases bad <;> contradiction

private theorem noNative {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p selects}
    (need : NativeNeed p selects) (offer : NativeOffer (reportRules bad) ⟨quiet m bad n, settledStop⟩ p selects) :
    False := by
  obtain ⟨e, next, selected, step, _⟩ := offer
  cases need
  case daemonTimed label handler => exact noObserved step selected (closeHandler (Or.inl handler))
  case dispatchTimed label handler => exact noObserved step selected (closeHandler (Or.inr handler))
  case start => obtain ⟨_, seen⟩ := selected; exact noObserved step seen trivial
  case enqueue => obtain ⟨_, seen⟩ := selected; exact noObserved step seen trivial
  case commitAsk => exact noObserved step selected trivial
  case reconnect => obtain ⟨_, rfl⟩ := selected; exact noNativeEdge step trivial
  case session => obtain ⟨_, rfl⟩ := selected; exact noNativeEdge step trivial
  case workerSource => obtain ⟨_, rfl⟩ := selected; exact noNativeEdge step trivial
  case finalized => obtain ⟨_, rfl⟩ := selected; exact noNativeEdge step trivial
  case choice => obtain ⟨_, rfl⟩ := selected; exact noNativeEdge step trivial
  all_goals cases selected; exact noNativeEdge step trivial

private theorem noScoped {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {selects e t}
    (need : ScopedNeed selects) (selected : selects (quiet m bad n) e)
    (step : RuleRunner.Step (reportRules bad) (quiet m bad n) .dispatch e t) : False := by
  cases need
  case conclusion =>
    rcases selected with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
    · exact noNativeEdge step trivial
    · exact noNativeEdge step trivial
    · cases bad <;> cases attached
  case nativeDisposition =>
    obtain ⟨⟨_, _, phase⟩, _⟩ := selected
    exact noDrain phase
  case attachedDisposition => cases bad <;> cases selected.1
  case dutyDisposition =>
    obtain ⟨_, _, allowed⟩ := selected
    obtain ⟨_, phase, _⟩ := allowed.2.2.2.2
    exact noDrain phase
  case rejectDecision => exact noUndecided (m := m) (bad := bad) (n := n) selected.1.2.1 selected.1.2.2.1
  case preTicketCancellation =>
    obtain ⟨_, _, enabled⟩ := selected
    obtain ⟨_, _, _, phase⟩ := enabled.1
    exact noDrain phase

private theorem noSender {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p action next}
    (step : RuleRunner.SenderStep (quiet m bad n) settledStop p action next) : False := by
  have received {req : RuleRunner.RequestRef}
      (nonWork : ∀ id, req ≠ .work id) (known : RuleRunner.RequestRecorded (quiet m bad n) req) :
      settledStop.reply req ≠ none := by
    cases req with
    | work id => exact (nonWork id rfl).elim
    | parent id => cases bad <;> exact (known rfl).elim
    | grant id =>
      by_cases same : id = 3
      · subst id; exact settledStopReplies.1
      · have absent : (fleet (quiet m bad n)).grants id = none := by
          cases bad <;> change (if id = 3 then _ else none) = none <;> simp [same]
        exact (known absent).elim
    | terminal id =>
      by_cases same : id = 2
      · subst id; exact settledStopReplies.2
      · have absent : (fleet (quiet m bad n)).finalRequests id = none := by
          cases bad <;> change (if id = 2 then _ else none) = none <;> simp [same]
        exact (known absent).elim
  cases step <;> first
  | exact received (by assumption) (by assumption) (by assumption)
  | (have offered := ‹settledStop.offered _ = some ()›; rw [(settledStopClear _).1] at offered; cases offered)

private theorem noDuty {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {duty attempt next f train}
    (step : NativeDuties.Step (quiet m bad n).native.duties (quiet m bad n).fleet
      (quiet m bad n).native.finalization .daemon (.delivery duty attempt) next f train) : False := by
  obtain ⟨_, _, k, _, _, live, _, _, rfl, _⟩ := step.deliveryExactly
  have found := live.2
  rw [NativeDuties.deliver_current] at found
  have ended := attemptsEnded (m := m) (bad := bad) (n := n) (a := ⟨k, .architect, .running⟩) found
  cases ended

theorem reportTailTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (reportTail merge bad) := by
  let tail := reportTail merge bad
  apply temporalOfServices (attachment := R9.modeAttachmentFixed tail)
  · intro p selects need first recurring
    obtain ⟨n, _, e, t, selected, step, permit⟩ := recurring first (Nat.le_refl _)
    exact (noNative (m := merge) (bad := bad) (n := n) need ⟨e, t, selected, step, permit⟩).elim
  · intro selects need first recurring
    obtain ⟨n, _, e, t, selected, step, _⟩ := recurring first (Nat.le_refl _)
    exact (noScoped (m := merge) (bad := bad) (n := n) need selected step).elim
  · intro p action need first recurring
    obtain ⟨n, _, t, step, _⟩ := recurring first (Nat.le_refl _)
    exact (noSender (m := merge) (bad := bad) (n := n) step).elim
  · intro duty attempt first recurring
    obtain ⟨n, _, ⟨next, f, train, step, _⟩, _⟩ := recurring first (Nat.le_refl _)
    exact (noDuty (m := merge) (bad := bad) (n := n) step).elim
  · intro n deadline
    exact ⟨max n deadline, Nat.le_max_left _ _, Nat.le_max_right _ _⟩
  · intro n episode active _
    cases bad <;> cases active

#print axioms reportTailTemporal

theorem reportTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (reportRun merge bad) :=
  (reportServicePrefix merge bad).temporalJoin (reportTail merge bad) rfl (by cases bad <;> rfl) rfl
    (reportCarry merge bad) (reportTailTemporal merge bad)

private theorem isolatedReportFault : SingleFault (reportRules true) := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro p listed
  simp only [List.mem_cons, List.not_mem_nil, or_false] at listed
  rcases listed with same | same | same | same | same | same | same | same |
    same | same | same | same | same | same | same <;>
    subst p <;> exact fun h => h rfl

private theorem reportCut (merge : OpaqueMerge.State) (bad : Bool) :
    (world ((reportRun merge bad).state 20)).agents.reports 0 = some workerReport ∧
    (world ((reportRun merge bad).state 20)).dispatch.recordedReports 0 = none ∧
    (world ((reportRun merge bad).state 20)).daemon.attempts 4 = some ⟨key, .worker, .ended⟩ ∧
    (world ((reportRun merge bad).state 20)).dispatch.acceptedLate 0 ≠ some workerReport := by
  cases bad <;> exact ⟨rfl, rfl, rfl, by intro unauthorized; cases unauthorized⟩

private theorem lateCommitBreaksCurrency (merge : OpaqueMerge.State) : ¬ ReportCurrent (reportRun merge true) := by
  intro current
  obtain ⟨_, _, _, _, allowed⟩ := current 20 0 workerReport rfl rfl
  rcases allowed.2.2.2.2 with running | approved
  · cases running
  · cases approved

theorem exactLateReportOfRobustness (original : CertifiedOriginal Temporal robustness) : r12_06_oldReport := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := reportRun merge false
  let bad := reportRun merge true
  have fitGood := reportCausal merge false
  have fitBad := reportCausal merge true
  have temporalGood := reportTemporal merge false
  have temporalBad := reportTemporal merge true
  have arrivals := FiniteInputs.sameWireArrivals good bad reportServiceScript {} 20 false
  have same := matchedReportPrefix merge
  have holds : robustness good (project good reportInput) :=
    original good reportInput (reportBoots merge false) fitGood temporalGood
  have broken : ¬ robustness bad (project bad reportInput) := fun h => lateCommitBreaksCurrency merge h.2.2.1
  unfold r12_06_oldReport LateReportControl ExactControl
  exact ⟨isolatedReportFault, original, good, bad, reportInput, reportInput, 20, (0, workerReport),
    reportBoots merge false, reportBoots merge true, fitGood, fitBad, rfl, arrivals.1, arrivals.2, same.1, same.2,
    temporalGood, temporalBad, reportCut merge false, reportCut merge true, rfl, rfl, holds, broken⟩

#print axioms reportTemporal
#print axioms exactLateReportOfRobustness

#print axioms noTimed
#print axioms noAudit

end Engine.V7.Contracts.Proofs.R12a.ReportFork
