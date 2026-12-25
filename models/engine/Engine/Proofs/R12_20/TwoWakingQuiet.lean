import Engine.Proofs.R12_20.TwoWakingFork
import Engine.Proofs.R12b.Quiet

/-! Row 20 `twoWakingParents`, part 6: the two tails are fair.

At every tail sample the target parent holds the only slot and waits on
an unanswered person, the stopped root has no live architect, both earlier
answer duties are settled for their readers, and every request is
answered. Only the mutant's re-taken enqueue label is offered, and the
mutant tail takes it at every even sample. -/

namespace Engine.V7.Proofs.R12_20.TwoWaking

open Engine.V6 Contracts TimedFleet FairContinuation
open Engine.V7.Contracts.Proofs.R12a2
open Engine.V7.Proofs.R12b (atClock QuietAtExcept daemonSelected dispatchSelected
  senderSelected scopedDispatchSelected temporalFromPulseTail pulseTailScheduled pulseTailClock)

noncomputable section

/-- The original tail starts after the parent duty is paid, read and its
reply received; the mutant tail repeats the cut on the same clock. -/
def tailPoint : Bool → Nat → RuleRunner.State
  | false, n => atClock forkDelivered (1 + n)
  | true, n => atClock pNudged (1 + n)

/-! ### Tables at the cut -/

theorem tailWorld (faulty : Bool) (n : Nat) : world (tailPoint faulty n) = world pNudged := by
  cases faulty <;> rfl

theorem cutWaits {issue id : Nat} (found : (world pNudged).daemon.personWaits issue = some id) :
    issue = 1 ∧ id = 8 := by
  have table : (world pNudged).daemon.personWaits issue =
      put (put (put (put (put (fun _ : IssueId => (none : Option Nat)) 0 (some 2)) 0 none) 1 (some 6)) 1 none)
        1 (some 8) issue := rfl
  rw [table] at found
  by_cases one : issue = 1
  · subst issue
    simp [put] at found
    exact ⟨rfl, found.symm⟩
  · by_cases zero : issue = 0
    · subst issue
      simp [put] at found
    · simp [put, one, zero] at found

theorem cutAnswers (id : Nat) :
    (world pNudged).dispatch.personAnswers id =
      put (put (fun _ : Nat => (none : Option Unit)) 2 (some ())) 6 (some ()) id := rfl

theorem cutObligations (id : Nat) :
    (world pNudged).dispatch.obligations id =
      put (put (fun _ : Nat => (none : Option OwedRecord)) 4 (some ⟨rootKey, 0, 1⟩)) 7
        (some ⟨pKey, 0, 1⟩) id := rfl

theorem cutObligationCases {id : Nat} {owed : OwedRecord}
    (found : (world pNudged).dispatch.obligations id = some owed) :
    (id = 4 ∧ owed = ⟨rootKey, 0, 1⟩) ∨ (id = 7 ∧ owed = ⟨pKey, 0, 1⟩) := by
  rw [cutObligations] at found
  by_cases seven : id = 7
  · subst id
    simp [put] at found
    exact Or.inr ⟨rfl, found.symm⟩
  · by_cases four : id = 4
    · subst id
      simp [put] at found
      exact Or.inl ⟨rfl, found.symm⟩
    · simp [put, seven, four] at found

theorem cutAuthority {key : EscalationKey} {id : SessionId}
    (found : (world pNudged).daemon.architectAuthority key = some id) (current : key = pKey) : id = 5 := by
  subst key
  have table : (world pNudged).daemon.architectAuthority pKey = some 5 := rfl
  exact (Option.some.inj (table.symm.trans found)).symm

theorem rootNotCurrent (f : TimedFleet.State) (row : f.fleet.engine.world.dispatch.issues 0 = some R12b.RootShutdown.parked) :
    ¬ f.current rootKey := by
  rintro ⟨x, found, _, active⟩
  have same : R12b.RootShutdown.parked = x := Option.some.inj (row.symm.trans found)
  subst x
  rcases active with h | h | h | h <;> cases h

theorem cutParents (i : IssueId) :
    (world pNudged).dispatch.parents i =
      put (put (put (fun _ : IssueId => (none : Option IssueId)) 0 none) 1 none) 2 (some 1) i := rfl

/-! ### Slot, wait and idle -/

theorem tailSlotKey {faulty n k} (held : (fleet (tailPoint faulty n)).hasAdmittedSlot k) : k = pKey := by
  obtain ⟨res, member, same, _⟩ := held
  have singleton : res ∈ [pRes] := by cases faulty <;> exact member
  have only := List.mem_singleton.mp singleton
  subst res
  exact same.symm

theorem tailPersonWait (faulty : Bool) (n : Nat) : (world (tailPoint faulty n)).openPersonWait pKey := by
  cases faulty <;> exact ⟨8, pAsk, rfl, rfl, rfl, rfl⟩

