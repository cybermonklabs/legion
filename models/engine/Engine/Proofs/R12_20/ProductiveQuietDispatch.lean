import Engine.Proofs.R12_20.ProductiveDefs
import Engine.Proofs.R12_20.ProductiveTemporal

namespace Engine.V7.Proofs.R12_20.Productive

open Engine.V6 Contracts TimedFleet R12b
open Engine.V7.Contracts.Proofs.R12a2

private theorem grantAnswered {faulty c p id res}
    (sent : (fleetAt faulty c p).fleet.grants id = some res) :
    (fleetAt faulty c p).fleet.grantReplies id ≠ none := by
  change (if id = 3 then some parentSlot else if id = 4 then some holderSlot else none) = some res at sent
  change (if id = 3 ∨ id = 4 then some grantReply else none) ≠ none
  by_cases h3 : id = 3 <;> by_cases h4 : id = 4 <;> simp_all

private theorem onlyPending {faulty k entry} (found : pendingAt faulty k = some entry) :
    faulty = false ∧ k = duty ∧ entry = parentDutyEntry := by
  cases faulty
  · by_cases same : k = duty
    · subst k
      exact ⟨rfl, rfl, (Option.some.inj found).symm⟩
    · simp [pendingAt, put, same] at found
  · cases found

private theorem currentDuty (faulty : Bool) (c p : Nat) :
    duty.current (fleetAt faulty c p).fleet.engine.world := by
  refine ⟨rfl, activeIssue, todoIssue, rfl, rfl, rfl, rfl, Or.inl rfl, ?_⟩
  intro _
  change ¬ (1 : IssueId) ∈ [2, 0]
  decide

private theorem answerPosition {c p id d}
    (sent : requestsAt c p id = some d) (pending : repliesAt c p id = none) :
    p = 2 ∧ id = transport c := by
  by_cases prior : id < c
  · have distinct : id ≠ transport c := by simpa [transport] using Nat.ne_of_lt prior
    by_cases phase : 3 ≤ p <;> simp [repliesAt, repliesBase, put, distinct, prior, phase] at pending
  · by_cases phase : 2 ≤ p
    · by_cases same : id = transport c
      · subst id
        have notLate : ¬ 3 ≤ p := by
          intro late
          simp [repliesAt, put, late] at pending
        exact ⟨by omega, rfl⟩
      · simp [requestsAt, requestsBase, put, phase, same, prior] at sent
    · simp [requestsAt, requestsBase, phase, prior] at sent

private def dispatchBaseSelected (action : Fleet.Action) : Prop :=
  DispatchHandler (.base action) ∨ ∃ id, action = .engine (.engine (.commitAsk id))

private theorem dispatchBase {faulty c p action next}
    (step : Fleet.Step (fleetAt faulty c p).fleet .dispatch action next)
    (selected : dispatchBaseSelected action) : p = 2 ∧ action = .work (.answer (transport c)) := by
  rcases selected with handler | ⟨id, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      cases step
      cases ‹Admission.Step _ _ _ _›
      exact (grantAnswered (faulty := faulty) (c := c) (p := p)
        (by assumption) (by assumption)).elim
    case work event =>
      cases event <;> try cases handler
      cases step
      cases ‹WorkStep _ _ _ _› <;> expose_names
      all_goals obtain ⟨atTwo, rfl⟩ := answerPosition sent pending
      all_goals exact ⟨atTwo, rfl⟩
    case terminal event =>
      cases event <;> try cases handler
      cases step
      cases ‹TerminalStep _ _ _ _› <;> expose_names <;> cases sent
    case engine event =>
      cases event <;> try cases handler
      all_goals cases step
      all_goals cases ‹V7.Step _ _ _ _›
      case commitDuty =>
        expose_names
        obtain ⟨rfl, rfl, rfl⟩ := onlyPending sent
        cases fresh
      case refuseStaleDuty =>
        expose_names
        obtain ⟨rfl, rfl, rfl⟩ := onlyPending sent
        cases fresh
      case cancelParentChoice =>
        expose_names
        obtain ⟨entry, found⟩ := Option.isSome_iff_exists.mp received
        obtain ⟨rfl, rfl, rfl⟩ := onlyPending found
        exact (stale (currentDuty false c p)).elim
      all_goals expose_names
      all_goals first | cases refused | cases sent | cases decided
  · cases step
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    expose_names
    change personAsksTable id = none at fresh
    change personAsksTable id = some _ at authored
    cases fresh.symm.trans authored

