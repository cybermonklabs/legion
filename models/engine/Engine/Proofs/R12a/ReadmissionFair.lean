import Engine.Proofs.R12a.EpochReadmit
import Engine.Proofs.R12a.CloseNativeService
import Engine.Proofs.R9.AttachedBoot

namespace Engine.V7.Contracts.Proofs.R12a.ReadmissionFair

open Engine.V6 TimedFleet ReadyClose FairContinuation

private noncomputable abbrev quiet (m : OpaqueMerge.State) (bad : Bool) (n : Nat) :=
  (readmissionTail m bad).state n

private theorem endedAttempt {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {a : Attempt}
    (found : (world (quiet m bad n)).daemon.attempts id = some a) : a.phase = .ended := by
  change (world (readmissionReleased m bad)).daemon.attempts id = some a at found
  rw [readmissionReleasedAttempts] at found
  split at found
  · cases Option.some.inj found; rfl
  · split at found
    · cases Option.some.inj found; rfl
    · cases found

private theorem noPending {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {ticket : StartClock}
    (pending : (quiet m bad n).fleet.pending id ticket) : False := by
  have ended := endedAttempt (m := m) (bad := bad) (n := n) pending.2.2
  cases ended

private theorem emptySlot {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {r : Admission.Reservation}
    (held : r ∈ (fleet (quiet m bad n)).occupied) : False := by
  change r ∈ (fleet (readmissionReleased m bad)).occupied at held
  rw [(readmissionStopsAndReleases m bad).2.2.2.2.2] at held
  exact List.not_mem_nil held

private theorem noSlot {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {k : EscalationKey}
    (held : (fleet (quiet m bad n)).hasAdmittedSlot k) : False := by
  obtain ⟨_, present, _⟩ := held
  exact emptySlot (m := m) (bad := bad) (n := n) present

private theorem noParent {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {k : ParentDutyKey}
    (current : k.current (world (quiet m bad n))) : False := by
  have link := current.1
  cases bad <;> change put (fun _ => none) 0 (none : Option IssueId) k.child.issue = _ at link
  all_goals by_cases same : k.child.issue = 0 <;> simp [put, same] at link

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
    | (cases ‹Move _ _ _ _› <;> first | exact needed | (cases bad <;> contradiction))
    | (cases bad <;> contradiction)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact needed
    case reserve => exact readmissionReleasedNoCandidate m bad _ _ _ (by assumption)
    case release => exact emptySlot (m := m) (bad := bad) (n := n) (by assumption)
    case answer => exact readmissionGrantAnswered (merge := m) (bad := bad) (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact needed
    case enqueue => exact noWork (m := m) (bad := bad) (n := n) (by assumption)
    all_goals cases bad <;> contradiction
  case terminal =>
    cases ‹TerminalStep _ _ _ _› <;> first
    | exact needed
    | exact readmissionTerminalAnswered (merge := m) (bad := bad) (by assumption) (by assumption)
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
    (step : RuleRunner.Step (earlyReadmissionRules bad) (quiet m bad n) p e t)
    (seen : timedEvent e = some label) (needed : CloseTimedNeed label) : False := by
  cases step <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at seen
  case fleet =>
    subst label
    cases bad <;> exact noTimed (Audit.originalStep (by assumption)) needed
  case admission =>
    subst label
    cases bad <;> cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact noTimed (by assumption) needed
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact needed
  case parent =>
    subst label
    cases bad <;> rcases ParentCapacityControls.originalMoves (by assumption) with move | ⟨_, observed⟩
    all_goals first | exact noTimed move needed | (cases observed <;> exact needed)
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    have disabled := (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases bad <;> cases disabled
  case gap => cases bad <;> contradiction
  case acceptReady => subst label; exact needed
  case recoverReady => subst label; exact needed
  case dutyInput => cases ‹NativeDuties.Duty› <;> cases seen <;> exact needed
  case duties =>
    cases ‹NativeDuties.Event› <;> first
    | assumption
    | (try simp at seen) <;> subst label <;> exact needed
  case eligibility => subst label; exact needed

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

private theorem noRunningWorker {m : OpaqueMerge.State} {bad : Bool} {n id : Nat} {key : EscalationKey}
    (found : (world (quiet m bad n)).daemon.attempts id = some ⟨key, .worker, .running⟩) : False := by
  have ended := endedAttempt (m := m) (bad := bad) (n := n) found
  cases ended

private theorem noNativeEdge {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {p e t}
    (move : RuleRunner.Step (earlyReadmissionRules bad) (quiet m bad n) p e t) (needed : CloseNativeNeed e) : False := by
  cases move <;> try exact needed
  case openChoice => exact readmissionNoChoice m bad _ _ (by assumption)
  case retireOlder => exact ‹_ ≠ AttemptPhase.ended› (endedAttempt (m := m) (bad := bad) (n := n) (by assumption))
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
    (need : NativeNeed p selects)
    (offer : NativeOffer (earlyReadmissionRules bad) ⟨quiet m bad n, readmissionFinalSender m⟩ p selects) :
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
    (step : RuleRunner.Step (earlyReadmissionRules bad) (quiet m bad n) .dispatch e t) : False := by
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
    (step : RuleRunner.SenderStep (quiet m bad n) (readmissionFinalSender m) p action next) : False := by
  cases step <;> first
  | exact readmissionRecordedSettled m bad _ (by assumption) (by assumption) (by assumption)
  | (have offered := ‹(readmissionFinalSender m).offered _ = some ()›;
     rw [readmissionOfferedCleared] at offered; cases offered)

private theorem noDuty {m : OpaqueMerge.State} {bad : Bool} {n : Nat} {duty attempt next f train}
    (step : NativeDuties.Step (quiet m bad n).native.duties (quiet m bad n).fleet
      (quiet m bad n).native.finalization .daemon (.delivery duty attempt) next f train) : False := by
  obtain ⟨_, _, k, _, _, live, _, _, rfl, _⟩ := step.deliveryExactly
  have found := live.2
  rw [NativeDuties.deliver_current] at found
  have ended := endedAttempt (m := m) (bad := bad) (n := n) (a := ⟨k, .architect, .running⟩) found
  cases ended

theorem readmissionTailTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (readmissionTail merge bad) := by
  let tail := readmissionTail merge bad
  apply temporalOfServices (attachment := R9.modeAttachmentFixed tail)
  · intro p selects need first recurring
    obtain ⟨n, _, e, t, selected, step, permit⟩ := recurring first (Nat.le_refl _)
    exact (noNative (m := merge) (bad := bad) (n := n) need ⟨e, t, selected, step, permit⟩).elim
  · intro selects need first recurring
    obtain ⟨n, _, e, t, selected, step, _⟩ := recurring first (Nat.le_refl _)
    exact (noScoped (m := merge) (bad := bad) (n := n) need selected step).elim
  · intro p act need first recurring
    obtain ⟨n, _, t, step, _⟩ := recurring first (Nat.le_refl _)
    exact (noSender (m := merge) (bad := bad) (n := n) step).elim
  · intro duty attempt first recurring
    obtain ⟨n, _, ⟨next, f, train, step, _⟩, _⟩ := recurring first (Nat.le_refl _)
    exact (noDuty (m := merge) (bad := bad) (n := n) step).elim
  · intro n deadline
    exact ⟨max n deadline, Nat.le_max_left _ _, Nat.le_max_right _ _⟩
  · intro n episode active _
    cases bad <;> cases active

theorem readmissionTemporal (merge : OpaqueMerge.State) (bad : Bool) : Temporal (readmissionRun merge bad) :=
  (settledReadmissionPrefix merge bad).temporalJoin (readmissionTail merge bad) rfl (by cases bad <;> rfl) rfl
    (readmissionReleaseCarry merge bad) (readmissionTailTemporal merge bad)

#print axioms readmissionTemporal

private theorem onlyEarlyReadmission : SingleFault (earlyReadmissionRules true) := by
  unfold SingleFault
  right; refine ⟨by decide, ?_⟩
  right; refine ⟨by decide, ?_⟩
  right; refine ⟨by decide, ?_⟩
  right; refine ⟨by decide, ?_⟩
  left
  refine ⟨by decide, ?_⟩
  intro p selected
  simp only [List.mem_cons, List.not_mem_nil, or_false] at selected
  rcases selected with same | same | same | same | same | same | same | same | same | same | same <;>
    subst p <;> exact fun h => h rfl

theorem exactEarlyReadmissionOfIdentity (original : CertifiedOriginal Temporal identity) :
    r12_07_earlyNewAct := by
  let merge := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := readmissionRun merge false
  let bad := readmissionRun merge true
  have causalGood := readmissionCausal merge false
  have causalBad := readmissionCausal merge true
  have fairGood := readmissionTemporal merge false
  have fairBad := readmissionTemporal merge true
  have arrivals := FiniteInputs.sameWireArrivals good bad settledReadmissionScript {} 15 false
  have same := readmissionMatching merge
  have holds := original good readmissionInput (readmissionBoots merge false) causalGood fairGood
  have broken : ¬ identity bad (project bad readmissionInput) := fun id => earlyStartBreaksEpochSafe merge id.2.2.1
  unfold r12_07_earlyNewAct ExactControl
  exact ⟨onlyEarlyReadmission, original, good, bad, readmissionInput, readmissionInput, 15, readmissionProbe,
    readmissionBoots merge false, readmissionBoots merge true, causalGood, causalBad, rfl,
    arrivals.1, arrivals.2, same.1, same.2, fairGood, fairBad, readmissionTrigger merge false,
    readmissionTrigger merge true, readmissionOriginalOutcome merge, readmissionFaultOutcome merge, holds, broken⟩

#print axioms exactEarlyReadmissionOfIdentity

end Engine.V7.Contracts.Proofs.R12a.ReadmissionFair