theorem tailHasNoIdleOffer (faulty : Bool) (n : Nat) (k : EscalationKey) :
    ¬ NativeChoice.idleScope (tailPoint faulty n).fleet k := by
  intro idle
  have same := tailSlotKey idle.2.1
  subst k
  obtain ⟨id, ask, registered, committed, keyMatches, _⟩ := tailPersonWait faulty n
  exact idle.2.2.1 id ask registered committed keyMatches

theorem tailAttemptCases {faulty n id a} (found : (world (tailPoint faulty n)).daemon.attempts id = some a) :
    (id = 5 ∧ a = ⟨pKey, .architect, .running⟩) ∨ (id = 3 ∧ a = ⟨rootKey, .architect, .ended⟩) := by
  rw [tailWorld] at found
  exact cutAttemptCases found

/-! ### Daemon offers -/

theorem tailHasNoSilentReplacement (faulty : Bool) (n id attempt : Nat) {t : RuleRunner.State} :
    ¬ RuleRunner.Step (rules (arm faulty)) (tailPoint faulty n) .daemon (.replaceSilent id attempt) t := by
  intro move
  cases move
  expose_names
  have recorded : (world pNudged).dispatch.obligations id = some owed := by
    rw [← tailWorld faulty n]; exact duty
  rcases cutObligationCases recorded with ⟨_, rfl⟩ | ⟨_, rfl⟩
  · exact rootNotCurrent _ (by cases faulty <;> rfl) current
  · exact noPersonWait (tailPersonWait faulty n)

theorem tailHasNoUnreadDelivery (faulty : Bool) (n attempt : Nat)
    (which : NativeDuties.Duty) {next fleet finalization} :
    ¬ NativeDuties.Step (tailPoint faulty n).native.duties (tailPoint faulty n).fleet
      (tailPoint faulty n).native.finalization .daemon (.delivery which attempt) next fleet finalization := by
  intro offered
  cases offered
  expose_names
  cases which with
  | work id =>
    obtain ⟨owed, found, sameKey, _⟩ := openDuty
    have recorded : (world pNudged).dispatch.obligations id = some owed := by
      rw [← tailWorld faulty n]; exact found
    rcases cutObligationCases recorded with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
    · subst key
      exact rootNotCurrent _ (by cases faulty <;> rfl) current
    · subst key
      have author : attempt = 5 := cutAuthority (by rw [← tailWorld faulty n]; exact reader.1) rfl
      subst attempt
      have known : (tailPoint faulty n).native.duties.reads (.work 7, 5) = some pKey := by
        cases faulty <;> rfl
      have mismatch : some pKey = none := known.symm.trans fresh.1
      cases mismatch
  | refusal id =>
    obtain ⟨owed, found, _⟩ := openDuty
    cases faulty <;> cases found
  | parent childDuty =>
    obtain ⟨parentKey, _, ⟨entry, found⟩, _, _⟩ := openDuty
    cases faulty
    · have check : put (fun _ => (none : Option ParentDuty)) duty (some ⟨1, 2⟩) childDuty = some entry := found
      have sameDuty : childDuty = duty := by
        by_cases same : childDuty = duty
        · exact same
        · simp [put, same] at check
      subst childDuty
      have author : attempt = 5 := cutAuthority (by rw [← tailWorld false n]; exact reader.1) parentKey.symm
      subst attempt
      have known : (tailPoint false n).native.duties.reads (.parent duty, 5) = some pKey := rfl
      have mismatch : some pKey = none := known.symm.trans fresh.1
      cases mismatch
    · cases found

theorem tailNoRelease {faulty n res} (held : res ∈ (fleet (tailPoint faulty n)).occupied)
    (reason : (∃ why, (fleet (tailPoint faulty n)).grantReplies res.id = some (.refused why)) ∨
      ∃ row, (world (tailPoint faulty n)).dispatch.issues res.key.issue = some row ∧
        (row.key res.key.issue ≠ res.key ∨ row.row.status = .done ∨ row.row.status = .backlog ∨
          row.row.status = .icebox ∨ row.row.status = .triage)) : False := by
  have known : res ∈ [pRes] := by cases faulty <;> exact held
  have exactRes := List.mem_singleton.mp known
  subst res
  rcases reason with ⟨why, denied⟩ | ⟨row, found, ended⟩
  · cases faulty <;> cases denied
  · have found' : some pWorking = some row := by cases faulty <;> exact found
    have same := Option.some.inj found'
    subst row
    rcases ended with stale | done | stopped | suspended | triage
    · exact stale rfl
    · cases done
    · cases stopped
    · cases suspended
    · cases triage

theorem tailRetiresNothing {faulty n id a row}
    (found : (world (tailPoint faulty n)).daemon.attempts id = some a)
    (current : (world (tailPoint faulty n)).dispatch.issues a.key.issue = some row)
    (stale : a.key.epoch < row.row.basis.epoch ∨ (tailPoint faulty n).staleNativeIncumbent id a)
    (live : a.phase ≠ .ended) : False := by
  rcases tailAttemptCases found with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
  · have sameRow : pWorking = row := by
      have known : some pWorking = some row := by cases faulty <;> exact current
      exact Option.some.inj known
    subst row
    rcases stale with older | native
    · exact Nat.lt_irrefl 0 older
    · obtain ⟨_, _, _, ticket, epoch, _, _, _, stamp, below⟩ := native
      have exactEpoch : epoch = 0 := by
        cases faulty <;> exact congrArg OpaqueModeDrain.Effect.epoch (Option.some.inj stamp).symm
      subst epoch
      cases faulty <;> exact Nat.lt_irrefl 0 below
  · exact live rfl