private def dispatchTimedSelected : TimedFleet.Event → Prop
  | .base action => dispatchBaseSelected action
  | event => DispatchHandler event

private theorem dispatchTimed {faulty c p event t}
    (edge : TimedFleet.Step (fleetAt faulty c p) .dispatch event t)
    (selected : dispatchTimedSelected event) : p = 2 ∧ event = answerLabel c := by
  cases edge
  obtain ⟨hp, rfl⟩ := dispatchBase (by assumption) selected
  exact ⟨hp, rfl⟩

private theorem dispatchTimedOffer {m faulty c p e t event}
    (edge : RuleRunner.Step (rulesOf faulty) (tailState m faulty c p) .dispatch e t)
    (label : timedEvent e = some event) (selected : dispatchTimedSelected event) :
    p = 2 ∧ e = .fleet (answerLabel c) := by
  cases edge <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at label <;> try contradiction
  case fleet =>
    cases label
    obtain ⟨hp, rfl⟩ := dispatchTimed (Audit.originalStep (by assumption)) selected
    exact ⟨hp, rfl⟩
  case admission =>
    cases label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | (obtain ⟨hp, rfl⟩ := dispatchTimed (by assumption) selected; exact ⟨hp, rfl⟩)
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> rcases selected with h | ⟨_, h⟩ <;> cases h)
      | contradiction
  case parent =>
    cases label
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | (obtain ⟨hp, rfl⟩ := dispatchTimed (by assumption) selected; exact ⟨hp, rfl⟩)
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> rcases selected with h | ⟨_, h⟩ <;> cases h)
      | (cases faulty <;> contradiction)
  case eligibility =>
    cases label
    rcases selected with h | ⟨_, h⟩ <;> cases h
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at label
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at label)
    all_goals cases label
    all_goals first | exact False.elim selected | (rcases selected with h | ⟨_, h⟩ <;> cases h)

private theorem noIdle {faulty c p k} : ¬ NativeChoice.idleScope (fleetAt faulty c p) k := by
  intro idle
  obtain ⟨res, member, same, _⟩ := idle.2.1
  change res ∈ [holderSlot, parentSlot] at member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl
  · subst k
    exact idle.2.2.1 5 holderAsk rfl rfl rfl
  · subst k
    exact idle.2.2.1 2 parentAsk rfl rfl rfl

private theorem activeLedger {faulty c p} {n : RuleRunner.NativeState}
    (shape : NativeShape faulty c p n) (i : Nat) :
    ∃ mode, (n.drain.ledger (fleetAt faulty c p) i).phase = .active mode := by
  unfold NativeDrain.State.ledger
  rw [shape.uncontrolled i]
  cases (NativeDrain.world (fleetAt faulty c p)).dispatch.issues i <;> exact ⟨_, rfl⟩

private theorem runningLedger {faulty c p} {n : RuleRunner.NativeState}
    (shape : NativeShape faulty c p n) (i : Nat) :
    (n.drain.ledger (fleetAt faulty c p) i).process = .running := by
  unfold NativeDrain.State.ledger
  rw [shape.uncontrolled i]
  cases (NativeDrain.world (fleetAt faulty c p)).dispatch.issues i <;> rfl

private theorem noDrain {faulty c p i old target} {n : RuleRunner.NativeState}
    (shape : NativeShape faulty c p n)
    (phase : (n.drain.ledger (fleetAt faulty c p) i).phase = .draining old target) : False := by
  obtain ⟨_, active⟩ := activeLedger shape i
  cases active.symm.trans phase

