import Engine.Proofs.R12a.TrackedStop
import Engine.Proofs.R12a.CloseNativeService
import Engine.Proofs.R9.AttachedBoot

namespace Engine.V7.Contracts.Proofs.R12a.TrackedStop

open Engine.V6 TimedFleet ReadyClose FairContinuation

private noncomputable abbrev quiet (m : OpaqueMerge.State) (bad : Bool) (n : Nat) :=
  (replayTail m bad).state n

private theorem endedAttempt {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {a : Attempt}
    (found : (world (quiet m bad n)).daemon.attempts id = some a) : a.phase = .ended := by
  change (world (afterSlotRelease m bad)).daemon.attempts id = some a at found
  rw [replayReleasedAttempts] at found
  split at found
  · cases Option.some.inj found; rfl
  · cases found

private theorem noPending {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {ticket : StartClock}
    (pending : (quiet m bad n).fleet.pending id ticket) : False := by
  have ended := endedAttempt (m := m) (bad := bad) (n := n) pending.2.2
  cases ended

private theorem noSlot {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {k : EscalationKey}
    (held : (fleet (quiet m bad n)).hasAdmittedSlot k) : False := by
  obtain ⟨_, present, _⟩ := held
  change _ ∈ (fleet (afterSlotRelease m bad)).occupied at present
  rw [(releaseObsoleteSlot m bad).2] at present
  exact List.not_mem_nil present

private theorem grantAlreadyAnswered {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {r : Admission.Reservation}
    (found : (fleet (quiet m bad n)).grants id = some r)
    (unanswered : (fleet (quiet m bad n)).grantReplies id = none) : False := by
  cases bad <;> change (if id = 3 then some (⟨3, ⟨0, 0⟩, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation) else none) = some r at found
  all_goals
    split at found
    · rename_i same; subst id; cases unanswered
    · cases found

private theorem terminalAlreadyAnswered {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {req : TerminalRequest}
    (found : (fleet (quiet m bad n)).finalRequests id = some req)
    (unanswered : (fleet (quiet m bad n)).finalReplies id = none) : False := by
  cases bad <;> change (if id = 2 then some (TerminalRequest.stop ⟨0, 0⟩ (.person 0) 0 3) else none) = some req at found
  all_goals
    split at found
    · rename_i same; subst id; cases unanswered
    · cases found

private theorem noParent {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {key : ParentDutyKey}
    (current : key.current (world (quiet m bad n))) : False := by
  have link := current.1
  cases bad <;> change put (fun _ => none) 0 (none : Option IssueId) key.child.issue = _ at link
  all_goals by_cases same : key.child.issue = 0 <;> simp [put, same] at link

private theorem noWork {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {d : DispatchDuty}
    (ready : d.effect.ready (world (quiet m bad n))) : False := by
  cases d
  case deliver => obtain ⟨_, _, report, _⟩ := ready; cases bad <;> cases report
  case commit => obtain ⟨_, _, _, _, _, _, authored, _⟩ := ready; cases bad <;> cases authored

private theorem noBase {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : Fleet.Step (fleet (quiet m bad n)) p e t) (needed : CloseBaseNeed e) : False := by
  cases move
  case engine =>
    cases ‹Engine.V7.Step _ _ _ _› <;> try exact needed
    all_goals first
    | exact noParent (m := m) (bad := bad) (n := n) (by assumption)
    | (cases bad <;> contradiction)
    | (cases ‹Move _ _ _ _› <;> first | exact needed | (cases bad <;> contradiction))
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact needed
    case reserve => exact replayNoCandidate m bad _ _ _ (by assumption)
    case release =>
      obtain ⟨r, held⟩ : ∃ r, r ∈ (fleet (afterSlotRelease m bad)).occupied := ⟨_, by assumption⟩
      rw [(releaseObsoleteSlot m bad).2] at held
      exact List.not_mem_nil held
    case answer => exact grantAlreadyAnswered (m := m) (bad := bad) (n := n) (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact needed
    case enqueue => exact noWork (m := m) (bad := bad) (n := n) (by assumption)
    all_goals cases bad <;> contradiction
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact needed
    | exact terminalAlreadyAnswered (m := m) (bad := bad) (n := n) (by assumption) (by assumption)
  all_goals exact needed

private theorem noTimed {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : TimedFleet.Step (quiet m bad n).fleet p e t) (needed : CloseTimedNeed e) : False := by
  cases move <;> try exact needed
  case base => exact noBase (by assumption) needed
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

private theorem noObserved {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t label}
    (step : RuleRunner.Step (policy bad) (quiet m bad n) p e t)
    (seen : timedEvent e = some label) (needed : CloseTimedNeed label) : False := by
  cases step <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at seen
  case gap =>
    cases ‹GapControls.Step _ _ _ _ _› <;> simp at seen
    subst label
    exact noTimed (by assumption) needed
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    have disabled := (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases bad <;> cases disabled
  case acceptReady => subst label; exact needed
  case recoverReady => subst label; exact needed
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> cases seen <;> exact needed
  case duties =>
    cases ‹NativeDuties.Event› <;> first
    | assumption
    | (try simp at seen) <;> subst label <;> exact needed
  case eligibility => subst label; exact needed
  all_goals cases bad <;> contradiction

#print axioms noObserved

private def fallbackLedger (s : RuleRunner.State) (i : IssueId) : NativeDrain.Control :=
  (((world s).dispatch.issues i).map fun x =>
    ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}

private theorem noDrain {m : OpaqueMerge.State} {bad : Bool} {n i : Nat} {old next}
    (phase : ((quiet m bad n).native.drain.ledger (quiet m bad n).fleet i).phase = .draining old next) : False := by
  let s := quiet m bad n
  have blank : s.native.drain.control i = none := by cases bad <;> rfl
  change ((s.native.drain.control i).getD (fallbackLedger s i)).phase = .draining old next at phase
  rw [blank] at phase
  change (fallbackLedger s i).phase = .draining old next at phase
  unfold fallbackLedger at phase
  cases found : (world s).dispatch.issues i <;> rw [found] at phase <;> cases phase

private theorem noCrash {m : OpaqueMerge.State} {bad : Bool} {n i : Nat} :
    ((quiet m bad n).native.drain.ledger (quiet m bad n).fleet i).process ≠ .crashed := by
  let s := quiet m bad n
  have blank : s.native.drain.control i = none := by cases bad <;> rfl
  change ((s.native.drain.control i).getD (fallbackLedger s i)).process ≠ .crashed
  rw [blank]
  unfold fallbackLedger
  cases (world s).dispatch.issues i <;> intro crashed <;> cases crashed

private theorem noChoice {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {key : EscalationKey} {since : Nat}
    (candidate : (quiet m bad n).native.choice.candidate key since) : False := by
  have idle : NativeChoice.idleScope (quiet m bad n).fleet key := by
    change (afterSlotRelease m bad).native.choice.candidate key since at candidate
    cases bad
    all_goals
      change (NativeChoice.State.capture (beforeSlotRelease m _).native.choice
        (beforeSlotRelease m _).fleet (afterSlotRelease m _).fleet).candidate key since at candidate
      rcases candidate with ⟨_, idle⟩ | ⟨ready, _, _, _⟩
      · exact idle
      · exact ready.1
  exact noSlot idle.2.1

private theorem noRunningWorker {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {key : EscalationKey}
    (found : (world (quiet m bad n)).daemon.attempts id = some ⟨key, .worker, .running⟩) : False := by
  have ended := endedAttempt found
  cases ended

private theorem noNativeEdge {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : RuleRunner.Step (policy bad) (quiet m bad n) p e t) (needed : CloseNativeNeed e) : False := by
  cases move <;> try exact needed
  case gap =>
    have noGap {c : GapControls.Cursor} (stored : (quiet m bad n).gap = some c)
        (missing : (c.withFleet (quiet m bad n).fleet).connected = false ∨
          (c.withFleet (quiet m bad n).fleet).acknowledged + 1 < (c.withFleet (quiet m bad n).fleet).published) : False := by
      obtain ⟨online, caughtUp⟩ := replayCursorSettled m bad n c stored
      change c.connected = false ∨ c.acknowledged + 1 < c.published at missing
      rw [online, caughtUp] at missing
      rcases missing with offline | skipped
      · cases offline
      · omega
    cases ‹GapControls.Step _ _ _ _ _› <;> try exact needed
    case retire =>
      obtain ⟨a, _, _, known, _, running, _⟩ := ‹GapControls.State.olderAttempt _ _ _›
      have ended := endedAttempt (m := m) (bad := bad) (n := n) (a := a) known
      rw [ended] at running
      cases running
    all_goals exact noGap (by assumption) (by assumption)
  case openChoice => exact noChoice (m := m) (bad := bad) (n := n) (by assumption)
  case retireOlder => exact ‹_ ≠ AttemptPhase.ended› (endedAttempt (by assumption))
  case expireQueue => exact noPending (by assumption)
  case applyCarriedWorkerNudge =>
    obtain ⟨_, absent, _⟩ := ‹RuleRunner.State.carriedWorkerNudgeEnabled _ _ _ _›
    cases bad <;> cases absent
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first | exact needed | exact noRunningWorker (by assumption)
  case workerDueSource =>
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    exact noRunningWorker (by assumption)
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact needed
    case authorizeStartCancellation => exact noPending (by assumption)
    case cancelStart => exact noPending (by assumption)
    case finishSwitch => exact noDrain (by assumption)
    case abortSwitch => exact noDrain (by assumption)
    case boot => exact noCrash (by assumption)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact needed
    case session => cases bad <;> contradiction
    case finalized => cases ‹NativeFinalization.Step _ _ _ _ _ _›; cases bad <;> contradiction
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> try exact needed
    cases bad <;> contradiction
  all_goals cases bad <;> contradiction

private theorem noNative {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p selects}
    (need : NativeNeed p selects) (offer : NativeOffer (policy bad) ⟨quiet m bad n, grantAndStop grantReply 6⟩ p selects) :
    False := by
  obtain ⟨e, next, selected, step, _⟩ := offer
  cases need
  case daemonTimed label handler => exact noObserved step selected (closeHandler (Or.inl handler))
  case dispatchTimed label handler => exact noObserved step selected (closeHandler (Or.inr handler))
  case start | enqueue => obtain ⟨_, seen⟩ := selected; exact noObserved step seen trivial
  case commitAsk => exact noObserved step selected trivial
  case reconnect | session | workerSource | finalized | choice =>
    obtain ⟨_, rfl⟩ := selected
    exact noNativeEdge step trivial
  all_goals cases selected; exact noNativeEdge step trivial

private theorem noScoped {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {selects e t}
    (need : ScopedNeed selects) (selected : selects (quiet m bad n) e)
    (step : RuleRunner.Step (policy bad) (quiet m bad n) .dispatch e t) : False := by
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
  case rejectDecision => cases bad <;> cases selected.1.2.1
  case preTicketCancellation =>
    obtain ⟨_, _, enabled⟩ := selected
    obtain ⟨_, _, _, phase⟩ := enabled.1
    exact noDrain phase

private theorem noSender {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p action next}
    (step : RuleRunner.SenderStep (quiet m bad n) (grantAndStop grantReply 6) p action next) : False := by
  have received {req : RuleRunner.RequestRef}
      (nonWork : ∀ id, req ≠ .work id) (known : RuleRunner.RequestRecorded (quiet m bad n) req) :
      (grantAndStop grantReply 6).reply req ≠ none := by
    cases req with
    | work id => exact (nonWork id rfl).elim
    | parent id => cases bad <;> exact (known rfl).elim
    | grant id =>
      by_cases same : id = 3
      · subst id; intro missing; cases missing
      · have absent : (fleet (quiet m bad n)).grants id = none := by
          cases bad <;> change (if id = 3 then _ else none) = none <;> simp [same]
        exact (known absent).elim
    | terminal id =>
      by_cases same : id = 2
      · subst id; intro missing; cases missing
      · have absent : (fleet (quiet m bad n)).finalRequests id = none := by
          cases bad <;> change (if id = 2 then _ else none) = none <;> simp [same]
        exact (known absent).elim
  cases step <;> first
  | exact received (by assumption) (by assumption) (by assumption)
  | (have offered := ‹(grantAndStop grantReply 6).offered _ = some ()›;
     rw [(grantAndStopClear grantReply _).1] at offered; cases offered)

private theorem noDuty {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {duty attempt next f train}
    (step : NativeDuties.Step (quiet m bad n).native.duties (quiet m bad n).fleet
      (quiet m bad n).native.finalization .daemon (.delivery duty attempt) next f train) : False := by
  obtain ⟨_, _, k, _, _, live, _, _, rfl, _⟩ := step.deliveryExactly
  have found := live.2
  rw [NativeDuties.deliver_current] at found
  have ended := endedAttempt (m := m) (bad := bad) (n := n) (a := ⟨k, .architect, .running⟩) found
  cases ended

theorem replayTailTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (replayTail merge bad) := by
  let tail := replayTail merge bad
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
    refine ⟨max n deadline, Nat.le_max_left _ _, ?_⟩
    change deadline ≤ replayClockStart bad + max n deadline
    omega
  · intro n episode active _
    cases bad <;> cases active

theorem replayTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (stoppedReplayRun merge bad) :=
  (settledReplayPrefix merge bad).temporalJoin (replayTail merge bad) rfl (by cases bad <;> rfl) rfl
    (replayReleaseCarry merge bad) (replayTailTemporal merge bad)

theorem exactStaleReplayOfIdentity (original : CertifiedOriginal Temporal identity) : r12_07_stopResume := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := stoppedReplayRun merge false
  let bad := stoppedReplayRun merge true
  have causalGood := replayCausal merge false
  have causalBad := replayCausal merge true
  have fairGood := replayTemporal merge false
  have fairBad := replayTemporal merge true
  have arrivals := FiniteInputs.sameWireArrivals good bad settledReplayScript {} 14 true
  have same := replayPrefixMatches merge
  have holds := original good replayInput (replayBoots merge false) causalGood fairGood
  have broken : ¬ identity bad (project bad replayInput) := fun id => replayBreaksRetirement merge id.2.2.2
  unfold r12_07_stopResume ExactControl
  exact ⟨replaySnapshotOnlyFault, original, good, bad, replayInput, replayInput, 14, replayProbe, replayBoots merge false,
    replayBoots merge true, causalGood, causalBad, rfl, arrivals.1, arrivals.2, same.1, same.2, fairGood, fairBad,
    replayTrigger merge false, replayTrigger merge true, originalReplayRetiresWithinBound merge,
    staleReplayMissesBound merge, holds, broken⟩

#print axioms replayTemporal
#print axioms exactStaleReplayOfIdentity

end Engine.V7.Contracts.Proofs.R12a.TrackedStop