private def tailPulse (faulty : Bool) (event : RuleRunner.Event) : Prop :=
  faulty = true ∧ event = .fleet enqueueLabel

private theorem onlyCurrentChildDuty {faulty n k clock}
    (cause : k.cause = .childOverdue)
    (current : k.current (world (tailPoint faulty n)))
    (episode : (fleet (tailPoint faulty n)).engine.firstOrRearmed k clock) :
    k = duty := by
  obtain ⟨link, parentRow, childRow, parentFound, childFound, parentKey, childCurrent, _, _⟩ := current
  rw [tailWorld] at link parentFound childFound
  rw [cutParents] at link
  have childId : k.child.issue = 2 := by
    by_cases atId : k.child.issue = 2
    · exact atId
    · by_cases one : k.child.issue = 1
      · rw [one] at link; simp [put] at link
      · by_cases zero : k.child.issue = 0
        · rw [zero] at link; simp [put] at link
        · simp [put, atId, one, zero] at link
  have parentId : k.parent.issue = 1 := by
    rw [childId] at link
    simp [put] at link
    exact link.symm
  have p : parentRow = pWorking := by
    rw [parentId] at parentFound
    have found : some pWorking = some parentRow := parentFound
    exact (Option.some.inj found).symm
  have c : childRow = childTodo := by
    rw [childId] at childFound
    have found : some childTodo = some childRow := childFound
    exact (Option.some.inj found).symm
  have zero : k.episode = 0 := by
    rcases episode with first | ⟨_, _, _, previous, _⟩
    · exact first
    · cases faulty <;> cases previous
  subst parentRow childRow
  have sameParent : k.parent = pKey := by rw [← parentKey, parentId]; rfl
  have sameChild : k.child = childKey := by rw [← childCurrent, childId]; rfl
  rcases k with ⟨p, c, role, issueEpisode⟩
  change p = pKey at sameParent
  change c = childKey at sameChild
  change role = .childOverdue at cause
  change issueEpisode = 0 at zero
  subst p c role issueEpisode
  rfl

private theorem tailAdmittedLive {faulty n k}
    (held : (fleet (tailPoint faulty n)).hasAdmittedSlot k) :
    LiveOrReplacing (world (tailPoint faulty n)) k := by
  have same := tailSlotKey held
  subst k
  cases faulty <;> exact ⟨5, ⟨pKey, .architect, .running⟩, rfl, rfl, rfl, Or.inl rfl⟩

private theorem tailNoPending (faulty : Bool) (n id : Nat) (ticket : StartClock) :
    ¬ (tailPoint faulty n).fleet.pending id ticket := by
  intro pending
  rcases tailAttemptCases pending.2.2 with ⟨_, shape⟩ | ⟨_, shape⟩ <;>
    cases congrArg Attempt.phase shape

private theorem tailDaemonBase {faulty n action next}
    (step : Fleet.Step (fleet (tailPoint faulty n)) .daemon action next)
    (guard : (tailPoint faulty n).fleet.baseGuard action)
    (selected : DaemonHandler (.base action) ∨ ∃ id req, action = .work (.enqueue id req)) :
    tailPulse faulty (.fleet (.base action)) := by
  rcases selected with handler | ⟨_, _, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      case reserve =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        have free := (by assumption : (fleet (tailPoint faulty n)).occupied.length <
          (fleet (tailPoint faulty n)).engine.capacity)
        cases faulty <;> exact (Nat.lt_irrefl 1 free).elim
      case release =>
        cases step
        cases ‹Admission.Step _ _ _ _›
        exact (tailNoRelease (by assumption) (by assumption)).elim
    case engine event =>
      cases event <;> try cases handler
      case enqueue pkey =>
        cases step
        cases ‹V7.Step _ _ _ _›
        case overdueChild =>
          expose_names
          have same := onlyCurrentChildDuty (faulty := faulty) (n := n) cause current episode
          subst pkey
          cases faulty
          · cases new
          · exact ⟨rfl, rfl⟩
        case reportRepeatedFailure =>
          expose_names
          cases faulty <;> cases recorded
      case engine e =>
        cases e <;> try cases handler
        case wakePersonWait issue =>
          obtain ⟨id, ask, row, registration, answer, _⟩ := guard
          rw [tailWorld] at registration answer
          obtain ⟨rfl, rfl⟩ := cutWaits registration
          rw [cutAnswers] at answer
          simp [put] at answer
        case nudgeArchitect id =>
          cases step
          cases ‹V7.Step _ _ _ _›
          cases ‹Move _ _ _ _›
          expose_names
          rw [tailWorld] at recorded once live
          rcases cutObligationCases recorded with ⟨rfl, rfl⟩ | ⟨rfl, rfl⟩
          · rcases cutAttemptCases live with ⟨_, shape⟩ | ⟨_, shape⟩ <;> cases shape
          · cases once
  · cases step
    cases ‹WorkStep _ _ _ _›
    expose_names
    cases ‹DispatchDuty› with
    | deliver id => obtain ⟨_, _, found, _⟩ := ready; cases faulty <;> cases found
    | commit id decision => obtain ⟨_, _, _, found, _⟩ := ready; cases faulty <;> cases found