private theorem sessionPosition {faulty c p attempt key seq} {n : RuleRunner.NativeState}
    (shape : NativeShape faulty c p n) (hp : p < 10)
    (found : n.duties.failures attempt = some ⟨key, seq⟩)
    (fresh : n.duties.consumedFailures attempt = none) : p = 8 ∧ attempt = worker c ∧ seq = c := by
  rw [shape.failures] at found
  rw [shape.consumed] at fresh
  have notPrior : ¬ priorWorker c attempt := by
    intro prior
    simp [consumedSpec, prior] at fresh
  have current : attempt = worker c ∧ 8 ≤ p := by
    by_cases present : attempt = worker c ∧ 8 ≤ p
    · exact present
    · simp [failuresSpec, notPrior, present] at found
  obtain ⟨rfl, ge⟩ := current
  have before : ¬ 9 ≤ p := by
    intro late
    simp [consumedSpec, late] at fresh
  have equal : (⟨holderKey, worker c - 10⟩ : NativeDuties.Failure) = ⟨key, seq⟩ := by
    simpa [failuresSpec, notPrior, ge] using found
  exact ⟨by omega, rfl, by have h := congrArg NativeDuties.Failure.sequence equal; simp [worker] at h; exact h.symm⟩

private theorem classifyDispatch {m faulty c p e t}
    (shape : NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p)) (hp : p < 10)
    (step : RuleRunner.Step (rulesOf faulty) (tailState m faulty c p) .dispatch e t)
    (selected : dispatchSelected e) :
    (p = 2 ∧ e = .fleet (answerLabel c)) ∨ (p = 8 ∧ ∃ o, e = .duties (.session (worker c) c o)) := by
  rcases selected with ⟨event, label, handler⟩ | ⟨id, label⟩ | localEvent
  · exact Or.inl (dispatchTimedOffer step label (by cases event <;> first | exact handler | exact Or.inl handler))
  · exact Or.inl (dispatchTimedOffer step label (Or.inr ⟨id, rfl⟩))
  cases e <;> try (change False at localEvent; contradiction)
  case request event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    obtain ⟨_, found⟩ : ∃ cursor, (tailState m faulty c p).request = some cursor := ⟨_, by assumption⟩
    cases found
  case duties event =>
    cases event <;> try (change False at localEvent; contradiction)
    case session =>
      cases step
      cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      obtain ⟨rfl, rfl, rfl⟩ := sessionPosition shape hp (by assumption) (by assumption)
      exact Or.inr ⟨rfl, _, rfl⟩
    case finalized =>
      cases step
      all_goals cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      all_goals cases ‹NativeFinalization.Step _ _ _ _ _ _›
      all_goals obtain ⟨_, found⟩ : ∃ result, (tailState m faulty c p).native.finalization.outcomes _ = some result :=
        ⟨_, by assumption⟩
      all_goals rw [show (tailState m faulty c p).native.finalization = {} from shape.finalization] at found
      all_goals cases found
  case finalization event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    obtain ⟨_, found⟩ : ∃ result, (tailState m faulty c p).native.finalization.recorded _ = some result :=
      ⟨_, by assumption⟩
    rw [show (tailState m faulty c p).native.finalization = {} from shape.finalization] at found
    cases found
  case workerDueSource event =>
    cases step
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    obtain ⟨_, _, _, found⟩ : ∃ attempt since due,
        (tailState m faulty c p).native.workers.due (attempt, since) = some due := ⟨_, _, _, by assumption⟩
    rw [show (tailState m faulty c p).native.workers = {} from shape.workers] at found
    cases found
  case openChoice =>
    cases step
    exact (noIdle (by assumption)).elim
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals cases ‹NativeDrain.Step _ _ _ _ _ _›
    all_goals expose_names
    case boot => cases (runningLedger shape _).symm.trans down
    all_goals first
      | exact (noDrain shape (by assumption)).elim
      | (obtain ⟨_, _, _, phase⟩ := (‹NativeDrain.InDrain _ _ _›); exact (noDrain shape phase).elim)

