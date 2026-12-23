import Engine.Proofs.R12a.PersonWaitTape
import Engine.Proofs.R12a.CloseNativeService
import Engine.Proofs.R9.AttachedBoot

namespace Engine.V7.Contracts.Proofs.R12a.PersonWaitTape

open Engine.V6 TimedFleet RuleRunner FairContinuation ReadyClose

private abbrev frame (choice : UnansweredChoice) (merge : OpaqueMerge.State) (n : Nat) :=
  (unansweredTail choice merge).state n

private theorem slotKey {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {k : EscalationKey}
    (slot : (fleet (frame c m n)).hasAdmittedSlot k) : k = key := by
  obtain ⟨res, held, same, _⟩ := slot
  change res ∈ (fleet (completedWait c m)).occupied at held
  rw [completedWaitSlots] at held
  cases c
  case dropsSlot => exact (List.not_mem_nil held).elim
  case keeps | forcesReplacement =>
    cases List.mem_singleton.mp held
    exact same.symm

private theorem liveFrame {c : UnansweredChoice} {m : OpaqueMerge.State} {n id : Nat} {a : Attempt}
    (found : (world (frame c m n)).daemon.attempts id = some a) (live : a.phase ≠ .ended) :
    c = .forcesReplacement ∧ a = ⟨key, .architect, .running⟩ := by
  change (world (completedWait c m)).daemon.attempts id = some a at found
  rw [completedWaitAttempts] at found
  split at found
  · cases c
    case forcesReplacement => exact ⟨rfl, (Option.some.inj found).symm⟩
    all_goals cases found
  · split at found
    · cases Option.some.inj found
      exact (live rfl).elim
    · cases found

private theorem noPending {c : UnansweredChoice} {m : OpaqueMerge.State} {n id : Nat} {ticket : StartClock}
    (pending : (frame c m n).fleet.pending id ticket) : False := by
  have live := liveFrame (c := c) (m := m) (n := n) pending.2.2 (by
    change AttemptPhase.pending ≠ .ended; decide)
  cases congrArg Attempt.phase live.2

private theorem noWorker {c : UnansweredChoice} {m : OpaqueMerge.State} {n id : Nat} {k : EscalationKey}
    (found : (world (frame c m n)).daemon.attempts id = some ⟨k, .worker, .running⟩) : False := by
  have live := liveFrame (c := c) (m := m) (n := n) found (by
    change AttemptPhase.running ≠ .ended; decide)
  cases congrArg Attempt.role live.2

private theorem noParent {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {duty : ParentDutyKey}
    (current : duty.current (world (frame c m n))) : False := by
  have found := current.1
  cases c <;> change put (fun _ => none) 0 (none : Option IssueId) duty.child.issue = _ at found
  all_goals by_cases same : duty.child.issue = 0 <;> simp [put, same] at found

private theorem noCandidate {c : UnansweredChoice} {m : OpaqueMerge.State} {n i : Nat} {x : Issue} {route : Admission.Route}
    (candidate : (fleet (frame c m n)).admission.candidate i x route) : False := by
  obtain ⟨⟨found, _, eligible⟩, _⟩ := candidate
  change (world (completedWait c m)).dispatch.issues i = some x at found
  rw [completedWaitRow] at found
  by_cases root : i = 0
  · subst i
    cases Option.some.inj found
    cases c <;> cases eligible
  · simp [root] at found

private theorem noGrant {c : UnansweredChoice} {m : OpaqueMerge.State} {n id : Nat} {res : Admission.Reservation}
    (stored : (fleet (frame c m n)).grants id = some res)
    (unanswered : (fleet (frame c m n)).grantReplies id = none) : False := by
  cases c <;> change (if id = 3 then some reservation else none) = some res at stored
  all_goals
    split at stored
    · rename_i same; subst id; cases unanswered
    · cases stored

private theorem noRelease {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {r : Admission.Reservation}
    (held : r ∈ (fleet (frame c m n)).admission.occupied)
    (reason : let a := (fleet (frame c m n)).admission
      (∃ why, a.replies r.id = some (.refused why)) ∨ ∃ x, a.world.dispatch.issues r.key.issue = some x ∧
        (x.key r.key.issue ≠ r.key ∨ x.row.status = .done ∨ x.row.status = .backlog ∨
          x.row.status = .icebox ∨ x.row.status = .triage)) : False := by
  change r ∈ (fleet (completedWait c m)).occupied at held
  rw [completedWaitSlots] at held
  cases c
  case dropsSlot => exact List.not_mem_nil held
  case keeps | forcesReplacement =>
    cases List.mem_singleton.mp held
    rcases reason with ⟨_, declined⟩ | ⟨x, found, stale | done | backlog | icebox | triage⟩
    · cases declined
    all_goals cases Option.some.inj found <;> contradiction

private theorem noWorkReady {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {d : DispatchDuty}
    (ready : d.effect.ready (world (frame c m n))) : False := by
  cases d
  case deliver => obtain ⟨_, _, absent, _⟩ := ready; cases c <;> cases absent
  case commit => obtain ⟨_, _, _, _, _, _, absent, _⟩ := ready; cases c <;> cases absent

private theorem noAskCommit {c : UnansweredChoice} {m : OpaqueMerge.State} {n id : Nat} {a : PersonAsk}
    (authored : (world (frame c m n)).agents.personAskIntents id = some a)
    (fresh : (world (frame c m n)).dispatch.personAsks id = none) : False := by
  cases c <;> change (if id = 3 then some ask else none) = some a at authored
  all_goals
    split at authored
    · rename_i same; subst id; cases fresh
    · cases authored

private theorem noBase {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {p e t}
    (step : Fleet.Step (fleet (frame c m n)) p e t) (needed : CloseBaseNeed e) : False := by
  cases step
  case engine =>
    cases ‹Engine.V7.Step _ _ _ _› <;> try exact needed
    all_goals first
    | exact noParent (c := c) (m := m) (n := n) (by assumption)
    | (cases ‹Move _ _ _ _› <;> first | exact needed |
        exact noAskCommit (c := c) (m := m) (n := n) (by assumption) (by assumption) |
        (cases c <;> contradiction))
    | (cases c <;> contradiction)
  case admission =>
    cases ‹Admission.Step _ _ _ _› <;> try exact needed
    case reserve => exact noCandidate (c := c) (m := m) (n := n) (by assumption)
    case answer => exact noGrant (c := c) (m := m) (n := n) (by assumption) (by assumption)
    case release => exact noRelease (c := c) (m := m) (n := n) (by assumption) (by assumption)
  case work =>
    cases ‹WorkStep _ _ _ _› <;> try exact needed
    case enqueue => exact noWorkReady (c := c) (m := m) (n := n) (by assumption)
    all_goals cases c <;> contradiction
  case terminal => cases ‹TerminalStep _ _ _ _› <;> first | exact needed | (cases c <;> contradiction)
  all_goals exact needed

private theorem noTimed {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {p e t}
    (move : TimedFleet.Step (frame c m n).fleet p e t) (needed : CloseTimedNeed e) : False := by
  cases move <;> try exact needed
  case base => exact noBase (by assumption) needed
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    have atKey := slotKey (c := c) (m := m) (n := n) (‹Fleet.State.engineGate _ (.retryArchitect _ _)›).2
    cases ‹Engine.V7.Step _ _ _ _›
    have noWait := ‹¬ World.openPersonWait _ _›
    rw [atKey] at noWait
    exact noWait (completedWaitRegistration c m).2
  case worker => cases ‹Fleet.Step _ _ _ _›; cases ‹Engine.V7.Step _ _ _ _›; cases c <;> contradiction
  case send => exact noPending (by assumption)
  case timeout => exact noPending (by assumption)
  case retire => exact noPending (by assumption)
  case finishRelease => cases ‹Fleet.Step _ _ _ _›; cases c <;> contradiction

private theorem noAudit {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {p e t}
    (move : Audit.MoveWith c.profile.rules.fleet (frame c m n).fleet p e t) (needed : CloseTimedNeed e) : False := by
  cases c
  case keeps => exact noTimed (Audit.originalStep move) needed
  case forcesReplacement =>
    cases move <;> try exact noTimed (by assumption) needed <;> try contradiction
    case replacesPersonWait =>
      have atKey := slotKey (c := .forcesReplacement) (m := m) (n := n) (by assumption)
      have absent := ‹¬ LiveOrReplacing _ _›
      rw [atKey] at absent
      exact absent (completedReplacementLive m)
    case acceptsWrongCloseEvidence =>
      cases ‹(fleet (frame .forcesReplacement m n)).finalRequests _ = some _›
    all_goals cases ‹UnansweredChoice.forcesReplacement.profile.rules.fleet = _›
  case dropsSlot =>
    cases move <;> first | exact noTimed (by assumption) needed | contradiction

private theorem noObserved {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {p e t label}
    (step : RuleRunner.Step c.profile.rules (frame c m n) p e t)
    (seen : timedEvent e = some label) (needed : CloseTimedNeed label) : False := by
  cases step <;> simp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at seen
  case fleet => subst label; exact noAudit (by assumption) needed
  case admission =>
    subst label
    cases c <;> cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
    | exact noTimed (by assumption) needed
    | contradiction
    | cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact needed
  case parent =>
    subst label
    cases c <;> rcases ParentCapacityControls.originalMoves (by assumption) with move | ⟨_, observed⟩
    all_goals first | exact noTimed move needed | (cases observed <;> exact needed)
  case dropChildFailureDuty | gapDropChildFailureDuty =>
    have disabled := (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
    cases c <;> cases disabled
  case gap => cases c <;> contradiction
  case acceptReady | recoverReady => subst label; exact needed
  case dutyInput => cases ‹NativeDuties.Duty› <;> cases seen <;> exact needed
  case duties =>
    cases ‹NativeDuties.Event› <;> first
    | assumption
    | (try simp at seen) <;> subst label <;> exact needed
  case eligibility => subst label; exact needed

private def fallback (s : RuleRunner.State) (i : IssueId) : NativeDrain.Control :=
  (((world s).dispatch.issues i).map fun x =>
    ({ phase := .active (NativeDrain.issueMode x), epoch := x.modeEpoch } : NativeDrain.Control)).getD {}

private theorem noDrain {c : UnansweredChoice} {m : OpaqueMerge.State} {n i : Nat} {old next}
    (phase : ((frame c m n).native.drain.ledger (frame c m n).fleet i).phase = .draining old next) : False := by
  let s := frame c m n
  have blank : s.native.drain.control i = none := by cases c <;> rfl
  change ((s.native.drain.control i).getD (fallback s i)).phase = .draining old next at phase
  rw [blank] at phase
  change (fallback s i).phase = .draining old next at phase
  unfold fallback at phase
  cases found : (world s).dispatch.issues i <;> rw [found] at phase <;> cases phase

private theorem noCrash {c : UnansweredChoice} {m : OpaqueMerge.State} {n i : Nat} :
    ((frame c m n).native.drain.ledger (frame c m n).fleet i).process ≠ .crashed := by
  let s := frame c m n
  have blank : s.native.drain.control i = none := by cases c <;> rfl
  change ((s.native.drain.control i).getD (fallback s i)).process ≠ .crashed
  rw [blank]
  unfold fallback
  cases (world s).dispatch.issues i <;> intro crashed <;> cases crashed

private theorem noRetirement {c : UnansweredChoice} {m : OpaqueMerge.State} {n id : Nat} {a : Attempt} {x : Issue}
    (found : (world (frame c m n)).daemon.attempts id = some a)
    (current : (world (frame c m n)).dispatch.issues a.key.issue = some x)
    (older : a.key.epoch < x.row.basis.epoch ∨ (frame c m n).staleNativeIncumbent id a)
    (live : a.phase ≠ .ended) : False := by
  obtain ⟨rfl, rfl⟩ := liveFrame (c := c) (m := m) (n := n) found live
  have same : row = x := Option.some.inj current
  subst x
  rcases older with run | ⟨_, _, _, _, stamp, _, _, _, _, mode⟩
  · exact (Nat.lt_irrefl 0) run
  · change stamp < 0 at mode
    exact (Nat.not_lt_zero _) mode

private theorem noNativeEdge {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {p e t}
    (move : RuleRunner.Step c.profile.rules (frame c m n) p e t) (needed : CloseNativeNeed e) : False := by
  cases move <;> try exact needed
  case openChoice => exact completedWaitNoChoice c m _ _ (by assumption)
  case retireOlder => exact noRetirement (by assumption) (by assumption) (by assumption) (by assumption)
  case expireQueue => exact noPending (by assumption)
  case applyCarriedWorkerNudge =>
    obtain ⟨_, absent, _⟩ := ‹RuleRunner.State.carriedWorkerNudgeEnabled _ _ _ _›
    cases c <;> cases absent
  case workerClock =>
    cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _› <;> first | exact needed | exact noWorker (by assumption)
  case workerDueSource => cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›; exact noWorker (by assumption)
  case drain =>
    cases ‹NativeDrain.Step _ _ _ _ _ _› <;> try exact needed
    case authorizeStartCancellation => exact noPending (by assumption)
    case cancelStart => exact noPending (by assumption)
    case finishSwitch => exact noDrain (by assumption)
    case abortSwitch => exact noDrain (by assumption)
    case boot => exact noCrash (by assumption)
  case duties =>
    cases ‹NativeDuties.Step _ _ _ _ _ _ _ _› <;> try exact needed
    case session => cases c <;> contradiction
    case finalized => cases ‹NativeFinalization.Step _ _ _ _ _ _›; cases c <;> contradiction
  case finalization =>
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _› <;> try exact needed
    cases c <;> contradiction
  all_goals cases c <;> contradiction

private theorem noNative {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {p selects}
    (need : NativeNeed p selects)
    (offer : NativeOffer c.profile.rules ⟨frame c m n, sentGrantReceipt⟩ p selects) : False := by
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

private theorem noScoped {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {selects e t}
    (need : ScopedNeed selects) (selected : selects (frame c m n) e)
    (step : RuleRunner.Step c.profile.rules (frame c m n) .dispatch e t) : False := by
  cases need
  case conclusion =>
    rcases selected with ⟨_, rfl⟩ | rfl | ⟨attached, _⟩
    · exact noNativeEdge step trivial
    · exact noNativeEdge step trivial
    · cases c <;> cases attached
  case nativeDisposition => obtain ⟨⟨_, _, phase⟩, _⟩ := selected; exact noDrain phase
  case attachedDisposition => cases c <;> cases selected.1
  case dutyDisposition =>
    obtain ⟨_, _, allowed⟩ := selected
    obtain ⟨_, phase, _⟩ := allowed.2.2.2.2
    exact noDrain phase
  case rejectDecision => cases c <;> cases selected.1.2.1
  case preTicketCancellation =>
    obtain ⟨_, _, enabled⟩ := selected
    obtain ⟨_, _, _, phase⟩ := enabled.1
    exact noDrain phase

private theorem noSender {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {p action next}
    (step : SenderStep (frame c m n) sentGrantReceipt p action next) : False := by
  have received {req : RequestRef} (nonWork : ∀ id, req ≠ .work id)
      (stored : RequestRecorded (frame c m n) req) : sentGrantReceipt.reply req ≠ none := by
    cases req with
    | work id => exact (nonWork id rfl).elim
    | parent id | terminal id => cases c <;> exact (stored rfl).elim
    | grant id =>
      by_cases same : id = 3
      · subst id; intro absent; cases absent
      · have noneStored : (fleet (frame c m n)).grants id = none := by
          cases c <;> change (if id = 3 then _ else none) = none <;> simp [same]
        exact (stored noneStored).elim
  cases step <;> first
  | exact received (by assumption) (by assumption) (by assumption)
  | (have offered := ‹sentGrantReceipt.offered _ = some ()›;
     simp [sentGrantReceipt, settleOne, replySettled, replyArrived, replyOffered, put] at offered)

private theorem noDuty {c : UnansweredChoice} {m : OpaqueMerge.State} {n : Nat} {duty attempt next f train}
    (step : NativeDuties.Step (frame c m n).native.duties (frame c m n).fleet
      (frame c m n).native.finalization .daemon (.delivery duty attempt) next f train) : False := by
  obtain ⟨_, _, _, opened, _, _, _, _, _, _⟩ := step.deliveryExactly
  cases duty
  case work => obtain ⟨_, absent, _⟩ := opened; cases c <;> cases absent
  case refusal => obtain ⟨_, absent, _⟩ := opened; cases c <;> cases absent
  case parent => exact noParent (c := c) (m := m) (n := n) opened.2.1

theorem unansweredTailTemporal (choice : UnansweredChoice) (merge : OpaqueMerge.State) : Temporal (unansweredTail choice merge) := by
  let tail := unansweredTail choice merge
  have policyAt (n : Nat) : tail.policy n = choice.profile.rules := by
    change (if n < 0 then Original else choice.profile.rules) = _
    simp only [Nat.not_lt_zero, ite_false]
  apply temporalOfServices (attachment := R9.modeAttachmentFixed tail)
  · intro p selects need first recurring
    obtain ⟨n, _, e, t, selected, step, permit⟩ := recurring first (Nat.le_refl _)
    rw [policyAt n] at step permit
    have actual : RuleRunner.Step choice.profile.rules (frame choice merge n) p e t := step
    have priority : RuleRunner.NativeUrgency.permits choice.profile.rules (frame choice merge n) e := permit
    exact (noNative need ⟨e, t, selected, actual, priority⟩).elim
  · intro selects need first recurring
    obtain ⟨n, _, e, t, selected, step, _⟩ := recurring first (Nat.le_refl _)
    rw [policyAt n] at step
    have actual : RuleRunner.Step choice.profile.rules (frame choice merge n) .dispatch e t := step
    exact (noScoped need selected actual).elim
  · intro p action _ first recurring
    obtain ⟨n, _, t, step, _⟩ := recurring first (Nat.le_refl _)
    exact (noSender (c := choice) (m := merge) (n := n) step).elim
  · intro duty attempt first recurring
    obtain ⟨n, _, ⟨next, f, train, step, _⟩, _⟩ := recurring first (Nat.le_refl _)
    exact (noDuty (c := choice) (m := merge) (n := n) step).elim
  · intro n deadline
    refine ⟨max n deadline, Nat.le_max_left _ _, ?_⟩
    change deadline ≤ (completedWait choice merge).fleet.now + max n deadline
    omega
  · intro n episode active _
    cases choice <;> cases active

theorem unansweredTemporal (choice : UnansweredChoice) (merge : OpaqueMerge.State) : Temporal (unansweredRun choice merge) :=
  (completedWaitPrefix choice merge).temporalJoin (unansweredTail choice merge) rfl (by cases choice <;> rfl) rfl
    (completedWaitCarry choice merge) (unansweredTailTemporal choice merge)

#print axioms unansweredTemporal

private theorem waitOnlyFault (choice : UnansweredChoice) (changed : choice.profile.rules.fleet ≠ Original.fleet) :
    SingleFault choice.profile.rules := by
  unfold SingleFault
  left
  refine ⟨changed, ?_⟩
  intro p listed
  simp only [List.mem_cons, List.not_mem_nil, or_false] at listed
  rcases listed with same | same | same | same | same | same | same | same |
    same | same | same | same | same | same | same <;>
    subst p <;> exact fun mismatch => mismatch rfl

theorem replaceDuringWaitOfR9B (original : R9B) :
    r12_02_replaceDuringWait { fleet := .replacesPersonWait } := by
  let m := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := unansweredRun .keeps m
  let bad := unansweredRun .forcesReplacement m
  let i := unansweredInput .keeps
  let j := unansweredInput .forcesReplacement
  have boot := unansweredBoots .keeps m
  have causal := unansweredCausal .keeps m
  have fair := unansweredTemporal .keeps m
  have same := unansweredMatchedPrefix .forcesReplacement m
  unfold r12_02_replaceDuringWait ExactControl
  exact ⟨waitOnlyFault .forcesReplacement (by decide), fun r input boot causal fair => (original r input boot causal fair).1,
    good, bad, i, j, 13, waitProbe, boot, unansweredBoots .forcesReplacement m, causal,
    unansweredCausal .forcesReplacement m, rfl, unansweredMatchedArrivals .forcesReplacement,
    unansweredCausalArrivals .forcesReplacement m, same.1, same.2, fair, unansweredTemporal .forcesReplacement m,
    unansweredTrigger .keeps m, unansweredTrigger .forcesReplacement m, keepsNoStart m, unsolicitedStart m,
    (original good i boot causal fair).1, unsolicitedStartBreaksR9B m (project bad j)⟩

theorem dropWaitSlotOfR9B (original : R9B) :
    r12_02_dropWaitSlot { fleet := .releasesSlotOnRegisteredWait } := by
  let m := OpaqueMerge.initial ⟨⟨0⟩, ⟨0⟩⟩ ⟨⟨0⟩, []⟩
  let good := unansweredRun .keeps m
  let bad := unansweredRun .dropsSlot m
  let i := unansweredInput .keeps
  let j := unansweredInput .dropsSlot
  have boot := unansweredBoots .keeps m
  have causal := unansweredCausal .keeps m
  have fair := unansweredTemporal .keeps m
  have same := unansweredMatchedPrefix .dropsSlot m
  unfold r12_02_dropWaitSlot ExactControl
  exact ⟨waitOnlyFault .dropsSlot (by decide), fun r input boot causal fair => (original r input boot causal fair).1,
    good, bad, i, j, 13, waitProbe, boot, unansweredBoots .dropsSlot m, causal,
    unansweredCausal .dropsSlot m, rfl, unansweredMatchedArrivals .dropsSlot,
    unansweredCausalArrivals .dropsSlot m, same.1, same.2, fair, unansweredTemporal .dropsSlot m,
    unansweredTrigger .keeps m, unansweredTrigger .dropsSlot m, keepsSlot m, removedSlot m,
    (original good i boot causal fair).1, removedSlotBreaksR9B m (project bad j)⟩

#print axioms replaceDuringWaitOfR9B
#print axioms dropWaitSlotOfR9B

end Engine.V7.Contracts.Proofs.R12a.PersonWaitTape