private def tailDaemonTimed : TimedFleet.Event → Prop
  | .start .. => True
  | .base action => DaemonHandler (.base action) ∨ ∃ id req, action = .work (.enqueue id req)
  | event => DaemonHandler event

private theorem tailTimedOffer {faulty n e t}
    (move : TimedFleet.Step (tailPoint faulty n).fleet .daemon e t)
    (selected : tailDaemonTimed e) : tailPulse faulty (.fleet e) := by
  cases move
  case base => exact tailDaemonBase (by assumption) (by assumption) selected
  case start =>
    cases ‹Fleet.Step _ _ _ _›
    expose_names
    have held := (‹_ ∧ (fleet (tailPoint faulty n)).hasAdmittedSlot _›).2
    exact (unique (tailAdmittedLive held)).elim
  case worker =>
    expose_names
    cases move
    have worker := (‹V7.Step _ _ _ _›).workerIntentStampsTurn
    obtain ⟨_, _, _, _, committed, _, _, _⟩ := worker
    cases faulty <;> cases committed
  case send => exact (tailNoPending _ _ _ _ (by assumption)).elim
  case timeout => exact (tailNoPending _ _ _ _ (by assumption)).elim
  case retire => exact (tailNoPending _ _ _ _ (by assumption)).elim
  case finishRelease =>
    obtain ⟨_, actor⟩ : ∃ who, (tailPoint faulty n).fleet.releaseActor = some who :=
      ⟨_, by assumption⟩
    cases faulty <;> cases actor
  all_goals cases selected

private theorem tailTimedIsSelected {e : TimedFleet.Event} (h : DaemonHandler e) : tailDaemonTimed e := by
  cases e <;> first | exact h | exact Or.inl h | trivial