private theorem activeDecisionNotInvalid {faulty c p} (early : p < 2) :
    ¬ (fleetAt faulty c p).fleet.engine.world.workDecisionInvalid (decision c) activeIssue := by
  have notWork : ¬ 3 ≤ p := by omega
  have notStarted : ¬ 6 ≤ p := by omega
  have notEnded : ¬ 8 ≤ p := by omega
  have eqWork : (fleetAt faulty c p).fleet.engine.world.dispatch.work = workBase c := by
    change workAt c p = workBase c
    simp [workAt, notWork]
  have noAttempt : (fleetAt faulty c p).fleet.engine.world.daemon.attempts (worker c) = none := by
    change attemptsAt c p (worker c) = none
    have h3 : worker c ≠ 3 :=
      Nat.ne_of_gt (Nat.lt_of_lt_of_le (by decide : 3 < 10) (Nat.le_add_right 10 c))
    have h4 : worker c ≠ 4 :=
      Nat.ne_of_gt (Nat.lt_of_lt_of_le (by decide : 4 < 10) (Nat.le_add_right 10 c))
    have notPrior : ¬ priorWorker c (worker c) := by simp [priorWorker, worker]
    simp [attemptsAt, notStarted, notEnded, attemptsBase, h3, h4, notPrior]
  have claim : (fleetAt faulty c p).fleet.engine.world.canClaimWorker (decision c) := by
    refine ⟨?_, noAttempt, ?_⟩
    · rw [eqWork]
      have later : ¬ c + 1 ≤ c := by omega
      simp [workBase, decision, holderKey, request, later]
    · intro i r w found
      rw [eqWork] at found
      unfold workBase at found
      split at found
      · rename_i bounds
        have eq := (Option.some.inj found).symm
        rw [eq]
        change 10 + (r.report - 1) ≠ 10 + c
        have := bounds.2.2.1
        have := bounds.2.2.2
        omega
      · cases found
  rintro (h | h | h | h | ⟨other, authority, distinct⟩ | h)
  all_goals try exact h rfl
  · have same : (some 4 : Option Nat) = some other := authority
    exact distinct (Option.some.inj same).symm
  · exact h claim

private theorem noDecisionReject {m faulty c p o d} :
    ¬ (fleet (tailState m faulty c p)).work.mayRejectDecision o d := by
  rintro ⟨⟨_, row, _, _, rowFound, _, _, _, invalid⟩, known, _, _, noTransport⟩
  change decisionsAt c p o = some d at known
  have impossiblePrior (prior : 20 ≤ o ∧ o < 20 + c) (same : d = decision (o - 20)) : False := by
    have qlt : o - 20 < c := by omega
    have qne : o - 20 ≠ transport c := by simpa [transport] using Nat.ne_of_lt qlt
    have hid : owed (o - 20) = o := by unfold owed; omega
    apply noTransport (o - 20)
    change requestsAt c p (o - 20) = some (.commit o d)
    by_cases phase : 2 ≤ p <;> simp [requestsAt, requestsBase, put, phase, qlt, qne, commitDuty, hid, same]
  by_cases current : o = owed c ∧ 1 ≤ p
  · obtain ⟨rfl, authored⟩ := current
    have deq : d = decision c := by
      simpa [decisionsAt, put, authored] using known.symm
    subst d
    by_cases enqueued : 2 ≤ p
    · apply noTransport (transport c)
      change requestsAt c p (transport c) = some (commitDuty c)
      simp [requestsAt, put, enqueued]
    · have rowEq : activeIssue = row := Option.some.inj rowFound
      subst row
      exact activeDecisionNotInvalid (by omega) invalid
  · have priorKnown : decisionsBase c o = some d := by
      by_cases phase : 1 ≤ p
      · have distinct : o ≠ owed c := fun h => current ⟨h, phase⟩
        simpa [decisionsAt, put, phase, distinct] using known
      · simpa [decisionsAt, phase] using known
    unfold decisionsBase at priorKnown
    split at priorKnown
    · rename_i prior
      exact impossiblePrior prior (Option.some.inj priorKnown).symm
    · cases priorKnown

private theorem recordedReply {m faulty c p req}
    (nonWork : ∀ id, req ≠ .work id) (recorded : RuleRunner.RequestRecorded (tailState m faulty c p) req) :
    (tailMail faulty).reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | grant id =>
    by_cases h3 : id = 3
    · subst id; cases faulty <;> intro missing <;> cases missing
    · by_cases h4 : id = 4
      · subst id; cases faulty <;> intro missing <;> cases missing
      · exact (recorded (by change (if id = 3 then some parentSlot else if id = 4 then some holderSlot else none) = none; simp [h3, h4])).elim
  | terminal id => exact (recorded rfl).elim
  | parent d =>
    cases faulty
    · by_cases same : d = duty
      · subst d; intro missing; cases missing
      · exact (recorded (by change pendingAt false d = none; simp [pendingAt, put, same])).elim
    · exact (recorded rfl).elim

