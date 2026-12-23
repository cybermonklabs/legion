import Engine.Proofs.R12a.ParentFork
import Engine.Proofs.R12a.CloseNativeService
import Engine.Proofs.R9.AttachedBoot

namespace Engine.V7.Contracts.Proofs.R12a.ParentFair

open Engine.V6 TimedFleet ReadyClose FairContinuation

noncomputable abbrev quiet (m : OpaqueMerge.State) (bad : Bool) (n : Nat) :=
  StopContinuation.clockSample (parentReleased m bad) (1 + n)

private theorem attemptsEnded {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {a : Attempt}
    (known : (world (quiet m bad n)).daemon.attempts id = some a) : a.phase = .ended := by
  change (world (parentReleased m bad)).daemon.attempts id = some a at known
  rw [parentReleasedAttempts] at known
  split at known
  · cases Option.some.inj known; rfl
  · cases known

private theorem noPending {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {ticket : StartClock}
    (pending : (quiet m bad n).fleet.pending id ticket) : False := by
  have ended := attemptsEnded (m := m) (bad := bad) (n := n) pending.2.2
  cases ended

private theorem noSlot {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {k : EscalationKey}
    (held : (fleet (quiet m bad n)).hasAdmittedSlot k) : False := by
  obtain ⟨_, held, _⟩ := held
  change _ ∈ (fleet (parentReleased m bad)).occupied at held
  rw [(parentStopSlotRelease m bad).2] at held
  exact List.not_mem_nil held

private theorem noReadyWork {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {d : DispatchDuty}
    (ready : d.effect.ready (world (quiet m bad n))) : False := by
  cases d
  case deliver =>
    obtain ⟨_, _, report, _⟩ := ready
    cases bad <;> cases report
  case commit =>
    obtain ⟨_, _, _, _, _, _, authored, _⟩ := ready
    cases bad <;> cases authored

private theorem grantAnswered {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {r : Admission.Reservation}
    (found : (fleet (quiet m bad n)).grants id = some r)
    (unanswered : (fleet (quiet m bad n)).grantReplies id = none) : False := by
  cases bad <;> change (if id = 3 then some (⟨3, parentForkRoot, ⟨1, 0⟩, .needsGrant⟩ : Admission.Reservation) else none) = some r at found
  all_goals
    split at found
    · rename_i same; subst id; cases unanswered
    · cases found

private theorem terminalAnswered {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {req : TerminalRequest}
    (found : (fleet (quiet m bad n)).finalRequests id = some req)
    (unanswered : (fleet (quiet m bad n)).finalReplies id = none) : False := by
  cases bad <;> change (if id = 2 then some (TerminalRequest.stop parentForkRoot (.person 0) 0 3) else none) = some req at found
  all_goals
    split at found
    · rename_i same; subst id; cases unanswered
    · cases found

private theorem noBase {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : Fleet.Step (fleet (quiet m bad n)) p e t) (required : CloseBaseNeed e) : False := by
  cases move
  case engine =>
    cases ‹Engine.V7.Step _ _ _ _› <;> try exact required
    all_goals first
    | exact parentReleasedNotCurrent m bad _ (by assumption)
    | exact parentReleasedNoCancellation m bad _ (by assumption) (by assumption) (by assumption)
    | (have sent := ‹(fleet (quiet m bad n)).engine.pending _ = some _›
       have owed := parentReleasedNoStaleRefusal m bad _ (fun absent => by cases sent.symm.trans absent)
       exact owed (by assumption))
    | (cases ‹Move _ _ _ _› <;> first | exact required | (cases bad <;> contradiction))
    | (cases bad <;> contradiction)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact required
    case reserve => exact parentReleasedNoCandidate m bad _ _ _ (by assumption)
    case release =>
      obtain ⟨r, held⟩ : ∃ r, r ∈ (fleet (parentReleased m bad)).occupied := ⟨_, by assumption⟩
      rw [(parentStopSlotRelease m bad).2] at held
      exact List.not_mem_nil held
    case answer => exact grantAnswered (m := m) (bad := bad) (n := n) (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact required
    case enqueue => exact noReadyWork (m := m) (bad := bad) (n := n) (by assumption)
    all_goals cases bad <;> contradiction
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
    (move : Audit.MoveWith (parentForkRules bad).fleet (quiet m bad n).fleet p e t) (required : CloseTimedNeed e) : False := by
  cases bad <;> cases move <;> first
  | exact noTimed (by assumption) required
  | contradiction
  | (have live := ‹World.currentArchitect _ _ _›
     have ended := attemptsEnded (m := m) (bad := true) (n := n) live.2
     cases ended)

private theorem noObserved {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t label}
    (step : RuleRunner.Step (parentForkRules bad) (quiet m bad n) p e t)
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

#print axioms noObserved

private def fallback (s : RuleRunner.State) (i : IssueId) : NativeDrain.Control :=
  (((world s).dispatch.issues i).map fun x =>
    ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}

private theorem noDrain {m : OpaqueMerge.State} {bad : Bool} {n i : Nat} {old target}
    (phase : ((quiet m bad n).native.drain.ledger (quiet m bad n).fleet i).phase = .draining old target) : False := by
  let s := quiet m bad n
  have blank : s.native.drain.control i = none := by cases bad <;> rfl
  change ((s.native.drain.control i).getD (fallback s i)).phase = .draining old target at phase
  rw [blank] at phase
  change (fallback s i).phase = .draining old target at phase
  unfold fallback at phase
  cases found : (world s).dispatch.issues i <;> rw [found] at phase <;> cases phase

private theorem notCrashed {m : OpaqueMerge.State} {bad : Bool} {n i : Nat} :
    ((quiet m bad n).native.drain.ledger (quiet m bad n).fleet i).process ≠ .crashed := by
  let s := quiet m bad n
  have blank : s.native.drain.control i = none := by cases bad <;> rfl
  change ((s.native.drain.control i).getD (fallback s i)).process ≠ .crashed
  rw [blank]
  unfold fallback
  cases (world s).dispatch.issues i <;> intro crashed <;> cases crashed

private theorem noRunningWorker {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {key : EscalationKey}
    (found : (world (quiet m bad n)).daemon.attempts id = some ⟨key, .worker, .running⟩) : False := by
  have ended := attemptsEnded found
  cases ended

private theorem noNativeEdge {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : RuleRunner.Step (parentForkRules bad) (quiet m bad n) p e t) (required : CloseNativeNeed e) : False := by
  cases move <;> try exact required
  case openChoice => exact noParentChoiceAfterStop m bad _ _ (by assumption)
  case retireOlder => exact ‹_ ≠ AttemptPhase.ended› (attemptsEnded (by assumption))
  case expireQueue => exact noPending (by assumption)
  case applyCarriedWorkerNudge =>
    obtain ⟨_, absent, _⟩ := ‹RuleRunner.State.carriedWorkerNudgeEnabled _ _ _ _›
    cases bad <;> cases absent
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first | exact required | exact noRunningWorker (by assumption)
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
  all_goals cases bad <;> contradiction

private theorem noNative {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p selects}
    (need : NativeNeed p selects)
    (offer : NativeOffer (parentForkRules bad) ⟨quiet m bad n, parentSettledSender⟩ p selects) : False := by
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
    (step : RuleRunner.Step (parentForkRules bad) (quiet m bad n) .dispatch e t) : False := by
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
    (step : RuleRunner.SenderStep (quiet m bad n) parentSettledSender p action next) : False := by
  have received {req : RuleRunner.RequestRef}
      (nonWork : ∀ id, req ≠ .work id) (known : RuleRunner.RequestRecorded (quiet m bad n) req) :
      parentSettledSender.reply req ≠ none := by
    cases req with
    | work id => exact (nonWork id rfl).elim
    | parent k =>
      by_cases same : k = movedDuty
      · subst k; exact parentSenderReplies.2.2
      · have absent : (fleet (quiet m bad n)).engine.pending k = none := by
          cases bad <;> change (if k = movedDuty then _ else none) = none <;> simp [same]
        exact (known absent).elim
    | grant id =>
      by_cases same : id = 3
      · subst id; exact parentSenderReplies.1
      · have absent : (fleet (quiet m bad n)).grants id = none := by
          cases bad <;> change (if id = 3 then _ else none) = none <;> simp [same]
        exact (known absent).elim
    | terminal id =>
      by_cases same : id = 2
      · subst id; exact parentSenderReplies.2.1
      · have absent : (fleet (quiet m bad n)).finalRequests id = none := by
          cases bad <;> change (if id = 2 then _ else none) = none <;> simp [same]
        exact (known absent).elim
  cases step <;> first
  | exact received (by assumption) (by assumption) (by assumption)
  | (have offered := ‹parentSettledSender.offered _ = some ()›; rw [(parentSenderCleared _).1] at offered; cases offered)

private theorem noDuty {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {duty attempt next f train}
    (step : NativeDuties.Step (quiet m bad n).native.duties (quiet m bad n).fleet
      (quiet m bad n).native.finalization .daemon (.delivery duty attempt) next f train) : False := by
  obtain ⟨_, _, k, _, _, live, _, _, rfl, _⟩ := step.deliveryExactly
  have found := live.2
  rw [NativeDuties.deliver_current] at found
  have ended := attemptsEnded (m := m) (bad := bad) (n := n) (a := ⟨k, .architect, .running⟩) found
  cases ended

theorem parentTailTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (parentTail merge bad) := by
  let tail := parentTail merge bad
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
    change deadline ≤ 1 + max n deadline
    omega
  · intro n episode active _
    cases bad <;> cases active

theorem parentTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (parentRun merge bad) :=
  (parentSettledPrefix merge bad).temporalJoin (parentTail merge bad) rfl (by cases bad <;> rfl) rfl
    (parentCarry merge bad) (parentTailTemporal merge bad)

#print axioms parentTailTemporal
#print axioms parentTemporal

private theorem onlyParentFault : SingleFault staleParentRules := by
  unfold SingleFault
  left
  refine ⟨by decide, ?_⟩
  intro p listed
  simp only [List.mem_cons, List.not_mem_nil, or_false] at listed
  rcases listed with same | same | same | same | same | same | same | same |
    same | same | same | same | same | same | same <;>
    subst p <;> exact fun h => h rfl

private theorem beforeParentEffect (merge : OpaqueMerge.State) (bad : Bool) :
    (fleet ((parentRun merge bad).state 18)).engine.decisions movedDuty = some .takeWork ∧
    (fleet ((parentRun merge bad).state 18)).engine.parentEffects movedDuty = none ∧
    (world ((parentRun merge bad).state 18)).dispatch.parents movedDuty.child.issue ≠ some movedDuty.parent.issue := by
  cases bad <;> exact ⟨rfl, rfl, by intro h; cases h⟩

theorem exactParentOfRobustness (original : CertifiedOriginal Temporal robustness) :
    r12_06_oldParent staleParentRules := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := parentRun merge false
  let bad := parentRun merge true
  have fitGood := parentCausal merge false
  have fitBad := parentCausal merge true
  have temporalGood := parentTemporal merge false
  have temporalBad := parentTemporal merge true
  have arrivals := FiniteInputs.sameWireArrivals good bad parentServiceScript {} 18 false
  have same := parentMatchedPrefix merge
  have holds : robustness good (project good parentServiceInput) :=
    original good parentServiceInput (parentBoots merge false) fitGood temporalGood
  unfold r12_06_oldParent ParentEffectAfterMove ExactControl
  exact ⟨onlyParentFault, original, good, bad, parentServiceInput, parentServiceInput, 18, (movedDuty, .takeWork),
    parentBoots merge false, parentBoots merge true, fitGood, fitBad, rfl, arrivals.1, arrivals.2, same.1, same.2,
    temporalGood, temporalBad, beforeParentEffect merge false, beforeParentEffect merge true, rfl, rfl,
    holds, staleParentBreaksRobustness merge⟩

#print axioms exactParentOfRobustness

end Engine.V7.Contracts.Proofs.R12a.ParentFair