private theorem tailOwnsTimedOffer {faulty n event t e}
    (move : RuleRunner.Step (rules (arm faulty)) (tailPoint faulty n) .daemon event t)
    (timed : timedEvent event = some e) (selected : tailDaemonTimed e) : tailPulse faulty event := by
  cases move <;> try simp [timedEvent, RuleRunner.Event.capturedFleet] at timed
  case fleet =>
    subst e
    exact tailTimedOffer (Audit.originalStep (by assumption)) selected
  case admission =>
    subst e
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact tailTimedOffer (by assumption) selected
      | contradiction
  case parent =>
    subst e
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact tailTimedOffer (by assumption) selected
      | exact ⟨by cases faulty <;> first | rfl | contradiction, rfl⟩
      | (cases faulty <;> contradiction)
  case gap =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (tailPoint faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases tracked
  case dropChildFailureDuty => cases faulty <;> cases (‹RuleRunner.ChildFailureDrop _ _ _ _ _›).fault
  case gapDropChildFailureDuty =>
    obtain ⟨_, tracked⟩ : ∃ cursor, (tailPoint faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases tracked
  case acceptReady => subst e; exact False.elim selected
  case recoverReady => subst e; exact False.elim selected
  case dutyInput =>
    cases ‹NativeDuties.Duty› <;> try simp at timed
    subst e
    exact False.elim selected
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at timed
    all_goals try (cases ‹NativeDuties.Duty› <;>
      dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at timed)
    all_goals try contradiction
    all_goals try subst e
    all_goals first | exact False.elim selected |
      exact False.elim (selected.elim (fun h => h) (by rintro ⟨_, _, h⟩; cases h))

/-! ### Dispatch offers -/

private theorem tailGrantAnswered {faulty n id res}
    (sent : (fleet (tailPoint faulty n)).grants id = some res) :
    (fleet (tailPoint faulty n)).grantReplies id ≠ none := by
  by_cases three : id = 3
  · subst id; cases faulty <;> intro missing <;> cases missing
  · by_cases five : id = 5
    · subst id; cases faulty <;> intro missing <;> cases missing
    · have table : (fleet (tailPoint faulty n)).grants id =
          put (put (fun _ : Nat => (none : Option Admission.Reservation)) 3 (some R12b.RootShutdown.res)) 5
            (some pRes) id := by cases faulty <;> rfl
      rw [table] at sent
      simp [put, three, five] at sent

private theorem tailPendingDuty {faulty n k clock}
    (sent : (fleet (tailPoint faulty n)).engine.pending k = some clock) :
    faulty = false ∧ k = duty := by
  cases faulty
  · refine ⟨rfl, ?_⟩
    by_cases same : k = duty
    · exact same
    · change put (fun _ => (none : Option ParentDuty)) duty (some ⟨1 + 0, 1 + 0 + 1⟩) k = some clock at sent
      simp [put, same] at sent
  · cases sent

private theorem tailOwedDuty {faulty n k clock}
    (sent : (fleet (tailPoint faulty n)).engine.owed k = some clock) :
    faulty = false ∧ k = duty := by
  cases faulty
  · refine ⟨rfl, ?_⟩
    by_cases same : k = duty
    · exact same
    · change put (fun _ => (none : Option ParentDuty)) duty (some ⟨1, 2⟩) k = some clock at sent
      simp [put, same] at sent
  · cases sent

private theorem tailTerminalAnswered {faulty n id req}
    (sent : (fleet (tailPoint faulty n)).finalRequests id = some req)
    (pending : (fleet (tailPoint faulty n)).finalReplies id = none) : False := by
  by_cases four : id = 4
  · subst id; cases faulty <;> cases pending
  · have table : (fleet (tailPoint faulty n)).finalRequests id =
        put (fun _ : Nat => (none : Option TerminalRequest)) 4 (some R12b.RootShutdown.request) id := by
      cases faulty <;> rfl
    rw [table] at sent
    simp [put, four] at sent

private theorem tailAsksCommitted {faulty n id ask}
    (authored : (world (tailPoint faulty n)).agents.personAskIntents id = some ask)
    (fresh : (world (tailPoint faulty n)).dispatch.personAsks id = none) : False := by
  rw [tailWorld] at authored fresh
  by_cases two : id = 2
  · subst id; cases fresh
  · by_cases six : id = 6
    · subst id; cases fresh
    · by_cases eight : id = 8
      · subst id; cases fresh
      · have table : (world pNudged).agents.personAskIntents id =
            put (put (put (fun _ : Nat => (none : Option PersonAsk)) 2 (some ⟨rootKey, 0, .issueProgress⟩)) 6
              (some pAsk)) 8 (some pAsk) id := rfl
        rw [table] at authored
        simp [put, two, six, eight] at authored

private theorem tailDispatchBase {faulty n action next}
    (step : Fleet.Step (fleet (tailPoint faulty n)) .dispatch action next)
    (selected : DispatchHandler (.base action) ∨
      ∃ id, action = .engine (.engine (.commitAsk id))) : False := by
  rcases selected with handler | ⟨id, rfl⟩
  · cases action <;> try cases handler
    case admission event =>
      cases event <;> try cases handler
      cases step
      cases ‹Admission.Step _ _ _ _›
      exact tailGrantAnswered (by assumption) (by assumption)
    case work event =>
      cases event <;> try cases handler
      cases step
      cases ‹WorkStep _ _ _ _› <;> expose_names <;> cases faulty <;> cases sent
    case terminal event =>
      cases event <;> try cases handler
      cases step
      cases ‹TerminalStep _ _ _ _› <;> expose_names <;> exact tailTerminalAnswered sent pending
    case engine event =>
      cases event <;> try cases handler
      all_goals cases step
      all_goals cases ‹V7.Step _ _ _ _›
      case commitDuty =>
        expose_names
        obtain ⟨rfl, rfl⟩ := tailPendingDuty sent
        cases fresh
      case refuseStaleDuty =>
        expose_names
        obtain ⟨rfl, rfl⟩ := tailPendingDuty sent
        exact stale cutCurrent
      case cancelParentChoice =>
        expose_names
        obtain ⟨clock, found⟩ := Option.isSome_iff_exists.mp received
        obtain ⟨rfl, rfl⟩ := tailOwedDuty found
        exact stale cutCurrent
      all_goals expose_names
      all_goals first
        | (cases faulty <;> cases refused)
        | (cases faulty <;> cases sent)
        | (cases faulty <;> cases decided)
  · cases step
    cases ‹V7.Step _ _ _ _›
    cases ‹Move _ _ _ _›
    expose_names
    exact tailAsksCommitted authored fresh

private theorem tailActiveLedger (faulty : Bool) (n i : Nat) :
    ∃ mode, ((tailPoint faulty n).native.drain.ledger (tailPoint faulty n).fleet i).phase = .active mode := by
  let s := tailPoint faulty n
  change ∃ mode, (s.native.drain.ledger s.fleet i).phase = .active mode
  have noControl : s.native.drain.control i = none := by cases faulty <;> rfl
  unfold NativeDrain.State.ledger
  rw [noControl]
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> exact ⟨_, rfl⟩

private theorem tailNoDrain {faulty n i old target}
    (draining : ((tailPoint faulty n).native.drain.ledger (tailPoint faulty n).fleet i).phase =
      .draining old target) : False := by
  obtain ⟨mode, active⟩ := tailActiveLedger faulty n i
  cases active.symm.trans draining

private theorem tailScopedQuiet (faulty : Bool) (n : Nat) (e : RuleRunner.Event) :
    ¬ scopedDispatchSelected (tailPoint faulty n) e := by
  rintro (⟨i, epoch, addr, source, ⟨a, b, phase⟩, _⟩ | ⟨i, epoch, source, attached, _⟩ |
    ⟨i, epoch, dutyId, disp, _, record⟩ | ⟨id, decision, rejected, _⟩ |
    ⟨i, attempt, source, successor, _, cancellation⟩)
  · exact tailNoDrain phase
  · cases faulty <;> cases attached
  · obtain ⟨_, _, _, _, target, phase, _⟩ := record
    exact tailNoDrain phase
  · obtain ⟨_, _, known, _⟩ := rejected.1
    cases faulty <;> cases known
  · obtain ⟨_, ⟨a, b, phase⟩⟩ := cancellation.1
    exact tailNoDrain phase

private theorem tailRecordedReply {faulty n req}
    (nonWork : ∀ id, req ≠ .work id)
    (recorded : RuleRunner.RequestRecorded (tailPoint faulty n) req) :
    (tailMail faulty).reply req ≠ none := by
  cases req with
  | work id => exact (nonWork id rfl).elim
  | grant id =>
    by_cases three : id = 3
    · subst id; cases faulty <;> intro missing <;> cases missing
    · by_cases five : id = 5
      · subst id; cases faulty <;> intro missing <;> cases missing
      · have noRecord : (fleet (tailPoint faulty n)).grants id = none := by
          cases faulty <;> change put (put (fun _ => (none : Option Admission.Reservation)) 3 (some _)) 5
            (some _) id = none <;> simp [put, three, five]
        exact (recorded noRecord).elim
  | terminal id =>
    by_cases four : id = 4
    · subst id; cases faulty <;> intro missing <;> cases missing
    · have noRecord : (fleet (tailPoint faulty n)).finalRequests id = none := by
        cases faulty <;> change put (fun _ => (none : Option TerminalRequest)) 4 (some _) id = none <;>
          simp [put, four]
      exact (recorded noRecord).elim
  | parent childDuty =>
    cases faulty
    · by_cases same : childDuty = duty
      · subst childDuty; intro missing; cases missing
      · have noRecord : (fleet (tailPoint false n)).engine.pending childDuty = none := by
          change put (fun _ => (none : Option ParentDuty)) duty (some ⟨1 + 0, 1 + 0 + 1⟩) childDuty = none
          simp [put, same]
        exact (recorded noRecord).elim
    · exact (recorded rfl).elim

private theorem tailNoOffers (faulty : Bool) (req : RuleRunner.RequestRef) : (tailMail faulty).offered req = none := by
  have base : ∀ other, mailAll.offered other = none :=
    CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (CloseMail.receivedClearsOffers (fun _ => rfl)))
  cases faulty
  · exact CloseMail.receivedClearsOffers base req
  · exact base req

private theorem tailSenderQuiet (faulty : Bool) (n : Nat)
    {p action next} (step : RuleRunner.SenderStep (tailPoint faulty n) (tailMail faulty) p action next) :
    ¬ senderSelected action := by
  intro selected
  cases step <;> try cases selected
  case offer => exact tailRecordedReply (by assumption) (by assumption) (by assumption)
  case receive => exact tailRecordedReply (by assumption) (by assumption) (by assumption)
  case retry => exact tailRecordedReply (by assumption) (by assumption) (by assumption)
  case arrive =>
    expose_names
    have empty := tailNoOffers faulty req
    cases empty.symm.trans offered

private theorem tailDaemonQuiet (faulty : Bool) (n : Nat)
    {e next} (step : RuleRunner.Step (rules (arm faulty)) (tailPoint faulty n) .daemon e next)
    (selected : daemonSelected e) : tailPulse faulty e := by
  rcases selected with ⟨timed, label, handler⟩ | ⟨k, id, label⟩ | ⟨id, request, label⟩ | localEvent
  · exact tailOwnsTimedOffer step label (tailTimedIsSelected handler)
  · exact tailOwnsTimedOffer step label trivial
  · exact tailOwnsTimedOffer step label (Or.inr ⟨id, request, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case gap event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals obtain ⟨_, found⟩ : ∃ cursor, (tailPoint faulty n).gap = some cursor := ⟨_, by assumption⟩
    all_goals cases faulty <;> cases found
  case request event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals obtain ⟨_, found⟩ : ∃ cursor, (tailPoint faulty n).request = some cursor := ⟨_, by assumption⟩
    all_goals cases faulty <;> cases found
  case queueExpired => cases step; exact (tailNoPending _ _ _ _ (by assumption)).elim
  case workerClock event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals cases ‹NativeWorker.Step _ _ _ _ _ _ _ _ _›
    all_goals obtain ⟨id, worker, found⟩ : ∃ id worker,
      (world (tailPoint faulty n)).daemon.attempts id = some ⟨worker, .worker, .running⟩ := ⟨_, _, by assumption⟩
    all_goals rcases tailAttemptCases found with ⟨_, shape⟩ | ⟨_, shape⟩ <;> cases shape
  case replaceSilent => exact (tailHasNoSilentReplacement faulty n _ _ step).elim
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    cases ‹NativeDrain.Step _ _ _ _ _ _›
    obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
    exact (tailNoDrain (faulty := faulty) (n := n) phase).elim
  case retireOlder =>
    cases step
    exact (tailRetiresNothing (by assumption) (by assumption) (by assumption) (by assumption)).elim
  case recoverReady =>
    cases step
    obtain ⟨id, frame, found⟩ : ∃ id frame, (tailPoint faulty n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases faulty <;> cases found
  case retireReady =>
    cases step
    obtain ⟨id, frame, found⟩ : ∃ id frame, (tailPoint faulty n).native.savedReady id = some frame :=
      ⟨_, _, by assumption⟩
    cases faulty <;> cases found
  case applyCarriedWorkerNudge =>
    cases step
    obtain ⟨attempt, owed, stamp, enabled⟩ : ∃ attempt owed stamp,
      (tailPoint faulty n).carriedWorkerNudgeEnabled attempt owed stamp := ⟨_, _, _, by assumption⟩
    obtain ⟨_, tracked, _⟩ := enabled
    cases faulty <;> cases tracked

private def tailDispatchTimed : TimedFleet.Event → Prop
  | .base action => DispatchHandler (.base action) ∨ ∃ id, action = .engine (.engine (.commitAsk id))
  | event => DispatchHandler event

private theorem tailNativeDispatchTimed {faulty n event t}
    (edge : TimedFleet.Step (tailPoint faulty n).fleet .dispatch event t)
    (selected : tailDispatchTimed event) : False := by
  cases edge
  exact tailDispatchBase (by assumption) selected

private theorem tailDispatchTimedOffer {faulty n e t event}
    (edge : RuleRunner.Step (rules (arm faulty)) (tailPoint faulty n) .dispatch e t)
    (label : timedEvent e = some event) (selected : tailDispatchTimed event) : False := by
  cases edge <;> try dsimp [timedEvent, RuleRunner.Event.capturedFleet, NativeDuties.Event.timedEvent] at label <;>
    try contradiction
  case fleet =>
    cases label
    exact tailNativeDispatchTimed (Audit.originalStep (by assumption)) selected
  case admission =>
    cases label
    cases ‹AdmissionControls.MoveWith _ _ _ _ _› <;> first
      | exact tailNativeDispatchTimed (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact selected.elim (fun h => h)
          (by rintro ⟨_, h⟩; cases h))
      | contradiction
  case parent =>
    cases label
    cases ‹ParentCapacityControls.MoveWith _ _ _ _ _› <;> first
      | exact tailNativeDispatchTimed (by assumption) selected
      | (cases ‹AdmissionControls.DispatchObservation _ _ _› <;> exact selected.elim (fun h => h)
          (by rintro ⟨_, h⟩; cases h))
      | (cases faulty <;> contradiction)
  case gap =>
    obtain ⟨_, found⟩ : ∃ cursor, (tailPoint faulty n).gap = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases found
  case eligibility =>
    cases label
    exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)
  case duties =>
    cases ‹NativeDuties.Event› <;> try dsimp [timedEvent, NativeDuties.Event.timedEvent] at label
    all_goals try (cases ‹NativeDuties.Duty› <;> dsimp [timedEvent, NativeDuties.Event.timedEvent] at label)
    all_goals cases label
    all_goals first | exact selected | exact selected.elim (fun h => h) (by rintro ⟨_, h⟩; cases h)

private theorem tailLedgerRunning (faulty : Bool) (n i : Nat) :
    let s := tailPoint faulty n
    (s.native.drain.ledger s.fleet i).process = .running := by
  let s := tailPoint faulty n
  change (s.native.drain.ledger s.fleet i).process = .running
  have noControl : s.native.drain.control i = none := by cases faulty <;> rfl
  unfold NativeDrain.State.ledger
  rw [noControl]
  cases (NativeDrain.world s.fleet).dispatch.issues i <;> rfl

private theorem tailDispatchQuiet (faulty : Bool) (n : Nat)
    {e next} (step : RuleRunner.Step (rules (arm faulty)) (tailPoint faulty n) .dispatch e next)
    (selected : dispatchSelected e) : False := by
  rcases selected with ⟨event, label, handler⟩ | ⟨id, label⟩ | localEvent
  · exact tailDispatchTimedOffer step label (by cases event <;> first | exact handler | exact Or.inl handler)
  · exact tailDispatchTimedOffer step label (Or.inr ⟨id, rfl⟩)
  cases e <;> try (change False at localEvent; contradiction)
  case request event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    obtain ⟨_, found⟩ : ∃ cursor, (tailPoint faulty n).request = some cursor := ⟨_, by assumption⟩
    cases faulty <;> cases found
  case duties event =>
    cases event <;> try (change False at localEvent; contradiction)
    case session =>
      cases step
      cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
      obtain ⟨attempt, failure, found⟩ : ∃ attempt failure,
        (tailPoint faulty n).native.duties.failures attempt = some failure := ⟨_, _, by assumption⟩
      cases faulty <;> cases found
    case finalized =>
      cases step
      · cases ‹NativeDuties.Step _ _ _ _ _ _ _ _›
        cases ‹NativeFinalization.Step _ _ _ _ _ _›
        obtain ⟨_, found⟩ : ∃ result, (tailPoint faulty n).native.finalization.outcomes _ = some result :=
          ⟨_, by assumption⟩
        cases faulty <;> cases found
      · expose_names
        cases faulty <;> simp [arm, rules, RuleRunner.Rules.creditsWrongDelivery] at fault
      · cases faulty <;> contradiction
  case finalization event =>
    cases event <;> try (change False at localEvent; contradiction)
    cases step
    cases ‹NativeFinalization.StepWith _ _ _ _ _ _ _›
    obtain ⟨_, found⟩ : ∃ result, (tailPoint faulty n).native.finalization.recorded _ = some result :=
      ⟨_, by assumption⟩
    cases faulty <;> cases found
  case workerDueSource event =>
    cases step
    cases ‹WorkerDueSource.Step _ _ _ _ _ _ _›
    obtain ⟨attempt, since, due, found⟩ : ∃ attempt since due,
      (tailPoint faulty n).native.workers.due (attempt, since) = some due := ⟨_, _, _, by assumption⟩
    cases faulty <;> cases found
  case openChoice =>
    cases step
    exact tailHasNoIdleOffer faulty n _ (by assumption)
  case drain event =>
    cases event <;> try (change False at localEvent; contradiction)
    all_goals cases step
    all_goals cases ‹NativeDrain.Step _ _ _ _ _ _›
    all_goals expose_names
    case boot =>
      have impossible := (tailLedgerRunning faulty n _).symm.trans down
      cases impossible
    all_goals first
      | exact tailNoDrain (faulty := faulty) (n := n) (by assumption)
      | (obtain ⟨_, old, target, phase⟩ := (‹NativeDrain.InDrain _ _ _›)
         exact tailNoDrain (faulty := faulty) (n := n) phase)

theorem tailQuietPoint (faulty : Bool) (n : Nat) :
    QuietAtExcept (rules (arm faulty)) (tailPoint faulty n) (tailMail faulty) (tailPulse faulty) := by
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · intro e next edge selected
    exact tailDaemonQuiet faulty n edge selected
  · intro e next edge selected
    exact (tailDispatchQuiet faulty n edge selected).elim
  · intro p action next edge
    exact tailSenderQuiet faulty n edge
  · intro which attempt next f z
    exact tailHasNoUnreadDelivery faulty n attempt which
  · intro e _ _
    exact tailScopedQuiet faulty n e

/-! ### Temporal -/

private theorem uniformPolicy {rules : Rules} (r : Runner rules) (uniform : r.originalUntil = 0) (n : Nat) :
    r.policy n = rules := by
  simp [Runner.policy, uniform]

private theorem originalTailTemporal : Temporal originalTail := by
  apply temporalFromPulseTail (finish := 0) (pulse := tailPulse false)
  · intro n _
    rw [uniformPolicy originalTail rfl n]
    exact tailQuietPoint false n
  · intro e selected
    cases selected.1
  · intro n deadline
    refine ⟨deadline + n, by omega, ?_⟩
    change deadline ≤ 1 + (deadline + n)
    omega
  · intro n episode active
    cases active
  · rfl

private theorem mutantTailTemporal : Temporal mutantTail := by
  apply temporalFromPulseTail (finish := 0) (pulse := tailPulse true)
  · intro n _
    rw [uniformPolicy mutantTail rfl n]
    exact tailQuietPoint true (n / 2)
  · intro e selected
    rw [selected.2]
    exact pulseTailScheduled _ _ _ _ _ _
  · exact pulseTailClock _ _ _ _ _ _
  · intro n episode active
    cases active
  · rfl

local macro "prefix_cases " n:Lean.Parser.Tactic.elimTarget : tactic =>
  `(tactic| rcases $n with _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ |
    _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | _ | later)

set_option maxHeartbeats 4000000 in
private theorem fullPrefixNoCarry (faulty : Bool) : (fullPrefix faulty).ReleaseCarry := by
  intro n before episode active _
  prefix_cases n <;> first | omega | (cases faulty <;> cases active)

theorem twoWakingPairTemporal : Temporal originalRun ∧ Temporal mutantRun :=
  ⟨(fullPrefix false).temporalJoin originalTail rfl originalTailStarts (fullPrefixEnds false).2.symm
      (fullPrefixNoCarry false) originalTailTemporal,
    (fullPrefix true).temporalJoin mutantTail rfl mutantTailStarts (fullPrefixEnds true).2.symm
      (fullPrefixNoCarry true) mutantTailTemporal⟩

#print axioms tailWorld
#print axioms cutWaits
#print axioms cutObligationCases
#print axioms tailHasNoIdleOffer
#print axioms tailHasNoSilentReplacement
#print axioms tailHasNoUnreadDelivery
#print axioms tailNoRelease
#print axioms tailRetiresNothing
#print axioms tailQuietPoint
#print axioms twoWakingPairTemporal

end

end Engine.V7.Proofs.R12_20.TwoWaking