theorem tailDispatchServed (m : OpaqueMerge.State) (faulty : Bool) (k : Nat)
    (shape : ∀ c p, p < 10 → NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p)) :
    ∀ e t, RuleRunner.Step (rulesOf faulty) (tailAt m faulty k) .dispatch e t → R12b.dispatchSelected e →
      ∃ n ≥ k, tailOwner (n % 10) = .dispatch ∧ SameService e (tailEvent faulty (n / 10) (n % 10)) := by
  intro e t step selected
  have hp : k % 10 < 10 := Nat.mod_lt _ (by decide)
  rcases classifyDispatch (shape _ _ hp) hp step selected with ⟨pos, rfl⟩ | ⟨pos, o, rfl⟩
  · refine ⟨k, Nat.le_refl k, ?_⟩
    rw [pos]
    exact ⟨rfl, Or.inl rfl⟩
  · refine ⟨k, Nat.le_refl k, ?_⟩
    rw [pos]
    exact ⟨rfl, Or.inr (Or.inr ⟨_, _, o, _, rfl, rfl⟩)⟩

theorem tailScopedQuiet (m : OpaqueMerge.State) (faulty : Bool) (k : Nat)
    (shape : ∀ c p, p < 10 → NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p)) :
    ∀ e t, RuleRunner.Step (rulesOf faulty) (tailAt m faulty k) .dispatch e t →
      ¬ R12b.scopedDispatchSelected (tailAt m faulty k) e := by
  intro e _ _
  have sh := shape (k / 10) (k % 10) (Nat.mod_lt _ (by decide))
  rintro (⟨i, _, _, _, ⟨_, _, phase⟩, _⟩ | ⟨_, _, _, attached, _⟩ |
    ⟨_, _, _, _, _, record⟩ | ⟨_, _, rejected, _⟩ | ⟨_, _, _, _, _, cancellation⟩)
  · exact noDrain sh phase
  · cases attached
  · obtain ⟨_, _, _, _, _, phase, _⟩ := record
    exact noDrain sh phase
  · exact noDecisionReject rejected
  · obtain ⟨_, ⟨_, _, phase⟩⟩ := cancellation.1
    exact noDrain sh phase

theorem tailTransportQuiet (m : OpaqueMerge.State) (faulty : Bool) (k : Nat)
    (shape : ∀ c p, p < 10 → NativeShape faulty c p (nativeAt (forkEnd m faulty).native faulty c p)) :
    ∀ p e next, RuleRunner.SenderStep (tailAt m faulty k) (tailMail faulty) p e next → ¬ R12b.senderSelected e := by
  intro p e next step selected
  have _pointShape := shape (k / 10) (k % 10) (Nat.mod_lt _ (by decide))
  cases step <;> try cases selected
  case offer => exact recordedReply (by assumption) (by assumption) (by assumption)
  case receive => exact recordedReply (by assumption) (by assumption) (by assumption)
  case retry => exact recordedReply (by assumption) (by assumption) (by assumption)
  case arrive =>
    expose_names
    have empty : (tailMail faulty).offered req = none := by
      have grants : ∀ other, grantMail.offered other = none :=
        CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl))
      cases faulty
      · exact CloseMail.receivedClearsOffers grants req
      · exact grants req
    cases empty.symm.trans offered

#print axioms grantAnswered
#print axioms onlyPending
#print axioms currentDuty
#print axioms answerPosition
#print axioms dispatchBaseSelected
#print axioms dispatchBase
#print axioms dispatchTimedSelected
#print axioms dispatchTimed
#print axioms dispatchTimedOffer
#print axioms noIdle
#print axioms activeLedger
#print axioms runningLedger
#print axioms noDrain
#print axioms sessionPosition
#print axioms classifyDispatch
#print axioms activeDecisionNotInvalid
#print axioms noDecisionReject
#print axioms recordedReply
#print axioms tailDispatchServed
#print axioms tailScopedQuiet
#print axioms tailTransportQuiet

end Engine.V7.Proofs.R12_20.Productive
